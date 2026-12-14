package web

// 桌面面板与网页版共用的 JSON API。
//
// 契约（全部 camelCase）：
//
//	GET  /api/state            卷列表 + 连接状态 + 传输进度 + 设置摘要 + 挂盘状态
//	GET  /api/files?vol=&dir=  目录直接子项；带 all=1 时返回整卷条目
//	POST /api/files/mkdir      {vol,dir,name}
//	POST /api/files/move       {vol,paths[],to}
//	POST /api/files/remove     {vol,paths[]}
//	POST /api/files/upload     multipart: vol,dir,rel,file
//	GET  /api/file?vol=&path=  原文件（支持 Range，inline=1 用于内嵌预览）
//	GET  /api/thumb?vol=&path= 图片缩略图（ETag 缓存）
//	GET  /api/settings         结构化设置 + 原始配置文本
//	PUT  /api/settings         只写结构化键，rawConfigText 仅展示不回写
//	POST /api/sync             立即增量同步

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
)

// filesAPI 汇总文件管理所需的全部依赖。
type filesAPI struct {
	manager func(volume string) (fm.Files, bool)
	volumes func() []string
	// stats 可选：返回卷内文件数与已用字节
	stats  func(volume string) (files, used int64, ok bool)
	thumbs *thumbCache
}

// newFilesAPI 构造文件 API；缺少卷或后端时返回 nil。
func newFilesAPI(manager func(volume string) (fm.Files, bool), volumes func() []string, stats func(volume string) (int64, int64, bool), thumbDir string) *filesAPI {
	if manager == nil || volumes == nil {
		return nil
	}
	return &filesAPI{manager: manager, volumes: volumes, stats: stats, thumbs: newThumbCache(thumbDir)}
}

// lookup 取指定卷的文件后端。
func (api *filesAPI) lookup(volume string) (fm.Files, bool) {
	if api == nil || volume == "" {
		return nil, false
	}
	return api.manager(volume)
}

// queryEscape 用 url.Values 语义拼查询串（空格转 +）。
func queryEscape(kv ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(kv); i += 2 {
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		b.WriteString(kv[i])
		b.WriteByte('=')
		b.WriteString(urlQueryEscape(kv[i+1]))
	}
	return b.String()
}

// urlQueryEscape 只转义查询参数需要的字符。
func urlQueryEscape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0xf])
	}
	return b.String()
}

// decodeBody 解析 JSON 请求体。
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(dst); err != nil {
		replyJSONError(w, http.StatusBadRequest, i18n.T("err.web_bad_json"))
		return false
	}
	return true
}

// requirePost 校验写接口的请求方法。
//
// 输入：w/r 当前请求
// 输出：true 表示方法正确；false 表示已回 405，调用方立即 return
// 预期：所有 JSON 写接口共用，免得每个 handler 抄一遍同样的四行
func requirePost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPost {
		return true
	}
	replyJSONError(w, http.StatusMethodNotAllowed, i18n.T("err.web_method"))
	return false
}

// replyJSON 输出 JSON 响应。
func replyJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// opFailed 把「本地化的操作名 + 上游原因」拼成一句人话。
//
// 输入：prefixKey 是描述这次操作的 i18n 键；err 是上游返回的错误
// 输出：形如「创建卷失败: rpc error ...」的字符串；err 为 nil 时返回空串
// 预期：前缀必定本地化，前端不会拿到只有原始英文 RPC 文本的错误；
// 与 CLI 的 failErr 口径一致，两个入口说的是同一句话
func opFailed(prefixKey string, err error) string {
	if err == nil {
		return ""
	}
	return i18n.T(prefixKey) + ": " + err.Error()
}

// replyJSONError 输出 {error:{message}} 形态的错误。
func replyJSONError(w http.ResponseWriter, code int, msg string) {
	replyJSON(w, code, map[string]any{"error": map[string]string{"message": msg}})
}
