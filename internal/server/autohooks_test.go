package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutoInstallClaudeHooksInstallsAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	// 配置目录存在即视为值得注入，不依赖 PATH 里的 claude。
	t.Setenv("PATH", t.TempDir())

	srv := &Server{cfgDir: t.TempDir()}
	srv.AutoInstallClaudeHooks()
	srv.AutoInstallClaudeHooks()

	settingsFile := filepath.Join(dir, "settings.json")
	data, err := os.ReadFile(settingsFile)
	if err != nil {
		t.Fatalf("settings.json 未生成：%v", err)
	}
	text := string(data)
	if !strings.Contains(text, "hook claude") {
		t.Fatalf("settings.json 未包含 shelldeck hook 命令：%s", text)
	}
	var cfg struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("settings.json 解析失败：%v", err)
	}
	events := []string{"UserPromptSubmit", "PreToolUse", "PostToolUse", "SubagentStart", "SubagentStop", "Stop"}
	for _, ev := range events {
		entries := cfg.Hooks[ev]
		count := 0
		for _, e := range entries {
			if hooks, ok := e["hooks"].([]any); ok {
				for _, h := range hooks {
					hm, _ := h.(map[string]any)
					if cmd, _ := hm["command"].(string); strings.Contains(cmd, "hook claude") {
						count++
					}
				}
			}
		}
		if count != 1 {
			t.Fatalf("事件 %s 的 shelldeck 钩子条目数 = %d，期望 1", ev, count)
		}
	}
}

func TestAutoInstallClaudeHooksWithClaudeInPath(t *testing.T) {
	binDir := t.TempDir()
	fakeClaude := filepath.Join(binDir, "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	dir := filepath.Join(t.TempDir(), "claude-config")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)

	srv := &Server{cfgDir: t.TempDir()}
	srv.AutoInstallClaudeHooks()

	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("settings.json 未生成：%v", err)
	}
	if !strings.Contains(string(data), "hook claude") {
		t.Fatalf("settings.json 未包含 shelldeck hook 命令：%s", data)
	}
}

func TestAutoInstallClaudeHooksSkipsWhenNoClaude(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing-claude-config")
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("PATH", t.TempDir())

	srv := &Server{cfgDir: t.TempDir()}
	srv.AutoInstallClaudeHooks()

	if _, err := os.Stat(filepath.Join(dir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("无 claude 时不应创建 settings.json，err=%v", err)
	}
}
