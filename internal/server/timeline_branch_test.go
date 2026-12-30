package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"shelldeck/internal/model"
)

func stubTimelineSpawn(t *testing.T, fn func(projectID, taskID, prompt string) (string, error)) *[]string {
	t.Helper()
	orig := timelineBranchSpawn
	prompts := []string{}
	timelineBranchSpawn = func(s *Server, projectID, taskID, prompt string) (string, error) {
		prompts = append(prompts, prompt)
		return fn(projectID, taskID, prompt)
	}
	t.Cleanup(func() { timelineBranchSpawn = orig })
	return &prompts
}

func TestTimelineForkEarlyNode(t *testing.T) {
	f := newTaskboardFixture(t)
	prompt := "实现功能 X"
	f.ingest(nil, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": prompt})
	active, _ := f.srv.Store.ActiveAgentTask(f.sid)
	if active == nil {
		t.Fatal("no active task")
	}
	taskID := active.ID
	f.ingest(nil, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "tool-1", "command": "echo early",
	})
	f.ingest(nil, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "TodoWrite", "tool_use_id": "tool-2",
		"todos": []any{map[string]any{"status": "pending", "content": "运行测试"}},
	})
	f.ingest(nil, map[string]any{"hook_event_name": "Stop"})

	nodes := f.timeline(t, taskID)
	if len(nodes) != 4 {
		t.Fatalf("nodes=%d want 4: %+v", len(nodes), nodes)
	}
	forkNode := nodes[1]
	prompts := stubTimelineSpawn(t, func(projectID, taskID, prompt string) (string, error) {
		if projectID != f.pid {
			t.Errorf("spawn projectID=%q want %q", projectID, f.pid)
		}
		return "new-sid", nil
	})

	mux := http.NewServeMux()
	f.srv.timelineBranchRoutes(mux)
	code, out := taskboardAPI(t, mux, "POST", "/api/taskboard/"+taskID+"/fork", map[string]any{"node_id": forkNode.ID})
	if code != 200 {
		t.Fatalf("fork code=%d body=%v", code, out)
	}
	task := out["task"].(map[string]any)
	if task["origin"] != "fork" || task["fork_kind"] != "fork" ||
		task["forked_from_task_id"] != taskID || task["forked_from_node_id"] != forkNode.ID {
		t.Fatalf("fork meta: %v", task)
	}
	if task["title"] != "实现功能 X（分叉）" || task["goal"] != prompt ||
		task["agent"] != "claude" || task["status"] != "working" ||
		task["current_activity"] != "分支会话已启动" || task["session_id"] != "new-sid" ||
		task["project_id"] != f.pid {
		t.Fatalf("fork task: %v", task)
	}
	newID := task["id"].(string)
	stored, err := f.srv.Store.GetAgentTask(newID)
	if err != nil || stored == nil {
		t.Fatalf("stored: %v %v", stored, err)
	}
	if stored.Origin != "fork" || stored.ForkKind != "fork" ||
		stored.ForkedFromTaskID == nil || *stored.ForkedFromTaskID != taskID ||
		stored.ForkedFromNodeID == nil || *stored.ForkedFromNodeID != forkNode.ID ||
		stored.SessionID != "new-sid" || stored.Status != "working" {
		t.Fatalf("stored fork task: %+v", stored)
	}
	tl, _ := out["timeline"].([]any)
	if len(tl) != 2 {
		t.Fatalf("response timeline: %v", out["timeline"])
	}
	newNodes := f.timeline(t, newID)
	if newNodes[0].Kind != "branch" || newNodes[0].Title != "从时间线分叉" ||
		!strings.Contains(newNodes[0].Detail, "实现功能 X") || !strings.Contains(newNodes[0].Detail, "Bash") {
		t.Fatalf("branch node: %+v", newNodes[0])
	}
	last := newNodes[len(newNodes)-1]
	if last.Kind != "dispatch" || last.Title != "分支 Claude 终端已启动" || last.Status != "ok" {
		t.Fatalf("dispatch node: %+v", last)
	}
	if len(*prompts) != 1 {
		t.Fatalf("prompts=%d", len(*prompts))
	}
	p := (*prompts)[0]
	if !strings.Contains(p, "分叉分支") || !strings.Contains(p, "原任务目标：实现功能 X") ||
		!strings.Contains(p, "echo early") || strings.Contains(p, "任务完成") || strings.Contains(p, "运行测试") {
		t.Fatalf("prompt: %s", p)
	}
	orig, _ := f.srv.Store.GetAgentTask(taskID)
	if orig.Status != "done" {
		t.Fatalf("original task changed: %+v", orig)
	}
}

