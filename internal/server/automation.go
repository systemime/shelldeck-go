package server

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"shelldeck/internal/agentstate"
	"shelldeck/internal/integrations"
	"shelldeck/internal/model"
)

type pendingPrompt struct {
	taskID string
	prompt string
}

// autoState 保存自动派发与自动拆分的开关和可注入的测试钩子。
type autoState struct {
	enabled     bool
	mu          sync.Mutex
	planned     map[string]bool
	pending     map[string]pendingPrompt
	spawnWindow func(projectID, taskID, prompt string) (sid string, err error)
	plan        func(projectPath, prompt string) ([]string, error)
}

func newAutoState() *autoState {
	return &autoState{planned: map[string]bool{}, pending: map[string]pendingPrompt{}}
}

func (s *Server) queuePendingPrompt(sid, taskID, prompt string) {
	if s.auto == nil {
		return
	}
	s.auto.mu.Lock()
	if s.auto.pending == nil {
		s.auto.pending = map[string]pendingPrompt{}
	}
	s.auto.pending[sid] = pendingPrompt{taskID: taskID, prompt: prompt}
	s.auto.mu.Unlock()
}

func (s *Server) takePendingPrompt(sid string) (pendingPrompt, bool) {
	if s.auto == nil {
		return pendingPrompt{}, false
	}
	s.auto.mu.Lock()
	defer s.auto.mu.Unlock()
	p, ok := s.auto.pending[sid]
	if ok {
		delete(s.auto.pending, sid)
	}
	return p, ok
}

func (s *Server) peekPendingPrompt(sid string) bool {
	if s.auto == nil {
		return false
	}
	s.auto.mu.Lock()
	defer s.auto.mu.Unlock()
	_, ok := s.auto.pending[sid]
	return ok
}

func (s *Server) dropPendingPrompt(sid string) {
	if s.auto == nil {
		return
	}
	s.auto.mu.Lock()
	delete(s.auto.pending, sid)
	s.auto.mu.Unlock()
}

// EnableAutomation 打开便签自动分配与自动拆分子任务；默认关闭。
func (s *Server) EnableAutomation() {
	if s.auto == nil {
		s.auto = newAutoState()
	}
	s.auto.mu.Lock()
	s.auto.enabled = true
	s.auto.mu.Unlock()
}

func (s *Server) autoEnabled() bool {
	if s.auto == nil {
		return false
	}
	s.auto.mu.Lock()
	defer s.auto.mu.Unlock()
	return s.auto.enabled
}

var (
	todoUncheckedRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+\[ \]\s+(.+)$`)
	todoCheckedRe   = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+\[[xX]\]\s+(.+)$`)
	todoTagRe       = regexp.MustCompile(`^\s*(?i:TODO)[:：]\s*(.+)$`)
	taskMarkerRe    = regexp.MustCompile(`\[shelldeck-task:([0-9a-fA-F]+)\]`)
)

type noteTodoItem struct {
	Text    string
	Key     string
	Checked bool
}

func normalizeTodoText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func noteTodoKey(text string) string {
	sum := sha1.Sum([]byte(normalizeTodoText(text)))
	return hex.EncodeToString(sum[:])[:12]
}

// parseNoteTodos 解析便签里的 Markdown TODO 行与 TODO: 行。
func parseNoteTodos(body string) []noteTodoItem {
	out := []noteTodoItem{}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		for _, re := range []*regexp.Regexp{todoUncheckedRe, todoCheckedRe, todoTagRe} {
			m := re.FindStringSubmatch(line)
			if len(m) != 2 {
				continue
			}
			text := strings.TrimSpace(m[1])
			if text == "" {
				continue
			}
			checked := re == todoCheckedRe
			out = append(out, noteTodoItem{Text: text, Key: noteTodoKey(text), Checked: checked})
			break
		}
	}
	return out
}

