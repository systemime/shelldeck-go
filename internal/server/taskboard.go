package server

import (
	"regexp"
	"strings"
	"time"

	"shelldeck/internal/agentstate"
	"shelldeck/internal/model"
)

func taskNowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
}

func taskStrPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

var (
	taskTitlePrefixRe = regexp.MustCompile(`^(?:#{1,6}\s*|[-*+]\s+|>\s*|\d+[.)、:：]\s*|\[[ xX]\]\s*)`)
	continuePromptRe  = regexp.MustCompile(`(?i)^(?:请)?(?:继续(?:执行|吧)?|好(?:的|吧)?|可以(?:的)?|确认|同意|行(?:吧)?|是的?|对(?:的)?|嗯+|ok(?:ay)?|yes|y|continue|proceed|go\s*(?:ahead|on)?|sure|next)(?:[吧啊呀哦嗯]+|[!！。.~～?？\s]+)*$`)
)

func taskTitle(prompt string) string {
	prompt = strings.ReplaceAll(prompt, "\r\n", "\n")
	for _, line := range strings.Split(prompt, "\n") {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		for {
			nl := strings.TrimSpace(taskTitlePrefixRe.ReplaceAllString(l, ""))
			if nl == l {
				break
			}
			l = nl
		}
		if l == "" {
			continue
		}
		return clipRunes(l, 80)
	}
	return ""
}

func isContinuePrompt(prompt string) bool {
	return continuePromptRe.MatchString(strings.TrimSpace(prompt))
}

func toolSummary(ev map[string]any) string {
	for _, k := range []string{"command", "file_path", "description"} {
		if v := strings.TrimSpace(str(ev, k)); v != "" {
			return clipRunes(v, 200)
		}
	}
	return ""
}

func parseTodos(v any) (detail string, activity string) {
	var items []any
	switch list := v.(type) {
	case []any:
		items = list
	case []map[string]any:
		for _, m := range list {
			items = append(items, m)
		}
	}
	lines := make([]string, 0, len(items))
	firstInProgress := ""
	firstPending := ""
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		st := strings.TrimSpace(str(m, "status"))
		if st == "" {
			st = "pending"
		}
		content := strings.TrimSpace(str(m, "content"))
		active := strings.TrimSpace(str(m, "activeForm"))
		if content == "" {
			content = active
		}
		lines = append(lines, "- ["+st+"] "+content)
		if st == "in_progress" && firstInProgress == "" {
			if active != "" {
				firstInProgress = active
			} else {
				firstInProgress = content
			}
		}
		if st == "pending" && firstPending == "" {
			if content != "" {
				firstPending = content
			} else {
				firstPending = active
			}
		}
	}
	detail = strings.Join(lines, "\n")
	if firstInProgress != "" {
		activity = firstInProgress
	} else {
		activity = firstPending
	}
	return
}

func (s *Server) sessionProjectCwd(sid string) (*string, *string) {
	sess, err := s.Store.GetSession(sid)
	if err != nil || sess == nil {
		return nil, nil
	}
	var pid, cwd *string
	if sess.ProjectID != "" {
		v := sess.ProjectID
		pid = &v
	}
	if sess.Cwd != "" {
		v := sess.Cwd
		cwd = &v
	}
	return pid, cwd
}

func (s *Server) addTaskNode(taskID, kind, title, detail, status, externalID, subagentID, agentSessionID string) {
	_, _ = s.Store.AddTaskTimelineNode(model.TaskTimelineNode{
		TaskID:         taskID,
		Kind:           kind,
		Title:          title,
		Detail:         detail,
		Status:         status,
		ExternalID:     taskStrPtr(externalID),
		SubagentID:     taskStrPtr(subagentID),
		AgentSessionID: taskStrPtr(agentSessionID),
	})
}

func (s *Server) saveTask(t model.AgentTask) {
	t.UpdatedAt = taskNowISO()
	updated, err := s.Store.UpdateAgentTask(t)
	if err != nil {
		return
	}
	s.broadcast(map[string]any{"type": "taskboard", "task_id": updated.ID})
}

