package web

// 文件读取与媒体分段流接口：/api/file、/api/file/window、/api/file/size。

import (
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"mytgfs/internal/i18n"
)

// mediaWindow 是单次媒体响应的字节上限（桌面壳每个响应会整份缓冲）。
const mediaWindow = 1 << 20

// handleAPIFile 输出原文件，支持 Range 与 inline。
func handleAPIFile(api *filesAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, i18n.T("err.web_method"), http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		m, ok := api.lookup(q.Get("vol"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		p := q.Get("path")
		if p == "" || strings.Contains(p, "..") {
			http.Error(w, i18n.T("err.fm_bad_path"), http.StatusBadRequest)
			return
		}
		f, err := m.Open(r.Context(), p)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		// inline=1 是内嵌预览/播放，不是下载任务；标记类型让前端操作队列跳过它
		if q.Get("inline") == "1" {
			if s, ok := f.(interface{ MarkStream() }); ok {
				s.MarkStream()
			}
		}
		st, err := f.Stat()
		if err != nil {
			// 底层错误里可能带内部路径，只给通用提示
			http.Error(w, i18n.T("err.http_bad_gateway"), http.StatusBadGateway)
			return
		}
		disp := "attachment"
		if q.Get("inline") == "1" {
			disp = "inline"
			w.Header().Set("Content-Security-Policy", "sandbox")
		}
		w.Header().Set("Content-Disposition", disp+"; filename*=UTF-8''"+urlQueryEscape(path.Base(p)))
		mime := mimeOf(path.Base(p))
		w.Header().Set("Content-Type", mime)
		// inline 会原样渲染 SVG：没有 nosniff 时浏览器可能按 HTML 解析，
		// 同源下等于给上传的 SVG 一个执行脚本的机会
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// 桌面壳会把一个响应的正文整份缓冲；媒体只给一个窗口，
		// 浏览器播到窗口末尾会自己再发 Range，于是内存有界且可拖动。
		// 只在客户端确实发了 Range 时窗口化：安卓壳只转发 200 的正文，
		// 把无 Range 的整份请求改成 206 会让它拿到空体。
		if isStreamMime(mime) && st.Size() > mediaWindow && r.Header.Get("Range") != "" {
			start, end := rangeWindow(r.Header.Get("Range"), st.Size())
			if end-start+1 > mediaWindow {
				end = start + mediaWindow - 1
			}
			r.Header.Set("Range", "bytes="+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10))
		}
		http.ServeContent(w, r, path.Base(p), st.ModTime(), f)
	}
}

// isStreamMime 判断是否是需要分段拉取的媒体类型。
//
// 输入：MIME
// 输出：video/* 或 audio/* 为 true
// 预期：图片/文档不窗口化，避免把多请求开销加到小文件上
func isStreamMime(mime string) bool {
	return strings.HasPrefix(mime, "video/") || strings.HasPrefix(mime, "audio/")
}

// rangeWindow 解析单段 Range，返回闭区间 [start,end]。
//
// 输入：Range 头（可为空）；文件总长
// 输出：起止偏移，已夹在文件范围内
// 预期：只支持单段；无法解析时按「从头开始」处理，交给上层去截窗口
func rangeWindow(header string, size int64) (int64, int64) {
	if size <= 0 {
		return 0, 0
	}
	start, end := int64(0), size-1
	spec, ok := strings.CutPrefix(header, "bytes=")
	if !ok {
		return start, end
	}
	spec = strings.TrimSpace(strings.SplitN(spec, ",", 2)[0])
	a, b, found := strings.Cut(spec, "-")
	if !found {
		return start, end
	}
	if a == "" {
		// 后缀形式 bytes=-N：最后 N 字节
		n, err := strconv.ParseInt(strings.TrimSpace(b), 10, 64)
		if err != nil || n <= 0 {
			return start, end
		}
		if n > size {
			n = size
		}
		return size - n, size - 1
	}
	parsed, err := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
	if err != nil || parsed < 0 {
		return start, end
	}
	if parsed >= size {
		// 起点已越过文件尾：返回空区间（end 小于 start），
		// 上层拼成 "bytes=<size>-<size-1>" 后由 ServeContent 回 416
		return size, size - 1
	}
	start = parsed
	if b != "" {
		if v, err := strconv.ParseInt(strings.TrimSpace(b), 10, 64); err == nil && v >= start {
			end = min(v, size-1)
		}
	}
	return start, end
}

// handleAPIFileWindow 是给安卓壳用的内部窗口读取。
//
// 输入：GET ?vol=&path=&offset=&length=
// 输出：200 + 实际可读字节（按 min(length, size-offset) 截断）；参数非法 400；越界 416
// 预期：这不是 HTTP Range 语义，只是「读一段」的 RPC；
// 对 WebView 的 206/Content-Range 由壳自己组装
func handleAPIFileWindow(api *filesAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, i18n.T("err.web_method"), http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		m, ok := api.lookup(q.Get("vol"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		p := q.Get("path")
		if p == "" || strings.Contains(p, "..") {
			http.Error(w, i18n.T("err.fm_bad_path"), http.StatusBadRequest)
			return
		}
		offset, offErr := strconv.ParseInt(q.Get("offset"), 10, 64)
		length, lenErr := strconv.ParseInt(q.Get("length"), 10, 64)
		if offErr != nil || lenErr != nil || offset < 0 || length <= 0 || length > 8<<20 {
			http.Error(w, i18n.T("err.web_bad_request"), http.StatusBadRequest)
			return
		}
		f, err := m.Open(r.Context(), p)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		// 窗口读取只服务媒体预览，进度不能算成下载任务
		if s, ok := f.(interface{ MarkStream() }); ok {
			s.MarkStream()
		}
		st, err := f.Stat()
		if err != nil {
			http.Error(w, i18n.T("err.http_bad_gateway"), http.StatusBadGateway)
			return
		}
		size := st.Size()
		if offset >= size {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
			http.Error(w, i18n.T("err.http_bad_request"), http.StatusRequestedRangeNotSatisfiable)
			return
		}
		n := min(length, size-offset)
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			http.Error(w, i18n.T("err.http_bad_request"), http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			return
		}
		bp := getCopyBuf()
		written, copyErr := io.CopyBuffer(w, io.LimitReader(f, n), *bp)
		putCopyBuf(bp)
		if copyErr != nil && written == 0 {
			http.Error(w, i18n.T("err.http_bad_gateway"), http.StatusBadGateway)
		}
	}
}

// handleAPIFileSize 返回文件字节数（安卓壳用来组装 Content-Range）。
//
// 输入：GET ?vol=&path=
// 输出：{"size":N}；目录/不存在 404
// 预期：只读元数据，不打开文件内容
func handleAPIFileSize(api *filesAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, i18n.T("err.web_method"), http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		m, ok := api.lookup(q.Get("vol"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		p := q.Get("path")
		if p == "" || strings.Contains(p, "..") {
			http.Error(w, i18n.T("err.fm_bad_path"), http.StatusBadRequest)
			return
		}
		info, err := m.Info(r.Context(), p)
		if err != nil || info.Dir {
			http.NotFound(w, r)
			return
		}
		replyJSON(w, http.StatusOK, map[string]any{"size": info.Size})
	}
}