// syncNoteTodos 将便签中未完成的 TODO 创建为任务，并联动已完成项。
func (s *Server) syncNoteTodos(noteID, body string) int {
	links, err := s.Store.ListNoteTodoLinks(noteID)
	if err != nil {
		links = nil
	}
	byKey := make(map[string]model.NoteTodoLink, len(links))
	for _, l := range links {
		byKey[l.ItemKey] = l
	}
	created := 0
	for _, item := range parseNoteTodos(body) {
		link, linked := byKey[item.Key]
		if item.Checked {
			if !linked || link.TaskID == "" {
				continue
			}
			t, err := s.Store.GetAgentTask(link.TaskID)
			if err != nil || t == nil || t.Status == "done" {
				continue
			}
			now := taskNowISO()
			t.Status = "done"
			t.FinishedAt = &now
			t.CurrentActivity = ""
			s.addTaskNode(t.ID, "done", "便签中已勾选完成", "", "ok", "", "", "")
			s.saveTask(*t)
			continue
		}
		if linked {
			continue
		}
		nid := noteID
		key := item.Key
		task, err := s.Store.CreateAgentTask(model.AgentTask{
			Title:           clipRunes(item.Text, 80),
			Goal:            item.Text,
			Status:          "working",
			Origin:          "note",
			NoteID:          &nid,
			NoteKey:         &key,
			SessionID:       "",
			CurrentActivity: "等待分配 Claude 终端",
		})
		if err != nil {
			continue
		}
		linkedNow, err := s.Store.AddNoteTodoLink(noteID, item.Key, item.Text, task.ID)
		if err != nil || !linkedNow {
			_ = s.Store.DeleteAgentTask(task.ID)
			continue
		}
		byKey[item.Key] = model.NoteTodoLink{NoteID: noteID, ItemKey: item.Key, Text: item.Text, TaskID: task.ID}
		s.addTaskNode(task.ID, "goal", "来自便签的 TODO", item.Text, "info", "", "", "")
		created++
		updated := s.dispatchNoteTask(task, item.Text)
		s.maybePlanTask(updated, item.Text)
	}
	return created
}

// dispatchNoteTask 把便签任务分派到现有空闲 Claude 终端，或新开一个 Claude 终端。
func (s *Server) dispatchNoteTask(task model.AgentTask, text string) model.AgentTask {
	if !s.autoEnabled() {
		task.Status = "waiting"
		task.CurrentActivity = "等待分配 Claude 终端"
		s.saveTask(task)
		return task
	}
	prompt := "请处理这个任务：" + text
	if sess := s.selectClaudeTarget(); sess != nil {
		task.SessionID = sess.ID
		if sess.ProjectID != "" {
			pid := sess.ProjectID
			task.ProjectID = &pid
		}
		task.Status = "working"
		task.CurrentActivity = "已分派到现有 Claude 终端"
		s.addTaskNode(task.ID, "dispatch", "分派到 Claude 终端", sessionLabel(*sess), "info", "", "", "")
		s.saveTask(task)
		sid, id := sess.ID, task.ID
		go func() {
			s.sendTaskPrompt(sid, id, prompt)
			s.broadcast(map[string]any{"type": "taskboard", "task_id": id})
		}()
		return task
	}
	projectID := s.resolveProjectID(task.ProjectID)
	if projectID == "" {
		task.Status = "waiting"
		task.CurrentActivity = "等待：没有可用项目或 Claude 终端"
		s.saveTask(task)
		return task
	}
	sid, err := s.spawnClaudeWindow(projectID, task.ID, prompt)
	if err != nil {
		task.Status = "waiting"
		task.CurrentActivity = "启动 Claude 终端失败：" + err.Error()
		s.saveTask(task)
		return task
	}
	task.SessionID = sid
	task.ProjectID = &projectID
	task.Status = "working"
	task.CurrentActivity = "已在新 Claude 终端启动"
	detail := projectID
	if p, _ := s.Store.GetProject(projectID); p != nil && p.Name != "" {
		detail = p.Name
	}
	s.addTaskNode(task.ID, "dispatch", "在新 Claude 终端启动", detail, "info", "", "", "")
	s.saveTask(task)
	return task
}

func sessionLabel(sess model.Session) string {
	if sess.Nick != "" {
		return sess.Nick
	}
	if sess.Name != nil && *sess.Name != "" {
		return *sess.Name
	}
	return sess.ID
}

