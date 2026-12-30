package main

import (
	"io/fs"
	"testing"
)

func TestIntegrationEmbedIncludesZshDotfiles(t *testing.T) {
	for _, name := range []string{"integration/zsh/.zshenv", "integration/zsh/.zshrc"} {
		if _, err := fs.ReadFile(integrationEmbed, name); err != nil {
			t.Errorf("嵌入资源缺少 %s: %v", name, err)
		}
	}
}
