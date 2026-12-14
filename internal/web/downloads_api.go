package web

// 下载 HTTP 接口：路由与请求处理，状态与复制逻辑在 downloads.go。

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"mytgfs/internal/i18n"
)

// handleAPIDownloadFile 把已下载文件本身提供给浏览器/桌面壳预览。
//
// 输入：GET/HEAD ?name=
// 输出：文件内容；支持 Range，可直接喂给 video/audio/iframe
// 预期：inline 展示，不触发另存为；文件名非法或不存在返回 400/404
func handleAPIDownloadFile(dl *downloadStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			replyJSONError(w, http.StatusMethodNotAllowed, i18n.T("err.web_method"))
			return
		}
		p, err := dl.Path(r.URL.Query().Get("name"))
		if err != nil {
			replyJSONError(w, downloadStatus(err), err.Error())
			return
		}
		f, err := os.Open(p)
		if err != nil {
			replyJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			replyJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	}
}

// handleAPIDownloadOpenFile 用系统默认程序打开已下载文件。
//
// 输入：POST ?name=
// 输出：{\"opened\":true}
// 预期：失败返回 502，由页面提示原因
func handleAPIDownloadOpenFile(dl *downloadStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePost(w, r) {
			return
		}
		// 绝对路径要一起回传：安卓没有文件管理器语义，
		// 由前端拿路径走 FileProvider + 系统选择器打开。
		path, err := dl.Path(r.URL.Query().Get("name"))
		if err != nil {
			replyJSONError(w, downloadStatus(err), err.Error())
			return
		}
		if oerr := dl.OpenFile(r.URL.Query().Get("name")); oerr != nil {
			replyJSON(w, http.StatusOK, map[string]any{"opened": false, "path": path})
			return
		}
		replyJSON(w, http.StatusOK, map[string]any{"opened": true, "path": path})
	}
}

// handleAPIDownloads 列出、启动、删除下载任务与本地文件。
//
// 输入：
//   - GET：无参，返回目录、文件与任务
//   - POST {"vol","path"}：启动后台下载，立即返回任务
//   - DELETE ?id=：取消任务；?name=：删除本地副本
//
// 输出：GET {"dir","files","tasks"}；POST 202 {"task"}；DELETE {"removed":true}
// 预期：卷后端或目录未配置时返回 501；参数不合法 400
func handleAPIDownloads(dl *downloadStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if dl == nil || dl.dirFn == nil {
			replyJSONError(w, http.StatusNotImplemented, i18n.T("err.downloads_unavailable"))
			return
		}
		switch r.Method {
		case http.MethodGet:
			files, err := dl.List()
			if err != nil {
				replyJSONError(w, http.StatusInternalServerError, i18n.T("err.downloads_list"))
				return
			}
			replyJSON(w, http.StatusOK, map[string]any{"dir": dl.Dir(), "files": files, "tasks": dl.Tasks()})
		case http.MethodPost:
			var in struct {
				Vol  string `json:"vol"`
				Path string `json:"path"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			task, err := dl.Start(strings.TrimSpace(in.Vol), strings.TrimSpace(in.Path))
			if err != nil {
				replyJSONError(w, downloadStatus(err), err.Error())
				return
			}
			replyJSON(w, http.StatusAccepted, map[string]any{"task": task})
		case http.MethodDelete:
			if id := r.URL.Query().Get("id"); id != "" {
				if err := dl.Cancel(id); err != nil {
					replyJSONError(w, downloadStatus(err), err.Error())
					return
				}
				replyJSON(w, http.StatusOK, map[string]any{"removed": true})
				return
			}
			name := r.URL.Query().Get("name")
			if err := dl.Remove(name); err != nil {
				replyJSONError(w, downloadStatus(err), err.Error())
				return
			}
			replyJSON(w, http.StatusOK, map[string]any{"removed": true})
		default:
			replyJSONError(w, http.StatusMethodNotAllowed, i18n.T("err.web_method"))
		}
	}
}

// handleAPIDownloadTask 暂停或继续一个下载任务。
//
// 输入：POST {"id","action"}，action 取 pause/resume
// 输出：{"ok":true}；任务不存在或状态不符 409
// 预期：暂停保留已下载字节，继续从断点续写
func handleAPIDownloadTask(dl *downloadStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePost(w, r) {
			return
		}
		if dl == nil || dl.dirFn == nil {
			replyJSONError(w, http.StatusNotImplemented, i18n.T("err.downloads_unavailable"))
			return
		}
		var in struct {
			ID     string `json:"id"`
			Action string `json:"action"`
		}
		if !decodeBody(w, r, &in) {
			return
		}
		var err error
		switch in.Action {
		case "pause":
			err = dl.Pause(strings.TrimSpace(in.ID))
		case "resume":
			err = dl.Resume(strings.TrimSpace(in.ID))
		default:
			replyJSONError(w, http.StatusBadRequest, i18n.T("err.downloads_bad_request"))
			return
		}
		if err != nil {
			replyJSONError(w, downloadStatus(err), err.Error())
			return
		}
		replyJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// handleAPIDownloadsOpen 用系统文件管理器打开下载目录。
//
// 输入：POST 无 body
// 输出：{"opened":true}
// 预期：目录不存在时先创建；打开失败返回 502
func handleAPIDownloadsOpen(dl *downloadStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePost(w, r) {
			return
		}
		if err := dl.Open(); err != nil {
			replyJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		replyJSON(w, http.StatusOK, map[string]any{"opened": true})
	}
}

// downloadStatus 把下载错误映射成 HTTP 状态码。
//
// 输入：error
// 输出：状态码
// 预期：参数类 400、卷/任务不存在 404 或 409、其余 502
func downloadStatus(err error) int {
	switch {
	case errors.Is(err, errDownloadPath), errors.Is(err, errDownloadName):
		return http.StatusBadRequest
	case errors.Is(err, errDownloadVolume):
		return http.StatusNotFound
	case errors.Is(err, errDownloadTask):
		return http.StatusConflict
	case errors.Is(err, errDownloadUnavailable):
		return http.StatusNotImplemented
	case errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound
	default:
		return http.StatusBadGateway
	}
}
