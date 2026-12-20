//go:build !windows

package context

import "syscall"

// hiddenAttr 在非 Windows 平台无需隐藏窗口。
func hiddenAttr() *syscall.SysProcAttr {
	return nil
}
