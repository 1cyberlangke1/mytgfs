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

// settingKeyAliases 把简写通知键映射到规范的 section.key。
var settingKeyAliases = map[string]string{
	"notify_transfer_complete":   "notify.notify_transfer_complete",
	"notify_android_progress":    "notify.notify_android_progress",
	"backfill_thumb_on_download": "downloads.backfill_thumb_on_download",
	"lightweight_mode":           "tray.lightweight_mode",
}

func canonicalSettingKey(k string) string {
	if mapped, ok := settingKeyAliases[k]; ok {
		return mapped
	}
	return k
}

// handleAPISettings 读写结构化设置。
//
// 输入：GET 无参；PUT/POST {"values":{"web.port":8720,...}}（亦支持直接传通知布尔字段）
// 输出：GET {"schema":[{"key","kind"}],"values":{...},"notify_transfer_complete":bool,"notify_android_progress":bool,"rawConfigText":"..."}
// 预期：
//   - schema 直接来自 config.Schema()，面板不需要手写键表
//   - 缺省键给真实默认值；PUT/POST 只改提交的键，未知键返回 400
//   - 写入经 opts.MutateConfig 收敛：写盘与内存副本一步完成；
//     成功后触发 opts.OnSettingsChanged，让并发数、日志级别、下载目录与通知开关立即生效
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
				"schema":                     schema,
				"values":                     values,
				"notify_transfer_complete":   parseBoolSetting(values["notify.notify_transfer_complete"]),
				"notify_android_progress":    parseBoolSetting(values["notify.notify_android_progress"]),
				"backfill_thumb_on_download": parseBoolSetting(values["downloads.backfill_thumb_on_download"]),
				"lightweight_mode":           parseBoolSetting(values["tray.lightweight_mode"]),
				"rawConfigText":              string(raw),
			})
		case http.MethodPut, http.MethodPost:
			var in struct {
				Values                  map[string]any `json:"values"`
				NotifyTransferComplete  *bool          `json:"notify_transfer_complete"`
				NotifyAndroidProgress   *bool          `json:"notify_android_progress"`
				BackfillThumbOnDownload *bool          `json:"backfill_thumb_on_download"`
				LightweightMode         *bool          `json:"lightweight_mode"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			updates := make(map[string]any, len(in.Values)+4)
			for k, v := range in.Values {
				updates[canonicalSettingKey(k)] = v
			}
			if in.NotifyTransferComplete != nil {
				updates["notify.notify_transfer_complete"] = *in.NotifyTransferComplete
			}
			if in.NotifyAndroidProgress != nil {
				updates["notify.notify_android_progress"] = *in.NotifyAndroidProgress
			}
			if in.BackfillThumbOnDownload != nil {
				updates["downloads.backfill_thumb_on_download"] = *in.BackfillThumbOnDownload
			}
			if in.LightweightMode != nil {
				updates["tray.lightweight_mode"] = *in.LightweightMode
			}
			// 走唯一写入口：写盘与内存副本同步，避免 App 按旧配置继续跑
			mutate := func(p string) error {
				for k, v := range updates {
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
			// 现读最新配置广播出去：装配根借此即时应用并发数/日志级别/通知开关并推送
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

func parseBoolSetting(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "on", "yes":
		return true
	default:
		return false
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
		if k == "" {
			continue
		}
		val = strings.Trim(stripSettingInlineComment(strings.TrimSpace(val)), `"'`)
		if section == "" {
			if mapped, ok := settingKeyAliases[k]; ok {
				if _, exists := out[mapped]; !exists {
					out[mapped] = val
				}
			}
			continue
		}
		out[section+"."+k] = val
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
