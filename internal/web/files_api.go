package web

// 文件目录与写操作接口：/api/files、mkdir、move、remove。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
)

const maxAllFiles = 50000

// fileItem 是前端 FileItem 的序列化形态；id 直接用绝对路径。
type fileItem struct {
	ID           string  `json:"id"`
	VolumeID     string  `json:"volumeId"`
	ParentID     *string `json:"parentId"`
	Name         string  `json:"name"`
	IsDir        bool    `json:"isDir"`
	Size         int64   `json:"size"`
	UpdatedAt    string  `json:"updatedAt"`
	Category     string  `json:"category"`
	Path         string  `json:"path"`
	ThumbnailURL string  `json:"thumbnailUrl,omitempty"`
	PreviewURL   string  `json:"previewUrl,omitempty"`
}

// toFileItem 把条目转换成前端结构。
//
// 输入：vol 卷名；p 绝对路径；e 目录项
// 输出：FileItem；图片带缩略图与预览地址
// 预期：根目录下的条目 parentId 为 null
func toFileItem(vol, p string, e fm.Entry) fileItem {
	dir := path.Dir(p)
	var parent *string
	if dir != "/" && dir != "." {
		parent = &dir
	}
	name := path.Base(p)
	cat := inferCategory(name, e.Dir)
	it := fileItem{
		ID:        p,
		VolumeID:  vol,
		ParentID:  parent,
		Name:      name,
		IsDir:     e.Dir,
		Size:      e.Size,
		UpdatedAt: e.Mod.UTC().Format(time.RFC3339),
		Category:  cat,
		Path:      p,
	}
	if !e.Dir {
		switch cat {
		case "image":
			it.ThumbnailURL = "/api/thumb?" + queryEscape("vol", vol, "path", p)
		case "video":
			it.ThumbnailURL = "/api/vthumb?" + queryEscape(
				"vol", vol, "path", p, "v", it.UpdatedAt)
		}
	}
	if !e.Dir {
		it.PreviewURL = "/api/file?" + queryEscape("vol", vol, "path", p, "inline", "1")
	}
	return it
}

// inferCategory 按扩展名推断前端分类。
func inferCategory(name string, isDir bool) string {
	if isDir {
		return "folder"
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg", ".avif", ".heic":
		return "image"
	case ".mp4", ".mkv", ".mov", ".webm", ".avi", ".m4v":
		return "video"
	case ".mp3", ".flac", ".wav", ".ogg", ".m4a", ".aac", ".opus":
		return "audio"
	case ".pdf":
		return "pdf"
	case ".zip", ".rar", ".7z", ".tar", ".gz", ".bz2", ".xz", ".zst":
		return "archive"
	default:
		return "document"
	}
}

// walkAll 递归收集整卷条目。
//
// 输入：ctx；m 文件后端；dir 起始目录；out 收集器；depth 当前深度
// 输出：truncated 是否因上限被截断；error
// 预期：深度上限 32、条目上限 50000，避免异常目录把内存打满；
// 命中上限时返回 truncated=true，调用方据此提示用户而不是装作完整
func walkAll(ctx context.Context, m fm.Files, vol, dir string, out *[]fileItem, depth int) (bool, error) {
	if depth > 32 {
		return true, nil
	}
	if len(*out) >= maxAllFiles {
		return true, nil
	}
	entries, err := m.List(ctx, dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name)
		*out = append(*out, toFileItem(vol, p, e))
		if e.Dir {
			trunc, err := walkAll(ctx, m, vol, p, out, depth+1)
			if err != nil {
				return trunc, err
			}
			if trunc {
				return true, nil
			}
		}
	}
	return false, nil
}

// listAllFiles 优先走单次索引查询收集整卷条目；底层不支持时平滑回落 walkAll。
func listAllFiles(ctx context.Context, m fm.Files, vol string) ([]fileItem, bool, error) {
	if lister, ok := m.(fm.AllLister); ok {
		entries, err := lister.ListAll(ctx)
		if err == nil {
			truncated := false
			if len(entries) > maxAllFiles {
				entries = entries[:maxAllFiles]
				truncated = true
			}
			out := make([]fileItem, 0, len(entries))
			for _, e := range entries {
				if e.Path == "" || e.Path == "/" {
					continue
				}
				out = append(out, toFileItem(vol, e.Path, fm.Entry{
					Name: path.Base(e.Path),
					Dir:  e.Dir,
					Size: e.Size,
					Mod:  e.Mod,
				}))
			}
			return out, truncated, nil
		}
		if !errors.Is(err, errors.ErrUnsupported) {
			return nil, false, err
		}
	}
	out := make([]fileItem, 0, 64)
	truncated, err := walkAll(ctx, m, vol, "/", &out, 0)
	return out, truncated, err
}