// claudeProcessAlive 用进程树确认会话里确实有 Claude 在运行，避免把任务文本写进已退回的 shell。
func (s *Server) claudeProcessAlive(sid string) bool {
	if s.Stats == nil || s.Manager == nil || !s.Manager.Alive(sid) {
		return false
	}
	sessions, ok := s.Stats.Collect(s.shellPIDs())["sessions"].(map[string]any)
	if !ok {
		return false
	}
	tree, _ := sessions[sid].(map[string]any)
	ag, _ := tree["agent"].(map[string]any)
	key, _ := ag["key"].(string)
	return key == "claude"
}

// claudeProcessSessions 一次采集返回当前有 Claude 进程的会话集合。
func (s *Server) claudeProcessSessions() map[string]bool {
	out := map[string]bool{}
	if s.Stats == nil || s.Manager == nil {
		return out
	}
	sessions, ok := s.Stats.Collect(s.shellPIDs())["sessions"].(map[string]any)
	if !ok {
		return out
	}
	for sid, raw := range sessions {
		tree, _ := raw.(map[string]any)
		ag, _ := tree["agent"].(map[string]any)
		if key, _ := ag["key"].(string); key == "claude" {
			out[sid] = true
		}
	}
	return out
}

// sessionAgentState 读取会话当前 Agent 状态（优先实时报告，其次缓存状态）。
func (s *Server) sessionAgentState(sid string) string {
	now := time.Now()
	s.mu.Lock()
	var live []*agentstate.Report
	for _, rep := range s.reports[sid] {
		if rep != nil && !rep.Expired(now) {
			live = append(live, rep)
		}
	}
	state := agentstate.Resolve(live, now).State
	if state == "" || state == agentstate.StateUnknown {
		if st := s.agentStatus[sid]; st != nil {
			if v, _ := st["state"].(string); v != "" {
				state = v
			}
		}
	}
	s.mu.Unlock()
	return state
}

// selectClaudeTarget 选择最合适的空闲 Claude 会话：idle 优先，其次 done，其次未知；同分取最近创建。
func (s *Server) selectClaudeTarget() *model.Session {
	if s.Manager == nil {
		return nil
	}
	sessions, err := s.Store.ListSessions("")
	if err != nil {
		return nil
	}
	alive := s.claudeProcessSessions()
	bestScore := 0
	var best *model.Session
	for i := range sessions {
		sess := sessions[i]
		if !s.Manager.Alive(sess.ID) || !alive[sess.ID] {
			continue
		}
		if active, _ := s.Store.ActiveAgentTask(sess.ID); active != nil {
			continue
		}
		score := 0
		switch s.sessionAgentState(sess.ID) {
		case agentstate.StateIdle:
			score = 3
		case agentstate.StateDone:
			score = 2
		case "", agentstate.StateUnknown:
			score = 1
		default:
			continue
		}
		if score > bestScore {
			bestScore = score
			cp := sess
			best = &cp
		}
	}
	return best
}

// resolveProjectID 按任务项目、最近会话项目、第一个项目的顺序选可用项目。
func (s *Server) resolveProjectID(preferred *string) string {
	if preferred != nil && *preferred != "" {
		if p, err := s.Store.GetProject(*preferred); err == nil && p != nil {
			return p.ID
		}
	}
	if sessions, err := s.Store.ListSessions(""); err == nil {
		for _, sess := range sessions {
			if sess.ProjectID == "" {
				continue
			}
			if p, err := s.Store.GetProject(sess.ProjectID); err == nil && p != nil {
				return p.ID
			}
		}
	}
	if projects, err := s.Store.ListProjects(); err == nil && len(projects) > 0 {
		return projects[0].ID
	}
	return ""
}

func (s *Server) taskPromptText(taskID, prompt string) string {
	return "[shelldeck-task:" + taskID + "] " + prompt
}

// sendTaskPrompt 向已有终端写入带任务标记的提示词并回车；写入前后都确认 Claude 进程仍在，避免落入 shell。
func (s *Server) sendTaskPrompt(sid, taskID, prompt string) {
	if s.Manager == nil || s.Manager.Get(sid) == nil || !s.claudeProcessAlive(sid) {
		return
	}
	if err := s.Manager.Write(sid, []byte(s.taskPromptText(taskID, prompt))); err != nil {
		return
	}
	for i := 0; i < 4; i++ {
		time.Sleep(500 * time.Millisecond)
		if s.sessionAgentState(sid) == agentstate.StateWorking {
			return
		}
		if !s.claudeProcessAlive(sid) {
			return
		}
		_ = s.Manager.Write(sid, []byte("\r"))
	}
}

