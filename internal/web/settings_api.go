package web

// 结构化设置读写接口：/api/settings。

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"mytgfs/internal/config"
	"mytgfs/internal/i18n"
)

// handleAPISettings 读写结构化设置。
//
// 输入：GET 无参；PUT {"values":{"web.port":8720,...}}
// 输出：GET {"schema":[{"key","kind"}],"values":{...},"rawConfigText":"..."}
// 预期：
//   - schema 直接来自 config.Schema()，面板不需要手写键表
//   - 缺省键不返回；PUT 只改提交的键，未知键返回 400
//   - PUT 经 opts.MutateConfig 收敛：写盘与内存副本一步完成；
//     成功后触发 opts.OnSettingsChanged，让并发数、日志级别、下载目录立即生效
func handleAPISettings(configPath string, opts Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			raw, err := os.ReadFile(configPath)
			if err != nil && !os.IsNotExist(err) {
				replyJSONError(w, http.StatusInternalServerError, i18n.T("err.config_read"))
				return
			}
			parsed := parseConfigKeys(raw)
			schema := config.Schema()
			values := make(map[string]string, len(schema))
			for _, s := range schema {
				v, ok := parsed[s.Key]
				if !ok {
					// 缺省键给真实默认值，面板显示 15/8/4 而不是 0
					v = config.DefaultValue(s.Key)
				}
				values[s.Key] = v
			}
			replyJSON(w, http.StatusOK, map[string]any{
				"schema":        schema,
				"values":        values,
				"rawConfigText": string(raw),
			})
		case http.MethodPut:
			var in struct {
				Values map[string]any `json:"values"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			// 走唯一写入口：写盘与内存副本同步，避免 App 按旧配置继续跑
			mutate := func(p string) error {
				for k, v := range in.Values {
					if err := config.SetKey(p, k, valueString(v)); err != nil {
						return err
					}
				}
				return nil
			}
			if opts.MutateConfig != nil {
				if err := opts.MutateConfig(mutate); err != nil {
					replyJSONError(w, http.StatusBadRequest, err.Error())
					return
				}
			} else if err := mutate(configPath); err != nil {
				replyJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			// 现读最新配置广播出去：装配根借此即时应用并发数/日志级别并推送
			if opts.OnSettingsChanged != nil {
				if cur, err := config.Load(configPath); err == nil {
					opts.OnSettingsChanged(cur)
				}
			}
			replyJSON(w, http.StatusOK, map[string]any{"saved": true})
		default:
			replyJSONError(w, http.StatusMethodNotAllowed, i18n.T("err.web_method"))
		}
	}
}

// parseConfigKeys 单次扫描原始 TOML 文本提取 section.key -> value，避免重复读盘。
func parseConfigKeys(raw []byte) map[string]string {
	out := make(map[string]string)
	if len(raw) == 0 {
		return out
	}
	section := ""
	for line := range strings.SplitSeq(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			section = strings.TrimSpace(strings.Trim(t, "[]"))
			continue
		}
		k, val, ok := strings.Cut(t, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" || section == "" {
			continue
		}
		val = stripSettingInlineComment(strings.TrimSpace(val))
		out[section+"."+k] = strings.Trim(val, `"'`)
	}
	return out
}

// stripSettingInlineComment 剥离引号外的行内注释。
func stripSettingInlineComment(v string) string {
	if v == "" || strings.HasPrefix(v, `"""`) || strings.HasPrefix(v, "'''") {
		return v
	}
	var quote rune
	for i, r := range v {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '#':
			return strings.TrimSpace(v[:i])
		}
	}
	return v
}

// valueString 把 JSON 值转成配置写入需要的字符串。
//
// 输入：任意 JSON 标量（string/bool/float64）
// 输出：字符串形式；float 整数不带小数点
// 预期：供 config.SetKey 再按类型校验，避免界面传 1 变成 "1.000000"
func valueString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}
