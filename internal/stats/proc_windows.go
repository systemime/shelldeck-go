//go:build windows

package stats

import "syscall"

// hiddenAttr 让 nvidia-smi 子进程不弹出控制台窗口。
func hiddenAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
