//go:build !windows

package main

import (
	"net"
	"os/exec"
	"syscall"
)

func setDetached(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func netListen(addr string) (net.Listener, error) {
	return net.Listen("tcp", addr)
}
