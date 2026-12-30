package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shelldeck/internal/model"
)

func TestParseNoteTodos(t *testing.T) {
	body := strings.Join([]string{
		"- [ ] 任务一",
		"* [x] 已完成项",
		"1. [ ] 任务二",
		"2) [X] 另一个已完成",
		"TODO: 任务三",
		"todo：任务四",
		"  - [ ]   多个   空白  ",
		"- [ ]   ",
		"普通文本",
	}, "\n")
	items := parseNoteTodos(body)
	if len(items) != 7 {
		t.Fatalf("items=%d %+v", len(items), items)
	}
	want := []struct {
		text    string
		checked bool
	}{
		{"任务一", false},
		{"已完成项", true},
		{"任务二", false},
		{"另一个已完成", true},
		{"任务三", false},
		{"任务四", false},
		{"多个   空白", false},
	}
	for i, w := range want {
		if items[i].Text != w.text || items[i].Checked != w.checked {
			t.Fatalf("item %d = %+v want %+v", i, items[i], w)
		}
		if len(items[i].Key) != 12 || strings.ToLower(items[i].Key) != items[i].Key {
			t.Fatalf("bad key %q", items[i].Key)
		}
	}
	// 规范化后相同文本的 key 一致
	a := parseNoteTodos("- [ ] 多个   空白\n")
	b := parseNoteTodos("- [ ] 多个 空白\n")
	if len(a) != 1 || len(b) != 1 || a[0].Key != b[0].Key {
		t.Fatalf("keys unstable: %+v %+v", a, b)
	}
	if k := noteTodoKey("多个   空白"); k != a[0].Key {
		t.Fatalf("key mismatch %q vs %q", k, a[0].Key)
	}
}

func automationFixture(t *testing.T) (*Server, string) {
	t.Helper()
	f := newTaskboardFixture(t)
	if f.srv.auto != nil {
		// 测试中禁止真实的外部规划命令
		f.srv.auto.plan = func(projectPath, prompt string) ([]string, error) { return nil, nil }
	}
	return f.srv, f.pid
}

func TestSyncNoteTodosDisabledAndCheckoff(t *testing.T) {
	srv, _ := automationFixture(t)
	body := "- [ ] 写测试\n- [ ] 修正文档\n"
	note, err := srv.Store.AddScratch(body)
	if err != nil {
		t.Fatal(err)
	}
	if n := srv.syncNoteTodos(note.ID, body); n != 2 {
		t.Fatalf("created=%d want 2", n)
	}
	// 重复保存不新建
	if n := srv.syncNoteTodos(note.ID, body); n != 0 {
		t.Fatalf("repeat created=%d want 0", n)
	}
	tasks, err := srv.Store.ListAgentTasks(0)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("tasks=%d err=%v", len(tasks), err)
	}
	var target model.AgentTask
	for _, task := range tasks {
		if task.Origin != "note" || task.NoteID == nil || *task.NoteID != note.ID || task.NoteKey == nil {
			t.Fatalf("task meta: %+v", task)
		}
		if task.Status != "waiting" || task.CurrentActivity != "等待分配 Claude 终端" || task.SessionID != "" {
			t.Fatalf("disabled task should wait: %+v", task)
		}
		nodes, _ := srv.Store.ListTaskTimeline(task.ID)
		if len(nodes) != 1 || nodes[0].Kind != "goal" || nodes[0].Title != "来自便签的 TODO" {
			t.Fatalf("goal node: %+v", nodes)
		}
		if task.Goal == "写测试" {
			target = task
		}
	}
	if target.ID == "" {
		t.Fatal("target task not found")
	}
	checked := "- [x] 写测试\n- [ ] 修正文档\n"
	if n := srv.syncNoteTodos(note.ID, checked); n != 0 {
		t.Fatalf("checkoff created=%d want 0", n)
	}
	done, err := srv.Store.GetAgentTask(target.ID)
	if err != nil || done == nil {
		t.Fatalf("get task: %v %v", done, err)
	}
	if done.Status != "done" || done.FinishedAt == nil || done.CurrentActivity != "" {
		t.Fatalf("task not done: %+v", done)
	}
	nodes, _ := srv.Store.ListTaskTimeline(target.ID)
	last := nodes[len(nodes)-1]
	if last.Kind != "done" || last.Title != "便签中已勾选完成" {
		t.Fatalf("done node: %+v", last)
	}
	// 再重复勾选不重复加节点
	before := len(nodes)
	srv.syncNoteTodos(note.ID, checked)
	nodes, _ = srv.Store.ListTaskTimeline(target.ID)
	if len(nodes) != before {
		t.Fatalf("duplicate done node: %d want %d", len(nodes), before)
	}
}