// spawnClaudeWindow 新建会话终端并启动 Claude，随后发送任务提示词。
func (s *Server) spawnClaudeWindow(projectID, taskID, prompt string) (string, error) {
	tagged := s.taskPromptText(taskID, prompt)
	if s.auto != nil && s.auto.spawnWindow != nil {
		return s.auto.spawnWindow(projectID, taskID, tagged)
	}
	p, err := s.Store.GetProject(projectID)
	if err != nil || p == nil {
		return "", fmt.Errorf("project_not_found")
	}
	name := "Claude Task"
	sess, err := s.Store.AddSession(p.ID, p.Path, "", &name, nil)
	if err != nil {
		return "", err
	}
	if err := s.attachSession(sess, 120, 30); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.agentKinds[sess.ID] = "claude"
	s.mu.Unlock()
	parts := []string{"claude"}
	for _, fl := range integrations.RunFlags("claude", exePath(), s.cfgDir) {
		if strings.ContainsAny(fl, " \t") {
			fl = `"` + fl + `"`
		}
		parts = append(parts, fl)
	}
	cmd := strings.Join(parts, " ")
	sid := sess.ID
	s.queuePendingPrompt(sid, taskID, prompt)
	go func() {
		time.Sleep(900 * time.Millisecond)
		_ = s.Manager.Write(sid, []byte(cmd+"\r"))
		// 正常由 Claude SessionStart 钩子触发投递；只有确认 Claude 进程已在且钩子报告 idle/done 才兜底
		for i := 0; i < 20; i++ {
			time.Sleep(2 * time.Second)
			if s.Manager.Get(sid) == nil || !s.Manager.Alive(sid) {
				s.dropPendingPrompt(sid)
				return
			}
			if !s.peekPendingPrompt(sid) {
				return
			}
			if s.claudeProcessAlive(sid) {
				if st := s.sessionAgentState(sid); st == agentstate.StateIdle || st == agentstate.StateDone {
					if p, ok := s.takePendingPrompt(sid); ok {
						s.sendTaskPrompt(sid, p.taskID, p.prompt)
					}
					return
				}
			} else if i >= 7 {
				// 16 秒仍无 Claude 进程，判定启动失败；保留 pending 供之后 SessionStart 兜底也无意义
				s.dropPendingPrompt(sid)
				return
			}
		}
	}()
	return sid, nil
}

// maybePlanTask 对顶层非子任务任务异步规划拆分子任务。
func (s *Server) maybePlanTask(task model.AgentTask, prompt string) {
	if !s.autoEnabled() || task.ID == "" || task.ParentTaskID != nil || task.Origin == "subtask" {
		return
	}
	auto := s.auto
	auto.mu.Lock()
	if auto.planned == nil {
		auto.planned = map[string]bool{}
	}
	if auto.planned[task.ID] {
		auto.mu.Unlock()
		return
	}
	auto.planned[task.ID] = true
	auto.mu.Unlock()
	go s.runPlanTask(task, prompt)
}

func (s *Server) runPlanTask(task model.AgentTask, prompt string) {
	if children, err := s.Store.ListChildAgentTasks(task.ID); err == nil && len(children) > 0 {
		return
	}
	goal := strings.TrimSpace(task.Goal)
	if goal == "" {
		goal = strings.TrimSpace(task.Title)
	}
	if goal == "" {
		goal = strings.TrimSpace(prompt)
	}
	if goal == "" {
		return
	}
	planPrompt := fmt.Sprintf("这是 shelldeck 任务，请把它拆分为 2-4 个可独立执行的子任务。\n任务目标：%s\n请只输出 JSON 字符串数组，例如 [\"子任务1\",\"子任务2\"]，不要输出其他文字。", goal)
	subs, err := s.planSubtasks(s.taskProjectPath(task), planPrompt)
	if err != nil || len(subs) < 2 {
		return
	}
	parentID := task.ID
	var children []model.AgentTask
	var texts []string
	for _, sub := range subs {
		child, err := s.Store.CreateAgentTask(model.AgentTask{
			ParentTaskID:    &parentID,
			Origin:          "subtask",
			ProjectID:       task.ProjectID,
			Title:           clipRunes(sub, 80),
			Goal:            sub,
			Status:          "working",
			SessionID:       "",
			CurrentActivity: "等待分配子代理终端",
			Cwd:             task.Cwd,
		})
		if err != nil {
			continue
		}
		s.addTaskNode(child.ID, "goal", "子任务目标", sub, "info", "", "", "")
		children = append(children, child)
		texts = append(texts, sub)
	}
	if len(children) == 0 {
		return
	}
	detailLines := make([]string, 0, len(children))
	for _, sub := range texts {
		detailLines = append(detailLines, "- "+sub)
	}
	s.addTaskNode(parentID, "plan", fmt.Sprintf("拆分为 %d 个子任务", len(children)), strings.Join(detailLines, "\n"), "info", "", "", "")
	if cur, err := s.Store.GetAgentTask(parentID); err == nil && cur != nil {
		s.saveTask(*cur)
	} else {
		s.broadcast(map[string]any{"type": "taskboard", "task_id": parentID})
	}
	for i, child := range children {
		s.launchSubtask(child, texts[i])
	}
}