// filesETag 基于整卷条目元信息生成强 ETag 摘要（不含双引号）。
func filesETag(vol string, items []fileItem, truncated bool) string {
	h := sha256.New()
	var buf [32]byte
	h.Write([]byte(vol))
	h.Write([]byte{0})
	if truncated {
		h.Write([]byte{'1', 0})
	} else {
		h.Write([]byte{'0', 0})
	}
	h.Write(strconv.AppendInt(buf[:0], int64(len(items)), 10))
	h.Write([]byte{0})
	for _, it := range items {
		h.Write([]byte(it.ID))
		h.Write([]byte{0})
		if it.IsDir {
			h.Write([]byte{'d'})
		} else {
			h.Write([]byte{'f'})
		}
		h.Write(strconv.AppendInt(buf[:0], it.Size, 10))
		h.Write([]byte{0})
		h.Write([]byte(it.UpdatedAt))
		h.Write([]byte{0})
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

type filesETagEntry struct {
	rev    uint64
	etag   string
	quoted string
}

type filesETagCache struct {
	mu      sync.RWMutex
	entries map[string]filesETagEntry
}

func (c *filesETagCache) get(vol string, rev uint64) (filesETagEntry, bool) {
	c.mu.RLock()
	e, ok := c.entries[vol]
	c.mu.RUnlock()
	if !ok || e.rev != rev {
		return filesETagEntry{}, false
	}
	return e, true
}

func (c *filesETagCache) put(vol string, rev uint64, tag string) {
	c.mu.Lock()
	if cur, ok := c.entries[vol]; !ok || rev >= cur.rev {
		c.entries[vol] = filesETagEntry{
			rev:    rev,
			etag:   tag,
			quoted: `"` + tag + `"`,
		}
	}
	c.mu.Unlock()
}

// filesRev 读取文件后端的底层索引写版本号；不支持时返回 false 并回退全量计算。
func filesRev(m fm.Files) (uint64, bool) {
	switch r := m.(type) {
	case interface{ IndexRev() (uint64, bool) }:
		return r.IndexRev()
	case interface{ Rev() uint64 }:
		return r.Rev(), true
	case interface{ WriteRev() uint64 }:
		return r.WriteRev(), true
	case interface{ Index() *index.Index }:
		if idx := r.Index(); idx != nil {
			return idx.Rev(), true
		}
	}
	return 0, false
}

// handleAPIFiles 列目录或整卷。
func handleAPIFiles(api *filesAPI) http.HandlerFunc {
	etagCache := &filesETagCache{entries: make(map[string]filesETagEntry)}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			replyJSONError(w, http.StatusMethodNotAllowed, i18n.T("err.web_method"))
			return
		}
		q := r.URL.Query()
		vol := q.Get("vol")
		m, ok := api.lookup(vol)
		if !ok {
			replyJSONError(w, http.StatusNotFound, i18n.T("err.fm_no_volume"))
			return
		}
		if q.Get("all") == "1" {
			inm := r.Header.Get("If-None-Match")
			rev, hasRev := filesRev(m)
			if hasRev && inm != "" {
				if cached, hit := etagCache.get(vol, rev); hit && etagMatches(inm, cached.etag) {
					w.Header().Set("ETag", cached.quoted)
					w.Header().Set("Cache-Control", "no-cache")
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			out, truncated, err := listAllFiles(r.Context(), m, vol)
			if err != nil {
				replyJSONError(w, http.StatusBadGateway, fmError(err))
				return
			}
			tag := filesETag(vol, out, truncated)
			if hasRev {
				if revAfter, ok := filesRev(m); ok && revAfter == rev {
					etagCache.put(vol, rev, tag)
				}
			}
			w.Header().Set("ETag", `"`+tag+`"`)
			w.Header().Set("Cache-Control", "no-cache")
			if etagMatches(inm, tag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			replyJSONWithCache(w, http.StatusOK, map[string]any{"files": out, "truncated": truncated}, "no-cache")
			return
		}
		dir := normalizeDir(q.Get("dir"))
		entries, err := m.List(r.Context(), dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				replyJSON(w, http.StatusNotFound, map[string]any{"files": []fileItem{}, "error": fmError(err)})
				return
			}
			replyJSONError(w, http.StatusBadGateway, fmError(err))
			return
		}
		out := make([]fileItem, 0, len(entries))
		for _, e := range entries {
			out = append(out, toFileItem(vol, path.Join(dir, e.Name), e))
		}
		replyJSON(w, http.StatusOK, map[string]any{"files": out, "dir": dir})
	}
}

// jsonBody 是写操作的公共入参。
//
// Dest 是改名/移动时的完整目标路径（例如 /a/b.txt），前端在改名时必填；
// 批量移动只给 To（目标目录），此时目标文件名沿用原名。
type jsonBody struct {
	Vol   string   `json:"vol"`
	Dir   string   `json:"dir"`
	Name  string   `json:"name"`
	To    string   `json:"to"`
	Dest  string   `json:"dest"`
	Paths []string `json:"paths"`
}

// pathFailure 是批量操作里单条的失败原因。
//
// 输入：Path 卷内路径；Error 人话原因
// 输出：JSON {"path","error"}
// 预期：让前端能按条展示「哪几个成功、哪几个失败」
type pathFailure struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// handleAPIMkdir 新建目录。
func handleAPIMkdir(api *filesAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePost(w, r) {
			return
		}
		var body jsonBody
		if !decodeBody(w, r, &body) {
			return
		}
		m, ok := api.lookup(body.Vol)
		if !ok {
			replyJSONError(w, http.StatusNotFound, i18n.T("err.fm_no_volume"))
			return
		}
		name := safeName(body.Name)
		if name == "" {
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
			return
		}
		target := path.Join(normalizeDir(body.Dir), name)
		// 已存在同名目录按成功返回：导入流程会对每个目录先建一次（空目录也要
		// 在远端存在），重复导入同一棵树不该被当成失败。
		if err := m.Mkdir(r.Context(), target); err != nil && !errors.Is(err, fm.ErrExists) {
			replyJSONError(w, http.StatusBadGateway, fmError(err))
			return
		}
		replyJSON(w, http.StatusOK, map[string]any{"path": target})
	}
}

// handleAPIMove 移动/改名一个或多个条目。
func handleAPIMove(api *filesAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePost(w, r) {
			return
		}
		var body jsonBody
		if !decodeBody(w, r, &body) {
			return
		}
		m, ok := api.lookup(body.Vol)
		if !ok {
			replyJSONError(w, http.StatusNotFound, i18n.T("err.fm_no_volume"))
			return
		}
		if len(body.Paths) == 0 || body.To == "" {
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
			return
		}
		// 单条给了 dest 就是改名（可能同时换目录）：名字必须按 dest 走，
		// 否则 path.Base(src) 会把新名字丢掉、只做同目录无操作
		dest := ""
		if len(body.Paths) == 1 && body.Dest != "" {
			raw := strings.TrimSpace(body.Dest)
			// 先查原始串里的 ..：path.Clean 会把 /../x 折成 /x，越界就看不出来了
			if !strings.HasPrefix(raw, "/") || strings.Contains(raw, "..") {
				replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
				return
			}
			dest = path.Clean(raw)
			if dest == "/" {
				replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
				return
			}
		}
		failed := make([]pathFailure, 0)
		moved := 0
		for _, src := range body.Paths {
			if strings.Contains(src, "..") {
				replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
				return
			}
			dst := path.Join(normalizeDir(body.To), path.Base(src))
			if dest != "" {
				dst = dest
			}
			if err := m.Move(r.Context(), src, dst); err != nil {
				// 批量操作逐条回报：前面成功的已经改了远端，
				// 整批 502 会让用户不知道哪些生效、重试还会重复移动
				failed = append(failed, pathFailure{Path: src, Error: fmError(err)})
				continue
			}
			moved++
			// 旧路径的缩略图/封面缓存随改名/移动一起清掉
			api.thumbs.purgeEntry(body.Vol, src)
		}
		status := http.StatusOK
		if moved == 0 && len(failed) > 0 {
			status = http.StatusBadGateway
		}
		replyJSON(w, status, map[string]any{"moved": moved, "failed": failed})
	}
}