func (s *Server) findNodeByExternal(taskID, ext, kind string) *model.TaskTimelineNode {
	if ext == "" {
		return nil
	}
	nodes, err := s.Store.ListTaskTimeline(taskID)
	if err != nil {
		return nil
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		n := nodes[i]
		if n.ExternalID != nil && *n.ExternalID == ext && (kind == "" || n.Kind == kind) {
			cp := n
			return &cp
		}
	}
	return nil
}

func (s *Server) upsertPlanNode(taskID, externalID, detail, status string) {
	const title = "更新计划"
	if externalID != "" {
		if existing := s.findNodeByExternal(taskID, externalID, "plan"); existing != nil {
			if detail == "" {
				detail = existing.Detail
			}
			_ = s.Store.UpdateTaskTimelineNode(existing.ID, title, detail, status)
			return
		}
	}
	s.addTaskNode(taskID, "plan", title, detail, status, externalID, "", "")
}

func (s *Server) createActiveTask(sid, agent string, ev map[string]any, agentSession, title, goal string, goalNode bool) *model.AgentTask {
	pid, sessCwd := s.sessionProjectCwd(sid)
	cwd := strings.TrimSpace(str(ev, "cwd"))
	if cwd == "" && sessCwd != nil {
		cwd = *sessCwd
	}
	created, err := s.Store.CreateAgentTask(model.AgentTask{
		SessionID:       sid,
		ProjectID:       pid,
		Agent:           agent,
		AgentSessionID:  taskStrPtr(agentSession),
		Title:           title,
		Goal:            goal,
		Status:          "working",
		Origin:          "hook",
		CurrentActivity: "正在处理用户请求",
		Cwd:             taskStrPtr(cwd),
	})
	if err != nil {
		return nil
	}
	if goalNode {
		s.addTaskNode(created.ID, "goal", "任务目标", goal, "info", "", "", agentSession)
	}
	s.maybePlanTask(created, goal)
	return &created
}

