//go:build windows

package pty

// terminateProcess 在 Windows 下终止 Shell 进程（ConPTY 子进程）。
func (s *Session) terminateProcess() {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
}
