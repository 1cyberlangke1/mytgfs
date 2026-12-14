package telegramstore

// 断点续传上传。
//
// Telegram 的上传协议是按 (file_id, file_part) 逐片存到服务端临时区，
// 分片可以乱序、重复发送，只要在临时区过期前把 0..n-1 片补齐即可。
// 因此续传需要三样东西：
//   - 稳定的 file_id：由调用方按内容决定，重启后仍指向同一份临时文件
//   - 已发分片位图：持久化到本地，重试时跳过
//   - 分片大小：必须与首次一致，否则 FILE_PARTS_INVALID
//
// 大文件阈值与 Telegram 一致：<=10MB 用 upload.saveFilePart，
// 更大的用 upload.saveBigFilePart（需要带总分片数）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"mytgfs/internal/i18n"
)

const (
	// uploadMaxPartSize 是协议允许的最大片大小。
	// 512KB × 4000 片恰好覆盖 2GB 上限，任何尺寸都不需要更小的片：
	// 小片只会让中等文件多发几倍的 RPC（第三方客户端同样固定 512KB）。
	uploadMaxPartSize = 512 * 1024
	// uploadMaxParts 是 upload.saveFilePart 的分片数上限（0..3999）。
	uploadMaxParts = 4000
	// uploadBigLimit 决定用 saveFilePart 还是 saveBigFilePart。
	uploadBigLimit = 10 * 1024 * 1024
	// defaultUploadWorkers 是没配置 upload_parallel 时的并发分片数。
	defaultUploadWorkers = 4
)

// resumeSaveInterval 是断点落盘间隔：按时间而不是片数，
// 网络快时少写盘、慢时不丢太多进度。用 var 便于同包测试注入短间隔。
var resumeSaveInterval = 2 * time.Second

// resumeSaveKey 唯一定位一笔正在落盘的断点（断点键 + 临时文件号）。
type resumeSaveKey struct {
	key    string
	fileID int64
}

// UploadResume 是一次未完成上传的断点。
type UploadResume struct {
	// FileID 是 Telegram 侧临时文件 ID，续传必须沿用。
	FileID int64 `json:"file_id"`
	// PartSize 是首次上传时的分片大小，续传必须一致。
	PartSize int `json:"part_size"`
	// TotalParts 是总分片数，兼容 file_id 复用时校验。
	TotalParts int `json:"total_parts"`
	// Done 是已确认写入的分片序号，升序。
	Done []int `json:"done"`
}

// ResumeStore 持久化上传断点。
//
// 输入：key 由调用方决定（建议内容 sha256）；输出：断点或 nil
// 预期：实现要能跨进程重启存活；文件不存在视为没有断点
type ResumeStore interface {
	Load(key string) (*UploadResume, error)
	Save(key string, r *UploadResume) error
	Clear(key string) error
}

// SetResumeStore 注入断点存储。
//
// 输入：rs 断点存储，可为 nil（此时退化为一次性上传）
// 输出：无
// 预期：只影响 UploadResumable，普通 Upload 行为不变
func (s *Store) SetResumeStore(rs ResumeStore) { s.resumeStore = rs }

// UploadOption 调整单次上传的行为。
type UploadOption func(*uploadOpts)

// uploadOpts 是一次上传的可选参数。
type uploadOpts struct {
	progress func(done, size int64)
	// thumbPath 是本地小图路径：作为文档缩略图随消息一起发出去
	thumbPath string
}

// WithUploadProgress 让上传按已完成字节汇报进度。
//
// 输入：fn 每次分片落地后回调（done 已完成字节，size 总字节）
// 输出：UploadOption
// 预期：回调可能在多个分片协程里并发触发，实现要自己保证线程安全；
//
//	回调里不要做重活，每片都会调一次
func WithUploadProgress(fn func(done, size int64)) UploadOption {
	return func(o *uploadOpts) { o.progress = fn }
}