func TestSaveScratchAPIReturnsTasksCreated(t *testing.T) {
	srv, _ := automationFixture(t)
	note, err := srv.Store.AddScratch("")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	srv.sessionRoutes(mux)
	raw, _ := json.Marshal(map[string]any{"body": "- [ ] 通过接口创建\n"})
	req := httptest.NewRequest("PUT", "/api/scratch/"+note.ID, strings.NewReader(string(raw)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["status"] != "ok" || out["tasks_created"].(float64) != 1 {
		t.Fatalf("response: %v", out)
	}
}

func TestNoteTodoSpawnsClaudeWindow(t *testing.T) {
	srv, pid := automationFixture(t)
	srv.EnableAutomation()
	var mu sync.Mutex
	var calls []string
	var spawnedTask string
	srv.auto.spawnWindow = func(projectID, taskID, prompt string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, projectID+"|"+taskID+"|"+prompt)
		spawnedTask = taskID
		return "sid-fake", nil
	}
	body := "- [ ] 新开终端处理\n"
	note, err := srv.Store.AddScratch(body)
	if err != nil {
		t.Fatal(err)
	}
	if n := srv.syncNoteTodos(note.ID, body); n != 1 {
		t.Fatalf("created=%d", n)
	}
	mu.Lock()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], pid+"|") {
		mu.Unlock()
		t.Fatalf("spawn calls: %+v", calls)
	}
	call := calls[0]
	mu.Unlock()
	if !strings.Contains(call, "请处理这个任务：") || !strings.Contains(call, "[shelldeck-task:"+spawnedTask+"]") {
		t.Fatalf("spawn prompt: %s", call)
	}
	task, err := srv.Store.GetAgentTask(spawnedTask)
	if err != nil || task == nil {
		t.Fatalf("task missing: %v %v", task, err)
	}
	if task.SessionID != "sid-fake" || task.ProjectID == nil || *task.ProjectID != pid ||
		task.Status != "working" || task.CurrentActivity != "已在新 Claude 终端启动" {
		t.Fatalf("task after spawn: %+v", task)
	}
	nodes, _ := srv.Store.ListTaskTimeline(task.ID)
	var dispatch *model.TaskTimelineNode
	for i := range nodes {
		if nodes[i].Kind == "dispatch" {
			dispatch = &nodes[i]
		}
	}
	if dispatch == nil || dispatch.Title != "在新 Claude 终端启动" {
		t.Fatalf("dispatch node: %+v", nodes)
	}
}

func TestIngestMarkerAdoptsTask(t *testing.T) {
	srv, pid := automationFixture(t)
	sess, err := srv.Store.ListSessions("")
	if err != nil || len(sess) == 0 {
		t.Fatalf("sessions: %v %v", sess, err)
	}
	sid := sess[0].ID
	task, err := srv.Store.CreateAgentTask(model.AgentTask{
		Title:           "Claude 会话任务",
		Goal:            "修复登录缺陷",
		Status:          "waiting",
		Origin:          "note",
		CurrentActivity: "等待分配 Claude 终端",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.ingestTaskEvent(sid, "claude", map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"prompt":          "[shelldeck-task:" + task.ID + "] 请处理这个任务：修复登录缺陷",
		"cwd":             "/tmp/work",
	}, nil)
	got, err := srv.Store.GetAgentTask(task.ID)
	if err != nil || got == nil {
		t.Fatalf("get: %v %v", got, err)
	}
	if got.SessionID != sid || got.Agent != "claude" || got.Status != "working" ||
		got.CurrentActivity != "正在处理用户请求" || got.Title != "修复登录缺陷" {
		t.Fatalf("adopted task: %+v", got)
	}
	if got.ProjectID == nil || *got.ProjectID != pid {
		t.Fatalf("adopted project: %v", got.ProjectID)
	}
	if got.Cwd == nil || *got.Cwd != "/tmp/work" {
		t.Fatalf("adopted cwd: %v", got.Cwd)
	}
	tasks, _ := srv.Store.ListAgentTasks(0)
	if len(tasks) != 1 {
		t.Fatalf("marker should not create task: %d", len(tasks))
	}
	nodes, _ := srv.Store.ListTaskTimeline(task.ID)
	last := nodes[len(nodes)-1]
	if last.Kind != "prompt" || last.Title != "任务已进入 Claude 终端" ||
		last.Detail != "请处理这个任务：修复登录缺陷" {
		t.Fatalf("prompt node: %+v", last)
	}

	// 普通 hook 仍正常创建任务
	srv.ingestTaskEvent(sid, "claude", map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"prompt":          "普通的新任务",
	}, nil)
	tasks, _ = srv.Store.ListAgentTasks(0)
	if len(tasks) != 2 {
		t.Fatalf("normal hook task count=%d want 2", len(tasks))
	}
	var created *model.AgentTask
	for i := range tasks {
		if tasks[i].Goal == "普通的新任务" {
			created = &tasks[i]
		}
	}
	if created == nil || created.Origin != "hook" || created.Status != "working" {
		t.Fatalf("normal task: %+v", created)
	}
}

