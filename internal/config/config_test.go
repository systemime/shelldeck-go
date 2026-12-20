package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirRespectsXDGConfigHome(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("SHELLDECK_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	got := Dir()
	if got != filepath.Join(xdg, "shelldeck") {
		t.Fatalf("期望使用 XDG_CONFIG_HOME，得到 %q", got)
	}
	if fi, err := os.Stat(got); err != nil || !fi.IsDir() {
		t.Fatalf("配置目录未创建: %v", err)
	}
	t.Setenv("SHELLDECK_HOME", t.TempDir())
	if got := Dir(); got != os.Getenv("SHELLDECK_HOME") {
		t.Fatalf("SHELLDECK_HOME 应优先: %q", got)
	}
}