// WithUploadThumb 指定这次上传要附带的缩略图文件。
//
// 输入：path 本地小图路径（JPEG，建议长边 256、≤32KB）；空表示不带
// 输出：UploadOption
// 预期：文件读不到或超限时不阻断上传，只丢掉缩略图
func WithUploadThumb(path string) UploadOption {
	return func(o *uploadOpts) { o.thumbPath = path }
}

// UploadResumable 上传文件并在中断后从断点继续。
//
// 输入：r 随机读源；size 字节数；key 断点键（空表示不续传）；name/mime/caption 同 Upload；
// opts 可选（进度回调）
// 输出：新消息的 Part
// 预期：
//   - 断点存在且分片大小一致时跳过已完成分片
//   - 断点失效（临时区过期/片数不符）时清空重传一次
//   - sendMedia 成功后才清断点，所以发送失败也能只重发最后一步
func (s *Store) UploadResumable(ctx context.Context, r io.ReaderAt, size int64, key, name, mime, caption string, opts ...UploadOption) (*Part, error) {
	var o uploadOpts
	for _, fn := range opts {
		fn(&o)
	}
	if size < 0 || size > MaxFileSize {
		return nil, ErrTooLarge
	}
	// access_hash 过期时 retryStale 会清缓存并整段重跑，闭包里重新 resolve
	var part *Part
	err := retryStaleErr(s, func() error {
		ch, rerr := s.resolve(ctx)
		if rerr != nil {
			return rerr
		}
		p, uerr := s.uploadOnce(ctx, ch, r, size, key, name, mime, caption, o)
		if uerr != nil {
			return uerr
		}
		part = p
		return nil
	})
	if err != nil {
		return nil, err
	}
	return part, nil
}

// uploadOnce 用给定的频道信息跑一次完整上传。
//
// 输入：ch 已解析的频道；r/size/key/name/mime/caption 文件与断点信息；o 上传选项
// 输出：上传好的 Part；失败返回原始错误
// 预期：分片走断点续传；服务端临时区失效时清断点整份重传一次
func (s *Store) uploadOnce(ctx context.Context, ch *tg.Channel, r io.ReaderAt, size int64, key, name, mime, caption string, o uploadOpts) (*Part, error) {
	peer := &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}
	// 缩略图先传：失败只丢缩略图，不阻断主文件
	thumb := s.sendThumb(ctx, o.thumbPath)

	partSize := uploadPartSizeFor(size)
	total := partsOf(size, partSize)
	resume, done := s.loadResume(key, partSize, total)
	if resume == nil {
		resume, done = s.newResume(partSize, total)
	} else if len(done) > 0 {
		slog.Debug(i18n.T("log.upload_resume", len(done), total), "key", key)
	}

	if err := s.sendParts(ctx, r, size, resume, done, key, o.progress); err != nil {
		if !IsUploadStateError(err) {
			return nil, err
		}
		// 服务端临时区已过期或分片状态对不上：清断点整份重传一次
		s.clearResume(key)
		resume, done = s.newResume(partSize, total)
		if err := s.sendParts(ctx, r, size, resume, done, key, o.progress); err != nil {
			return nil, err
		}
	}
	part, err := s.sendUploaded(ctx, peer, resume, size, name, mime, caption, thumb)
	if err == nil {
		s.clearResume(key)
		return part, nil
	}
	if !IsUploadStateError(err) {
		return nil, err
	}
	// 服务端临时文件过期或片数不符：清断点，整份重传一次
	s.clearResume(key)
	resume, done = s.newResume(partSize, total)
	if err := s.sendParts(ctx, r, size, resume, done, key, o.progress); err != nil {
		return nil, err
	}
	part, err = s.sendUploaded(ctx, peer, resume, size, name, mime, caption, thumb)
	if err != nil {
		return nil, err
	}
	s.clearResume(key)
	return part, nil
}

