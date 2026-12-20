package server

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadEndpoint(t *testing.T) {
	srv, ts, cl := newTestServer(t)
	defer srv.Close()
	defer ts.Close()
	dir := t.TempDir()
	t.Setenv("SHELLDECK_UPLOAD_DIR", dir)

	upload := func(filename string, content []byte, auth bool) (int, map[string]any) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(content)
		_ = mw.Close()
		req, _ := http.NewRequest("POST", ts.URL+"/api/upload", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		client := cl.c
		if !auth {
			client = &http.Client{}
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 未登录拒绝
	if code, _ := upload("a.png", []byte("x"), false); code != 401 {
		t.Fatalf("未登录上传应返回 401，得到 %d", code)
	}
	// 正常上传 + 路径穿越/空格文件名清理
	content := []byte("\x89PNG fake image bytes")
	code, out := upload(`..\..\evil dir/我的 图片.png`, content, true)
	if code != 200 {
		t.Fatalf("upload: %d %v", code, out)
	}
	p, _ := out["path"].(string)
	if p == "" || !strings.HasPrefix(p, dir+string(os.PathSeparator)) {
		t.Fatalf("上传路径不在临时目录内: %q", p)
	}
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("上传内容不一致: %v", err)
	}
	if strings.Contains(filepath.Base(p), " ") || strings.Contains(p, "..") {
		t.Fatalf("文件名未清理: %q", p)
	}
	if intVal(out, "size", 0) != len(content) {
		t.Fatalf("size 字段错误: %v", out)
	}
	// 缺失 file 字段
	if code, _ := upload("", nil, true); code == 200 {
		t.Fatal("空文件字段应被拒绝")
	}
}

func TestUploadDirDefault(t *testing.T) {
	t.Setenv("SHELLDECK_UPLOAD_DIR", "")
	got := uploadDir()
	if runtimeIsWindows() {
		if !strings.Contains(strings.ToLower(got), "shelldeck-uploads") {
			t.Fatalf("Windows 上传目录异常: %q", got)
		}
	} else if got != "/tmp/shelldeck-uploads" {
		t.Fatalf("Linux 上传目录应为 /tmp/shelldeck-uploads，得到 %q", got)
	}
}
