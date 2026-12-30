package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shelldeck/internal/agentstate"
	"shelldeck/internal/model"
)

type taskboardFixture struct {
	srv *Server
	sid string
	pid string
}

func newTaskboardFixture(t *testing.T) *taskboardFixture {
	t.Helper()
	srv, err := New(t.TempDir(), "127.0.0.1", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	proj, err := srv.Store.EnsureProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := srv.Store.AddSession(proj.ID, proj.Path, "sh", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &taskboardFixture{srv: srv, sid: sess.ID, pid: proj.ID}
}

func (f *taskboardFixture) ingest(report *agentstate.Report, ev map[string]any) {
	f.srv.ingestTaskEvent(f.sid, "claude", ev, report)
}

func (f *taskboardFixture) timeline(t *testing.T, taskID string) []model.TaskTimelineNode {
	t.Helper()
	nodes, err := f.srv.Store.ListTaskTimeline(taskID)
	if err != nil {
		t.Fatal(err)
	}
	return nodes
}

func TestTaskboardIngestLifecycle(t *testing.T) {
	f := newTaskboardFixture(t)
	report := &agentstate.Report{AgentSessionID: "claude-sess-1"}
	prompt := "## 1. 修复登录 bug\n详细描述"

	f.ingest(report, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": prompt, "cwd": "/tmp/work"})
	active, err := f.srv.Store.ActiveAgentTask(f.sid)
	if err != nil || active == nil {
		t.Fatalf("active after prompt: %v %v", active, err)
	}
	if active.Status != "working" || active.Title != "修复登录 bug" || active.Goal != prompt {
		t.Fatalf("task fields: %+v", active)
	}
	if active.CurrentActivity != "正在处理用户请求" || active.ProjectID == nil || *active.ProjectID != f.pid {
		t.Fatalf("task meta: %+v", active)
	}
	if active.Cwd == nil || *active.Cwd != "/tmp/work" {
		t.Fatalf("cwd: %v", active.Cwd)
	}
	if active.AgentSessionID == nil || *active.AgentSessionID != "claude-sess-1" {
		t.Fatalf("agent_session_id: %v", active.AgentSessionID)
	}
	taskID := active.ID
	nodes := f.timeline(t, taskID)
	if len(nodes) != 1 || nodes[0].Kind != "goal" || nodes[0].Title != "任务目标" || nodes[0].Detail != prompt {
		t.Fatalf("goal node: %+v", nodes)
	}

	// PreToolUse Bash
	f.ingest(report, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "tool-1", "command": "go test ./...",
	})
	active, _ = f.srv.Store.ActiveAgentTask(f.sid)
	if active.Status != "working" || active.CurrentActivity != "正在执行：go test ./..." {
		t.Fatalf("after pre tool: %+v", active)
	}
	nodes = f.timeline(t, taskID)
	last := nodes[len(nodes)-1]
	if last.Kind != "tool" || last.Title != "Bash" || last.Detail != "go test ./..." ||
		last.Status != "running" || last.ExternalID == nil || *last.ExternalID != "tool-1" {
		t.Fatalf("pre tool node: %+v", last)
	}

	// PostToolUse Bash
	f.ingest(report, map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "tool-1", "command": "go test ./...",
	})
	active, _ = f.srv.Store.ActiveAgentTask(f.sid)
	if active.Status != "working" || active.CurrentActivity != "已完成：go test ./..." {
		t.Fatalf("after post tool: %+v", active)
	}
	nodes = f.timeline(t, taskID)
	last = nodes[len(nodes)-1]
	if last.Status != "ok" || last.Kind != "tool" {
		t.Fatalf("post tool node: %+v", last)
	}

	// PreToolUse TodoWrite
	todos := []any{
		map[string]any{"status": "in_progress", "content": "修改代码", "activeForm": "正在修改代码"},
		map[string]any{"status": "pending", "content": "运行测试"},
	}
	f.ingest(report, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "TodoWrite", "tool_use_id": "tool-2", "todos": todos,
	})
	active, _ = f.srv.Store.ActiveAgentTask(f.sid)
	if active.CurrentActivity != "正在修改代码" {
		t.Fatalf("todo activity: %q", active.CurrentActivity)
	}
	nodes = f.timeline(t, taskID)
	last = nodes[len(nodes)-1]
	if last.Kind != "plan" || last.Title != "更新计划" ||
		last.Detail != "- [in_progress] 修改代码\n- [pending] 运行测试" {
		t.Fatalf("plan node: %+v", last)
	}

	// PostToolUse TodoWrite 不带 todos，应保留详情并更新状态
	f.ingest(report, map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "TodoWrite", "tool_use_id": "tool-2",
	})
	active, _ = f.srv.Store.ActiveAgentTask(f.sid)
	if active.Status != "working" {
		t.Fatalf("after todo post: %+v", active)
	}
	nodes = f.timeline(t, taskID)
	if got := nodes[len(nodes)-1]; got.Kind != "plan" || got.Status != "ok" ||
		got.Detail != "- [in_progress] 修改代码\n- [pending] 运行测试" {
		t.Fatalf("plan after post: %+v", got)
	}

	// PermissionRequest
	f.ingest(report, map[string]any{
		"hook_event_name": "PermissionRequest", "tool_name": "Bash",
	})
	active, _ = f.srv.Store.ActiveAgentTask(f.sid)
	if active.Status != "waiting" || active.CurrentActivity != "等待权限批准" {
		t.Fatalf("waiting: %+v", active)
	}
	nodes = f.timeline(t, taskID)
	if got := nodes[len(nodes)-1]; got.Kind != "waiting" || got.Title != "等待权限批准" || got.Detail != "Bash" {
		t.Fatalf("waiting node: %+v", got)
	}

	// Stop
	f.ingest(report, map[string]any{"hook_event_name": "Stop"})
	active, err = f.srv.Store.ActiveAgentTask(f.sid)
	if err != nil || active != nil {
		t.Fatalf("active after stop: %v %v", active, err)
	}
	done, err := f.srv.Store.GetAgentTask(taskID)
	if err != nil || done == nil {
		t.Fatalf("get done task: %v %v", done, err)
	}
	if done.Status != "done" || done.FinishedAt == nil || done.CurrentActivity != "" {
		t.Fatalf("done task: %+v", done)
	}
	nodes = f.timeline(t, taskID)
	last = nodes[len(nodes)-1]
	if last.Kind != "done" || last.Title != "任务完成" || last.Status != "ok" {
		t.Fatalf("done node: %+v", last)
	}
	if done.NodeCount != len(nodes) {
		t.Fatalf("node_count=%d want %d", done.NodeCount, len(nodes))
	}
}