// IsUploadStateError 判断错误是否说明上传临时文件状态不可用。
//
// 输入：任意 error
// 输出：true 表示清空断点后整份重传可能成功
// 预期：覆盖临时区过期、片数不符、分片缺失这几类
func IsUploadStateError(err error) bool {
	e, ok := errors.AsType[*tgerr.Error](err)
	if !ok {
		return false
	}
	switch e.Type {
	case "FILE_PART_INVALID", "FILE_PART_MISSING", "FILE_PART_EMPTY",
		"FILE_PARTS_INVALID", "FILE_ID_INVALID", "PART_SIZE_INVALID", "MEDIA_INVALID":
		return true
	}
	return false
}

// newResume 生成一份新的断点。
//
// 输入：total 总分片数
// 输出：断点与空位图
// 预期：file_id 随机但为正数，Telegram 只要求不要与在传文件撞号
func (s *Store) newResume(partSize, total int) (*UploadResume, map[int]bool) {
	id := rand.Int63()
	if id == 0 {
		id = 1
	}
	return &UploadResume{FileID: id, PartSize: partSize, TotalParts: total}, make(map[int]bool)
}

// uploadPartSizeFor 返回上传分片大小。
//
// 输入：size 文件字节数（保留参数以匹配断点记录的推导语义）
// 输出：恒为协议上限 512KB；512KB × 4000 片恰好覆盖 2GB，任何尺寸都不需要更小的片
// 预期：结果只与协议常量有关，续传按 PartSize 记录校验，旧断点分片不符时自动整份重传
func uploadPartSizeFor(int64) int {
	return uploadMaxPartSize
}

// partsOf 计算分片数。
func partsOf(size int64, partSize int) int {
	if size <= 0 {
		return 0
	}
	n := int(size / int64(partSize))
	if size%int64(partSize) != 0 {
		n++
	}
	return n
}

// SetUploadParallel 设置上传并发分片数。
//
// 输入：n 并发数；<=0 用默认值，>16 按 16 处理
// 输出：无
// 预期：网络好的用户可以调大，慢网络调小；与下载并发独立
func (s *Store) SetUploadParallel(n int) {
	switch {
	case n <= 0:
		s.uploadWorkers.Store(defaultUploadWorkers)
	case n > 16:
		s.uploadWorkers.Store(16)
	default:
		s.uploadWorkers.Store(int64(n))
	}
}

// workers 返回上传并发数。
func (s *Store) workers() int {
	if n := int(s.uploadWorkers.Load()); n > 0 {
		return n
	}
	return defaultUploadWorkers
}

// loadResume 读取可用断点。
//
// 输入：key 断点键；total 本次总分片数
// 输出：断点、已完成位图；不可用时返回 nil
// 预期：分片大小或总分片数不一致视为不可用，避免把两段数据拼在一起
func (s *Store) loadResume(key string, partSize, total int) (*UploadResume, map[int]bool) {
	if s.resumeStore == nil || key == "" {
		return nil, nil
	}
	r, err := s.resumeStore.Load(key)
	if err != nil || r == nil || r.FileID == 0 {
		return nil, nil
	}
	if r.PartSize != partSize || r.TotalParts != total {
		return nil, nil
	}
	done := make(map[int]bool, len(r.Done))
	for _, i := range r.Done {
		if i >= 0 && i < total {
			done[i] = true
		}
	}
	return r, done
}

