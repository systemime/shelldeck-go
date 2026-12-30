package server

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"shelldeck/internal/integrations"
)

// AutoInstallClaudeHooks 在检测到 Claude Code 已安装时自动安装/更新全局钩子，
// 让用户在 shelldeck 终端里手动运行 claude 也能被任务面板采集。失败不阻塞启动。
func (s *Server) AutoInstallClaudeHooks() {
	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if claudeDir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return
		}
		claudeDir = filepath.Join(home, ".claude")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		if st, statErr := os.Stat(claudeDir); statErr != nil || !st.IsDir() {
			return
		}
	}
	exe := exePath()
	if _, err := integrations.Install("claude", exe, s.cfgDir); err != nil {
		log.Printf("自动安装 Claude 钩子失败：%v", err)
		return
	}
	_ = integrations.RunFlags("claude", exe, s.cfgDir)
}
