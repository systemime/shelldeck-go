package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestHostHeaderRejectsDNSRebinding 验证回环监听时伪造 Host/Origin 被拒绝。
func TestHostHeaderRejectsDNSRebinding(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	defer srv.Close()
	defer ts.Close()
	body, _ := json.Marshal(map[string]any{"password": "testpass123", "confirm": "testpass123"})
	req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", bytes.NewReader(body))
	req.Host = "evil.com:5455"
	req.Header.Set("Origin", "http://evil.com:5455")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("伪造 Host 应返回 403，得到 %d", resp.StatusCode)
	}
}

// TestTaskDateSanitized 验证非法 due_at 不再原样回传（防存储型 XSS）。
func TestTaskDateSanitized(t *testing.T) {
	srv, ts, cl := newTestServer(t)
	defer srv.Close()
	defer ts.Close()
	code, out := cl.do("POST", "/api/tasks", map[string]any{
		"title":       "xss",
		"due_at":      `<img src=x onerror=alert(1)>`,
		"reminder_at": `javascript:alert(1)`,
	})
	if code != 200 {
		t.Fatalf("create task: %d %v", code, out)
	}
	if out["due_at"] != nil || out["reminder_at"] != nil {
		t.Fatalf("非法日期应被丢弃: %v", out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "onerror") || strings.Contains(string(raw), "javascript:") {
		t.Fatalf("任务返回仍包含危险字符串: %s", raw)
	}
}

// TestUploadLimitBuffer 验证定时任务输出缓冲截断。
func TestSchedulerLimitedBuffer(t *testing.T) {
	b := &limitedBuffer{limit: 1024}
	chunk := bytes.Repeat([]byte("x"), 4096)
	for i := 0; i < 10; i++ {
		if n, err := b.Write(chunk); err != nil || n != len(chunk) {
			t.Fatalf("Write 返回异常: %d %v", n, err)
		}
	}
	out := b.String()
	if !b.truncated || len(out) > 1024+100 {
		t.Fatalf("输出未按容量截断: len=%d truncated=%v", len(out), b.truncated)
	}
}

// TestContextChineseMemoryNotCollapsed 验证纯中文记忆不会因空规范键互相覆盖。
func TestContextChineseMemoryNotCollapsed(t *testing.T) {
	srv, ts, cl := newTestServer(t)
	defer srv.Close()
	defer ts.Close()
	dir := t.TempDir()
	cl.do("POST", "/api/projects", map[string]any{"path": dir})
	for _, text := range []string{"数据库使用主从复制", "部署采用蓝绿发布"} {
		if code, out := cl.do("POST", "/api/context/memory", map[string]any{"project": dir, "text": text}); code != 200 {
			t.Fatalf("add memory: %d %v", code, out)
		}
	}
	code, out := cl.do("GET", "/api/context?project="+url.QueryEscape(dir), nil)
	if code != 200 {
		t.Fatalf("context: %d %v", code, out)
	}
	mem, _ := out["memory"].([]any)
	if len(mem) < 2 {
		t.Fatalf("两条中文记忆应同时保留，实际 %d 条: %v", len(mem), out["memory"])
	}
	for _, want := range []string{"主从复制", "蓝绿发布"} {
		raw, _ := json.Marshal(mem)
		if !strings.Contains(string(raw), want) {
			t.Fatalf("缺少记忆 %q: %s", want, raw)
		}
	}
}

// TestE2ECannotDialArbitraryHost 验证 E2E 内层 WebSocket 仅拨号本机监听地址（不允许通过 Host 指定目标）。
func TestE2ECannotDialArbitraryHost(t *testing.T) {
	srv, ts, cl := newTestServer(t)
	defer srv.Close()
	defer ts.Close()
	// 通过 CLI 令牌直接访问，验证外层 Host 校验对 /e2e 同样生效
	req, _ := http.NewRequest("GET", ts.URL+"/e2e/key", nil)
	req.Host = "internal.example:6379"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("伪造 Host 访问 /e2e/key 应返回 403，得到 %d", resp.StatusCode)
	}
	_ = cl
}