// saveResume 落一次断点。
//
// 输入：key、断点、位图快照（调用方须保证快照不再被修改）
// 输出：无
// 预期：saveMu 串行落盘并按已完成数单调拦截旧快照，位图转成升序切片写盘；
// 失败只打印，不打断上传，也不占用已落盘的最大进度
func (s *Store) saveResume(key string, r *UploadResume, done map[int]bool) {
	if s.resumeStore == nil || key == "" || r == nil {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.saveSizes == nil {
		s.saveSizes = map[resumeSaveKey]int{}
	}
	id := resumeSaveKey{key: key, fileID: r.FileID}
	if len(done) < s.saveSizes[id] {
		// 旧快照晚到：已落盘进度更大，直接丢弃，避免断点倒退
		return
	}
	r.Done = slices.Sorted(maps.Keys(done))
	if err := s.resumeStore.Save(key, r); err != nil {
		slog.Debug(i18n.T("log.resume_save"), "err", err)
		return
	}
	s.saveSizes[id] = len(done)
}

// clearResume 删除断点。
//
// 输入：key 断点键
// 输出：无
// 预期：先清单调账本再删文件；与在飞落盘共用 saveMu，删除不会被旧快照复活
func (s *Store) clearResume(key string) {
	if s.resumeStore == nil || key == "" {
		return
	}
	s.saveMu.Lock()
	for id := range s.saveSizes {
		if id.key == key {
			delete(s.saveSizes, id)
		}
	}
	s.saveMu.Unlock()
	if err := s.resumeStore.Clear(key); err != nil {
		slog.Debug(i18n.T("log.resume_delete"), "err", err)
	}
}

// sendParts 并发上传所有未完成分片。
//
// 输入：r 随机读源；size 总字节；resume 断点（含 file_id）；done 已完成位图；key 断点键；
// progress 可选的字节进度回调（每片落地后按已传字节调用）
// 输出：error；任一分片失败即取消其余分片
// 预期：顺序无关，Telegram 按 file_part 组装；断点按 resumeSaveInterval 定时落盘
func (s *Store) sendParts(ctx context.Context, r io.ReaderAt, size int64, resume *UploadResume, done map[int]bool, key string, progress func(done, size int64)) error {
	total := resume.TotalParts
	partSize := resume.PartSize
	big := size > uploadBigLimit
	lastSave := time.Now()

	var (
		mu        sync.Mutex
		firstErr  error
		doneBytes atomic.Int64
	)
	// 续传时先把已完成的分片算进进度，面板不会从 0 重来
	for idx := range total {
		if done[idx] {
			doneBytes.Add(partLen(idx, partSize, size))
		}
	}
	report := func() {
		if progress != nil {
			progress(min(doneBytes.Load(), size), size)
		}
	}
	report()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan int)
	var wg sync.WaitGroup
	workers := min(total, s.workers())
	for range workers {
		wg.Go(func() {
			buf := make([]byte, partSize)
			for idx := range jobs {
				off := int64(idx) * int64(partSize)
				n := partSize
				if off+int64(n) > size {
					n = int(size - off)
				}
				data := buf[:n]
				if _, err := r.ReadAt(data, off); err != nil && !errors.Is(err, io.EOF) {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("%s: %w", i18n.T("err.upload_part_read", idx), err)
					}
					mu.Unlock()
					cancel()
					return
				}
				if err := s.savePart(ctx, resume.FileID, idx, total, data, big); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("%s: %w", i18n.T("err.upload_part", idx), err)
					}
					mu.Unlock()
					cancel()
					return
				}
				mu.Lock()
				done[idx] = true
				doneBytes.Add(int64(n))
				// 按时间落盘：快网络少写盘，慢网络也不会丢太多进度；
				// 只在锁内拍位图快照，写盘放到锁外，慢盘不阻塞其他 worker 推进
				var snap map[int]bool
				if now := time.Now(); now.Sub(lastSave) >= resumeSaveInterval {
					lastSave = now
					snap = maps.Clone(done)
				}
				mu.Unlock()
				if snap != nil {
					s.saveResume(key, resume, snap)
				}
				// 回调放在锁外：上层会写内存映射并推事件，不能占着队列的锁
				report()
			}
		})
	}

	for idx := range total {
		mu.Lock()
		skip := done[idx]
		mu.Unlock()
		if skip {
			continue
		}
		select {
		case jobs <- idx:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			mu.Lock()
			err := firstErr
			snap := maps.Clone(done)
			mu.Unlock()
			s.saveResume(key, resume, snap)
			if err == nil {
				err = ctx.Err()
			}
			return err
		}
	}
	close(jobs)
	wg.Wait()

	mu.Lock()
	err := firstErr
	snap := maps.Clone(done)
	mu.Unlock()
	s.saveResume(key, resume, snap)
	return err
}

