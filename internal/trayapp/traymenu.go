package trayapp

// 托盘菜单与悬浮提示：菜单重建销毁旧对象防句柄泄漏，tooltip 自适应采样。

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"mytgfs/internal/i18n"
	"mytgfs/internal/logging"
	"mytgfs/internal/queue"
	"mytgfs/internal/vfs"
)

// tipSample 是一次上传进度采样。
type tipSample struct {
	done int64
	at   time.Time
}

func (rt *trayRuntime) openVolume(name string) {
	rt.showWindow()
	rt.win.SetURL(volumeURL(name))
}

type volumeUsage struct {
	name string
	used int64
}

func (rt *trayRuntime) readVolumeUsages() []volumeUsage {
	vs := rt.reg.Snapshot()
	out := make([]volumeUsage, 0, len(vs))
	for _, v := range vs {
		used, uerr := v.idx.Used(rt.rootCtx)
		if uerr != nil {
			// 读库失败不冒充 0 字节：日志留痕，菜单文案退化成「未知」
			logging.Warn("log.volume_warn", uerr, v.name)
			used = -1
		}
		out = append(out, volumeUsage{name: v.name, used: used})
	}
	return out
}

func (rt *trayRuntime) buildMenu(usages []volumeUsage) *application.Menu {
	menu := rt.wailsApp.NewMenu()
	rt.stateMu.Lock()
	text := rt.connText
	rt.stateMu.Unlock()
	rt.statusItem = menu.Add(text)
	rt.statusItem.SetEnabled(false)

	if len(usages) > 0 {
		menu.AddSeparator()
		// 每卷一项：名字 + 已用容量，点击直接打开该卷文件页
		for _, u := range usages {
			name := u.name
			menu.Add(volumeMenuLabel(name, u.used)).OnClick(func(*application.Context) {
				rt.openVolume(name)
			})
		}
	}

	menu.AddSeparator()
	menu.Add(i18n.T("tray.menu.open")).OnClick(func(*application.Context) {
		rt.showWindow()
	})
	menu.AddSeparator()
	menu.Add(i18n.T("tray.menu.quit")).OnClick(func(*application.Context) {
		// 先停卷协程再退出，避免关到一半的索引
		rt.unmountAll()
		rt.rootCancel()
		rt.wailsApp.Quit()
	})
	rt.trayMenu = menu
	return menu
}

// rebuildMenu 重建托盘菜单并销毁旧菜单。
//
// 输入：无
// 输出：无
// 预期：先把新菜单交给托盘再销毁旧对象释放原生句柄；同一对象不销毁
func (rt *trayRuntime) rebuildMenu() {
	if rt.sysTray == nil {
		return
	}
	usages := rt.readVolumeUsages()
	rt.uiUpdate(func() {
		old := rt.trayMenu
		next := rt.buildMenu(usages)
		rt.sysTray.SetMenu(next)
		if old != nil && old != next {
			old.Destroy()
		}
	})
}

// usageLines 返回状态与每卷占用；调用方必须持有 rt.tipMu。
func (rt *trayRuntime) usageLines() []string {
	if rt.usage != nil && time.Since(rt.usageAt) < 5*time.Second {
		return rt.usage
	}
	rt.stateMu.Lock()
	st := rt.connText
	rt.stateMu.Unlock()
	lines := []string{st}
	for _, v := range rt.reg.Snapshot() {
		// 一次 Stats 聚合同时取文件条数与占用，避免两次 COUNT/SUM 往返
		st, serr := v.idx.Stats(rt.rootCtx)
		if serr != nil {
			continue
		}
		files, used := st.Files, st.Used
		if used < 0 {
			lines = append(lines, fmt.Sprintf(i18n.T("tray.tip.vol_unknown"), v.name, files))
		} else {
			lines = append(lines, fmt.Sprintf(i18n.T("tray.tip.vol"), v.name, files, humanBytes(used)))
		}
	}
	rt.usage, rt.usageAt = lines, time.Now()
	return rt.usage
}

