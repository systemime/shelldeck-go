package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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

	"shelldeck/internal/e2e"
)

func newTestServer(t *testing.T) (*Server, *httptest.Server, *apiClient) {
	t.Helper()
	srv, err := New(t.TempDir(), "127.0.0.1", 0, os.DirFS(filepath.Join("..", "..", "static")), "")
	if err != nil {
		t.Fatal(err)
	}
	srv.Auth.InitAuth()
	ts := httptest.NewServer(srv.Handler())
	jar, _ := cookiejar.New(nil)
	cl := &apiClient{t: t, base: ts.URL, c: &http.Client{Jar: jar}}
	if code, out := cl.do("POST", "/api/auth/setup", map[string]any{"password": "testpass123", "confirm": "testpass123"}); code != 200 {
		t.Fatalf("setup: %d %v", code, out)
	}
	return srv, ts, cl
}

// TestE2EEncryptedChannel 验证端到端加密通道：握手、加密 HTTP 请求与会话内鉴权。
func TestE2EEncryptedChannel(t *testing.T) {
	srv, ts, cl := newTestServer(t)
	defer srv.Close()
	defer ts.Close()

	// 获取静态公钥
	code, out := cl.do("GET", "/e2e/key", nil)
	if code != 200 {
		t.Fatalf("e2e key: %d %v", code, out)
	}
	pubStr, _ := out["key"].(string)
	serverPub, err := base64.RawURLEncoding.DecodeString(pubStr)
	if err != nil || len(serverPub) != 32 {
		t.Fatalf("公钥格式错误: %v len=%d", err, len(serverPub))
	}

	u, _ := url.Parse(ts.URL)
	wsURL := "ws://" + u.Host + "/e2e"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial e2e: %v", err)
	}
	defer conn.Close()

	client, err := e2e.NewClient(serverPub)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, client.Hello); err != nil {
		t.Fatal(err)
	}
	mt, reply, err := conn.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage || len(reply) != 32 {
		t.Fatalf("握手回复错误: %v %d", err, len(reply))
	}
	if err := client.Finish(reply); err != nil {
		t.Fatal(err)
	}

	send := func(msg map[string]any) {
		data, _ := json.Marshal(msg)
		frame, err := client.Seal(data)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
	}
	recv := func() map[string]any {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		mt, raw, err := conn.ReadMessage()
		if err != nil || mt != websocket.BinaryMessage {
			t.Fatalf("读取加密帧失败: %v", err)
		}
		plain, err := client.Open(raw)
		if err != nil {
			t.Fatalf("解密失败: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(plain, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// 加密通道内发送免登录健康检查请求
	send(map[string]any{"id": 1, "t": "http", "method": "GET", "path": "/api/health", "headers": map[string]any{}})
	resp := recv()
	if resp["t"] != "http" || intVal(resp, "status", 0) != 200 {
		t.Fatalf("内层 HTTP 响应异常: %v", resp)
	}
	bodyBytes, _ := base64.StdEncoding.DecodeString(str(resp, "body"))
	if !strings.Contains(string(bodyBytes), `"app":"shelldeck"`) {
		t.Fatalf("健康检查响应异常: %s", bodyBytes)
	}

	// 通道内未登录访问设置应返回 401（鉴权与直连一致）
	send(map[string]any{"id": 2, "t": "http", "method": "GET", "path": "/api/settings", "headers": map[string]any{}})
	resp = recv()
	if intVal(resp, "status", 0) != 401 {
		t.Fatalf("期望未登录 401，得到 %v", resp)
	}

	// 状态内 WebSocket：经加密通道连接 /ws/alarms 并收到快照
	cookie := ""
	for _, c := range cl.c.Jar.Cookies(u) {
		if c.Name == "sd_session" {
			cookie = c.Name + "=" + c.Value
		}
	}
	if cookie == "" {
		t.Fatal("缺少登录 Cookie")
	}
	send(map[string]any{"id": 3, "t": "ws", "path": "/ws/alarms", "headers": map[string]any{"cookie": cookie}})
	gotOpen, gotMsg := false, false
	for !(gotOpen && gotMsg) {
		resp = recv()
		switch str(resp, "t") {
		case "open":
			gotOpen = true
		case "msg":
			if strings.Contains(str(resp, "data"), "alarm_snapshot") {
				gotMsg = true
			}
		case "close":
			t.Fatalf("内层 WebSocket 意外关闭: %v", resp)
		}
	}
	send(map[string]any{"id": 3, "t": "close", "code": 1000})
	resp = recv()
	if str(resp, "t") != "close" {
		t.Fatalf("期望内层 WebSocket 关闭消息，得到 %v", resp)
	}

	// 篡改密文应导致通道关闭
	tampered := make([]byte, 32)
	_ = conn.WriteMessage(websocket.BinaryMessage, tampered)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("篡改帧后通道应关闭")
	}
}

// TestContextFTS5Endpoints 验证 FTS5 上下文记忆检索与上下文包接口。
func TestContextFTS5Endpoints(t *testing.T) {
	srv, ts, cl := newTestServer(t)
	defer srv.Close()
	defer ts.Close()
	if !srv.Ctx.HasFTS() {
		t.Fatal("当前构建未启用 FTS5")
	}
	projectDir := t.TempDir()
	cl.do("POST", "/api/projects", map[string]any{"path": projectDir})

	code, out := cl.do("POST", "/api/context/memory", map[string]any{
		"project": projectDir, "text": "JWT 令牌包含 tenant_id 字段，用于多租户隔离与鉴权",
	})
	if code != 200 {
		t.Fatalf("add memory: %d %v", code, out)
	}
	cl.do("POST", "/api/context/decisions", map[string]any{"project": projectDir, "title": "使用 SQLite 嵌入式存储", "reason": "单二进制部署"})
	cl.do("POST", "/api/context/state", map[string]any{"project": projectDir, "task": "实现端到端加密", "status": "IN_PROGRESS", "next_action": "编写测试"})

	code, out = cl.do("GET", "/api/context/recall?q=tenant_id&project="+url.QueryEscape(projectDir), nil)
	if code != 200 {
		t.Fatalf("recall: %d %v", code, out)
	}
	results, _ := out["results"].([]any)
	if len(results) == 0 {
		t.Fatalf("FTS5 未检索到记忆: %v", out)
	}
	first, _ := results[0].(map[string]any)
	if !strings.Contains(str(first, "title"), "tenant_id") && !strings.Contains(str(first, "snippet"), "tenant_id") {
		t.Fatalf("检索结果不匹配: %v", first)
	}
	if first["relevance"] == nil {
		t.Fatalf("缺少 relevance 字段: %v", first)
	}

	// 上下文包
	code, out = cl.do("GET", "/api/context?project="+url.QueryEscape(projectDir), nil)
	if code != 200 {
		t.Fatalf("context: %d %v", code, out)
	}
	if txt, _ := out["text"].(string); txt == "" || !strings.Contains(txt, "SHELLDECK CONTEXT") {
		t.Fatalf("上下文渲染文本缺失: %v", out["text"])
	}
	if mem, _ := out["memory"].([]any); len(mem) == 0 {
		t.Fatalf("上下文缺少 memory: %v", out)
	}

	// 投影文件
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(projectDir, ".shelldeck", "MEMORY.md")); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(projectDir, ".shelldeck", "MEMORY.md")); err != nil {
		t.Fatalf("未生成 .shelldeck/MEMORY.md: %v", err)
	}
}