// partLen 返回第 idx 片的字节数（最后一片可能不满）。
//
// 输入：idx 分片序号；partSize 分片大小；size 总字节
// 输出：该片实际字节数
// 预期：用于按字节汇报进度；越界时返回 0
func partLen(idx, partSize int, size int64) int64 {
	off := int64(idx) * int64(partSize)
	if off >= size {
		return 0
	}
	if rest := size - off; rest < int64(partSize) {
		return rest
	}
	return int64(partSize)
}

// savePart 发送单个分片。
//
// 输入：fileID、idx 分片序号、total 总分片数、data 分片内容、big 是否走大文件接口
// 输出：error
// 预期：服务端返回 false 视为失败；FLOOD_WAIT 由 gotd 中间件处理
func (s *Store) savePart(ctx context.Context, fileID int64, idx, total int, data []byte, big bool) error {
	if big {
		ok, err := s.api.UploadSaveBigFilePart(ctx, &tg.UploadSaveBigFilePartRequest{
			FileID:         fileID,
			FilePart:       idx,
			FileTotalParts: total,
			Bytes:          data,
		})
		if err != nil {
			return err
		}
		if !ok {
			return errors.New(i18n.T("err.upload_part_rejected"))
		}
		return nil
	}
	ok, err := s.api.UploadSaveFilePart(ctx, &tg.UploadSaveFilePartRequest{
		FileID:   fileID,
		FilePart: idx,
		Bytes:    data,
	})
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(i18n.T("err.upload_part_rejected"))
	}
	return nil
}

// sendUploaded 把已上传的分片挂成频道消息。
//
// 输入：peer 目标频道；resume 断点（含 file_id 与片数）；size/name/mime/caption；
// thumb 已上传的缩略图（nil 表示没有）
// 输出：Part
// 预期：只发一次 sendMedia，不再传字节
func (s *Store) sendUploaded(ctx context.Context, peer tg.InputPeerClass, resume *UploadResume, size int64, name, mime, caption string, thumb tg.InputFileClass) (*Part, error) {
	if err := s.throttle(ctx); err != nil {
		return nil, err
	}
	var file tg.InputFileClass
	if size > uploadBigLimit {
		file = &tg.InputFileBig{ID: resume.FileID, Parts: resume.TotalParts, Name: name}
	} else {
		file = &tg.InputFile{ID: resume.FileID, Parts: resume.TotalParts, Name: name}
	}
	media := &tg.InputMediaUploadedDocument{
		File:     file,
		MimeType: mime,
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeFilename{FileName: name},
		},
	}
	if thumb != nil {
		media.Thumb = thumb
	}
	updates, err := s.api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
		Peer:     peer,
		Media:    media,
		Message:  caption,
		RandomID: rand.Int63(),
	})
	if err != nil {
		return nil, err
	}
	return partFromUpdates(updates)
}

// sendThumb 把本地小图上传成文档缩略图。
//
// 输入：ctx；path 本地 JPEG 路径（空表示不带）
// 输出：可放进 InputMediaUploadedDocument.Thumb 的文件；失败返回 nil
// 预期：读不到、不是 JPEG、超过 512KB 都当作没有缩略图，不阻断主文件
func (s *Store) sendThumb(ctx context.Context, path string) tg.InputFileClass {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 4 || len(b) > 512<<10 {
		return nil
	}
	// 只认 JPEG：别的格式 Telegram 不一定能生成 stripped 预览
	if b[0] != 0xFF || b[1] != 0xD8 || b[2] != 0xFF {
		return nil
	}
	if err := s.throttle(ctx); err != nil {
		return nil
	}
	id := rand.Int63()
	ok, err := s.api.UploadSaveFilePart(ctx, &tg.UploadSaveFilePartRequest{
		FileID:   id,
		FilePart: 0,
		Bytes:    b,
	})
	if err != nil || !ok {
		return nil
	}
	return &tg.InputFile{ID: id, Parts: 1, Name: "thumb.jpg"}
}
