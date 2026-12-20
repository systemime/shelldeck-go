package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"os"
	"regexp"
	"strings"
)

func removeFile(path string) error {
	if path == "" {
		return nil
	}
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func randToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func shortID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var (
	ansiRe      = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]|[\x00-\x08\x0b-\x1f\x7f]`)
	cursorFwdRe = regexp.MustCompile(`\x1b\[(\d*)C`)
)

// plainText 将终端控制序列剥离成纯文本（把光标前移转换为空格）。
func plainText(s string) string {
	out := cursorFwdRe.ReplaceAllStringFunc(s, func(m string) string {
		n := 1
		if g := cursorFwdRe.FindStringSubmatch(m); len(g) > 1 && g[1] != "" {
			n = 0
			for _, c := range g[1] {
				n = n*10 + int(c-'0')
			}
			if n == 0 {
				n = 1
			}
		}
		if n > 500 {
			n = 500
		}
		return strings.Repeat(" ", n)
	})
	out = strings.ReplaceAll(out, "\r\n", "\n")
	return ansiRe.ReplaceAllString(out, "")
}
