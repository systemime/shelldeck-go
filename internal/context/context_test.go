package context

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }

func openTest(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "context.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newProject(t *testing.T, st *Store) (Project, string) {
	t.Helper()
	dir := t.TempDir()
	p, err := st.ProjectFor(dir, nil)
	if err != nil {
		t.Fatalf("ProjectFor: %v", err)
	}
	return p, dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProjectsStateMemoryDecision(t *testing.T) {
	st := openTest(t)
	dir := t.TempDir()
	p, err := st.ProjectFor(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.ID, "p") || len(p.ID) != 9 {
		t.Fatalf("bad project id %q", p.ID)
	}
	if p.Path != resolvePath(dir) || p.Name != filepath.Base(resolvePath(dir)) {
		t.Fatalf("unexpected project %+v", p)
	}
	// 再次解析同一目录返回同一项目
	again, err := st.ProjectFor(dir, nil)
	if err != nil || again.ID != p.ID {
		t.Fatalf("ProjectFor repeat: %+v err=%v", again, err)
	}
	// refs 中已知项目：取包含 cwd 的最深项目
	base := t.TempDir()
	parentDir := filepath.Join(base, "repo")
	childDir := filepath.Join(parentDir, "pkg", "sub")
	writeFile(t, filepath.Join(childDir, "f.txt"), "x")
	refs := []ProjectRef{{Path: base, Name: "base-name"}, {Path: parentDir, Name: "repo-name"}}
	nested, err := st.ProjectFor(childDir, refs)
	if err != nil {
		t.Fatal(err)
	}
	if nested.Path != resolvePath(parentDir) || nested.Name != "repo-name" {
		t.Fatalf("deepest project = %+v", nested)
	}

	got, err := st.GetProject(p.ID)
	if err != nil || got == nil || got.ID != p.ID {
		t.Fatalf("GetProject = %+v err=%v", got, err)
	}
	if missing, err := st.GetProject("p_missing"); err != nil || missing != nil {
		t.Fatalf("missing project = %+v err=%v", missing, err)
	}

	// SaveState：创建任务并只更新给出的字段
	ctx, err := st.SaveState(p, StateInput{
		Task: sp("Implement login"), Objective: sp("Add OAuth login"), Status: sp("in_progress"),
		Step: sp("Writing handler"), NextAction: sp("Add tests"), Git: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, _ := ctx["task"].(map[string]any)
	state, _ := ctx["state"].(map[string]any)
	if strVal(task, "title") != "Implement login" || strVal(task, "status") != "IN_PROGRESS" || strVal(task, "objective") != "Add OAuth login" {
		t.Fatalf("task = %+v", task)
	}
	if strVal(state, "step") != "Writing handler" || strVal(state, "next_action") != "Add tests" {
		t.Fatalf("state = %+v", state)
	}
	events, _ := ctx["recent_events"].([]map[string]any)
	if len(events) == 0 || strVal(events[0], "type") != "TASK_START" {
		t.Fatalf("events = %+v", events)
	}
	// 只给 next_action：step 保留
	ctx, err = st.SaveState(p, StateInput{NextAction: sp("Ship it"), Git: false})
	if err != nil {
		t.Fatal(err)
	}
	state, _ = ctx["state"].(map[string]any)
	if strVal(state, "step") != "Writing handler" || strVal(state, "next_action") != "Ship it" {
		t.Fatalf("partial state = %+v", state)
	}
	// DONE 产生 TASK_COMPLETE
	ctx, err = st.SaveState(p, StateInput{Status: sp("DONE"), Git: false})
	if err != nil {
		t.Fatal(err)
	}
	task, _ = ctx["task"].(map[string]any)
	if strVal(task, "status") != "DONE" {
		t.Fatalf("done task = %+v", task)
	}
	events, _ = ctx["recent_events"].([]map[string]any)
	if len(events) == 0 || strVal(events[0], "type") != "TASK_COMPLETE" {
		t.Fatalf("complete event = %+v", events)
	}
	if _, err := st.SaveState(p, StateInput{Status: sp("BOGUS"), Git: false}); err == nil {
		t.Fatal("expected invalid_status")
	}

	// Memory 写入与同义去重
	k1, err := st.RecordMemory(p, "JWT contains tenant_id in claims", MemoryOpts{Type: "architecture", Topic: "auth", Title: "JWT tenant"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strVal(k1, "id"), "k") || k1["confidence"].(float64) != 0.9 || strVal(k1, "status") != "NEW" {
		t.Fatalf("memory = %+v", k1)
	}
	k2, err := st.RecordMemory(p, "jwt includes tenant_id in claims.", MemoryOpts{Type: "architecture"})
	if err != nil {
		t.Fatal(err)
	}
	if strVal(k2, "id") != strVal(k1, "id") {
		t.Fatalf("dedup failed: %v vs %v", strVal(k1, "id"), strVal(k2, "id"))
	}
	mem, err := st.Memory(p, 100)
	if err != nil || len(mem) != 1 {
		t.Fatalf("memory list len=%d err=%v", len(mem), err)
	}
	// 跨项目不合并
	p2, _ := newProject(t, st)
	k3, err := st.RecordMemory(p2, "JWT contains tenant_id in claims", MemoryOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if strVal(k3, "id") == strVal(k1, "id") {
		t.Fatal("knowledge merged across projects")
	}
	memA, _ := st.Memory(p, 100)
	memB, _ := st.Memory(p2, 100)
	if len(memA) != 1 || len(memB) != 1 {
		t.Fatalf("per-project memory len A=%d B=%d", len(memA), len(memB))
	}
	// confidence 按 kind；未知 kind 默认 0.8
	kd, err := st.RecordMemory(p, "discovered fact about cache", MemoryOpts{Kind: "discover", Type: "gotcha"})
	if err != nil || kd["confidence"].(float64) != 0.8 {
		t.Fatalf("discover = %+v err=%v", kd, err)
	}
	kv, err := st.RecordMemory(p, "verified fact about queue", MemoryOpts{Kind: "verified", Type: "api"})
	if err != nil || kv["confidence"].(float64) != 0.95 {
		t.Fatalf("verified = %+v err=%v", kv, err)
	}
	// 重复写入 STALE 知识恢复 NEW
	if _, err := st.SetKnowledgeStatus(strVal(k1, "id"), "STALE"); err != nil {
		t.Fatal(err)
	}
	k1b, err := st.RecordMemory(p, "JWT contains tenant_id in claims", MemoryOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if strVal(k1b, "status") != "NEW" {
		t.Fatalf("status after re-record = %q", strVal(k1b, "status"))
	}
	if _, err := st.RecordMemory(p, "", MemoryOpts{}); err == nil {
		t.Fatal("expected text_required")
	}
	if _, err := st.RecordMemory(p, "x", MemoryOpts{Type: "nope"}); err == nil {
		t.Fatal("expected invalid_type")
	}

	// Decision
	d, err := st.RecordDecision(p, "Use JWT", "Use JWT for auth", "Stateless", "Sessions", "Need rotation", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strVal(d, "id"), "d") || strVal(d, "decision") != "Use JWT for auth" || strVal(d, "reason") != "Stateless" {
		t.Fatalf("decision = %+v", d)
	}
	decs, err := st.Decisions(p, 10)
	if err != nil || len(decs) != 1 || strVal(decs[0], "title") != "Use JWT" {
		t.Fatalf("decisions = %+v err=%v", decs, err)
	}
	if _, err := st.RecordDecision(p, "  ", "x", "", "", "", ""); err == nil {
		t.Fatal("expected title_required")
	}

	// list_projects 附带 knowledge 数与 task
	projects, err := st.ListProjects()
	if err != nil || len(projects) == 0 {
		t.Fatalf("ListProjects = %+v err=%v", projects, err)
	}
	var found *Project
	for i := range projects {
		if projects[i].ID == p.ID {
			found = &projects[i]
		}
	}
	if found == nil || found.Knowledge != 3 || strVal(found.Task, "status") != "DONE" {
		t.Fatalf("ListProjects project = %+v", found)
	}
}

func TestRecallFTSAndFallback(t *testing.T) {
	st := openTest(t)
	if !st.HasFTS() {
		t.Fatalf("FTS5 unavailable in this build")
	}
	a, _ := newProject(t, st)
	b, _ := newProject(t, st)
	c, _ := newProject(t, st)

	const fact = "JWT authentication token validation for tenant requests"
	ka, err := st.RecordMemory(a, fact, MemoryOpts{Type: "authentication", Title: "Auth flow", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	kb, err := st.RecordMemory(b, fact, MemoryOpts{Type: "authentication", Title: "Auth flow"})
	if err != nil {
		t.Fatal(err)
	}
	kc, err := st.RecordMemory(c, fact, MemoryOpts{Type: "authentication", Title: "Auth flow"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Relate(a, "related-to", b); err != nil {
		t.Fatal(err)
	}

	res, err := st.Recall("jwt authentication token", &a, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 3 {
		t.Fatalf("recall len = %d: %+v", len(res), res)
	}
	ids := []string{strVal(res[0], "id"), strVal(res[1], "id"), strVal(res[2], "id")}
	wantOrder := []string{strVal(ka, "id"), strVal(kb, "id"), strVal(kc, "id")}
	for i := range wantOrder {
		if ids[i] != wantOrder[i] {
			t.Fatalf("order = %v, want %v", ids, wantOrder)
		}
	}
	if strVal(res[0], "project") != a.Name || strVal(res[0], "type") != "authentication" || strVal(res[0], "status") != "NEW" {
		t.Fatalf("first result = %+v", res[0])
	}
	if res[0]["confidence"].(float64) != 0.9 || strVal(res[0], "created_by") != "claude" {
		t.Fatalf("first result metadata = %+v", res[0])
	}
	for _, key := range []string{"kind", "id", "project", "type", "title", "snippet", "status", "confidence", "sources", "created_by", "updated_at", "relevance"} {
		if _, ok := res[0][key]; !ok {
			t.Fatalf("missing key %q in %+v", key, res[0])
		}
	}
	r0, r1, r2 := res[0]["relevance"].(float64), res[1]["relevance"].(float64), res[2]["relevance"].(float64)
	if !(r0 == 1.0 && r0 > r1 && r1 > r2 && r2 > 0) {
		t.Fatalf("relevance = %v %v %v", r0, r1, r2)
	}

	// decision 与 task 也进 FTS
	if _, err := st.RecordDecision(a, "Deploy Kubernetes manifests", "Use Helm charts for Kubernetes", "Repeatable", "", "", "claude"); err != nil {
		t.Fatal(err)
	}
	dres, err := st.Recall("kubernetes", &a, 10, nil)
	if err != nil || len(dres) == 0 {
		t.Fatalf("decision recall = %+v err=%v", dres, err)
	}
	var decisionHit map[string]any
	for _, r := range dres {
		if strVal(r, "kind") == "decision" {
			decisionHit = r
		}
	}
	if decisionHit == nil || strVal(decisionHit, "type") != "decision" || strVal(decisionHit, "status") != "DECIDED" || decisionHit["confidence"].(float64) != 0.9 {
		t.Fatalf("decision hit = %+v (all %+v)", decisionHit, dres)
	}
	if _, err := st.SaveState(a, StateInput{Task: sp("Rollout Kubernetes release"), Objective: sp("Ship it"), Git: false}); err != nil {
		t.Fatal(err)
	}
	tres, err := st.Recall("rollout", &a, 10, nil)
	if err != nil || len(tres) == 0 {
		t.Fatalf("task recall = %+v err=%v", tres, err)
	}
	if strVal(tres[0], "kind") != "task" || strVal(tres[0], "type") != "task" || tres[0]["confidence"].(float64) != 0.7 {
		t.Fatalf("task hit = %+v", tres[0])
	}

	// extra 关键词扩展
	if _, err := st.RecordMemory(a, "Blue green deployment pipeline uses argocd", MemoryOpts{Type: "deployment", Title: "Pipeline"}); err != nil {
		t.Fatal(err)
	}
	if r, err := st.Recall("canary", &a, 10, nil); err != nil || len(r) != 0 {
		t.Fatalf("unexpected canary hits = %+v err=%v", r, err)
	}
	ext, err := st.Recall("canary", &a, 10, []string{"argocd"})
	if err != nil || len(ext) != 1 || strVal(ext[0], "title") != "Pipeline" {
		t.Fatalf("extra recall = %+v err=%v", ext, err)
	}

	// STALE / INVALIDATED 过滤
	ks, err := st.RecordMemory(a, "Redis cache layer for sessions", MemoryOpts{Type: "infrastructure"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetKnowledgeStatus(strVal(ks, "id"), "STALE"); err != nil {
		t.Fatal(err)
	}
	staleIncluded, err := st.Recall("redis", &a, 10, nil)
	if err != nil || len(staleIncluded) != 1 || strVal(staleIncluded[0], "status") != "STALE" {
		t.Fatalf("stale included = %+v err=%v", staleIncluded, err)
	}
	staleExcluded, err := st.Recall("redis", &a, 10, nil, false)
	if err != nil || len(staleExcluded) != 0 {
		t.Fatalf("stale excluded = %+v err=%v", staleExcluded, err)
	}
	ki, err := st.RecordMemory(a, "Kafka queue legacy topic", MemoryOpts{Type: "infrastructure"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetKnowledgeStatus(strVal(ki, "id"), "INVALIDATED"); err != nil {
		t.Fatal(err)
	}
	if inv, err := st.Recall("kafka", &a, 10, nil); err != nil || len(inv) != 0 {
		t.Fatalf("invalidated recall = %+v err=%v", inv, err)
	}

	// LIKE 回退路径
	if _, err := st.RecordMemory(a, "SQLite fallback unique word zanzibar", MemoryOpts{Type: "database", Title: "Fallback"}); err != nil {
		t.Fatal(err)
	}
	st.fts = false
	defer func() { st.fts = true }()
	likeRes, err := st.Recall("zanzibar", &a, 10, nil)
	if err != nil || len(likeRes) != 1 || strVal(likeRes[0], "title") != "Fallback" || strVal(likeRes[0], "kind") != "knowledge" {
		t.Fatalf("like recall = %+v err=%v", likeRes, err)
	}
	if _, ok := likeRes[0]["relevance"]; !ok {
		t.Fatalf("like result missing relevance: %+v", likeRes[0])
	}
	if likeExtra, err := st.Recall("nothing", &a, 10, []string{"zanzibar"}); err != nil || len(likeExtra) != 0 {
		t.Fatalf("like ignores extra, got %+v err=%v", likeExtra, err)
	}
}

func TestRedactAndSensitiveFiles(t *testing.T) {
	cases := []struct{ in, secret string }{
		{"api key sk-abcdefghijklmnopqrstuvwxyz123", "sk-abcdefghijklmnopqrstuvwxyz123"},
		{"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----", "MIIEowIBAAKCAQEA"},
		{"Authorization: Bearer abcdefghijklmnop1234", "abcdefghijklmnop1234"},
		{"password=hunter2secret", "hunter2secret"},
		{`api_key = "super-secret-value"`, "super-secret-value"},
		{"postgres://user:pa55word@db.example.com/app", "pa55word"},
	}
	for _, tc := range cases {
		got := Redact(tc.in)
		if strings.Contains(got, tc.secret) || !strings.Contains(got, "[REDACTED]") {
			t.Errorf("Redact(%q) = %q", tc.in, got)
		}
	}

	st := openTest(t)
	base := t.TempDir()
	dir := filepath.Join(base, "proj")
	writeFile(t, filepath.Join(dir, "src", "config.go"), "package config\n")
	writeFile(t, filepath.Join(dir, ".env"), "SECRET=1\n")
	writeFile(t, filepath.Join(dir, "secrets.txt"), "top secret\n")
	writeFile(t, filepath.Join(dir, "certs", "server.pem"), "pem\n")
	writeFile(t, filepath.Join(dir, "id_rsa"), "key\n")
	writeFile(t, filepath.Join(base, "outside.txt"), "outside\n")
	p, err := st.ProjectFor(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	k, err := st.RecordMemory(p, "secret is sk-abcdefghijklmnopqrstuvwxyz123 and password=hunter2", MemoryOpts{
		Type: "security", Title: "config",
		Files: []string{"src/config.go", ".env", "secrets.txt", "certs/server.pem", "id_rsa", filepath.Join("..", "outside.txt")},
	})
	if err != nil {
		t.Fatal(err)
	}
	content := strVal(k, "content")
	if strings.Contains(content, "sk-abcdefghijklmnopqrstuvwxyz123") || strings.Contains(content, "hunter2") || !strings.Contains(content, "[REDACTED]") {
		t.Fatalf("stored content not redacted: %q", content)
	}
	sources := mapSlice(k["sources"])
	if len(sources) != 1 || strVal(sources[0], "file_path") != "src/config.go" {
		t.Fatalf("sources = %+v", sources)
	}
	if sources[0]["file_hash"] == nil || len(strVal(sources[0], "file_hash")) != 16 {
		t.Fatalf("source hash = %+v", sources[0])
	}

	// 事件 payload 字符串值先脱敏
	if err := st.RecordEvent(p, "COMMAND", map[string]any{
		"command": "curl -H 'Authorization: Bearer abcdefghijklmnop1234' https://example.com",
		"ok":      true,
	}, "claude", "sess-1", 2); err != nil {
		t.Fatal(err)
	}
	events, err := st.RecentEvents(p, 5)
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %+v err=%v", events, err)
	}
	payload := strVal(events[0], "payload")
	if strings.Contains(payload, "abcdefghijklmnop1234") || !strings.Contains(payload, "[REDACTED]") {
		t.Fatalf("payload not redacted: %q", payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil || decoded["ok"] != true {
		t.Fatalf("payload json = %q err=%v", payload, err)
	}
	if err := st.RecordEvent(p, "NOT_A_TYPE", nil, "", "", 1); err == nil {
		t.Fatal("expected invalid_event_type")
	}
}

func TestStaleFilesContextRelate(t *testing.T) {
	st := openTest(t)
	base := t.TempDir()
	dir := filepath.Join(base, "app")
	writeFile(t, filepath.Join(dir, "docs", "spec.md"), "version 1\n")
	p, err := st.ProjectFor(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveState(p, StateInput{
		Task: sp("Build parser"), Objective: sp("Parse config"), Plan: sp("Step 1"),
		Step: sp("Writing parser"), NextAction: sp("Test parser"), Tests: sp("passed: go test"), Agent: sp("claude"), Git: false,
	}); err != nil {
		t.Fatal(err)
	}
	decision, err := st.RecordDecision(p, "Recursive descent parser", "Hand-written parser", "Simple grammar", "Parser generator", "Easier debugging", "claude")
	if err != nil {
		t.Fatal(err)
	}
	kid, err := st.RecordMemory(p, "Parser uses recursive descent", MemoryOpts{
		Type: "architecture", Topic: "parser", Title: "Parser design", Files: []string{"docs/spec.md"}, Agent: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := strVal(kid, "id")

	// 初始不 stale
	marked, err := st.CheckStale(&p)
	if err != nil || len(marked) != 0 {
		t.Fatalf("initial stale = %v err=%v", marked, err)
	}
	// 修改来源文件 -> STALE
	writeFile(t, filepath.Join(dir, "docs", "spec.md"), "version 2\n")
	marked, err = st.CheckStale(&p)
	if err != nil || len(marked) != 1 || marked[0] != id {
		t.Fatalf("stale after modify = %v err=%v", marked, err)
	}
	k, _ := st.GetKnowledge(id)
	if strVal(k, "status") != "STALE" {
		t.Fatalf("status = %q", strVal(k, "status"))
	}
	// VERIFIED 重新哈希
	kv, err := st.SetKnowledgeStatus(id, "verified")
	if err != nil || strVal(kv, "status") != "VERIFIED" || kv["confidence"].(float64) < 0.95 {
		t.Fatalf("verified = %+v err=%v", kv, err)
	}
	if marked, err = st.CheckStale(&p); err != nil || len(marked) != 0 {
		t.Fatalf("stale after verify = %v err=%v", marked, err)
	}
	// 删除来源文件 -> STALE
	if err := os.Remove(filepath.Join(dir, "docs", "spec.md")); err != nil {
		t.Fatal(err)
	}
	if marked, err = st.CheckStale(&p); err != nil || len(marked) != 1 || marked[0] != id {
		t.Fatalf("stale after delete = %v err=%v", marked, err)
	}

	// 关联项目及 ProjectContext
	q, _ := newProject(t, st)
	if _, err := st.RecordMemory(q, "Parser grammar tricks for recursive descent", MemoryOpts{Type: "pattern", Title: "Grammar tricks"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Relate(p, "related-to", q); err != nil {
		t.Fatal(err)
	}
	if err := st.Relate(p, "related-to", p); err == nil {
		t.Fatal("expected self_relation")
	}
	if err := st.Relate(p, "bogus", q); err == nil {
		t.Fatal("expected invalid_relation")
	}
	relsP, err := st.RelatedProjects(p)
	if err != nil || len(relsP) != 1 || strVal(relsP[0], "relation") != "related-to" || strVal(relsP[0], "name") != q.Name {
		t.Fatalf("related p = %+v err=%v", relsP, err)
	}
	relsQ, err := st.RelatedProjects(q)
	if err != nil || len(relsQ) != 1 || strVal(relsQ[0], "relation") != "related-to (reverse)" || strVal(relsQ[0], "name") != p.Name {
		t.Fatalf("related q = %+v err=%v", relsQ, err)
	}

	handoff := map[string]any{"id": "h1", "from_nick": "alice", "to_nick": "bob", "status": "open", "task": "finish parser"}
	ctx, err := st.ProjectContext(p, "Parser", handoff)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"project", "task", "state", "memory", "decisions", "handoff", "related_projects", "relevant_knowledge", "git_state", "recent_events", "stale", "text"} {
		if _, ok := ctx[key]; !ok {
			t.Fatalf("context missing %q: %+v", key, ctx)
		}
	}
	if strVal(ctx["task"].(map[string]any), "title") != "Build parser" || strVal(ctx["state"].(map[string]any), "step") != "Writing parser" {
		t.Fatalf("task/state = %+v / %+v", ctx["task"], ctx["state"])
	}
	if len(ctx["memory"].([]map[string]any)) == 0 || len(ctx["decisions"].([]map[string]any)) == 0 {
		t.Fatalf("memory/decisions empty")
	}
	if len(ctx["related_projects"].([]map[string]any)) != 1 {
		t.Fatalf("related = %+v", ctx["related_projects"])
	}
	rk := ctx["relevant_knowledge"].([]map[string]any)
	if len(rk) == 0 || strVal(rk[0], "project") != q.Name {
		t.Fatalf("relevant knowledge = %+v", rk)
	}
	if _, ok := ctx["git_state"].(map[string]any); !ok {
		t.Fatalf("git_state type = %T", ctx["git_state"])
	}
	events := ctx["recent_events"].([]map[string]any)
	if len(events) == 0 {
		t.Fatal("recent_events empty")
	}
	stale := ctx["stale"].([]string)
	if len(stale) != 1 || stale[0] != "Parser design" {
		t.Fatalf("stale = %v", stale)
	}
	text := strVal(ctx, "text")
	for _, want := range []string{
		"SHELLDECK CONTEXT", "Project: " + p.Name, "Task [IN_PROGRESS]: Build parser",
		"Current step: Writing parser", "Hand-off:", "h1 from alice [open]: finish parser",
		"Memory and decisions:", "decision: Recursive descent parser",
		"Related (reference only; adapt, don't copy):", "Warning: may be stale (source changed): Parser design",
		"Recent events:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}

	// ProjectFiles 写 4 个 md 与 .gitignore
	if err := st.ProjectFiles(p); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(p.Path, ".shelldeck")
	ignore, err := os.ReadFile(filepath.Join(folder, ".gitignore"))
	if err != nil || string(ignore) != "*\n" {
		t.Fatalf(".gitignore = %q err=%v", ignore, err)
	}
	stateMD, _ := os.ReadFile(filepath.Join(folder, "STATE.md"))
	taskMD, _ := os.ReadFile(filepath.Join(folder, "TASK.md"))
	memMD, _ := os.ReadFile(filepath.Join(folder, "MEMORY.md"))
	decMD, _ := os.ReadFile(filepath.Join(folder, "DECISIONS.md"))
	for name, body := range map[string]string{
		"STATE.md": string(stateMD), "TASK.md": string(taskMD), "MEMORY.md": string(memMD), "DECISIONS.md": string(decMD),
	} {
		if !strings.Contains(body, "generated by shelldeck") {
			t.Errorf("%s missing header: %q", name, body)
		}
	}
	if !strings.Contains(string(stateMD), "## Current Step\n\nWriting parser") || !strings.Contains(string(stateMD), "## Tests\n\npassed: go test") {
		t.Errorf("STATE.md content:\n%s", stateMD)
	}
	if !strings.Contains(string(taskMD), "## Objective\n\nParse config") || !strings.Contains(string(taskMD), "## Plan\n\nStep 1") || !strings.Contains(string(taskMD), "## Status\n\nIN_PROGRESS") {
		t.Errorf("TASK.md content:\n%s", taskMD)
	}
	if !strings.Contains(string(memMD), "**Parser design** (architecture, STALE, "+id+")") || !strings.Contains(string(memMD), "Sources: docs/spec.md") {
		t.Errorf("MEMORY.md content:\n%s", memMD)
	}
	if !strings.Contains(string(decMD), "Recursive descent parser") || !strings.Contains(string(decMD), "### Reason\n\nSimple grammar") ||
		!strings.Contains(string(decMD), "### Alternatives Considered\n\nParser generator") || !strings.Contains(string(decMD), "### Consequence\n\nEasier debugging") {
		t.Errorf("DECISIONS.md content:\n%s", decMD)
	}
	_ = decision

	// 非 git 目录返回空 map
	if gs := st.GitState(p.Path); len(gs) != 0 {
		t.Fatalf("non-git GitState = %+v", gs)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestGitStateAndTopLevel(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	st := openTest(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n")
	writeFile(t, filepath.Join(dir, ".env"), "SECRET=1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "init")

	// 无 refs 时取 git 顶层
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := st.ProjectFor(sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(p.Path, resolvePath(dir)) {
		t.Fatalf("git top-level project = %+v, want %q", p, resolvePath(dir))
	}
	gs := st.GitState(dir)
	if strVal(gs, "branch") == "" || strVal(gs, "commit") == "" || boolVal(gs, "dirty") {
		t.Fatalf("clean git state = %+v", gs)
	}
	// 修改普通文件与敏感文件：changed 过滤敏感文件
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n// edited\n")
	writeFile(t, filepath.Join(dir, ".env"), "SECRET=2\n")
	gs = st.GitState(dir)
	if !boolVal(gs, "dirty") {
		t.Fatalf("dirty git state = %+v", gs)
	}
	changed := stringList(gs["changed"])
	if len(changed) != 1 || changed[0] != "main.go" {
		t.Fatalf("changed = %v", changed)
	}
	// SaveState Git:true 捕获 git 状态，ProjectFiles 写出 Git 段
	if _, err := st.SaveState(p, StateInput{Task: sp("Git task"), Git: true}); err != nil {
		t.Fatal(err)
	}
	ctx, err := st.ProjectContext(p, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	gitState := ctx["git_state"].(map[string]any)
	if strVal(gitState, "branch") == "" || boolVal(gitState, "dirty") != true {
		t.Fatalf("context git_state = %+v", gitState)
	}
	if err := st.ProjectFiles(p); err != nil {
		t.Fatal(err)
	}
	stateMD, _ := os.ReadFile(filepath.Join(p.Path, ".shelldeck", "STATE.md"))
	if !strings.Contains(string(stateMD), "## Git\n\nBranch: ") || !strings.Contains(string(stateMD), "- main.go\n") {
		t.Fatalf("STATE.md git section:\n%s", stateMD)
	}
	if strings.Contains(string(stateMD), ".env") {
		t.Fatalf("STATE.md leaked sensitive file:\n%s", stateMD)
	}
}

func TestPersistenceReopen(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "context.db")
	dir := t.TempDir()
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.ProjectFor(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveState(p, StateInput{Task: sp("Persistent task"), Step: sp("Persisted step"), Git: false}); err != nil {
		t.Fatal(err)
	}
	k, err := st.RecordMemory(p, "Persistent knowledge about layout", MemoryOpts{Type: "architecture", Title: "Layout"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.RecordDecision(p, "Persistent decision", "Do the thing", "Because", "", "", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordEvent(p, "NOTE", map[string]any{"note": "hello"}, "claude", "s1", 2); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if !st2.HasFTS() {
		t.Fatal("FTS lost after reopen")
	}
	got, err := st2.GetProject(p.ID)
	if err != nil || got == nil || got.Path != p.Path || got.Name != p.Name {
		t.Fatalf("GetProject after reopen = %+v err=%v", got, err)
	}
	same, err := st2.ProjectFor(dir, nil)
	if err != nil || same.ID != p.ID {
		t.Fatalf("ProjectFor after reopen = %+v err=%v", same, err)
	}
	ks, err := st2.GetKnowledge(strVal(k, "id"))
	if err != nil || ks == nil || strVal(ks, "content") != "Persistent knowledge about layout" {
		t.Fatalf("knowledge after reopen = %+v err=%v", ks, err)
	}
	decs, err := st2.Decisions(p, 10)
	if err != nil || len(decs) != 1 || strVal(decs[0], "id") != strVal(d, "id") {
		t.Fatalf("decisions after reopen = %+v err=%v", decs, err)
	}
	ctx, err := st2.ProjectContext(p, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strVal(ctx["task"].(map[string]any), "title") != "Persistent task" || strVal(ctx["state"].(map[string]any), "step") != "Persisted step" {
		t.Fatalf("context after reopen = %+v", ctx)
	}
	if len(ctx["memory"].([]map[string]any)) != 1 || len(ctx["decisions"].([]map[string]any)) != 1 || len(ctx["recent_events"].([]map[string]any)) == 0 {
		t.Fatalf("context lists after reopen = %+v", ctx)
	}
	res, err := st2.Recall("Persistent knowledge", &same, 10, nil)
	if err != nil || len(res) == 0 || strVal(res[0], "id") != strVal(k, "id") {
		t.Fatalf("recall after reopen = %+v err=%v", res, err)
	}
}
