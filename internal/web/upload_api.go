package web

// 浏览器分片上传：把一次大文件上传拆成可重试的若干段。
//
// 为什么需要：表单上传一旦连接中断就要从头再来，
// 而回环网络之外的家宽上行经常断。这里把进度留在服务端，
// 断了只重传当前分片；提交时再交给 fm 走正常的入库流程。
//
// 生命周期：
//	POST /api/upload/init    建会话 + 临时文件
//	PUT  /api/upload/chunk   追加一段（offset 必须等于已收字节数）
//	PUT  /api/upload/thumb   给会话补一张缩略图（与分片并行）
//	POST /api/upload/commit  提交入库并清理
//	DELETE /api/upload       放弃并清理
//
// 本文件是会话与分片接口；接管/合并/清理逻辑在 upload_adopt.go。

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
)

// 会话上限与空闲回收时间。
//
// 上限存在的意义：会话持有临时文件句柄，不设上限等于允许匿名占满磁盘。
const (
	uploadMaxSessions = 32
	uploadIdleTimeout = time.Hour
	// uploadMaxFileSize 对齐 Telegram 2 GB 单文件上限，不对图片上传设小上限
	uploadMaxFileSize int64 = 2 << 30
)

// uploadSession 是一次分片上传的状态。
type uploadSession struct {
	mu     sync.Mutex
	id     string
	vol    string
	dir    string
	target string
	size   int64
	// done 是已经落盘的字节数，也是下一段允许的 offset
	done int64
	file *os.File
	// sum 在收分片时累计内容摘要：提交时不用再读一遍整个文件
	sum hash.Hash
	// adopted 表示临时文件已交给文件后端，本会话不再负责删除
	adopted bool
	// thumb 是 init 带上来的缩略图临时文件；交给队列后置空，由执行体删除
	thumb string
	// lastUsed 是纳秒时间戳：回收扫描与取会话并发读，用原子量避免数据竞争
	lastUsed atomic.Int64
	// busy 表示正在提交：回收协程不得关闭这个句柄
	busy bool
}

// uploadAPI 管理所有分片会话。
type uploadAPI struct {
	manager        func(volume string) (fm.Files, bool)
	tmpDir         string
	allowHostPaths bool
	thumbs         *thumbCache
	mu             sync.Mutex
	sess           map[string]*uploadSession
}

// newUploadAPI 创建分片上传接口。
//
// 输入：manager 按卷取文件后端；tmpDir 临时目录（空则系统临时目录）
// 输出：*uploadAPI；manager 为 nil 时返回 nil
// 预期：临时文件放进 tmpDir，异常中断的残留由 dav 的统一清扫处理
func newUploadAPI(manager func(volume string) (fm.Files, bool), tmpDir string) *uploadAPI {
	return newUploadAPIWithMode(manager, tmpDir, true)
}

func newUploadAPIWithMode(manager func(volume string) (fm.Files, bool), tmpDir string, allowHostPaths bool) *uploadAPI {
	if manager == nil {
		return nil
	}
	tmpDir = cmp.Or(tmpDir, os.TempDir())
	return &uploadAPI{manager: manager, tmpDir: tmpDir, allowHostPaths: allowHostPaths, sess: map[string]*uploadSession{}}
}