// TestIntegrationsAndLifecycleReports 验证 Claude Code / Pi 集成安装与生命周期报告。
func TestIntegrationsAndLifecycleReports(t *testing.T) {
	srv, ts, cl := newTestServer(t)
	defer srv.Close()
	defer ts.Close()

	claudeDir := t.TempDir()
	piDir := filepath.Join(t.TempDir(), "piagent")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("PI_CODING_AGENT_DIR", piDir)

	code, out := cl.do("POST", "/api/integrations/claude", nil)
	if code != 200 {
		t.Fatalf("install claude: %d %v", code, out)
	}
	settings, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settings), "hook claude") {
		t.Fatalf("Claude settings 未写入钩子: %s", settings)
	}
	code, out = cl.do("POST", "/api/integrations/pi", nil)
	if code != 200 {
		t.Fatalf("install pi: %d %v", code, out)
	}
	ext, err := os.ReadFile(filepath.Join(piDir, "extensions", "shelldeck-agent-state.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ext), "shelldeck-pi-extension") || !strings.Contains(string(ext), `pi.on("agent_settled"`) {
		t.Fatalf("Pi 扩展内容异常: %s", ext)
	}
	code, out = cl.do("GET", "/api/integrations", nil)
	if code != 200 {
		t.Fatalf("list integrations: %d", code)
	}

	// 创建真实终端会话并发送生命周期报告
	projectDir := t.TempDir()
	_, out = cl.do("POST", "/api/projects", map[string]any{"path": projectDir})
	pid := out["id"].(string)
	shellKind := "bash"
	if runtimeIsWindows() {
		shellKind = "cmd"
	}
	code, out = cl.do("POST", "/api/sessions", map[string]any{"project_id": pid, "shell": shellKind})
	if code != 200 {
		t.Fatalf("session: %d %v", code, out)
	}
	sid := out["id"].(string)

	u, _ := url.Parse(ts.URL)
	wsURL := "ws://" + u.Host + "/ws/" + sid
	hdr := http.Header{}
	for _, c := range cl.c.Jar.Cookies(u) {
		hdr.Add("Cookie", c.Name+"="+c.Value)
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()
	_ = conn.WriteJSON(map[string]any{"type": "resize", "cols": 80, "rows": 24})
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, _ = conn.ReadMessage()

	srv.mu.Lock()
	token := srv.reportTokens[sid]
	srv.mu.Unlock()
	if token == "" {
		t.Fatal("未生成报告令牌")
	}
	postReport := func(body map[string]any) (int, map[string]any) {
		data, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", ts.URL+"/api/agent-reports", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Shelldeck-Report-Token", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	code, out = postReport(map[string]any{
		"source": "integration:claude", "agent": "claude", "state": "blocked", "blocked_reason": "approval",
		"ttl_ms": 60000, "agent_session_id": "sess-123", "resume_argv": []string{"claude", "--resume", "sess-123"},
		"activity": map[string]any{"command": "go test ./...", "ok": true},
	})
	if code != 200 {
		t.Fatalf("agent report: %d %v", code, out)
	}
	st, _ := out["status"].(map[string]any)
	if st["state"] != "blocked" || st["reason"] != "approval" {
		t.Fatalf("状态解析异常: %v", out)
	}
	// 非法报告被拒绝
	code, _ = postReport(map[string]any{"source": "integration:claude", "agent": "claude", "state": "bogus"})
	if code == 200 {
		t.Fatal("非法状态应被拒绝")
	}
	// 会话表与活动捕获
	code, out = cl.do("GET", "/api/agent-status", nil)
	if code != 200 {
		t.Fatalf("agent-status: %d", code)
	}
	rows, _ := out["agents"].([]any)
	if len(rows) == 0 {
		t.Fatalf("agent-status 为空: %v", out)
	}
	code, out = cl.do("GET", "/api/agent-sessions", nil)
	if code != 200 {
		t.Fatalf("agent-sessions: %d", code)
	}
	sessions, _ := out["sessions"].([]any)
	if len(sessions) == 0 {
		t.Fatalf("未保存原生 Agent 会话: %v", out)
	}
	code, out = cl.do("GET", "/api/context?project="+url.QueryEscape(projectDir), nil)
	if code != 200 {
		t.Fatalf("context: %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	if !strings.Contains(string(raw), "go test ./...") {
		t.Fatalf("钩子活动未写入上下文: %s", raw)
	}

	// 卸载 Pi 集成
	code, out = cl.do("DELETE", "/api/integrations/pi", nil)
	if code != 200 {
		t.Fatalf("uninstall pi: %d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(piDir, "extensions", "shelldeck-agent-state.ts")); !os.IsNotExist(err) {
		t.Fatalf("Pi 扩展未删除: %v", err)
	}
}

func runtimeIsWindows() bool {
	return os.PathSeparator == '\\'
}