// handleAPIRemove 删除一个或多个条目。
func handleAPIRemove(api *filesAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePost(w, r) {
			return
		}
		var body jsonBody
		if !decodeBody(w, r, &body) {
			return
		}
		m, ok := api.lookup(body.Vol)
		if !ok {
			replyJSONError(w, http.StatusNotFound, i18n.T("err.fm_no_volume"))
			return
		}
		if len(body.Paths) == 0 {
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
			return
		}
		failed := make([]pathFailure, 0)
		removed := 0
		for _, p := range body.Paths {
			if strings.Contains(p, "..") {
				replyJSONError(w, http.StatusBadRequest, i18n.T("err.fm_bad_path"))
				return
			}
			if err := m.Remove(r.Context(), p); err != nil && !errors.Is(err, os.ErrNotExist) {
				// 逐条回报，理由同批量移动：已删的不可回滚
				failed = append(failed, pathFailure{Path: p, Error: fmError(err)})
				continue
			}
			removed++
			// 文件没了，缩略图/封面缓存也一起清掉，不留孤儿
			api.thumbs.purgeEntry(body.Vol, p)
		}
		status := http.StatusOK
		if removed == 0 && len(failed) > 0 {
			status = http.StatusBadGateway
		}
		replyJSON(w, status, map[string]any{"removed": removed, "failed": failed})
	}
}

// mimeOf 按扩展名给出常见 MIME；未知回退二进制流。
func mimeOf(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".avif":
		return "image/avif"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".mkv":
		return "video/x-matroska"
	case ".mp3":
		return "audio/mpeg"
	case ".flac":
		return "audio/flac"
	case ".wav":
		return "audio/wav"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".m4a", ".aac":
		return "audio/mp4"
	case ".pdf":
		return "application/pdf"
	case ".txt", ".md", ".log":
		return "text/plain; charset=utf-8"
	case ".json":
		return "application/json"
	default:
		return "application/octet-stream"
	}
}