func TestTaskboardContinueAndReplacePrompt(t *testing.T) {
	f := newTaskboardFixture(t)
	f.ingest(nil, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "实现功能 A"})
	first, err := f.srv.Store.ActiveAgentTask(f.sid)
	if err != nil || first == nil {
		t.Fatalf("first task: %v %v", first, err)
	}
	// 继续类短句不新建任务
	f.ingest(nil, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "继续"})
	after, _ := f.srv.Store.ActiveAgentTask(f.sid)
	if after == nil || after.ID != first.ID || after.Status != "working" {
		t.Fatalf("continue reused task: %+v", after)
	}
	tasks, _ := f.srv.Store.ListAgentTasks(0)
	if len(tasks) != 1 {
		t.Fatalf("continue created task: %d", len(tasks))
	}
	nodes := f.timeline(t, first.ID)
	if got := nodes[len(nodes)-1]; got.Kind != "prompt" || got.Title != "用户跟进" || got.Detail != "继续" {
		t.Fatalf("prompt node: %+v", got)
	}

	// 非继续类 prompt 结束旧任务并新建
	f.ingest(nil, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "实现功能 B"})
	next, _ := f.srv.Store.ActiveAgentTask(f.sid)
	if next == nil || next.ID == first.ID || next.Title != "实现功能 B" {
		t.Fatalf("new task: %+v", next)
	}
	old, _ := f.srv.Store.GetAgentTask(first.ID)
	if old == nil || old.Status != "done" || old.FinishedAt == nil {
		t.Fatalf("old task not done: %+v", old)
	}
	nodes = f.timeline(t, first.ID)
	if got := nodes[len(nodes)-1]; got.Kind != "done" || got.Title != "被新请求替代" {
		t.Fatalf("replace node: %+v", got)
	}
	tasks, _ = f.srv.Store.ListAgentTasks(0)
	if len(tasks) != 2 {
		t.Fatalf("task count=%d want 2", len(tasks))
	}
}

func TestTaskboardFallbackAndSubagent(t *testing.T) {
	f := newTaskboardFixture(t)
	f.ingest(nil, map[string]any{"hook_event_name": "SubagentStart", "agent_id": "sub-1", "agent_type": "Explore"})
	active, _ := f.srv.Store.ActiveAgentTask(f.sid)
	if active == nil || active.Title != "Claude 会话任务" || active.CurrentActivity != "子代理运行中：Explore" {
		t.Fatalf("fallback task: %+v", active)
	}
	f.ingest(nil, map[string]any{"hook_event_name": "SubagentStop", "agent_id": "sub-1"})
	active, _ = f.srv.Store.ActiveAgentTask(f.sid)
	if active.CurrentActivity != "子代理已完成" {
		t.Fatalf("subagent stop activity: %+v", active)
	}
	nodes := f.timeline(t, active.ID)
	if len(nodes) != 1 || nodes[0].Kind != "subagent" || nodes[0].Status != "ok" ||
		nodes[0].Title != "子代理启动：Explore" {
		t.Fatalf("subagent nodes: %+v", nodes)
	}
}

