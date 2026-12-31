package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseClaudeArgs(t *testing.T) {
	sid, model, bg := parseClaudeArgs([]string{"--session-id", "abc-123", "--model", "opus", "--bg", "--settings", "/tmp/s.json"})
	if sid != "abc-123" || model != "opus" || !bg {
		t.Fatalf("got sid=%q model=%q bg=%v", sid, model, bg)
	}
	sid, _, bg = parseClaudeArgs([]string{"--resume=def-456", "--dangerously-skip-permissions", "prompt text"})
	if sid != "def-456" || bg {
		t.Fatalf("resume: sid=%q bg=%v", sid, bg)
	}
	if sid, _, _ := parseClaudeArgs([]string{"--session-id", "../bad id"}); sid != "" {
		t.Fatalf("unsafe sid accepted: %q", sid)
	}
}

func TestClaudeProjectDirName(t *testing.T) {
	cases := map[string]string{
		"/Users/ovohqvq/Project/MyTools/shelldeck-go": "-Users-ovohqvq-Project-MyTools-shelldeck-go",
		"/Users/ovohqvq/.config/rex":                  "-Users-ovohqvq--config-rex",
	}
	for in, want := range cases {
		if got := claudeProjectDirName(in); got != want {
			t.Errorf("%s -> %q want %q", in, got, want)
		}
	}
}

func TestReadClaudeTranscriptMeta(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s1.jsonl")
	data := strings.Join([]string{
		`{"type":"user","sessionId":"s1","message":{"role":"user","content":"实现登录接口"}}`,
		`{"type":"assistant","sessionId":"s1","message":{"role":"assistant","model":"deepseek-v4.1-flash","content":[{"type":"text","text":"好的"}]}}`,
	}, "\n")
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	model, summary, last := readClaudeTranscriptMeta(p)
	if model != "deepseek-v4.1-flash" || summary != "实现登录接口" || last <= time.Now().Unix()-120 {
		t.Fatalf("model=%q summary=%q last=%d", model, summary, last)
	}
}

func TestExternalAgentMissingPID(t *testing.T) {
	f := newTaskboardFixture(t)
	for _, h := range []http.HandlerFunc{f.srv.handleExternalObserve, f.srv.handleExternalAttach} {
		req := httptest.NewRequest("POST", "/api/agents/external/observe", strings.NewReader(`{"pid":999999999}`))
		rr := httptest.NewRecorder()
		h(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("got %d body=%s", rr.Code, rr.Body.String())
		}
	}
	req := httptest.NewRequest("DELETE", "/api/agents/external/observe/999999999", nil)
	rr := httptest.NewRecorder()
	f.srv.handleExternalUnobserve(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("unobserve got %d", rr.Code)
	}
}
