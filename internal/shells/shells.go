// Package shells 提供各操作系统的交互式 Shell 种类探测与启动参数。
//
// Windows：pwsh（默认）、powershell、cmd、gitbash、wsl。
// Linux/macOS：从 /etc/shells 读取登录 Shell（排除 rbash/tmux/screen 等），默认取 $SHELL。
package shells

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

// winKinds 是 Windows 下固定的 Shell 种类顺序。
var winKinds = []string{"pwsh", "powershell", "cmd", "gitbash", "wsl"}

// notShells 是 /etc/shells 中不是交互式 Shell 的条目。
var notShells = map[string]bool{
	"rbash": true, "tmux": true, "screen": true, "nologin": true, "false": true, "git-shell": true,
}

// labels 是面向用户的中文标签（未列出的种类原样返回）。
var labels = map[string]string{
	"pwsh":       "PowerShell 7",
	"powershell": "Windows PowerShell",
	"cmd":        "命令提示符",
	"gitbash":    "Git Bash",
	"wsl":        "WSL",
}

func isWindows() bool { return runtime.GOOS == "windows" }

// Kinds 返回当前系统支持的 Shell 种类列表。
func Kinds() []string {
	if isWindows() {
		out := make([]string, len(winKinds))
		copy(out, winKinds)
		return out
	}
	return posixShellNames()
}

// Label 返回 Shell 的中文标签。
func Label(kind string) string {
	if v, ok := labels[kind]; ok {
		return v
	}
	return kind
}

