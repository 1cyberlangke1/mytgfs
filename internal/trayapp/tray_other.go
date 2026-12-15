//go:build !windows

package trayapp

// 非 Windows 桌面平台沿用 Wails 原生系统托盘；Android 无托盘返回 nil。

import (
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"

	"mytgfs/internal/brand"
)

type wailsPlatformTray struct {
	app  *application.App
	tray *application.SystemTray
	menu *application.Menu
}

func newPlatformTray(wailsApp *application.App, onClick func()) platformTray {
	if runtime.GOOS == "android" || wailsApp == nil {
		return nil
	}
	st := wailsApp.SystemTray.New()
	st.SetIcon(brand.PNG256)
	if onClick != nil {
		st.OnClick(onClick)
	}
	return &wailsPlatformTray{app: wailsApp, tray: st}
}

func (w *wailsPlatformTray) SetTooltip(text string) {
	application.InvokeSync(func() {
		w.tray.SetTooltip(text)
	})
}

func (w *wailsPlatformTray) SetMenu(entries []trayMenuEntry) {
	application.InvokeSync(func() {
		old := w.menu
		next := w.app.NewMenu()
		for _, entry := range entries {
			if entry.separator {
				next.AddSeparator()
				continue
			}
			item := next.Add(entry.label)
			if entry.disabled {
				item.SetEnabled(false)
			} else if entry.onClick != nil {
				fn := entry.onClick
				item.OnClick(func(*application.Context) { fn() })
			}
		}
		w.menu = next
		w.tray.SetMenu(next)
		if old != nil && old != next {
			old.Destroy()
		}
	})
}

func (w *wailsPlatformTray) Close() {}
