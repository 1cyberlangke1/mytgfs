package web

// 分片上传的接管、提交合并与会话清理。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
	"mytgfs/internal/upload"
)

// handleCommit 提交入库（POST /api/upload/commit?id=）。
//
// 输入：查询串 id
// 输出：JSON {path}；文件后端出错返回 400
// 预期：大小与 init 声明不符时拒绝，避免半截文件入库
func (u *uploadAPI) handleCommit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s, ok := u.get(r.URL.Query().Get("id"))
	if !ok {
		replyJSONError(w, http.StatusNotFound, i18n.T("err.upload_no_session"))
		return
	}
	s.mu.Lock()
	if s.busy {
		// 同一个会话只允许一个提交在跑：否则两条协程会同时读同一个临时文件
		s.mu.Unlock()
		replyJSONError(w, http.StatusConflict, i18n.T("err.upload_busy"))
		return
	}
	done, size := s.done, s.size
	s.busy = true
	s.mu.Unlock()
	// 提交期间抓住 busy 标记，回收协程不会把正在读的句柄关掉
	defer func() {
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
	}()
	if size >= 0 && done != size {
		u.drop(s.id)
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_incomplete"))
		return
	}
	m, ok := u.manager(s.vol)
	if !ok {
		u.drop(s.id)
		replyJSONError(w, http.StatusNotFound, i18n.T("err.fm_no_volume"))
		return
	}
	// 文件夹上传会带上相对路径：先把缺失的父目录补出来，再落文件
	if err := ensureParents(r.Context(), m, s.target); err != nil {
		u.drop(s.id)
		replyJSONError(w, http.StatusBadRequest, fmError(err))
		return
	}
	// 接管临时文件：先关句柄（Windows 下执行体要重新打开），所有权转给文件后端。
	// 摘要在收分片时已经算好，这里不再整文件读一遍。
	s.mu.Lock()
	temp := s.file.Name()
	sha := hex.EncodeToString(s.sum.Sum(nil))
	thumb := s.thumb
	cerr := s.file.Close()
	s.mu.Unlock()
	if cerr != nil {
		u.drop(s.id)
		replyJSONError(w, http.StatusInternalServerError, cerr.Error())
		return
	}
	thumb, thumbBytes := u.prepareImageThumb(s.target, temp, thumb)
	job, err := m.AdoptUpload(r.Context(), s.target, temp, done, sha, thumb)
	if err != nil {
		u.drop(s.id)
		if thumb != "" {
			_ = os.Remove(thumb)
		}
		replyJSONError(w, http.StatusBadRequest, fmError(err))
		return
	}
	// 入队成功后临时文件与缩略图所有权才交给文件后端，同时预热本地缩略图磁盘缓存
	u.warmThumbCache(r.Context(), m, s.vol, s.target, thumbBytes)
	s.mu.Lock()
	s.adopted = true
	s.thumb = ""
	s.mu.Unlock()
	u.drop(s.id)
	// job 是后台队列任务号：面板据此跟踪 Telegram 上传的真实字节进度
	replyJSON(w, http.StatusOK, map[string]any{"path": s.target, "job": job})
}

// adoptRequest 是 /api/upload/adopt 的请求体。
//
// Path 是选择器把文件落到本地磁盘后的真实路径（安卓由 Wails 的
// dialogs.OpenFile 复制进应用 cache 后返回）。面板只传路径，不传字节。
type adoptRequest struct {
	Vol  string `json:"vol"`
	Dir  string `json:"dir"`
	Rel  string `json:"rel"`
	Name string `json:"name"`
	Path string `json:"path"`
	// Thumb 是宿主抽帧后的本地 JPEG 路径（安卓原生选择器用）；空表示不带
	Thumb string `json:"thumb,omitempty"`
}

