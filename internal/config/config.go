// Package config 管理配置目录与设置项默认值/校验。
package config

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Dir 返回配置目录：SHELLDECK_HOME 优先，其次 $XDG_CONFIG_HOME/shelldeck，
// 默认 ~/.config/shelldeck。
func Dir() string {
	if v := os.Getenv("SHELLDECK_HOME"); v != "" {
		_ = os.MkdirAll(v, 0o700)
		return v
	}
	var p string
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		p = filepath.Join(xdg, "shelldeck")
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "."
		}
		p = filepath.Join(home, ".config", "shelldeck")
	}
	_ = os.MkdirAll(p, 0o700)
	return p
}

// Version 为当前版本。
const Version = "0.0.15-go"

var terminalThemes = map[string]bool{
	"default": true, "dracula": true, "one-dark": true, "nord": true,
	"gruvbox-dark": true, "solarized-dark": true, "solarized-light": true, "github-light": true,
}

var fontFamilyRe = regexp.MustCompile(`^[\w ,.'"-]{0,120}$`)

// Defaults 返回全部设置项默认值。
func Defaults() map[string]string {
	shell := "pwsh"
	if runtime.GOOS != "windows" {
		shell = filepath.Base(os.Getenv("SHELL"))
		if shell == "" || shell == "." || shell == "/" {
			shell = "bash"
		}
	}
	return map[string]string{
		"default_shell":  shell,
		"wsl_distro":     "",
		"font_size":      "13",
		"theme":          "dark",
		"layout_mode":    "tiled",
		"project_tint":   "on",
		"terminal_theme": "default",
		"font_family":    "",
		"editor":         "vscode",
		"agent_resume":   "ask",
		"ask_agent":      "auto",
		"ask_model":      "",
		"recall_agent":   "off",
		"hw_accel":       "on",
	}
}

// Validate 校验并规范化单个设置项。返回 (值, 是否合法)。
func Validate(key, value string) (string, bool) {
	value = strings.TrimSpace(value)
	switch key {
	case "default_shell":
		return value, value != ""
	case "wsl_distro", "ask_model":
		return value, len(value) <= 200
	case "font_size":
		n, err := strconv.Atoi(value)
		if err != nil || n < 8 || n > 32 {
			return "", false
		}
		return strconv.Itoa(n), true
	case "theme":
		return value, value == "dark" || value == "light" || value == "system"
	case "layout_mode":
		return value, value == "tiled" || value == "free"
	case "project_tint", "hw_accel":
		return value, value == "on" || value == "off"
	case "terminal_theme":
		return value, terminalThemes[value]
	case "font_family":
		return value, fontFamilyRe.MatchString(value)
	case "editor":
		return value, value == "vscode" || value == "shelldeck" || value == "system"
	case "agent_resume":
		return value, value == "never" || value == "ask" || value == "auto"
	case "ask_agent":
		return value, value == "auto" || value == "claude" || value == "codex" || value == "gemini" || value == "devin"
	case "recall_agent":
		return value, value == "off" || value == "auto" || value == "claude" || value == "codex" || value == "gemini" || value == "devin"
	}
	return value, true
}