func TestAutoPlanSplitsSubtasks(t *testing.T) {
	srv, _ := automationFixture(t)
	srv.EnableAutomation()
	var planCalls atomic.Int32
	var planPrompt string
	var mu, muPlan sync.Mutex
	srv.auto.plan = func(projectPath, prompt string) ([]string, error) {
		planCalls.Add(1)
		muPlan.Lock()
		planPrompt = prompt
		muPlan.Unlock()
		return []string{"子任务一", "子任务二"}, nil
	}
	spawned := map[string]string{}
	srv.auto.spawnWindow = func(projectID, taskID, prompt string) (string, error) {
		mu.Lock()
		spawned[taskID] = prompt
		mu.Unlock()
		return "sid-" + taskID, nil
	}
	sess, _ := srv.Store.ListSessions("")
	if len(sess) == 0 {
		t.Fatal("no session")
	}
	sid := sess[0].ID
	srv.ingestTaskEvent(sid, "claude", map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"prompt":          "总任务",
	}, nil)
	active, err := srv.Store.ActiveAgentTask(sid)
	if err != nil || active == nil {
		t.Fatalf("parent task: %v %v", active, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var children []model.AgentTask
	for time.Now().Before(deadline) {
		children, _ = srv.Store.ListChildAgentTasks(active.ID)
		if len(children) == 2 && children[0].Status == "working" && children[1].Status == "working" && children[0].SessionID != "" && children[1].SessionID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(children) != 2 {
		t.Fatalf("children=%d %+v", len(children), children)
	}
	for _, child := range children {
		if child.ParentTaskID == nil || *child.ParentTaskID != active.ID || child.Origin != "subtask" {
			t.Fatalf("child meta: %+v", child)
		}
		if child.Status != "working" || child.SessionID != "sid-"+child.ID ||
			child.CurrentActivity != "子代理已在新 Claude 终端启动" {
			t.Fatalf("child dispatch: %+v", child)
		}
		nodes, _ := srv.Store.ListTaskTimeline(child.ID)
		var hasGoal, hasDispatch bool
		for _, n := range nodes {
			if n.Kind == "goal" && n.Title == "子任务目标" && (n.Detail == "子任务一" || n.Detail == "子任务二") {
				hasGoal = true
			}
			if n.Kind == "dispatch" && n.Title == "启动子代理 Claude 终端" {
				hasDispatch = true
			}
		}
		if !hasGoal || !hasDispatch {
			t.Fatalf("child nodes: %+v", nodes)
		}
		mu.Lock()
		prompt := spawned[child.ID]
		mu.Unlock()
		if !strings.Contains(prompt, "请完成子任务：") || !strings.Contains(prompt, "[shelldeck-task:"+child.ID+"]") {
			t.Fatalf("child spawn prompt: %q", prompt)
		}
	}
	parentNodes, _ := srv.Store.ListTaskTimeline(active.ID)
	var planNode *model.TaskTimelineNode
	for i := range parentNodes {
		if parentNodes[i].Kind == "plan" && parentNodes[i].Title == "拆分为 2 个子任务" {
			planNode = &parentNodes[i]
		}
	}
	if planNode == nil || planNode.Detail != "- 子任务一\n- 子任务二" {
		t.Fatalf("parent plan node: %+v", parentNodes)
	}
	if planCalls.Load() != 1 {
		t.Fatalf("plan calls=%d want 1", planCalls.Load())
	}
	muPlan.Lock()
	gotPlanPrompt := planPrompt
	muPlan.Unlock()
	if !strings.Contains(gotPlanPrompt, "总任务") || !strings.Contains(gotPlanPrompt, "JSON 字符串数组") {
		t.Fatalf("plan prompt: %s", gotPlanPrompt)
	}
}

func TestPlanOutputParsing(t *testing.T) {
	subs := parsePlanOutput([]byte("前置说明\n[\"a\",\"b\",\"c\"]\n后置说明"))
	if len(subs) != 3 || subs[0] != "a" || subs[2] != "c" {
		t.Fatalf("parsed: %+v", subs)
	}
	if got := normalizeSubtasks([]string{"  ", "x"}); got != nil {
		t.Fatalf("normalize should drop <2: %+v", got)
	}
	if got := normalizeSubtasks([]string{"1", "2", "3", "4", "5"}); len(got) != 4 {
		t.Fatalf("normalize max 4: %+v", got)
	}
	if parsePlanOutput([]byte("没有数组")) != nil {
		t.Fatal("expected nil")
	}
}