// handleAdopt 接管宿主已落盘的文件（POST /api/upload/adopt）。
//
// 输入：JSON {vol,dir,rel,name,path}，或查询串 vol/dir/rel/name/path
// 输出：JSON {path,job}；路径非法/不可读/空文件返回 400
// 预期：
//   - 字节不经 JS 层：单文件走原生选择器路径，文件夹走 Android fd（/proc/self/fd/N）
//   - 摘要流式计算，不把文件读进内存；fd 路径一遍拷贝同步算出摘要，不二次读盘
//   - 成功后文件所有权交给文件后端，磁盘上的临时副本由它消费
func (u *uploadAPI) handleAdopt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req adoptRequest
	if q := r.URL.Query(); q.Get("path") != "" {
		// 原生侧直接调用（无请求体）：参数全在 query
		req = adoptRequest{
			Vol:   q.Get("vol"),
			Dir:   q.Get("dir"),
			Rel:   q.Get("rel"),
			Name:  q.Get("name"),
			Path:  q.Get("path"),
			Thumb: q.Get("thumb"),
		}
	} else if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
		return
	}
	if _, ok := u.manager(req.Vol); !ok {
		replyJSONError(w, http.StatusNotFound, i18n.T("err.fm_no_volume"))
		return
	}
	target, err := uploadTarget(req.Dir, req.Rel, req.Name)
	if err != nil {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
		return
	}
	if req.Path == "" || !filepath.IsAbs(req.Path) {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
		return
	}
	if !u.allowHostPaths && !isPathWithin(u.tmpDir, req.Path) {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
		return
	}
	// /proc/self/fd/N 只保证调用期间有效：先一遍拷贝落到本层临时目录并同步算摘要，
	// 之后队列再慢慢上传。其它路径由调用方保证生命周期，直接接管。
	src := req.Path
	adopted := false
	var (
		fileSize int64
		sha      string
	)
	if strings.HasPrefix(src, "/proc/self/fd/") {
		tmp, sz, sum, cpErr := copyFdToTemp(u.tmpDir, src)
		if cpErr != nil {
			if errors.Is(cpErr, errUploadTooLarge) {
				replyJSONError(w, http.StatusRequestEntityTooLarge, i18n.T("err.upload_too_large"))
				return
			}
			// 安卓的 SAF fd 可能不允许二次打开：这里必须留下系统错误，
			// 否则前端只会看到一个笼统的 400。
			slog.Warn("adopt copy failed", "src", src, "dir", u.tmpDir, "err", cpErr)
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
			return
		}
		src = tmp
		defer func() {
			// 入队成功后所有权交给文件后端，由队列上传完再删；
			// 失败时这里清掉刚复制的临时副本。
			if !adopted {
				_ = os.Remove(tmp)
			}
		}()
		if sz <= 0 {
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_empty"))
			return
		}
		fileSize, sha = sz, sum
	} else {
		f, err := os.Open(src)
		if err != nil {
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
			return
		}
		st, statErr := f.Stat()
		if statErr != nil || st.IsDir() || st.Size() <= 0 {
			f.Close()
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_empty"))
			return
		}
		if st.Size() > uploadMaxFileSize {
			f.Close()
			replyJSONError(w, http.StatusRequestEntityTooLarge, i18n.T("err.upload_too_large"))
			return
		}
		sum, hashErr := upload.Hash(f, st.Size())
		f.Close()
		if hashErr != nil {
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
			return
		}
		fileSize, sha = st.Size(), sum
	}
	m, _ := u.manager(req.Vol)
	if err := ensureParents(r.Context(), m, target); err != nil {
		replyJSONError(w, http.StatusBadRequest, fmError(err))
		return
	}
	thumb := u.acceptThumb(req.Thumb)
	thumb, thumbBytes := u.prepareImageThumb(target, src, thumb)
	job, err := m.AdoptUpload(r.Context(), target, src, fileSize, sha, thumb)
	if err != nil {
		if thumb != "" {
			// 没有入队就没有执行体来删这张小图
			_ = os.Remove(thumb)
		}
		replyJSONError(w, http.StatusBadRequest, fmError(err))
		return
	}
	u.warmThumbCache(r.Context(), m, req.Vol, target, thumbBytes)
	adopted = true
	replyJSON(w, http.StatusOK, map[string]any{"path": target, "job": job})
}

