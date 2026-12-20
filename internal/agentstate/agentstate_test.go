package agentstate

import (
	"strings"
	"testing"
	"time"
)

func base(now time.Time) map[string]any {
	return map[string]any{
		"source":           "integration:claude",
		"agent":            "claude",
		"state":            "working",
		"agent_session_id": "sess-1",
		"resume_argv":      []any{"claude", "--resume", "sess-1"},
	}
}

func TestParseReportValid(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p := base(now)
	p["detail"] = "  running\ttool\x00 "
	p["ttl_ms"] = float64(60000)
	p["activity"] = map[string]any{"command": "  ls -la ", "ok": false}
	p["metadata"] = map[string]any{
		"title":         "Fix bug",
		"display_agent": "Claude Code",
		"state_label":   "working",
		"tokens":        map[string]any{"model": "sonnet", "pct": 12.5},
	}
	r, err := ParseReport(p, "claude", now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r == nil {
		t.Fatal("expected report")
	}
	if r.Source != "integration:claude" || r.Agent != "claude" || r.Category() != "integration" {
		t.Fatalf("bad source/agent: %+v", r)
	}
	if r.Status.State != StateWorking || r.Status.Source != "integration:claude" {
		t.Fatalf("bad status: %+v", r.Status)
	}
	if r.Status.BlockedReason != nil {
		t.Fatalf("unexpected reason: %v", *r.Status.BlockedReason)
	}
	if r.Status.Detail == nil || *r.Status.Detail != "running tool" {
		t.Fatalf("bad detail: %v", r.Status.Detail)
	}
	if !r.ReportedAt.Equal(now) || !r.ExpiresAt.Equal(now.Add(60*time.Second)) {
		t.Fatalf("bad times: %v %v", r.ReportedAt, r.ExpiresAt)
	}
	if r.Expired(now) || r.Expired(now.Add(59*time.Second)) {
		t.Fatal("should not be expired yet")
	}
	if !r.Expired(now.Add(60 * time.Second)) {
		t.Fatal("should be expired at expires_at")
	}
	if r.AgentSessionID != "sess-1" || strings.Join(r.ResumeArgv, " ") != "claude --resume sess-1" {
		t.Fatalf("bad session: %+v", r)
	}
	if r.Activity["command"] != "ls -la" || r.Activity["ok"] != false {
		t.Fatalf("bad activity: %+v", r.Activity)
	}
	if r.Metadata["title"] != "Fix bug" || r.Metadata["display_agent"] != "Claude Code" {
		t.Fatalf("bad metadata: %+v", r.Metadata)
	}
	tokens, ok := r.Metadata["tokens"].(map[string]string)
	if !ok || tokens["model"] != "sonnet" || tokens["pct"] != "12.5" {
		t.Fatalf("bad tokens: %+v", r.Metadata["tokens"])
	}
}

func TestParseReportBlockedAndTTL(t *testing.T) {
	now := time.Now()
	p := base(now)
	p["state"] = "blocked"
	p["blocked_reason"] = "question"
	p["ttl_ms"] = 999999
	r, err := ParseReport(p, "claude", now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Status.State != StateBlocked || r.Status.BlockedReason == nil || *r.Status.BlockedReason != "question" {
		t.Fatalf("bad blocked status: %+v", r.Status)
	}
	if !r.ExpiresAt.Equal(now.Add(MaxTTLMS * time.Millisecond)) {
		t.Fatalf("ttl should be capped, got %v", r.ExpiresAt.Sub(now))
	}

	// 默认 TTL
	delete(p, "ttl_ms")
	r, err = ParseReport(p, "claude", now)
	if err != nil {
		t.Fatal(err)
	}
	if !r.ExpiresAt.Equal(now.Add(DefaultTTLMS * time.Millisecond)) {
		t.Fatalf("default ttl mismatch: %v", r.ExpiresAt.Sub(now))
	}
}

func TestParseReportSessionOnly(t *testing.T) {
	now := time.Now()
	p := map[string]any{
		"source":           "integration:pi",
		"agent":            "pi",
		"agent_session_id": "abc",
		"resume_argv":      []any{"pi", "--session", "abc"},
	}
	r, err := ParseReport(p, "pi", now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r == nil || r.AgentSessionID != "abc" || strings.Join(r.ResumeArgv, " ") != "pi --session abc" {
		t.Fatalf("bad session-only report: %+v", r)
	}
	if !r.Expired(now) {
		t.Fatal("session-only report must not participate in state resolution")
	}

	// state 为空且没有 agent_session_id 报错
	delete(p, "agent_session_id")
	delete(p, "resume_argv")
	if _, err := ParseReport(p, "pi", now); err == nil || err.Error() != "invalid_state" {
		t.Fatalf("want invalid_state, got %v", err)
	}
}

func TestParseReportActivityFile(t *testing.T) {
	now := time.Now()
	p := base(now)
	p["activity"] = map[string]any{"file": "a\x00b.go", "change": "write"}
	r, err := ParseReport(p, "claude", now)
	if err != nil {
		t.Fatal(err)
	}
	if r.Activity["file"] != "ab.go" || r.Activity["change"] != "write" {
		t.Fatalf("bad file activity: %+v", r.Activity)
	}
}

func TestParseReportResumeRules(t *testing.T) {
	now := time.Now()
	cases := []struct {
		agent string
		argv  []any
		want  string
	}{
		{"cursor", []any{"cursor-agent", "--resume", "x"}, ""},
		{"cursor", []any{"CURSOR-AGENT.EXE", "x"}, ""},
		{"antigravity", []any{"agy.cmd", "--conversation", "x"}, ""},
		{"claude", []any{"claude.exe", "--resume", "x"}, ""},
	}
	for _, tc := range cases {
		p := map[string]any{
			"source":           "integration:" + tc.agent,
			"agent":            tc.agent,
			"state":            "idle",
			"agent_session_id": "x",
			"resume_argv":      tc.argv,
		}
		if _, err := ParseReport(p, tc.agent, now); err != nil {
			t.Errorf("%s %v: unexpected error %v", tc.agent, tc.argv, err)
		}
	}
}

func TestParseReportErrors(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"nil payload", nil, "invalid_payload"},
		{"bad source", func(p map[string]any) { p["source"] = "nope" }, "invalid_source"},
		{"heuristic source", func(p map[string]any) { p["source"] = "heuristic:screen" }, "invalid_source"},
		{"unknown category", func(p map[string]any) { p["source"] = "weird:x" }, "invalid_source"},
		{"agent mismatch", func(p map[string]any) { p["agent"] = "codex" }, "agent_mismatch"},
		{"invalid state", func(p map[string]any) { p["state"] = "sleeping" }, "invalid_state"},
		{"blocked reason wrong state", func(p map[string]any) { p["blocked_reason"] = "approval" }, "invalid_blocked_reason"},
		{"blocked reason invalid", func(p map[string]any) {
			p["state"] = "blocked"
			p["blocked_reason"] = "bogus"
		}, "invalid_blocked_reason"},
		{"blocked reason empty", func(p map[string]any) {
			p["state"] = "blocked"
			p["blocked_reason"] = ""
		}, "invalid_blocked_reason"},
		{"ttl zero", func(p map[string]any) { p["ttl_ms"] = 0 }, "invalid_ttl"},
		{"ttl bool", func(p map[string]any) { p["ttl_ms"] = true }, "invalid_ttl"},
		{"ttl fraction", func(p map[string]any) { p["ttl_ms"] = 1.5 }, "invalid_ttl"},
		{"ttl string", func(p map[string]any) { p["ttl_ms"] = "5000" }, "invalid_ttl"},
		{"detail wrong type", func(p map[string]any) { p["detail"] = 42 }, "invalid_detail"},
		{"session id empty", func(p map[string]any) { p["agent_session_id"] = "" }, "invalid_agent_session_id"},
		{"session id ctrl", func(p map[string]any) { p["agent_session_id"] = "a\nb" }, "invalid_agent_session_id"},
		{"session id long", func(p map[string]any) { p["agent_session_id"] = strings.Repeat("a", 201) }, "invalid_agent_session_id"},
		{"resume not allowed custom", func(p map[string]any) { p["source"] = "custom:test" }, "resume_not_allowed"},
		{"resume argv not list", func(p map[string]any) { p["resume_argv"] = "claude" }, "invalid_resume_argv"},
		{"resume argv empty", func(p map[string]any) { p["resume_argv"] = []any{} }, "invalid_resume_argv"},
		{"resume argv path", func(p map[string]any) { p["resume_argv"] = []any{"/usr/bin/claude", "x"} }, "invalid_resume_argv"},
		{"resume argv ctrl", func(p map[string]any) { p["resume_argv"] = []any{"claude", "x\n"} }, "invalid_resume_argv"},
		{"resume argv many", func(p map[string]any) {
			a := make([]any, 17)
			for i := range a {
				a[i] = "x"
			}
			a[0] = "claude"
			p["resume_argv"] = a
		}, "invalid_resume_argv"},
		{"resume argv big", func(p map[string]any) {
			p["resume_argv"] = []any{"claude", strings.Repeat("a", 1024)}
		}, "invalid_resume_argv"},
		{"resume mismatch", func(p map[string]any) { p["resume_argv"] = []any{"codex", "x"} }, "resume_agent_mismatch"},
		{"activity not map", func(p map[string]any) { p["activity"] = "x" }, "invalid_activity"},
		{"activity empty", func(p map[string]any) { p["activity"] = map[string]any{} }, "invalid_activity"},
		{"metadata not map", func(p map[string]any) { p["metadata"] = []any{} }, "invalid_metadata"},
		{"metadata title type", func(p map[string]any) { p["metadata"] = map[string]any{"title": 1} }, "invalid_metadata"},
		{"tokens not map", func(p map[string]any) { p["metadata"] = map[string]any{"tokens": []any{"x"}} }, "invalid_tokens"},
		{"tokens bad key", func(p map[string]any) {
			p["metadata"] = map[string]any{"tokens": map[string]any{"Bad": "x"}}
		}, "invalid_tokens"},
		{"tokens bad value", func(p map[string]any) {
			p["metadata"] = map[string]any{"tokens": map[string]any{"ok": []any{}}}
		}, "invalid_tokens"},
		{"tokens too many", func(p map[string]any) {
			toks := map[string]any{}
			for i := 0; i < 9; i++ {
				toks["k"+string(rune('a'+i))] = "v"
			}
			p["metadata"] = map[string]any{"tokens": toks}
		}, "invalid_tokens"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p map[string]any
			if tc.mutate != nil {
				p = base(now)
				tc.mutate(p)
			}
			_, err := ParseReport(p, "claude", now)
			if err == nil {
				t.Fatalf("expected error %q, got nil", tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("want %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestResolve(t *testing.T) {
	now := time.Now()
	mk := func(source, state string, reported, expires time.Time) *Report {
		return &Report{Source: source, Status: Status{State: state, Source: source}, ReportedAt: reported, ExpiresAt: expires}
	}
	// 过期报告被忽略
	expired := mk("integration:claude", StateDone, now.Add(-2*time.Minute), now.Add(-time.Second))
	if got := Resolve([]*Report{expired}, now); got.State != StateUnknown {
		t.Fatalf("expired should yield unknown, got %+v", got)
	}
	// 没有报告
	if got := Resolve(nil, now); got.State != StateUnknown {
		t.Fatalf("nil should yield unknown, got %+v", got)
	}
	// 优先级：integration > custom > native > manifest > heuristic
	reports := []*Report{
		mk("heuristic:screen", StateIdle, now.Add(time.Second), now.Add(time.Minute)),
		mk("manifest:x", StateDone, now.Add(time.Second), now.Add(time.Minute)),
		mk("native:claude", StateIdle, now.Add(time.Second), now.Add(time.Minute)),
		mk("custom:me", StateWorking, now.Add(time.Second), now.Add(time.Minute)),
		mk("integration:claude", StateBlocked, now.Add(-time.Second), now.Add(time.Minute)),
	}
	if got := Resolve(reports, now); got.State != StateBlocked {
		t.Fatalf("integration should win, got %+v", got)
	}
	// 同级取最新
	older := mk("integration:a", StateIdle, now.Add(-2*time.Second), now.Add(time.Minute))
	newer := mk("integration:b", StateDone, now.Add(-time.Second), now.Add(time.Minute))
	if got := Resolve([]*Report{older, newer}, now); got.State != StateDone {
		t.Fatalf("newest same-tier should win, got %+v", got)
	}
	// 删除最高优先级后依次回落
	reports = reports[:4]
	if got := Resolve(reports, now); got.State != StateWorking {
		t.Fatalf("custom should win, got %+v", got)
	}
}
