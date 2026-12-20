package server

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
)

const maxUploadSize = 25 << 20 // 25MB

var uploadCleanOnce sync.Once

func (s *Server) uploadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/upload", s.handleUpload)
}

// uploadDir 返回临时上传目录：Unix 优先 /tmp/shelldeck-uploads（符合 Web Shell 习惯），
// 其他情况回退到系统临时目录；可用 SHELLDECK_UPLOAD_DIR 覆盖。
func uploadDir() string {
	if v := strings.TrimSpace(os.Getenv("SHELLDECK_UPLOAD_DIR")); v != "" {
		return v
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat("/tmp"); err == nil && st.IsDir() {
			return "/tmp/shelldeck-uploads"
		}
	}
	return filepath.Join(os.TempDir(), "shelldeck-uploads")
}

// cleanOldUploads 在首次上传时清理 7 天前的临时文件，避免长期运行占满磁盘。
func cleanOldUploads(dir string) {
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// safeUploadName 清理文件名：去掉路径与控制字符，空白替换为下划线，仅保留常见安全字符。
func safeUploadName(raw string) string {
	raw = strings.ReplaceAll(raw, "\\", "/")
	raw = filepath.Base(raw)
	var b strings.Builder
	for _, r := range raw {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte('_')
		default:
			b.WriteByte('_')
		}
	}
	name := strings.Trim(b.String(), "._")
	if name == "" {
		name = "file"
	}
	// 保留扩展名并限制长度，避免超长文件名或路径问题
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if ext == "" && len(base) > 40 {
		ext = base[40:]
		base = base[:40]
	}
	if len(base) > 60 {
		base = base[:60]
	}
	if len(ext) > 16 {
		ext = ext[:16]
	}
	if base == "" {
		base = "file"
	}
	return base + ext
}

// handleUpload 接收 multipart 表单中的文件（字段名 file），保存到临时目录并返回绝对路径。
// 前端终端粘贴/拖入图片或文件后会上传并把返回路径自动插入终端输入。
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize+1<<20)
	if err := r.ParseMultipartForm(maxUploadSize); err != nil {
		fail(w, "upload_too_large_or_invalid", http.StatusRequestEntityTooLarge)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		fail(w, "file_required")
		return
	}
	defer file.Close()
	dir := uploadDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fail(w, "upload_dir_failed", http.StatusInternalServerError)
		return
	}
	uploadCleanOnce.Do(func() { cleanOldUploads(dir) })

	original := "file"
	if header != nil && header.Filename != "" {
		original = header.Filename
	}
	if header != nil && (header.Filename == "image.png" || header.Filename == "blob") {
		original = fmt.Sprintf("paste-%s.png", time.Now().Format("20060102-150405"))
	}
	name := safeUploadName(original)
	finalName := shortID() + "-" + name
	target := filepath.Join(dir, finalName)
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		fail(w, "upload_write_failed", http.StatusInternalServerError)
		return
	}
	written, copyErr := io.Copy(out, io.LimitReader(file, maxUploadSize+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(target)
		fail(w, "upload_write_failed", http.StatusInternalServerError)
		return
	}
	if written > maxUploadSize {
		_ = os.Remove(target)
		fail(w, "file_too_large", http.StatusRequestEntityTooLarge)
		return
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		abs = target
	}
	ok(w, map[string]any{"path": abs, "name": name, "original": original, "size": written})
}