// copyFdToTemp 把 /proc/self/fd/N 的内容复制到本层临时目录并同步计算 SHA-256。
//
// 输入：dir 临时目录；src fd 路径
// 输出：新文件路径、字节数、十六进制 SHA-256、error
// 预期：一遍拷贝同步算摘要，消除二次整文件读盘；入库前做一次 Sync 避免队列读到短文件
var errUploadTooLarge = errors.New("upload exceeds max file size")

func copyFdToTemp(dir, src string) (string, int64, string, error) {
	return copyFdToTempLimit(dir, src, uploadMaxFileSize)
}

func copyFdToTempLimit(dir, src string, maxSize int64) (string, int64, string, error) {
	in, err := openHostFile(src)
	if err != nil {
		return "", 0, "", err
	}
	defer in.Close()
	// 安卓宿主的 data/tmp 可能还没被创建：CreateTemp 在缺失目录上直接失败，
	// 先把目录补出来，失败才算真正错误。
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", 0, "", err
		}
	}
	out, err := os.CreateTemp(dir, ".mytgfs-dav-fd-*")
	if err != nil {
		return "", 0, "", err
	}
	name := out.Name()
	h := sha256.New()
	bp := getCopyBuf()
	n, err := io.CopyBuffer(io.MultiWriter(out, h), io.LimitReader(in, maxSize+1), *bp)
	putCopyBuf(bp)
	if err == nil && n > maxSize {
		err = errUploadTooLarge
	}
	if err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(name)
		return "", 0, "", err
	}
	return name, n, hex.EncodeToString(h.Sum(nil)), nil
}

// ensureParents 建好目标文件的父目录层级。
//
// 输入：ctx；m 文件后端；target 卷内绝对文件路径
// 输出：error；父目录无法创建时返回
// 预期：
//   - 文件夹上传带相对路径时，层级要原样保留
//   - 已存在的目录视为成功（重复上传同一个文件夹不报错）
func ensureParents(ctx context.Context, m fm.Files, target string) error {
	dir := path.Dir(target)
	if dir == "/" || dir == "." {
		return nil
	}
	var cur strings.Builder
	for seg := range strings.SplitSeq(strings.TrimPrefix(dir, "/"), "/") {
		cur.WriteString("/" + seg)
		err := m.Mkdir(ctx, cur.String())
		if err == nil || errors.Is(err, fm.ErrExists) || errors.Is(err, os.ErrExist) {
			continue
		}
		return err
	}
	return nil
}

// get 取会话并刷新活跃时间。
//
// 输入：id 会话标识
// 输出：会话指针；false 表示不存在
// 预期：顺带回收闲置/超量会话（keep=id，本次要用的那个不会被回收）
func (u *uploadAPI) get(id string) (*uploadSession, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.evictLocked(id)
	s, ok := u.sess[id]
	if !ok {
		return nil, false
	}
	s.lastUsed.Store(time.Now().UnixNano())
	return s, true
}

// drop 关临时文件、删会话。
func (u *uploadAPI) drop(id string) {
	u.mu.Lock()
	s, ok := u.sess[id]
	if ok {
		delete(u.sess, id)
	}
	u.mu.Unlock()
	if !ok {
		return
	}
	s.mu.Lock()
	name := s.file.Name()
	_ = s.file.Close()
	adopted := s.adopted
	thumb := s.thumb
	s.mu.Unlock()
	if adopted {
		// 文件已经交给上传队列，删掉会把重放要用的内容弄丢
		return
	}
	if thumb != "" {
		_ = os.Remove(thumb)
	}
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn(i18n.T("log.tmp_sweep_failed"), "path", name, "err", err)
	}
}

