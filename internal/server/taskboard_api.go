package server

import (
	"net/http"
	"strings"

	"shelldeck/internal/model"
)

func (s *Server) taskboardRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/taskboard", s.handleListTaskboard)
	mux.HandleFunc("GET /api/taskboard/{task_id}", s.handleGetTaskboard)
	mux.HandleFunc("PATCH /api/taskboard/{task_id}", s.handleUpdateTaskboard)
	mux.HandleFunc("POST /api/taskboard", s.handleCreateTaskboard)
	mux.HandleFunc("DELETE /api/taskboard/{task_id}", s.handleDeleteTaskboard)
	s.timelineBranchRoutes(mux)
}

type taskboardItem struct {
	model.AgentTask
	SessionName string `json:"session_name"`
	SessionNick string `json:"session_nick"`
	ProjectName string `json:"project_name"`
	Alive       bool   `json:"alive"`
	ChildCount  int    `json:"child_count"`
}

func (s *Server) enrichTasks(tasks []model.AgentTask) []taskboardItem {
	sessions, _ := s.Store.ListSessions("")
	projects, _ := s.Store.ListProjects()
	sessByID := make(map[string]model.Session, len(sessions))
	for _, sess := range sessions {
		sessByID[sess.ID] = sess
	}
	projByID := make(map[string]model.Project, len(projects))
	for _, p := range projects {
		projByID[p.ID] = p
	}
	childCounts, _ := s.Store.AgentTaskChildCounts()
	out := make([]taskboardItem, 0, len(tasks))
	for _, t := range tasks {
		name, nick, projName := t.SessionID, "", ""
		sess, hasSess := sessByID[t.SessionID]
		if hasSess {
			nick = sess.Nick
			if sess.Name != nil && *sess.Name != "" {
				name = *sess.Name
			} else if nick != "" {
				name = nick
			} else {
				name = sess.ID
			}
		}
		if t.ProjectID != nil {
			if p, ok := projByID[*t.ProjectID]; ok {
				projName = p.Name
			}
		} else if hasSess {
			if p, ok := projByID[sess.ProjectID]; ok {
				projName = p.Name
			}
		}
		alive := false
		if s.Manager != nil && s.Manager.Get(t.SessionID) != nil && s.Manager.Alive(t.SessionID) {
			alive = true
		}
		out = append(out, taskboardItem{
			AgentTask:   t,
			SessionName: name,
			SessionNick: nick,
			ProjectName: projName,
			Alive:       alive,
			ChildCount:  childCounts[t.ID],
		})
	}
	return out
}

func (s *Server) enrichOne(t model.AgentTask) taskboardItem {
	return s.enrichTasks([]model.AgentTask{t})[0]
}

func (s *Server) handleListTaskboard(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.Store.ListAgentTasks(0)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	items := s.enrichTasks(tasks)
	summary := map[string]int{"working": 0, "waiting": 0, "done": 0, "total": len(tasks), "sessions": 0}
	sids := map[string]bool{}
	for _, t := range tasks {
		switch t.Status {
		case "working", "waiting", "done":
			summary[t.Status]++
		}
		sids[t.SessionID] = true
	}
	summary["sessions"] = len(sids)
	ok(w, map[string]any{"tasks": items, "summary": summary})
}

func (s *Server) handleGetTaskboard(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("task_id")
	t, err := s.Store.GetAgentTask(id)
	if err != nil || t == nil {
		fail(w, "task_not_found", http.StatusNotFound)
		return
	}
	nodes, err := s.Store.ListTaskTimeline(id)
	if err != nil {
		nodes = nil
	}
	if nodes == nil {
		nodes = []model.TaskTimelineNode{}
	}
	children, err := s.Store.ListChildAgentTasks(id)
	if err != nil {
		children = nil
	}
	ok(w, map[string]any{"task": s.enrichOne(*t), "timeline": nodes, "children": s.enrichTasks(children)})
}

func (s *Server) handleUpdateTaskboard(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("task_id")
	t, err := s.Store.GetAgentTask(id)
	if err != nil || t == nil {
		fail(w, "task_not_found", http.StatusNotFound)
		return
	}
	body := readJSON(r)
	if v, exists := body["title"]; exists {
		if s0, isStr := v.(string); isStr && strings.TrimSpace(s0) != "" {
			t.Title = strings.TrimSpace(s0)
		}
	}
	if v, exists := body["note"]; exists {
		if s0, isStr := v.(string); isStr {
			t.Note = s0
		}
	}
	newStatus := ""
	if v, exists := body["status"]; exists {
		if s0, isStr := v.(string); isStr {
			newStatus = strings.TrimSpace(s0)
		}
	}
	if newStatus != "" {
		if newStatus != "working" && newStatus != "waiting" && newStatus != "done" {
			fail(w, "invalid_status", http.StatusBadRequest)
			return
		}
		if newStatus == "done" {
			if t.Status != "done" {
				now := taskNowISO()
				t.FinishedAt = &now
			}
		} else if newStatus == "working" {
			t.FinishedAt = nil
		}
		t.Status = newStatus
	}
	t.UpdatedAt = taskNowISO()
	updated, err := s.Store.UpdateAgentTask(*t)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	s.broadcast(map[string]any{"type": "taskboard", "task_id": updated.ID})
	ok(w, map[string]any{"task": s.enrichOne(updated)})
}

func (s *Server) handleCreateTaskboard(w http.ResponseWriter, r *http.Request) {
	body := readJSON(r)
	sid := strings.TrimSpace(str(body, "session_id"))
	title := strings.TrimSpace(str(body, "title"))
	if sid == "" {
		fail(w, "session_id_required", http.StatusBadRequest)
		return
	}
	if title == "" {
		fail(w, "title_required", http.StatusBadRequest)
		return
	}
	sess, err := s.Store.GetSession(sid)
	if err != nil || sess == nil {
		fail(w, "session_not_found", http.StatusNotFound)
		return
	}
	var pid *string
	if sess.ProjectID != "" {
		v := sess.ProjectID
		pid = &v
	}
	goal := str(body, "goal")
	created, err := s.Store.CreateAgentTask(model.AgentTask{
		SessionID:       sid,
		ProjectID:       pid,
		Title:           title,
		Goal:            goal,
		Status:          "working",
		Origin:          "manual",
		Note:            str(body, "note"),
		CurrentActivity: "正在处理用户请求",
		Cwd:             taskStrPtr(sess.Cwd),
	})
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	s.addTaskNode(created.ID, "goal", "任务目标", goal, "info", "", "", "")
	updated, err := s.Store.UpdateAgentTask(created)
	if err != nil {
		updated = created
	}
	s.broadcast(map[string]any{"type": "taskboard", "task_id": updated.ID})
	s.maybePlanTask(updated, goal)
	ok(w, map[string]any{"task": s.enrichOne(updated)})
}

func (s *Server) handleDeleteTaskboard(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("task_id")
	t, err := s.Store.GetAgentTask(id)
	if err != nil || t == nil {
		fail(w, "task_not_found", http.StatusNotFound)
		return
	}
	if err := s.Store.DeleteAgentTask(id); err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	s.broadcast(map[string]any{"type": "taskboard", "task_id": id})
	ok(w, map[string]any{"ok": true})
}