func TestTimelineRollback(t *testing.T) {
	f := newTaskboardFixture(t)
	f.ingest(nil, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "修复登录"})
	active, _ := f.srv.Store.ActiveAgentTask(f.sid)
	if active == nil {
		t.Fatal("no active task")
	}
	taskID := active.ID
	f.ingest(nil, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "tool-1", "command": "git status",
	})
	nodes := f.timeline(t, taskID)
	if len(nodes) != 2 {
		t.Fatalf("nodes=%d: %+v", len(nodes), nodes)
	}
	target := nodes[1]
	prompts := stubTimelineSpawn(t, func(projectID, taskID, prompt string) (string, error) {
		return "rb-sid", nil
	})

	mux := http.NewServeMux()
	f.srv.timelineBranchRoutes(mux)
	code, out := taskboardAPI(t, mux, "POST", "/api/taskboard/"+taskID+"/rollback", map[string]any{"node_id": target.ID})
	if code != 200 {
		t.Fatalf("rollback code=%d body=%v", code, out)
	}
	task := out["task"].(map[string]any)
	if task["origin"] != "rollback" || task["fork_kind"] != "rollback" ||
		task["title"] != "修复登录（回滚）" ||
		task["forked_from_task_id"] != taskID || task["forked_from_node_id"] != target.ID {
		t.Fatalf("rollback task: %v", task)
	}
	orig, _ := f.srv.Store.GetAgentTask(taskID)
	if orig == nil || orig.Status != "done" || orig.FinishedAt == nil || orig.CurrentActivity != "" {
		t.Fatalf("original not rolled back: %+v", orig)
	}
	origNodes := f.timeline(t, taskID)
	last := origNodes[len(origNodes)-1]
	if last.Kind != "rollback" || last.Title != "已回滚到指定节点" || last.Detail != "Bash" {
		t.Fatalf("rollback node: %+v", last)
	}
	newNodes := f.timeline(t, task["id"].(string))
	if newNodes[0].Kind != "branch" || newNodes[0].Title != "回滚到时间线节点" {
		t.Fatalf("branch node: %+v", newNodes[0])
	}
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "回滚分支") {
		t.Fatalf("prompt: %v", *prompts)
	}
}

