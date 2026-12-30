package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"shelldeck/internal/model"
)

var (
	errTaskNotFound = errors.New("task_not_found")
	errNodeNotFound = errors.New("node_not_found")
)

// timelineBranchSpawn 可在测试中替换，避免启动真实终端。
var timelineBranchSpawn = func(s *Server, projectID, taskID, prompt string) (string, error) {
	return s.spawnClaudeWindow(projectID, taskID, prompt)
}

func (s *Server) timelineBranchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/taskboard/{task_id}/fork", s.handleTimelineBranch("fork"))
	mux.HandleFunc("POST /api/taskboard/{task_id}/rollback", s.handleTimelineBranch("rollback"))
}

func (s *Server) handleTimelineBranch(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		taskID := r.PathValue("task_id")
		body := readJSON(r)
		nodeID := strings.TrimSpace(str(body, "node_id"))
		task, timeline, err := s.forkOrRollback(taskID, nodeID, kind)
		if err != nil {
			switch {
			case errors.Is(err, errTaskNotFound):
				fail(w, "task_not_found", http.StatusNotFound)
			case errors.Is(err, errNodeNotFound):
				fail(w, "node_not_found", http.StatusNotFound)
			default:
				fail(w, "internal_error", http.StatusInternalServerError)
			}
			return
		}
		ok(w, map[string]any{"task": s.enrichOne(task), "timeline": timeline})
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

func branchTitle(title, kind string) string {
	suffix := "（分叉）"
	if kind == "rollback" {
		suffix = "（回滚）"
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "任务"
	}
	return clipRunes(title, 120-len([]rune(suffix))) + suffix
}

func branchDetail(srcTitle, goal string, selected []model.TaskTimelineNode) string {
	detail := "来源任务：" + clipRunes(srcTitle, 200)
	if g := strings.TrimSpace(goal); g != "" {
		detail += "\n原目标：" + clipRunes(g, 300)
	}
	titles := make([]string, 0, len(selected))
	for _, n := range selected {
		t := strings.TrimSpace(n.Title)
		if t == "" {
			t = n.Kind
		}
		titles = append(titles, t)
	}
	if len(titles) > 0 {
		detail += "\n截至节点：" + clipRunes(strings.Join(titles, "、"), 500)
	}
	return detail
}

func gitShortHead(cwd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", cwd, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (s *Server) buildBranchPrompt(task model.AgentTask, nodes []model.TaskTimelineNode, kind string) string {
	label := "分叉"
	if kind == "rollback" {
		label = "回滚"
	}
	goal := strings.TrimSpace(task.Goal)
	if goal == "" {
		goal = strings.TrimSpace(task.Title)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "这是从 shelldeck 任务时间线创建的%s分支，原任务目标：%s。\n\n", label, goal)
	b.WriteString("以下为截至所选节点的进展：\n")
	if len(nodes) > 30 {
		nodes = nodes[len(nodes)-30:]
	}
	if len(nodes) == 0 {
		b.WriteString("（无时间线节点）\n")
	}
	for i, n := range nodes {
		title := strings.TrimSpace(n.Title)
		if title == "" {
			title = n.Kind
		}
		line := fmt.Sprintf("%d. [%s] %s", i+1, n.Kind, title)
		if d := strings.TrimSpace(n.Detail); d != "" {
			d = strings.ReplaceAll(d, "\r\n", "\n")
			d = strings.ReplaceAll(d, "\n", " / ")
			line += "：" + clipRunes(d, 500)
		}
		b.WriteString(line + "\n")
	}
	if task.Cwd != nil && strings.TrimSpace(*task.Cwd) != "" {
		if head := gitShortHead(strings.TrimSpace(*task.Cwd)); head != "" {
			fmt.Fprintf(&b, "\n当前工作区 git HEAD: %s（未自动重置文件）\n", head)
		}
	}
	b.WriteString("\n请在此基础上继续完成目标，不要重复已完成的工作。注意：shelldeck 未自动修改工作区文件；如需恢复代码状态请先检查 git 状态。")
	prompt := b.String()
	if r := []rune(prompt); len(r) > 8000 {
		prompt = string(r[:8000])
	}
	return prompt
}

// forkOrRollback 从任务时间线的某个节点创建分支任务；kind 为 fork 或 rollback。
func (s *Server) forkOrRollback(taskID, nodeID, kind string) (model.AgentTask, []model.TaskTimelineNode, error) {
	orig, err := s.Store.GetAgentTask(taskID)
	if err != nil {
		return model.AgentTask{}, nil, err
	}
	if orig == nil {
		return model.AgentTask{}, nil, errTaskNotFound
	}
	nodes, err := s.Store.ListTaskTimeline(taskID)
	if err != nil {
		return model.AgentTask{}, nil, err
	}
	selected := nodes
	if nodeID != "" {
		idx := -1
		for i, n := range nodes {
			if n.ID == nodeID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return model.AgentTask{}, nil, errNodeNotFound
		}
		selected = nodes[:idx+1]
	} else if len(nodes) > 0 {
		nodeID = nodes[len(nodes)-1].ID
	}
	selectedTitle := ""
	if len(selected) > 0 {
		selectedTitle = selected[len(selected)-1].Title
	}

	projectID := ""
	if orig.ProjectID != nil {
		projectID = *orig.ProjectID
	}
	cwd := ""
	if orig.Cwd != nil {
		cwd = *orig.Cwd
	}
	if projectID == "" || cwd == "" {
		pid, scwd := s.sessionProjectCwd(orig.SessionID)
		if projectID == "" && pid != nil {
			projectID = *pid
		}
		if cwd == "" && scwd != nil {
			cwd = *scwd
		}
	}

	goal := orig.Goal
	if strings.TrimSpace(goal) == "" {
		goal = orig.Title
	}
	created, err := s.Store.CreateAgentTask(model.AgentTask{
		ProjectID:        taskStrPtr(projectID),
		SessionID:        "",
		Agent:            "claude",
		Title:            branchTitle(orig.Title, kind),
		Goal:             goal,
		Status:           "working",
		CurrentActivity:  "正在准备分支会话",
		Cwd:              taskStrPtr(cwd),
		Origin:           kind,
		ForkedFromTaskID: taskStrPtr(taskID),
		ForkedFromNodeID: taskStrPtr(nodeID),
		ForkKind:         kind,
	})
	if err != nil {
		return model.AgentTask{}, nil, err
	}
	newTask := created

	branchNodeTitle := "从时间线分叉"
	if kind == "rollback" {
		branchNodeTitle = "回滚到时间线节点"
	}
	s.addTaskNode(newTask.ID, "branch", branchNodeTitle, branchDetail(orig.Title, orig.Goal, selected), "info", "", "", "")

	prompt := s.buildBranchPrompt(*orig, selected, kind)

	if kind == "rollback" && orig.Status != "done" {
		now := taskNowISO()
		orig.Status = "done"
		orig.FinishedAt = &now
		orig.CurrentActivity = ""
		s.addTaskNode(orig.ID, "rollback", "已回滚到指定节点", selectedTitle, "info", "", "", "")
		s.saveTask(*orig)
	}

	sid, spawnErr := timelineBranchSpawn(s, projectID, newTask.ID, prompt)
	if spawnErr == nil {
		newTask.SessionID = sid
		if projectID != "" {
			newTask.ProjectID = taskStrPtr(projectID)
		}
		newTask.Status = "working"
		newTask.CurrentActivity = "分支会话已启动"
		s.addTaskNode(newTask.ID, "dispatch", "分支 Claude 终端已启动", "", "ok", "", "", "")
	} else {
		newTask.Status = "waiting"
		newTask.CurrentActivity = "分支已创建，等待启动 Claude 终端：" + spawnErr.Error()
		s.addTaskNode(newTask.ID, "dispatch", "分支已创建，未启动终端", spawnErr.Error(), "failed", "", "", "")
	}

	updated, err := s.Store.UpdateAgentTask(newTask)
	if err != nil {
		return model.AgentTask{}, nil, err
	}
	newTask = updated
	s.broadcast(map[string]any{"type": "taskboard", "task_id": newTask.ID})

	timeline, err := s.Store.ListTaskTimeline(newTask.ID)
	if err != nil {
		timeline = []model.TaskTimelineNode{}
	}
	return newTask, timeline, nil
}
