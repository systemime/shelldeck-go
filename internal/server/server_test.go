package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"shelldeck/internal/shells"
)

type apiClient struct {
	t    *testing.T
	base string
	c    *http.Client
}

func (a *apiClient) do(method, path string, body any) (int, map[string]any) {
	a.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.base+path, rdr)
	if err != nil {
		a.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.c.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestServerCoreFlow(t *testing.T) {
	cfgDir := t.TempDir()
	projectDir := t.TempDir()
	structFS := os.DirFS(filepath.Join("..", "..", "static"))
	srv, err := New(cfgDir, "127.0.0.1", 0, structFS, "")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.Auth.InitAuth()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	cl := &apiClient{t: t, base: ts.URL, c: &http.Client{Jar: jar}}

	// 健康检查（免登录）
	code, out := cl.do("GET", "/api/health", nil)
	if code != 200 || out["app"] != "shelldeck" {
		t.Fatalf("health: %d %v", code, out)
	}
	// 未登录时设置接口被拒绝
	if code, _ := cl.do("GET", "/api/settings", nil); code != 401 {
		t.Fatalf("期望未登录 401，得到 %d", code)
	}
	// 首次设置密码并自动登录
	code, out = cl.do("POST", "/api/auth/setup", map[string]any{"password": "testpass123", "confirm": "testpass123"})
	if code != 200 {
		t.Fatalf("setup: %d %v", code, out)
	}
	code, st := cl.do("GET", "/api/auth/status", nil)
	if code != 200 || st["authenticated"] != true {
		t.Fatalf("auth status: %d %v", code, st)
	}
	// 设置读写
	code, out = cl.do("PUT", "/api/settings", map[string]any{"hw_accel": "off", "font_size": "14"})
	if code != 200 || out["hw_accel"] != "off" || out["font_size"] != "14" {
		t.Fatalf("settings: %d %v", code, out)
	}
	if code, _ = cl.do("PUT", "/api/settings", map[string]any{"font_size": "99"}); code == 200 {
		t.Fatalf("非法字号应被拒绝")
	}
	// 项目
	code, out = cl.do("POST", "/api/projects", map[string]any{"path": projectDir})
	if code != 200 || out["id"] == "" {
		t.Fatalf("add project: %d %v", code, out)
	}
	pid := out["id"].(string)
	code, out = cl.do("GET", "/api/projects", nil)
	if code != 200 {
		t.Fatalf("list projects: %d", code)
	}
	// 会话
	code, out = cl.do("POST", "/api/sessions", map[string]any{"project_id": pid})
	if code != 200 || out["id"] == "" {
		t.Fatalf("create session: %d %v", code, out)
	}
	// 书签 / 草稿 / 任务
	if code, out = cl.do("POST", "/api/bookmarks", map[string]any{"name": "你好", "command": "echo hi"}); code != 200 {
		t.Fatalf("bookmark: %d %v", code, out)
	}
	if code, out = cl.do("POST", "/api/scratch", map[string]any{"body": "# 便签"}); code != 200 {
		t.Fatalf("scratch: %d %v", code, out)
	}
	if code, out = cl.do("POST", "/api/tasks", map[string]any{"title": "写测试"}); code != 200 || out["column"] != "backlog" {
		t.Fatalf("task: %d %v", code, out)
	}
	if code, out = cl.do("GET", "/api/shells", nil); code != 200 || out["kinds"] == nil {
		t.Fatalf("shells: %d %v", code, out)
	}
}

// testShellKind 返回当前系统可用的真实 Shell 类型，避免测试硬编码平台差异。
func testShellKind(t *testing.T) string {
	t.Helper()
	if av := shells.Available(); len(av) > 0 {
		return av[0]
	}
	return shells.DefaultKind()
}

// TestTerminalWebSocketRoundTrip 验证真实 PTY 的 WebSocket 往返（输入命令并读回输出）。
func TestTerminalWebSocketRoundTrip(t *testing.T) {
	cfgDir := t.TempDir()
	srv, err := New(cfgDir, "127.0.0.1", 0, os.DirFS(filepath.Join("..", "..", "static")), "")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.Auth.InitAuth()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	cl := &apiClient{t: t, base: ts.URL, c: &http.Client{Jar: jar}}
	if code, out := cl.do("POST", "/api/auth/setup", map[string]any{"password": "testpass123", "confirm": "testpass123"}); code != 200 {
		t.Fatalf("setup: %d %v", code, out)
	}
	projDir := t.TempDir()
	code, out := cl.do("POST", "/api/projects", map[string]any{"path": projDir})
	if code != 200 {
		t.Fatalf("project: %d %v", code, out)
	}
	pid := out["id"].(string)
	shellKind := testShellKind(t)
	code, out = cl.do("POST", "/api/sessions", map[string]any{"project_id": pid, "shell": shellKind})
	if code != 200 {
		t.Fatalf("session: %d %v", code, out)
	}
	sid := out["id"].(string)

	u, _ := url.Parse(ts.URL)
	wsURL := "ws://" + u.Host + "/ws/" + sid
	hdr := http.Header{}
	for _, c := range jar.Cookies(u) {
		hdr.Add("Cookie", c.Name+"="+c.Value)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, resp, err := dialer.Dial(wsURL, hdr)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("ws dial: %v (status %d)", err, status)
	}
	defer conn.Close()
	_ = conn.WriteJSON(map[string]any{"type": "resize", "cols": 80, "rows": 24})

	var got strings.Builder
	deadline := time.Now().Add(10 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read before input: %v, got=%q", err, got.String())
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m["type"] == "error" {
			t.Fatalf("ws error: %v", m)
		}
		if json.Unmarshal(raw, &m) == nil && m["type"] == "output" {
			got.WriteString(m["data"].(string))
			break
		}
	}
	if got.Len() == 0 {
		t.Fatal("未收到终端初始输出")
	}
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "echo ws-roundtrip-ok\r\n"}); err != nil {
		t.Fatal(err)
	}
	marker := "ws-roundtrip-ok"
	okFound := strings.Contains(got.String(), marker)
	deadline = time.Now().Add(10 * time.Second)
	for !okFound && time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, raw, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m["type"] == "output" {
			if d, yes := m["data"].(string); yes {
				got.WriteString(d)
				okFound = strings.Contains(got.String(), marker)
			}
		}
	}
	if !okFound {
		t.Fatalf("终端未回显命令输出，收到: %q", got.String())
	}
}