func (s *Server) ingestTaskEvent(sid, agent string, ev map[string]any, report *agentstate.Report) {
	if ev == nil {
		return
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	hook := strings.TrimSpace(str(ev, "hook_event_name"))
	if hook == "" {
		return
	}
	agentSession := ""
	if report != nil {
		agentSession = strings.TrimSpace(report.AgentSessionID)
	}

	if hook == "SessionStart" {
		if p, ok := s.takePendingPrompt(sid); ok {
			go s.sendTaskPrompt(sid, p.taskID, p.prompt)
		}
		if agentSession == "" {
			return
		}
		active, err := s.Store.ActiveAgentTask(sid)
		if err != nil || active == nil {
			return
		}
		if active.AgentSessionID != nil && *active.AgentSessionID == agentSession {
			return
		}
		active.AgentSessionID = taskStrPtr(agentSession)
		s.saveTask(*active)
		return
	}

	if hook == "UserPromptSubmit" {
		prompt := strings.TrimSpace(str(ev, "prompt"))
		if prompt == "" {
			return
		}
		if m := taskMarkerRe.FindStringSubmatch(prompt); len(m) == 2 {
			taskID := m[1]
			existing, err := s.Store.GetAgentTask(taskID)
			if err == nil && existing != nil && existing.Status != "done" {
				clean := strings.TrimSpace(taskMarkerRe.ReplaceAllString(prompt, ""))
				existing.SessionID = sid
				if agent != "" {
					existing.Agent = agent
				}
				if existing.AgentSessionID == nil && agentSession != "" {
					existing.AgentSessionID = taskStrPtr(agentSession)
				}
				pid, sessCwd := s.sessionProjectCwd(sid)
				if existing.ProjectID == nil && pid != nil {
					existing.ProjectID = pid
				}
				if existing.Cwd == nil {
					if cwd := strings.TrimSpace(str(ev, "cwd")); cwd != "" {
						existing.Cwd = taskStrPtr(cwd)
					} else if sessCwd != nil {
						existing.Cwd = sessCwd
					}
				}
				existing.Status = "working"
				existing.CurrentActivity = "正在处理用户请求"
				if (existing.Title == "" || existing.Title == "Claude 会话任务") && strings.TrimSpace(existing.Goal) != "" {
					if t := taskTitle(existing.Goal); t != "" {
						existing.Title = t
					}
				}
				s.addTaskNode(existing.ID, "prompt", "任务已进入 Claude 终端", clean, "info", "", "", agentSession)
				s.saveTask(*existing)
				return
			}
			prompt = strings.TrimSpace(taskMarkerRe.ReplaceAllString(prompt, ""))
			if prompt == "" {
				return
			}
		}
		active, err := s.Store.ActiveAgentTask(sid)
		if err != nil {
			active = nil
		}
		if active != nil && isContinuePrompt(prompt) {
			active.Status = "working"
			active.CurrentActivity = "正在处理用户请求"
			if active.AgentSessionID == nil && agentSession != "" {
				active.AgentSessionID = taskStrPtr(agentSession)
			}
			s.addTaskNode(active.ID, "prompt", "用户跟进", prompt, "info", "", "", agentSession)
			s.saveTask(*active)
			return
		}
		if active != nil {
			now := taskNowISO()
			active.Status = "done"
			active.FinishedAt = &now
			active.CurrentActivity = ""
			s.addTaskNode(active.ID, "done", "被新请求替代", "", "ok", "", "", agentSession)
			s.saveTask(*active)
		}
		title := taskTitle(prompt)
		if title == "" {
			title = "Claude 会话任务"
		}
		created := s.createActiveTask(sid, agent, ev, agentSession, title, prompt, true)
		if created != nil {
			s.saveTask(*created)
		}
		return
	}

	if hook == "Stop" {
		active, err := s.Store.ActiveAgentTask(sid)
		if err != nil || active == nil {
			return
		}
		now := taskNowISO()
		active.Status = "done"
		active.FinishedAt = &now
		active.CurrentActivity = ""
		s.addTaskNode(active.ID, "done", "任务完成", "", "ok", "", "", agentSession)
		s.saveTask(*active)
		return
	}

	if hook == "Notification" {
		nt := strings.TrimSpace(str(ev, "notification_type"))
		msg := strings.TrimSpace(str(ev, "message"))
		relevant := nt == "permission_prompt" || nt == "idle_prompt" ||
			strings.Contains(strings.ToLower(msg), "waiting for your input")
		if !relevant {
			return
		}
	}

	switch hook {
	case "PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest",
		"Notification", "SubagentStart", "SubagentStop", "PreCompact":
	default:
		return
	}

	active, err := s.Store.ActiveAgentTask(sid)
	if err != nil {
		active = nil
	}
	if active == nil {
		if last, err := s.Store.LatestAgentTask(sid); err == nil && last != nil && last.Status == "done" {
			return
		}
		prompt := strings.TrimSpace(str(ev, "prompt"))
		title := "Claude 会话任务"
		goal := ""
		goalNode := false
		if prompt != "" {
			if t := taskTitle(prompt); t != "" {
				title = t
			}
			goal = prompt
			goalNode = true
		}
		active = s.createActiveTask(sid, agent, ev, agentSession, title, goal, goalNode)
		if active == nil {
			return
		}
		if prompt == "" {
			active.CurrentActivity = ""
		}
	}
	if agentSession != "" && active.AgentSessionID == nil {
		active.AgentSessionID = taskStrPtr(agentSession)
	}

	switch hook {
	case "PreToolUse":
		tool := strings.TrimSpace(str(ev, "tool_name"))
		if tool == "" {
			tool = "工具"
		}
		toolUseID := strings.TrimSpace(str(ev, "tool_use_id"))
		switch tool {
		case "AskUserQuestion":
			active.Status = "waiting"
			active.CurrentActivity = "等待你的回答"
			s.addTaskNode(active.ID, "waiting", "等待你的回答", "", "info", toolUseID, "", agentSession)
		case "ExitPlanMode":
			active.Status = "waiting"
			active.CurrentActivity = "等待计划批准"
			s.addTaskNode(active.ID, "waiting", "等待计划批准", "", "info", toolUseID, "", agentSession)
		case "TodoWrite":
			active.Status = "working"
			detail, activity := parseTodos(ev["todos"])
			if activity != "" {
				active.CurrentActivity = activity
			} else {
				active.CurrentActivity = "更新计划"
			}
			s.upsertPlanNode(active.ID, toolUseID, detail, "info")
		default:
			active.Status = "working"
			summary := toolSummary(ev)
			act := summary
			if act == "" {
				act = tool
			}
			active.CurrentActivity = "正在执行：" + act
			s.addTaskNode(active.ID, "tool", tool, summary, "running", toolUseID, "", agentSession)
		}
		s.saveTask(*active)

	case "PostToolUse", "PostToolUseFailure":
		status := "ok"
		if hook == "PostToolUseFailure" {
			status = "failed"
		}
		tool := strings.TrimSpace(str(ev, "tool_name"))
		if tool == "" {
			tool = "工具"
		}
		toolUseID := strings.TrimSpace(str(ev, "tool_use_id"))
		summary := toolSummary(ev)
		if active.Status != "done" {
			active.Status = "working"
		}
		if tool == "TodoWrite" {
			detail, _ := parseTodos(ev["todos"])
			s.upsertPlanNode(active.ID, toolUseID, detail, status)
			act := summary
			if act == "" {
				act = "更新计划"
			}
			if status == "failed" {
				active.CurrentActivity = "工具失败：" + act
			} else {
				active.CurrentActivity = "已完成：" + act
			}
		} else {
			if existing := s.findNodeByExternal(active.ID, toolUseID, "tool"); existing != nil {
				title := existing.Title
				if title == "" {
					title = tool
				}
				detail := existing.Detail
				if summary != "" {
					detail = summary
				}
				_ = s.Store.UpdateTaskTimelineNode(existing.ID, title, detail, status)
			} else {
				s.addTaskNode(active.ID, "tool", tool, summary, status, toolUseID, "", agentSession)
			}
			act := summary
			if act == "" {
				act = tool
			}
			if status == "failed" {
				active.CurrentActivity = "工具失败：" + act
			} else {
				active.CurrentActivity = "已完成：" + act
			}
		}
		s.saveTask(*active)

	case "PermissionRequest":
		tool := strings.TrimSpace(str(ev, "tool_name"))
		active.Status = "waiting"
		active.CurrentActivity = "等待权限批准"
		s.addTaskNode(active.ID, "waiting", "等待权限批准", tool, "info", "", "", agentSession)
		s.saveTask(*active)

	case "Notification":
		nt := strings.TrimSpace(str(ev, "notification_type"))
		msg := strings.TrimSpace(str(ev, "message"))
		active.Status = "waiting"
		if nt == "permission_prompt" {
			active.CurrentActivity = "等待权限批准"
			s.addTaskNode(active.ID, "waiting", "等待权限批准", msg, "info", "", "", agentSession)
		} else {
			active.CurrentActivity = "等待你的输入"
			s.addTaskNode(active.ID, "waiting", "等待你的输入", msg, "info", "", "", agentSession)
		}
		s.saveTask(*active)

	case "SubagentStart":
		agentID := strings.TrimSpace(str(ev, "agent_id"))
		agentType := strings.TrimSpace(str(ev, "agent_type"))
		label := agentType
		if label == "" {
			label = agentID
		}
		if label == "" {
			label = "子代理"
		}
		active.CurrentActivity = "子代理运行中：" + label
		s.addTaskNode(active.ID, "subagent", "子代理启动："+label, "", "running", agentID, agentID, agentSession)
		s.saveTask(*active)

	case "SubagentStop":
		agentID := strings.TrimSpace(str(ev, "agent_id"))
		if existing := s.findNodeByExternal(active.ID, agentID, "subagent"); existing != nil {
			_ = s.Store.UpdateTaskTimelineNode(existing.ID, existing.Title, existing.Detail, "ok")
		} else {
			s.addTaskNode(active.ID, "subagent", "子代理完成", "", "ok", agentID, agentID, agentSession)
		}
		active.CurrentActivity = "子代理已完成"
		s.saveTask(*active)

	case "PreCompact":
		s.addTaskNode(active.ID, "compact", "压缩会话上下文", "", "info", "", "", agentSession)
		s.saveTask(*active)
	}
}