func (s *Server) taskProjectPath(task model.AgentTask) string {
	if task.ProjectID != nil && *task.ProjectID != "" {
		if p, err := s.Store.GetProject(*task.ProjectID); err == nil && p != nil {
			return p.Path
		}
	}
	if task.Cwd != nil {
		return *task.Cwd
	}
	return ""
}

func (s *Server) launchSubtask(child model.AgentTask, sub string) {
	prompt := "请完成子任务：" + sub
	if !s.autoEnabled() {
		child.Status = "waiting"
		child.CurrentActivity = "等待可用项目或 Claude 终端"
		s.saveTask(child)
		return
	}
	if projID := s.resolveProjectID(child.ProjectID); projID != "" {
		if sid, err := s.spawnClaudeWindow(projID, child.ID, prompt); err == nil {
			child.SessionID = sid
			child.ProjectID = &projID
			child.Status = "working"
			child.CurrentActivity = "子代理已在新 Claude 终端启动"
			if child.Agent == "" {
				child.Agent = "claude"
			}
			s.addTaskNode(child.ID, "dispatch", "启动子代理 Claude 终端", "", "info", "", "", "")
			s.saveTask(child)
			return
		}
	}
	if sess := s.selectClaudeTarget(); sess != nil {
		child.SessionID = sess.ID
		if sess.ProjectID != "" {
			pid := sess.ProjectID
			child.ProjectID = &pid
		}
		child.Status = "working"
		child.CurrentActivity = "已分派到现有 Claude 终端"
		if child.Agent == "" {
			child.Agent = "claude"
		}
		s.addTaskNode(child.ID, "dispatch", "分派到 Claude 终端", sessionLabel(*sess), "info", "", "", "")
		s.saveTask(child)
		sid, cid := sess.ID, child.ID
		go func() {
			s.sendTaskPrompt(sid, cid, prompt)
			s.broadcast(map[string]any{"type": "taskboard", "task_id": cid})
		}()
		return
	}
	child.Status = "waiting"
	child.CurrentActivity = "等待可用项目或 Claude 终端"
	s.saveTask(child)
}

func (s *Server) planSubtasks(projectPath, prompt string) ([]string, error) {
	if s.auto != nil && s.auto.plan != nil {
		subs, err := s.auto.plan(projectPath, prompt)
		if err != nil {
			return nil, err
		}
		return normalizeSubtasks(subs), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", "-p", prompt)
	if projectPath != "" {
		cmd.Dir = projectPath
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return normalizeSubtasks(parsePlanOutput(out)), nil
}

func parsePlanOutput(out []byte) []string {
	text := string(out)
	start := strings.Index(text, "[")
	end := strings.LastIndex(text, "]")
	if start < 0 || end <= start {
		return nil
	}
	var subs []string
	if err := json.Unmarshal([]byte(text[start:end+1]), &subs); err != nil {
		return nil
	}
	return subs
}

func normalizeSubtasks(subs []string) []string {
	out := make([]string, 0, len(subs))
	for _, sub := range subs {
		sub = strings.TrimSpace(sub)
		if sub == "" {
			continue
		}
		out = append(out, sub)
		if len(out) == 4 {
			break
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}
