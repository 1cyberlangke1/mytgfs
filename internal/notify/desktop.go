//go:build !android && !windows

package notify

// 桌面端通知适配器（Linux / macOS）：对接 Wails v3 notifications 服务。

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// DesktopSender 通过 Wails v3 NotificationService 发送系统通知。
type DesktopSender struct {
	svc *notifications.NotificationService
	seq atomic.Uint64
}

// NewDesktopSender 构造桌面端通知发送器；svc 为 nil 时退回无操作。
func NewDesktopSender(svc *notifications.NotificationService) *DesktopSender {
	return &DesktopSender{svc: svc}
}

// NewPlatform 返回当前桌面平台的发送器与需注册到 Wails 应用的服务实例。
func NewPlatform() (Sender, *application.Service) {
	ns := notifications.New()
	svc := application.NewService(ns)
	return NewDesktopSender(ns), &svc
}

func (d *DesktopSender) Send(title, body string) error {
	if d == nil || d.svc == nil {
		return nil
	}
	id := fmt.Sprintf("mytgfs-%d-%d", time.Now().UnixMilli(), d.seq.Add(1))
	return d.svc.SendNotification(notifications.NotificationOptions{
		ID:    id,
		Title: title,
		Body:  body,
	})
}

func (d *DesktopSender) UpdateProgress(string, string, int) error { return nil }
func (d *DesktopSender) ClearProgress() error                     { return nil }
