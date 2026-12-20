package context

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectFilesRefusesSymlink(t *testing.T) {
	projectDir := t.TempDir()
	victimDir := t.TempDir()
	link := filepath.Join(projectDir, ".shelldeck")
	if err := os.Symlink(victimDir, link); err != nil {
		t.Skipf("当前环境无法创建符号链接: %v", err)
	}
	st, err := Open(filepath.Join(t.TempDir(), "context.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.ProjectFor(projectDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ProjectFiles(p); err == nil {
		t.Fatal(".shelldeck 为符号链接时应拒绝写入")
	}
	if entries, _ := os.ReadDir(victimDir); len(entries) != 0 {
		t.Fatalf("符号链接目标目录被写入: %v", entries)
	}
}
