package telegramstore

// 断点状态读写与分片尺寸/并发参数计算。

import (
	"log/slog"
	"maps"
	"math/rand"
	"slices"

	"mytgfs/internal/i18n"
)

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

// hasSavedResume 判断本次上传期间是否已经为 key 落过断点盘。
func (s *Store) hasSavedResume(key string) bool {
	if s.resumeStore == nil || key == "" {
		return false
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	for id := range s.saveSizes {
		if id.key == key {
			return true
		}
	}
	return false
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
	defer s.saveMu.Unlock()
	for id := range s.saveSizes {
		if id.key == key {
			delete(s.saveSizes, id)
		}
	}
	if err := s.resumeStore.Clear(key); err != nil {
		slog.Debug(i18n.T("log.resume_delete"), "err", err)
	}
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