// DefaultKind 返回当前系统的默认 Shell 种类。
func DefaultKind() string {
	if isWindows() {
		return "pwsh"
	}
	user := strings.ToLower(filepath.Base(os.Getenv("SHELL")))
	names := posixShellNames()
	for _, name := range names {
		if name == user {
			return user
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return "sh"
}

// Exe 返回 Shell 可执行文件路径；未找到时返回空字符串。
func Exe(kind string) string {
	if !isWindows() {
		return posixShells()[kind]
	}
	switch kind {
	case "pwsh":
		if p, err := exec.LookPath("pwsh"); err == nil {
			return p
		}
		if p, err := exec.LookPath("powershell"); err == nil {
			return p
		}
		return ""
	case "powershell":
		if p, err := exec.LookPath("powershell"); err == nil {
			return p
		}
		return ""
	case "cmd":
		if v := os.Getenv("COMSPEC"); v != "" {
			return v
		}
		if p, err := exec.LookPath("cmd"); err == nil {
			return p
		}
		return ""
	case "gitbash":
		return gitBash()
	case "wsl":
		if p, err := exec.LookPath("wsl"); err == nil {
			return p
		}
		return ""
	}
	return ""
}

// gitBash 在常见安装位置查找 Git Bash。
func gitBash() string {
	for _, base := range []string{os.Getenv("PROGRAMFILES"), os.Getenv("LOCALAPPDATA")} {
		if base == "" {
			continue
		}
		for _, rel := range []string{filepath.Join("Git", "bin", "bash.exe"), filepath.Join("Programs", "Git", "bin", "bash.exe")} {
			p := filepath.Join(base, rel)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	return ""
}

// posixShells 读取 $SHELL、/etc/shells 与常见路径，返回 name -> path。
func posixShells() map[string]string {
	found := map[string]string{}
	candidates := []string{os.Getenv("SHELL")}
	if data, err := os.ReadFile("/etc/shells"); err == nil {
		candidates = append(candidates, strings.Split(string(data), "\n")...)
	}
	candidates = append(candidates, "/bin/bash", "/bin/sh")
	for _, line := range candidates {
		line = strings.TrimSpace(line)
		name := filepath.Base(line)
		if line == "" || strings.HasPrefix(line, "#") || notShells[name] || found[name] != "" {
			continue
		}
		if st, err := os.Stat(line); err == nil && !st.IsDir() && st.Mode()&0111 != 0 {
			found[name] = line
		}
	}
	return found
}

// posixShellNames 返回按 bash、zsh、fish 优先排序的 Shell 名称。
func posixShellNames() []string {
	found := posixShells()
	names := make([]string, 0, len(found))
	for n := range found {
		names = append(names, n)
	}
	order := []string{"bash", "zsh", "fish"}
	rank := func(n string) (bool, int, string) {
		for i, o := range order {
			if n == o {
				return false, i, n
			}
		}
		return true, 0, n
	}
	sort.Slice(names, func(i, j int) bool {
		ai, bi, ci := rank(names[i])
		aj, bj, cj := rank(names[j])
		if ai != aj {
			return !ai
		}
		if bi != bj {
			return bi < bj
		}
		return ci < cj
	})
	return names
}

// Available 返回当前系统实际可用的 Shell 种类。
func Available() []string {
	out := []string{}
	for _, k := range Kinds() {
		if Exe(k) != "" {
			out = append(out, k)
		}
	}
	return out
}

// WSLDistros 列出已安装的 WSL 发行版（解析 wsl.exe 的 UTF-16LE 输出）。
func WSLDistros() []string {
	if !isWindows() || Exe("wsl") == "" {
		return []string{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wsl.exe", "-l", "-q")
	out, err := cmd.Output()
	if err != nil {
		return []string{}
	}
	text := decodeUTF16LE(out)
	out2 := []string{}
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line != "" {
			out2 = append(out2, line)
		}
	}
	return out2
}

// decodeUTF16LE 按小端 UTF-16 解码并忽略奇数尾部字节与非法码元。
func decodeUTF16LE(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
	}
	return strings.ReplaceAll(string(utf16.Decode(u)), "\x00", "")
}

// wslPrefix 构造 wsl.exe 启动前缀。
func wslPrefix(distro, cwd string) []string {
	path := Exe("wsl")
	if path == "" {
		path = "wsl.exe"
	}
	argv := []string{path}
	if distro != "" {
		argv = append(argv, "-d", distro)
	}
	if cwd != "" {
		argv = append(argv, "--cd", cwd)
	}
	return argv
}

// fallback 返回默认 Shell 可执行文件，保证始终有可启动的命令。
func fallback() string {
	if p := Exe(DefaultKind()); p != "" {
		return p
	}
	if isWindows() {
		return "cmd.exe"
	}
	return "/bin/sh"
}

// interactiveArgv 返回交互式 Shell 的基础启动参数。
// 非空但未知的 kind 视为旧版直接命令行字符串。
func interactiveArgv(kind, distro, cwd string) []string {
	if kind == "" {
		kind = DefaultKind()
	}
	if kind == "wsl" && isWindows() {
		return wslPrefix(distro, cwd)
	}
	for _, k := range Kinds() {
		if k == kind {
			path := Exe(kind)
			if path == "" {
				path = fallback()
			}
			switch kind {
			case "pwsh", "powershell":
				return []string{path, "-NoLogo"}
			case "gitbash":
				return []string{path, "--login", "-i"}
			default:
				return []string{path}
			}
		}
	}
	if parts := splitCommandLine(kind, !isWindows()); len(parts) > 0 {
		return parts
	}
	return []string{fallback()}
}

// Launch 返回交互式 Shell 的完整启动参数以及集成脚本需要的额外环境变量。
// integrationDir 为集成脚本目录；为空时不做集成，仅返回基础启动参数。
func Launch(kind, wslDistro, cwd, integrationDir string) ([]string, map[string]string, error) {
	argv := interactiveArgv(kind, wslDistro, cwd)
	if integrationDir == "" {
		return argv, map[string]string{}, nil
	}
	return withIntegration(argv, integrationDir)
}

// Argv 返回交互式 Shell 的启动参数（含集成脚本参数）。
// integrationDir 为集成脚本目录；为空时为默认启动参数（不做集成）。
func Argv(kind, wslDistro, cwd, integrationDir string) ([]string, error) {
	argv, _, err := Launch(kind, wslDistro, cwd, integrationDir)
	return argv, err
}

// withIntegration 为交互式 Shell 添加集成脚本（OSC 133/633 提示符、退出码、工作目录上报）。
// 未知 Shell 与 WSL 原样返回。
func withIntegration(argv []string, integrationDir string) ([]string, map[string]string, error) {
	if len(argv) == 0 {
		return argv, map[string]string{}, nil
	}
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(argv[0]), ".exe"))
	rest := append([]string{}, argv[1:]...)
	env := map[string]string{}
	switch name {
	case "pwsh", "powershell":
		// 内联 -EncodedCommand：执行策略可能阻止 .ps1 文件，但不会阻止 -EncodedCommand
		code, err := powershellIntegration(integrationDir)
		if err != nil {
			return nil, nil, err
		}
		out := append([]string{argv[0]}, rest...)
		out = append(out, "-NoExit", "-EncodedCommand", code)
		return out, env, nil
	case "cmd":
		prompt := os.Getenv("PROMPT")
		if prompt == "" {
			prompt = "$P$G"
		}
		mark := func(s string) string { return "$E]" + s + "$E\\" }
		env["PROMPT"] = mark("633;P;Cwd=$P") + mark("133;D") + mark("133;A") + prompt + mark("133;B")
		return argv, env, nil
	case "bash":
		login := false
		kept := make([]string, 0, len(rest))
		for _, a := range rest {
			switch a {
			case "--login", "-l":
				login = true
			case "-i":
				// 下面统一补回 -i
			default:
				kept = append(kept, a)
			}
		}
		if login {
			env["SHELLDECK_LOGIN"] = "1"
		}
		rc := filepath.ToSlash(filepath.Join(integrationDir, "bash.sh"))
		out := []string{argv[0], "--rcfile", rc, "-i"}
		out = append(out, kept...)
		return out, env, nil
	case "zsh":
		env["ZDOTDIR"] = filepath.Join(integrationDir, "zsh")
		if user := os.Getenv("ZDOTDIR"); user != "" {
			env["SHELLDECK_USER_ZDOTDIR"] = user
		}
		return argv, env, nil
	case "fish":
		script := filepath.Join(integrationDir, "shelldeck.fish")
		out := append([]string{}, argv...)
		out = append(out, "-C", "source '"+script+"'")
		return out, env, nil
	default:
		return argv, env, nil
	}
}

// powershellIntegration 读取 shelldeck.ps1 并以 UTF-16LE+Base64 编码为 -EncodedCommand 参数。
func powershellIntegration(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "shelldeck.ps1"))
	if err != nil {
		return "", errors.New("读取 PowerShell 集成脚本失败: " + err.Error())
	}
	u := utf16.Encode([]rune(string(data)))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// splitCommandLine 拆分旧版直接命令行字符串（尽量贴近 Python shlex.split）。
func splitCommandLine(s string, posix bool) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble, hasToken := false, false, false
	flush := func() {
		if hasToken {
			out = append(out, cur.String())
			cur.Reset()
			hasToken = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			} else if c == '\\' && posix && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\' || s[i+1] == '$' || s[i+1] == '`') {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
		case c == '\'' && posix:
			inSingle, hasToken = true, true
		case c == '"':
			inDouble, hasToken = true, true
		case c == '\\' && posix && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			hasToken = true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			flush()
		default:
			cur.WriteByte(c)
			hasToken = true
		}
	}
	flush()
	return out
}