// initRequest 是 /api/upload/init 的请求体。
type initRequest struct {
	Vol  string `json:"vol"`
	Dir  string `json:"dir"`
	Rel  string `json:"rel"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// handleInit 建会话（POST /api/upload/init）。
//
// 输入：JSON {vol,dir,rel,name,size}
// 输出：JSON {id}；参数非法 400
// 预期：只建空临时文件，不读内容
func (u *uploadAPI) handleInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req initRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
		return
	}
	if req.Size <= 0 {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_empty"))
		return
	}
	if req.Size > uploadMaxFileSize {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_too_large"))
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
	if err := os.MkdirAll(u.tmpDir, 0o700); err != nil {
		replyJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	f, err := os.CreateTemp(u.tmpDir, ".mytgfs-dav-up-*")
	if err != nil {
		replyJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s := &uploadSession{
		id: newToken(12), vol: req.Vol, dir: req.Dir, target: target,
		size: req.Size, file: f, sum: sha256.New(),
	}
	s.lastUsed.Store(time.Now().UnixNano())
	u.mu.Lock()
	u.evictLocked(s.id)
	u.sess[s.id] = s
	u.mu.Unlock()
	replyJSON(w, http.StatusOK, map[string]any{"id": s.id})
}

// handleChunk 追加一段（PUT /api/upload/chunk?id=&offset=）。
//
// 输入：查询串 id/offset；请求体是这一段字节
// 输出：JSON {offset} 表示已收字节数；offset 不匹配返回 409
// 预期：只追加不覆盖，写完立即 fsync 之外的持久化交给内核
func (u *uploadAPI) handleChunk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s, ok := u.get(r.URL.Query().Get("id"))
	if !ok {
		replyJSONError(w, http.StatusNotFound, i18n.T("err.upload_no_session"))
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		// 提交正在读这个临时文件：再写会让读到的字节和声明大小对不上
		replyJSONError(w, http.StatusConflict, i18n.T("err.upload_busy"))
		return
	}
	if offset != s.done {
		replyJSON(w, http.StatusConflict, map[string]any{
			"offset": s.done, "error": i18n.T("err.upload_offset"),
		})
		return
	}
	// 只允许写满 init 声明的大小：否则单个分片就能把临时文件撑到任意大
	remaining := s.size - s.done
	if remaining <= 0 {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_incomplete"))
		return
	}
	body := http.MaxBytesReader(w, r.Body, remaining)
	bp := getCopyBuf()
	n, cerr := io.CopyBuffer(io.MultiWriter(s.file, s.sum), body, *bp)
	putCopyBuf(bp)
	// 先记已写字节：超限时 MaxBytesReader 已经把磁盘填到声明大小，
	// 不记下来会让下一段的 offset 校验对着错误的进度比
	s.done += n
	s.lastUsed.Store(time.Now().UnixNano())
	if cerr != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(cerr, &tooLarge) {
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_too_large"))
			return
		}
		replyJSONError(w, http.StatusInternalServerError, cerr.Error())
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"offset": s.done})
}

// thumbMaxBytes 是缩略图上限：前端按长边 256、质量 62% 出图，正常远小于这个值。
const thumbMaxBytes = 64 << 10

// saveThumb 校验并落盘一帧缩略图。
//
// 输入：tmpDir 临时目录；b 原始字节
// 输出：临时文件路径；空串表示不合格（不是 JPEG / 超限 / 写盘失败）
// 预期：任何不合格都静默丢弃，不能因为一张小图让整个上传失败
func saveThumb(tmpDir string, b []byte) string {
	if len(b) < 4 || len(b) > thumbMaxBytes {
		return ""
	}
	if b[0] != 0xFF || b[1] != 0xD8 || b[2] != 0xFF {
		return ""
	}
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return ""
	}
	f, err := os.CreateTemp(tmpDir, ".mytgfs-thumb-*")
	if err != nil {
		return ""
	}
	name := f.Name()
	if _, werr := f.Write(b); werr != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return ""
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(name)
		return ""
	}
	return name
}

// handleThumb 给会话补一张缩略图（PUT /api/upload/thumb?id=）。
//
// 输入：查询串 id；请求体是原始 JPEG
// 输出：204；会话不存在 404、内容不合格 400
// 预期：与分片上传并行进行，抽帧慢不挡内容上传；重复设置时删掉旧文件
func (u *uploadAPI) handleThumb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s, ok := u.get(r.URL.Query().Get("id"))
	if !ok {
		replyJSONError(w, http.StatusNotFound, i18n.T("err.upload_no_session"))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, thumbMaxBytes+1))
	if err != nil || len(body) > thumbMaxBytes {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
		return
	}
	name := saveThumb(u.tmpDir, body)
	if name == "" {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.upload_bad_request"))
		return
	}
	s.mu.Lock()
	old := s.thumb
	s.thumb = name
	s.mu.Unlock()
	if old != "" {
		_ = os.Remove(old)
	}
	w.WriteHeader(http.StatusNoContent)
}

// acceptThumbPath 校验宿主抽帧后给的缩略图路径。
//
// 输入：绝对路径（安卓侧写在 cache 里的小 JPEG）
// 输出：可用路径；空串表示没有或不合格
// 预期：读不到、超过 64KB、不是 JPEG 都丢弃；合格时所有权随任务交给执行体
func (u *uploadAPI) acceptThumb(p string) string {
	if !u.allowHostPaths && !isPathWithin(u.tmpDir, p) {
		return ""
	}
	return acceptThumbPath(p)
}

func acceptThumbPath(p string) string {
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil || len(b) < 4 || len(b) > thumbMaxBytes {
		return ""
	}
	if b[0] != 0xFF || b[1] != 0xD8 || b[2] != 0xFF {
		return ""
	}
	return p
}

// handleAbort 放弃会话（DELETE /api/upload?id=）。
func (u *uploadAPI) handleAbort(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	u.drop(r.URL.Query().Get("id"))
	w.WriteHeader(http.StatusNoContent)
}

// handleStatus 返回会话进度（GET /api/upload?id=），供断线后接着传。
func (u *uploadAPI) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s, ok := u.get(r.URL.Query().Get("id"))
	if !ok {
		replyJSONError(w, http.StatusNotFound, i18n.T("err.upload_no_session"))
		return
	}
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	replyJSON(w, http.StatusOK, map[string]any{"offset": done, "path": path.Base(s.target)})
}

// newToken 生成 n 字节随机数的十六进制串。
func newToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// 随机源不可用时退回时间戳，仍然保证唯一性足够本次会话使用
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}