// tooltipText 返回悬浮提示文本与当前是否有活跃上传/下载（供采样循环调频）
func (rt *trayRuntime) tooltipText() (string, bool) {
	rt.tipMu.Lock()
	defer rt.tipMu.Unlock()
	lines := append([]string(nil), rt.usageLines()...)
	now := time.Now()
	var (
		uploadLines []string
		downloads   int
		others      int
	)
	active := make(map[string]bool)
	for _, v := range rt.reg.Snapshot() {
		if v.fsys == nil {
			continue
		}
		// 只有真正取文件的记录才算下载：媒体播放读取（stream）不计入
		for _, t := range v.fsys.Transfers() {
			if t.Kind != vfs.TransferStream {
				downloads++
			}
		}
		q := v.fsys.Queue()
		if q == nil {
			continue
		}
		if rest := q.Pending() - q.PendingKind(queue.KindUpload); rest > 0 {
			others += rest
		}
		for _, it := range q.ActiveUploads() {
			if it.Size <= 0 {
				continue
			}
			jobKey := v.name + ":" + strconv.FormatInt(it.ID, 10)
			active[jobKey] = true
			var speed int64
			if prev, ok := rt.upSamples[jobKey]; ok {
				if dt := now.Sub(prev.at).Seconds(); dt > 0 && it.Done >= prev.done {
					speed = int64(float64(it.Done-prev.done) / dt)
				}
			}
			rt.upSamples[jobKey] = tipSample{done: it.Done, at: now}
			name := path.Base(it.Name)
			if speed > 0 {
				uploadLines = append(uploadLines, fmt.Sprintf(i18n.T("tray.tip.upload_speed"),
					name, humanBytes(it.Done), humanBytes(it.Size), humanBytes(speed)))
			} else {
				uploadLines = append(uploadLines, fmt.Sprintf(i18n.T("tray.tip.upload"),
					name, humanBytes(it.Done), humanBytes(it.Size)))
			}
		}
	}
	for id := range rt.upSamples {
		if !active[id] {
			delete(rt.upSamples, id)
		}
	}
	lines = append(lines, uploadLines...)
	var parts []string
	if downloads > 0 {
		parts = append(parts, fmt.Sprintf(i18n.T("tray.tip.downloads"), downloads))
	}
	if others > 0 {
		parts = append(parts, fmt.Sprintf(i18n.T("tray.tip.others"), others))
	}
	if len(parts) > 0 {
		lines = append(lines, strings.Join(parts, " · "))
	}
	return clampTooltip(lines, 127), len(active) > 0 || downloads > 0
}

// startTooltipLoop 自适应采样刷新托盘悬浮提示。
//
// 输入：无（生命周期由 rt.rootCtx 控制）
// 输出：无
// 预期：有活跃上传/下载时 1 秒一轮，空闲 10 秒一轮，文本不变不重复设置
func (rt *trayRuntime) startTooltipLoop() {
	// 自适应采样：有活跃上传/下载时 1 秒一轮，空闲 10 秒一轮，
	// 用 Reset 切换间隔，避免 time.Tick 的固定 1 秒空转唤醒
	interval := tooltipInterval(false)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	last := ""
	wasActive := false
	for {
		text, active := rt.tooltipText()
		if !active && (wasActive || !rt.winVisible.Load()) {
			rt.pruneIdleCaches()
		}
		wasActive = active
		if text != last {
			last = text
			tip := text
			if rt.sysTray != nil {
				rt.uiUpdate(func() { rt.sysTray.SetTooltip(tip) })
			}
		}
		if want := tooltipInterval(active); want != interval {
			interval = want
			ticker.Reset(interval)
		}
		select {
		case <-rt.rootCtx.Done():
			return
		case <-ticker.C:
		}
	}
}
