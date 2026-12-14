package trayapp

// 托盘主管进程：挂载卷、自动增量同步、按需开关 Web 面板、托盘菜单。
//
// 这个包不依赖命令行参数解析，方便 CLI 的 `tray` 子命令和
// GUI 子系统的 `mytgfs-tray.exe` 共用同一套逻辑。

import (
	"fmt"
	"net/url"
	"strings"

	"mytgfs/internal/i18n"
)

// volumeMenuLabel 返回托盘卷入口的文字。
//
// 输入：name 卷名；used 已用字节（<0 表示读库失败，容量未知）
// 输出：形如 "demo · 159.1 MB"；容量未知时只有卷名
// 预期：托盘一眼看清是哪个盘、占多少；绝不把读取失败显示成 0 B
func volumeMenuLabel(name string, used int64) string {
	if used < 0 {
		return name
	}
	return fmt.Sprintf("%s · %s", name, humanBytes(used))
}

// volumeURL 返回面板按卷快速打开的地址。
//
// 输入：name 卷名
// 输出：带 tab/vol 查询参数的站内路径
// 预期：前端首屏读参数直接切到该卷文件页；卷名做 URL 转义
func volumeURL(name string) string {
	return "/?tab=files&vol=" + url.QueryEscape(name)
}

// humanBytes 把字节数格式化成人读文本。
//
// 输入：n 字节数
// 输出：带单位的两段式字符串
// 预期：按 1024 进位，单位最大到 TB
func humanBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d %s", n, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// utf16Units 返回字符串在 UTF-16 下的码元数。
//
// 输入：s 任意 UTF-8 字符串
// 输出：BMP 字符计 1，星形平面字符计 2
// 预期：对齐 Windows 托盘 szTip 的 127 单元上限
func utf16Units(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// truncateUnits 把字符串截到最多 limit 个 UTF-16 单元并补省略号。
//
// 输入：s 原文；limit 允许的总单元数（含省略号）
// 输出：不产生半个代理对的截断结果
// 预期：limit <= 0 返回空串；原文不超限时原样返回
func truncateUnits(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf16Units(s) <= limit {
		return s
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		// 留一个单元给省略号
		if used+w > limit-1 {
			break
		}
		b.WriteRune(r)
		used += w
	}
	return b.String() + "…"
}

// clampTooltip 把多行内容压进 UTF-16 单元上限。
//
// 输入：lines 每行文本；limit 最大单元数（不含结尾 NUL）
// 输出：换行拼接的文本，超限处按字符边界截断并补省略号
// 预期：Windows szTip 只有 128 个单元，超长会被封装层砍在行中间
func clampTooltip(lines []string, limit int) string {
	var b strings.Builder
	used := 0
	for _, line := range lines {
		if line == "" {
			continue
		}
		sep := 0
		if used > 0 {
			sep = 1
		}
		room := limit - used - sep
		if room <= 0 {
			break
		}
		if utf16Units(line) > room {
			if sep == 1 {
				b.WriteByte('\n')
			}
			b.WriteString(truncateUnits(line, room))
			break
		}
		if sep == 1 {
			b.WriteByte('\n')
			used++
		}
		b.WriteString(line)
		used += utf16Units(line)
	}
	return b.String()
}

// stateCode 把托盘状态语言包键映射成机器可读代码。
//
// 输入：key 形如 tray.state.connected
// 输出：online / connecting / reconnecting / auth_lost / starting
// 预期：面板按代码决定状态条颜色，不再匹配翻译后的文本

func stateCode(key string) string {
	switch key {
	case "tray.state.connected":
		return "online"
	case "tray.state.connecting":
		return "connecting"
	case "tray.state.reconnecting":
		return "reconnecting"
	case "tray.state.auth_lost":
		return "auth_lost"
	default:
		return "starting"
	}
}

// StateText 把连接状态码翻成展示文案，与 stateCode 共用同一套键。
//
// 输入：状态码（online/connecting/reconnecting/auth_lost/starting）
// 输出：当前语言的提示文本
// 预期：未知码按「连接中」处理，不显示空白
func StateText(code string) string {
	switch code {
	case "online":
		return i18n.T("tray.state.connected")
	case "reconnecting":
		return i18n.T("tray.state.reconnecting")
	case "auth_lost":
		return i18n.T("tray.state.auth_lost")
	case "starting":
		return i18n.T("tray.state.starting")
	default:
		return i18n.T("tray.state.connecting")
	}
}
