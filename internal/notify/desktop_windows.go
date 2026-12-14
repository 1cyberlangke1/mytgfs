//go:build windows

package notify

// Windows 端通知适配器：通过系统 WinRT Toast 发送桌面通知，零额外第三方依赖。

import (
	"context"
	"encoding/xml"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// WindowsSender 通过 Windows 10/11 原生 ToastNotificationManager 发送完成通知。
type WindowsSender struct {
	appID string
}

// NewWindowsSender 构造 Windows 通知发送器。
func NewWindowsSender(appID string) *WindowsSender {
	if strings.TrimSpace(appID) == "" {
		appID = "com.mytgfs.tray"
	}
	return &WindowsSender{appID: appID}
}

// NewPlatform 返回 Windows 端发送器。
func NewPlatform() (Sender, *application.Service) {
	return NewWindowsSender("com.mytgfs.tray"), nil
}

func (w *WindowsSender) Send(title, body string) error {
	if w == nil {
		return nil
	}
	escTitle := escapeXMLText(title)
	escBody := escapeXMLText(body)
	ps := `[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null;` +
		`$xml = New-Object Windows.Data.Xml.Dom.XmlDocument;` +
		`$xml.LoadXml('<toast><visual><binding template="ToastGeneric"><text>' + $env:MYTGFS_N_TITLE + '</text><text>' + $env:MYTGFS_N_BODY + '</text></binding></visual></toast>');` +
		`$toast = [Windows.UI.Notifications.ToastNotification]::new($xml);` +
		`[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier($env:MYTGFS_N_APPID).Show($toast)`

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(cmd.Environ(),
		"MYTGFS_N_APPID="+w.appID,
		"MYTGFS_N_TITLE="+escTitle,
		"MYTGFS_N_BODY="+escBody,
	)
	return cmd.Run()
}

func (w *WindowsSender) UpdateProgress(string, string, int) error { return nil }
func (w *WindowsSender) ClearProgress() error                     { return nil }

func escapeXMLText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
