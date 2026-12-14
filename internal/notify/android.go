//go:build android

package notify

// Android 端通知适配器：通过 Wails Android 原生桥接触发
// postNotification、updateTransferProgress 与 clearTransferProgress。

import (
	"encoding/json"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	androidChannelTransferDone = "mytgfs_transfer_done"
)

// AndroidSender 通过 Wails Android 桥接发送完成通知与进度条通知。
type AndroidSender struct{}

// NewAndroidSender 构造 Android 端通知发送器。
func NewAndroidSender() *AndroidSender { return &AndroidSender{} }

// NewPlatform 返回 Android 端发送器；Android 不需要桌面 notifications 服务。
func NewPlatform() (Sender, *application.Service) {
	return NewAndroidSender(), nil
}

func (a *AndroidSender) Send(title, body string) error {
	payload, err := json.Marshal(map[string]any{
		"title":   title,
		"body":    body,
		"channel": androidChannelTransferDone,
	})
	if err != nil {
		return err
	}
	application.Android.Notify(string(payload))
	return nil
}

func (a *AndroidSender) UpdateProgress(title, body string, percent int) error {
	payload, err := json.Marshal(map[string]any{
		"action":  "progress",
		"title":   title,
		"body":    body,
		"percent": percent,
	})
	if err != nil {
		return err
	}
	application.Android.Notify(string(payload))
	return nil
}

func (a *AndroidSender) ClearProgress() error {
	application.Android.Notify(`{"action":"clear_progress"}`)
	return nil
}