func taskboardAPI(t *testing.T, mux *http.ServeMux, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rdr *strings.Reader
	if body == nil {
		rdr = strings.NewReader("")
	} else {
		b, _ := json.Marshal(body)
		rdr = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, rdr)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestTaskboardAPI(t *testing.T) {
	f := newTaskboardFixture(t)
	f.ingest(nil, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "做一个任务"})
	active, _ := f.srv.Store.ActiveAgentTask(f.sid)
	if active == nil {
		t.Fatal("no active task")
	}
	mux := http.NewServeMux()
	f.srv.taskboardRoutes(mux)

	code, out := taskboardAPI(t, mux, "GET", "/api/taskboard", nil)
	if code != 200 {
		t.Fatalf("list code=%d body=%v", code, out)
	}
	tasks, _ := out["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("tasks=%v", out["tasks"])
	}
	item := tasks[0].(map[string]any)
	if item["id"] != active.ID || item["session_name"] == "" || item["session_nick"] == "" ||
		item["project_name"] == "" || item["alive"] != false {
		t.Fatalf("enriched item: %v", item)
	}
	summary := out["summary"].(map[string]any)
	if summary["total"].(float64) != 1 || summary["working"].(float64) != 1 ||
		summary["waiting"].(float64) != 0 || summary["done"].(float64) != 0 ||
		summary["sessions"].(float64) != 1 {
		t.Fatalf("summary: %v", summary)
	}

	code, out = taskboardAPI(t, mux, "GET", "/api/taskboard/"+active.ID, nil)
	if code != 200 || out["task"] == nil {
		t.Fatalf("detail: %d %v", code, out)
	}
	if tl, _ := out["timeline"].([]any); len(tl) != 1 {
		t.Fatalf("timeline: %v", out["timeline"])
	}
	code, out = taskboardAPI(t, mux, "GET", "/api/taskboard/missing", nil)
	if code != 404 || out["error"] != "task_not_found" {
		t.Fatalf("missing detail: %d %v", code, out)
	}

	code, out = taskboardAPI(t, mux, "PATCH", "/api/taskboard/"+active.ID, map[string]any{
		"title": "新标题", "note": "备注",
	})
	if code != 200 {
		t.Fatalf("patch: %d %v", code, out)
	}
	if task := out["task"].(map[string]any); task["title"] != "新标题" || task["note"] != "备注" {
		t.Fatalf("patched task: %v", task)
	}
	code, out = taskboardAPI(t, mux, "PATCH", "/api/taskboard/"+active.ID, map[string]any{"status": "done"})
	if code != 200 {
		t.Fatalf("patch done: %d %v", code, out)
	}
	if task := out["task"].(map[string]any); task["status"] != "done" || task["finished_at"] == nil {
		t.Fatalf("done patch: %v", task)
	}
	code, out = taskboardAPI(t, mux, "PATCH", "/api/taskboard/"+active.ID, map[string]any{"status": "working"})
	if code != 200 {
		t.Fatalf("patch working: %d %v", code, out)
	}
	if task := out["task"].(map[string]any); task["status"] != "working" || task["finished_at"] != nil {
		t.Fatalf("working patch: %v", task)
	}
	code, _ = taskboardAPI(t, mux, "PATCH", "/api/taskboard/"+active.ID, map[string]any{"status": "bogus"})
	if code != 400 {
		t.Fatalf("invalid status code=%d", code)
	}

	code, out = taskboardAPI(t, mux, "POST", "/api/taskboard", map[string]any{
		"session_id": f.sid, "title": "手动任务", "goal": "手动目标",
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	manual := out["task"].(map[string]any)
	manualID := manual["id"].(string)
	if manual["status"] != "working" || manual["title"] != "手动任务" {
		t.Fatalf("created task: %v", manual)
	}
	if nodes := f.timeline(t, manualID); len(nodes) != 1 || nodes[0].Kind != "goal" || nodes[0].Detail != "手动目标" {
		t.Fatalf("manual timeline: %+v", nodes)
	}
	code, _ = taskboardAPI(t, mux, "POST", "/api/taskboard", map[string]any{"session_id": "missing", "title": "x"})
	if code != 404 {
		t.Fatalf("create missing session code=%d", code)
	}

	code, out = taskboardAPI(t, mux, "DELETE", "/api/taskboard/"+manualID, nil)
	if code != 200 || out["ok"] != true {
		t.Fatalf("delete: %d %v", code, out)
	}
	code, out = taskboardAPI(t, mux, "GET", "/api/taskboard/"+manualID, nil)
	if code != 404 || out["error"] != "task_not_found" {
		t.Fatalf("get deleted: %d %v", code, out)
	}
}