func TestTimelineErrorsLatestAndSpawnFailure(t *testing.T) {
	f := newTaskboardFixture(t)
	f.ingest(nil, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "目标任务"})
	active, _ := f.srv.Store.ActiveAgentTask(f.sid)
	if active == nil {
		t.Fatal("no active task")
	}
	taskID := active.ID
	f.ingest(nil, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "tool-1", "command": "ls",
	})
	nodes := f.timeline(t, taskID)
	latestID := nodes[len(nodes)-1].ID

	mux := http.NewServeMux()
	f.srv.timelineBranchRoutes(mux)

	code, out := taskboardAPI(t, mux, "POST", "/api/taskboard/missing/fork", map[string]any{})
	if code != 404 || out["error"] != "task_not_found" {
		t.Fatalf("missing task: %d %v", code, out)
	}
	code, out = taskboardAPI(t, mux, "POST", "/api/taskboard/"+taskID+"/fork", map[string]any{"node_id": "bogus"})
	if code != 404 || out["error"] != "node_not_found" {
		t.Fatalf("missing node: %d %v", code, out)
	}

	prompts := stubTimelineSpawn(t, func(projectID, taskID, prompt string) (string, error) {
		return "latest-sid", nil
	})
	code, out = taskboardAPI(t, mux, "POST", "/api/taskboard/"+taskID+"/fork", map[string]any{})
	if code != 200 {
		t.Fatalf("latest fork: %d %v", code, out)
	}
	task := out["task"].(map[string]any)
	if task["forked_from_node_id"] != latestID {
		t.Fatalf("latest node: %v want %s", task["forked_from_node_id"], latestID)
	}
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "目标任务") || !strings.Contains((*prompts)[0], "ls") {
		t.Fatalf("latest prompt: %v", *prompts)
	}

	stubTimelineSpawn(t, func(projectID, taskID, prompt string) (string, error) {
		return "", errors.New("找不到 claude")
	})
	code, out = taskboardAPI(t, mux, "POST", "/api/taskboard/"+taskID+"/fork", map[string]any{})
	if code != 200 {
		t.Fatalf("spawn failure fork: %d %v", code, out)
	}
	failed := out["task"].(map[string]any)
	if failed["status"] != "waiting" ||
		!strings.Contains(failed["current_activity"].(string), "分支已创建，等待启动 Claude 终端：") {
		t.Fatalf("failed task: %v", failed)
	}
	failedNodes := f.timeline(t, failed["id"].(string))
	last := failedNodes[len(failedNodes)-1]
	if last.Kind != "dispatch" || last.Title != "分支已创建，未启动终端" || last.Detail != "找不到 claude" {
		t.Fatalf("failed dispatch node: %+v", last)
	}

	// 已 done 的原任务 rollback 不再改状态，也不追加 rollback 节点
	f.ingest(nil, map[string]any{"hook_event_name": "Stop"})
	doneTask, _ := f.srv.Store.GetAgentTask(taskID)
	if doneTask == nil || doneTask.Status != "done" {
		t.Fatalf("done task: %+v", doneTask)
	}
	before := len(f.timeline(t, taskID))
	stubTimelineSpawn(t, func(projectID, taskID, prompt string) (string, error) { return "rb2", nil })
	code, out = taskboardAPI(t, mux, "POST", "/api/taskboard/"+taskID+"/rollback", map[string]any{"node_id": latestID})
	if code != 200 {
		t.Fatalf("rollback done task: %d %v", code, out)
	}
	if after := len(f.timeline(t, taskID)); after != before {
		t.Fatalf("done original got rollback node: %d -> %d", before, after)
	}
}

func TestTimelineBranchPromptBounds(t *testing.T) {
	task := model.AgentTask{Title: "目标", Goal: "目标", Cwd: taskStrPtr(t.TempDir())}
	nodes := make([]model.TaskTimelineNode, 0, 35)
	for i := 0; i < 35; i++ {
		nodes = append(nodes, model.TaskTimelineNode{
			ID:     "n",
			Kind:   "tool",
			Title:  "节点" + strings.Repeat("a", i%5),
			Detail: "详情",
		})
	}
	nodes[0].Title = "最早节点"
	nodes[34].Title = "最新节点"
	p := (&Server{}).buildBranchPrompt(task, nodes, "fork")
	if strings.Contains(p, "最早节点") || !strings.Contains(p, "最新节点") {
		t.Fatalf("node window wrong: %s", p[:200])
	}

	longNodes := make([]model.TaskTimelineNode, 0, 30)
	for i := 0; i < 30; i++ {
		longNodes = append(longNodes, model.TaskTimelineNode{
			ID: "n", Kind: "tool", Title: "节点", Detail: strings.Repeat("长", 600),
		})
	}
	lp := (&Server{}).buildBranchPrompt(task, longNodes, "fork")
	if len([]rune(lp)) > 8000 {
		t.Fatalf("prompt too long: %d", len([]rune(lp)))
	}
	if strings.Contains(lp, strings.Repeat("长", 501)) {
		t.Fatal("detail not clipped to 500")
	}

	longTitle := strings.Repeat("标", 140)
	got := branchTitle(longTitle, "fork")
	if n := len([]rune(got)); n != 120 || !strings.HasSuffix(got, "（分叉）") {
		t.Fatalf("branch title len=%d title=%s", n, got)
	}
}
