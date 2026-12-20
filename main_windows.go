//go:build windows

package main

import (
	"net"
	"os/exec"
	"syscall"
)

func setDetached(cmd *exec.Cmd) {
	// CREATE_NEW_PROCESS_GROUP | CREATE_NO_WINDOW：后台运行且不弹出控制台窗口
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000200 | 0x08000000}
}

func netListen(addr string) (net.Listener, error) {
	return net.Listen("tcp", addr)
}
