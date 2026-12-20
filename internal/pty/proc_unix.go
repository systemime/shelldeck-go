//go:build !windows

package pty

import (
	"syscall"
	"time"
)

// terminateProcess 在 Unix 下先向进程组发送 SIGHUP/SIGTERM，500ms 内未退出则 SIGKILL。
func (s *Session) terminateProcess() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	pid := s.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGHUP)
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	go func() {
		select {
		case <-s.done:
			return
		case <-time.After(500 * time.Millisecond):
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}()
}