// evictLocked 回收超时或超量的会话；调用方需持 u.mu。
//
// 输入：keep 本次请求正在使用的会话 id，永不回收（传空表示没有）
// 输出：无
// 预期：
//   - 回收由每次会话请求触发，而不是只在新建会话时扫一遍，
//     否则用户放弃上传后再没有新上传，临时文件就一直留着
//   - 正在提交（busy）或正在写分片（TryLock 失败）的会话跳过：
//     关掉正在使用的句柄会把临时文件写坏，留到下一轮回收
func (u *uploadAPI) evictLocked(keep string) {
	cutoff := time.Now().Add(-uploadIdleTimeout).UnixNano()
	for id, s := range u.sess {
		if id == keep {
			continue
		}
		if s.lastUsed.Load() < cutoff && u.discard(s) {
			delete(u.sess, id)
		}
	}
	for len(u.sess) >= uploadMaxSessions {
		var oldest *uploadSession
		for id, s := range u.sess {
			if id == keep {
				continue
			}
			if !s.mu.TryLock() {
				continue
			}
			inUse := s.busy
			s.mu.Unlock()
			if inUse {
				continue
			}
			if oldest == nil || s.lastUsed.Load() < oldest.lastUsed.Load() {
				oldest = s
			}
		}
		if oldest == nil || !u.discard(oldest) {
			return
		}
		delete(u.sess, oldest.id)
	}
}

// discard 关闭并删除会话的临时文件。
//
// 输入：s 会话
// 输出：true 表示已关闭并删除；false 表示正在使用，本轮跳过
func (u *uploadAPI) discard(s *uploadSession) bool {
	if !s.mu.TryLock() {
		return false
	}
	if s.busy {
		s.mu.Unlock()
		return false
	}
	name := s.file.Name()
	thumb := s.thumb
	_ = s.file.Close()
	s.mu.Unlock()
	_ = os.Remove(name)
	if thumb != "" {
		_ = os.Remove(thumb)
	}
	return true
}

// isPathWithin 判断 target 是否落在 root 目录树内（防穿越与符号链接逃逸）。
func isPathWithin(root, target string) bool {
	if root == "" || target == "" || !filepath.IsAbs(target) || strings.ContainsRune(target, 0) {
		return false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	if realRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = realRoot
	}
	if realTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = realTarget
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// prepareImageThumb 在图片上传未提供前端缩略图时，从本地临时文件生成 320px JPEG 缩略图。
//
// 输入：target 卷内目标路径；localPath 本地临时文件路径；existingThumb 前端或宿主已提供的缩略图路径
// 输出：挂载给 AdoptUpload 的缩略图路径；JPEG 字节（供入队后预热本地 thumbs 缓存）
func (u *uploadAPI) prepareImageThumb(target, localPath, existingThumb string) (string, []byte) {
	if existingThumb != "" {
		b, _ := os.ReadFile(existingThumb)
		return existingThumb, b
	}
	if !thumbExts[strings.ToLower(path.Ext(target))] {
		return "", nil
	}
	b := u.thumbs.generateLocal(localPath, thumbMaxSide)
	if len(b) == 0 {
		return "", nil
	}
	saved := saveThumb(u.tmpDir, b)
	if saved == "" {
		return "", b
	}
	return saved, b
}

// warmThumbCache 在上传入队成功后将缩略图字节预热写入本地磁盘缓存，
// 后续预览超大图片时直接命中本地缓存而无需回源拉原图。
func (u *uploadAPI) warmThumbCache(ctx context.Context, m fm.Files, vol, target string, thumbBytes []byte) {
	if u.thumbs == nil || len(thumbBytes) == 0 {
		return
	}
	e, err := m.Info(ctx, target)
	if err != nil || e.Dir {
		return
	}
	u.thumbs.save(vol, target, thumbKey(vol, target, e), thumbBytes)
}
