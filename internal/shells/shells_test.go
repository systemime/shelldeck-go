package shells

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestKindsAndLabels(t *testing.T) {
	kinds := Kinds()
	if len(kinds) == 0 {
		t.Fatal("Kinds 不应为空")
	}
	for _, k := range kinds {
		if Label(k) == "" {
			t.Errorf("Label(%q) 为空", k)
		}
	}
	if isWindows() {
		if Label("cmd") != "命令提示符" || Label("pwsh") != "PowerShell 7" ||
			Label("powershell") != "Windows PowerShell" {
			t.Errorf("Windows 中文标签不匹配: %v", labels)
		}
	}
	if DefaultKind() == "" {
		t.Error("DefaultKind 不应为空")
	}
}

func TestArgvDoesNotPanic(t *testing.T) {
	for _, k := range append(Kinds(), "", "unknown-shell") {
		argv, err := Argv(k, "", "", "")
		if err != nil {
			t.Errorf("Argv(%q) 出错: %v", k, err)
			continue
		}
		if len(argv) == 0 {
			t.Errorf("Argv(%q) 返回空参数", k)
		}
	}
}

func TestIntegration(t *testing.T) {
	dir := t.TempDir()
	ps := "Write-Host hi"
	if err := os.WriteFile(filepath.Join(dir, "shelldeck.ps1"), []byte(ps), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "zsh"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"bash.sh", "shelldeck.fish"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("# test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// PowerShell：-EncodedCommand 解码后应为 UTF-16LE 脚本内容
	argv, err := Argv("pwsh", "", "", dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) < 4 || argv[len(argv)-3] != "-NoExit" || argv[len(argv)-2] != "-EncodedCommand" {
		t.Fatalf("pwsh 参数不符: %v", argv)
	}
	raw, err := base64.StdEncoding.DecodeString(argv[len(argv)-1])
	if err != nil {
		t.Fatalf("EncodedCommand 不是合法 base64: %v", err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(u)); got != ps {
		t.Errorf("解码脚本 = %q, 期望 %q", got, ps)
	}

	// cmd：PROMPT 环境变量含 OSC 标记且保留 $P$G
	t.Setenv("PROMPT", "")
	argv, err = Argv("cmd", "", "", dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) != 1 {
		t.Errorf("cmd 参数应为单个可执行文件: %v", argv)
	}
	_, env, _ := withIntegration([]string{"cmd.exe"}, dir)
	if !strings.Contains(env["PROMPT"], "133;A") || strings.Count(env["PROMPT"], "$P$G") != 1 {
		t.Errorf("cmd PROMPT 不符: %q", env["PROMPT"])
	}

	// bash：--login 转为 SHELLDECK_LOGIN
	argv, env, err = withIntegration([]string{"/bin/bash", "--login", "-i"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if env["SHELLDECK_LOGIN"] != "1" {
		t.Errorf("缺少 SHELLDECK_LOGIN: %v", env)
	}
	if argv[1] != "--rcfile" || !strings.HasSuffix(filepath.ToSlash(argv[2]), "bash.sh") || argv[3] != "-i" {
		t.Errorf("bash 参数不符: %v", argv)
	}
	if strings.Contains(strings.Join(argv, " "), "--login") {
		t.Errorf("bash 仍含 --login: %v", argv)
	}

	// zsh / fish
	_, env, err = withIntegration([]string{"/usr/bin/zsh"}, dir)
	if err != nil || !strings.HasSuffix(filepath.ToSlash(env["ZDOTDIR"]), "/zsh") {
		t.Errorf("zsh 集成不符: %v %v", env, err)
	}
	argv, _, err = withIntegration([]string{"/usr/bin/fish"}, dir)
	if err != nil || len(argv) < 3 || argv[len(argv)-2] != "-C" || !strings.Contains(argv[len(argv)-1], "shelldeck.fish") {
		t.Errorf("fish 集成不符: %v %v", argv, err)
	}

	// 未知 shell 与 wsl 原样返回
	argv, env, _ = withIntegration([]string{"wsl.exe", "-d", "Ubuntu"}, dir)
	if len(argv) != 3 || len(env) != 0 {
		t.Errorf("wsl 不应注入集成: %v %v", argv, env)
	}
}

func TestDecodeUTF16LE(t *testing.T) {
	src := "Ubuntu-22.04\r\ndebian\r\n"
	b := make([]byte, 0, len(src)*2)
	for _, c := range utf16.Encode([]rune(src)) {
		b = append(b, byte(c), byte(c>>8))
	}
	// 模拟 wsl.exe 输出中夹杂的 NUL
	b = append(b, 0x00)
	got := decodeUTF16LE(b)
	if !strings.Contains(got, "Ubuntu-22.04") || !strings.Contains(got, "debian") {
		t.Errorf("UTF-16 解码错误: %q", got)
	}
}
