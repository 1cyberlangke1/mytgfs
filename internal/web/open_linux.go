//go:build linux && !android

package web

// Linux：交给桌面环境的默认文件管理器或默认程序。

import "os/exec"

func openPath(dir string) error {
	cmd := exec.Command("xdg-open", dir)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
