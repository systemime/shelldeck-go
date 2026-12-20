//go:build windows

package context

import "syscall"

// hiddenAttr 让 git 子进程不弹出控制台窗口。
func hiddenAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
