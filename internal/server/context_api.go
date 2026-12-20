package server

import (
	"net/http"
	"strconv"
	"strings"

	ctxstore "shelldeck/internal/context"
	"shelldeck/internal/model"
)

func (s *Server) contextRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/context", s.handleGetContext)
	mux.HandleFunc("POST /api/context/init", s.handleContextInit)
	mux.HandleFunc("GET /api/context/projects", s.handleContextProjects)
	mux.HandleFunc("GET /api/context/memory", s.handleGetMemory)
	mux.HandleFunc("POST /api/context/memory", s.handleAddMemory)
	mux.HandleFunc("POST /api/context/decisions", s.handleAddDecision)
	mux.HandleFunc("POST /api/context/state", s.handleSaveState)
	mux.HandleFunc("GET /api/context/recall", s.handleContextRecall)
	mux.HandleFunc("GET /api/context/recall-agents", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"agents": []any{}, "default": "off"})
	})
	mux.HandleFunc("POST /api/context/knowledge/{knowledge_id}/status", s.handleKnowledgeStatus)
	mux.HandleFunc("POST /api/context/relationships", s.handleAddRelationship)
}

func (s *Server) contextRefs() []ctxstore.ProjectRef {
	projects, _ := s.Store.ListProjects()
	refs := make([]ctxstore.ProjectRef, 0, len(projects))
	for _, p := range projects {
		refs = append(refs, ctxstore.ProjectRef{Path: p.Path, Name: p.Name})
	}
	return refs
}

// contextProject 解析请求指向的上下文项目：project 可为 shelldeck 项目 id/名称、上下文项目名或目录路径；
// 否则使用 session_id 或 cwd。
func (s *Server) contextProject(m map[string]any) (*ctxstore.Project, error) {
	name := strings.TrimSpace(str(m, "project"))
	if name != "" {
		projects, _ := s.Store.ListProjects()
		for _, p := range projects {
			if p.ID == name || strings.EqualFold(p.Name, name) {
				proj, err := s.Ctx.ProjectFor(p.Path, s.contextRefs())
				return &proj, err
			}
		}
		if all, err := s.Ctx.ListProjects(); err == nil {
			for _, p := range all {
				if strings.EqualFold(p.Name, name) {
					pp := p
					return &pp, nil
				}
			}
		}
		path := expandHome(name)
		if dirExists(path) {
			proj, err := s.Ctx.ProjectFor(path, s.contextRefs())
			return &proj, err
		}
		return nil, nil
	}
	if sid := str(m, "session_id"); sid != "" {
		if sess, err := s.Store.GetSession(sid); err == nil && sess != nil {
			cwd := sess.Cwd
			if cwd == "" {
				if p, _ := s.Store.GetProject(sess.ProjectID); p != nil {
					cwd = p.Path
				}
			}
			if cwd != "" {
				proj, err := s.Ctx.ProjectFor(cwd, s.contextRefs())
				return &proj, err
			}
		}
	}
	if cwd := strings.TrimSpace(str(m, "cwd")); cwd != "" {
		proj, err := s.Ctx.ProjectFor(expandHome(cwd), s.contextRefs())
		return &proj, err
	}
	return nil, nil
}

func (s *Server) contextFailure(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not_found"):
		fail(w, msg, http.StatusNotFound)
	case strings.HasPrefix(msg, "invalid_") || strings.Contains(msg, "required") || strings.Contains(msg, "relation"):
		fail(w, msg)
	default:
		fail(w, "context_unavailable", http.StatusServiceUnavailable)
	}
}

func (s *Server) projectLater(p ctxstore.Project) {
	go func() {
		_ = s.Ctx.ProjectFiles(p)
	}()
}

func (s *Server) contextProjectForSession(sess *model.Session) *ctxstore.Project {
	if sess == nil {
		return nil
	}
	cwd := sess.Cwd
	if cwd == "" {
		if p, _ := s.Store.GetProject(sess.ProjectID); p != nil {
			cwd = p.Path
		}
	}
	if cwd == "" {
		return nil
	}
	proj, err := s.Ctx.ProjectFor(cwd, s.contextRefs())
	if err != nil {
		return nil
	}
	return &proj
}

func queryMap(r *http.Request) map[string]any {
	out := map[string]any{}
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out
}

func (s *Server) agentForPayload(m map[string]any) string {
	if sid := str(m, "session_id"); sid != "" {
		s.mu.Lock()
		agent := s.agentKinds[sid]
		s.mu.Unlock()
		if agent != "" {
			return agent
		}
	}
	a := strings.TrimSpace(str(m, "agent"))
	if len(a) > 40 {
		a = a[:40]
	}
	return a
}

func (s *Server) handleGetContext(w http.ResponseWriter, r *http.Request) {
	params := queryMap(r)
	p, err := s.contextProject(params)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	var handoff map[string]any
	if sid := str(params, "session_id"); sid != "" {
		if hs, err := s.Store.ListHandoffs(""); err == nil {
			for i := range hs {
				h := hs[i]
				if h.Status == "open" && h.ToSid != nil && *h.ToSid == sid {
					handoff = handoffMap(h)
					break
				}
			}
		}
	}
	res, err := s.Ctx.ProjectContext(*p, str(params, "q"), handoff)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	ok(w, res)
}

func handoffMap(h model.Handoff) map[string]any {
	return map[string]any{
		"id": h.ID, "project_id": h.ProjectID, "from_sid": h.FromSid, "from_nick": h.FromNick,
		"to_sid": h.ToSid, "to_nick": h.ToNick, "agent": h.Agent, "model": h.Model,
		"task": h.Task, "status": h.Status, "result": h.Result, "created_at": h.CreatedAt, "updated_at": h.UpdatedAt,
	}
}

func (s *Server) handleContextInit(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	path := expandHome(strings.TrimSpace(str(m, "path")))
	if path == "" || !dirExists(path) {
		fail(w, "not_a_directory")
		return
	}
	added := false
	if projects, err := s.Store.ListProjects(); err == nil {
		found := false
		for _, p := range projects {
			if strings.EqualFold(p.Path, path) {
				found = true
				break
			}
		}
		added = !found
	}
	if added && boolVal(m, "add_project", true) {
		_, _ = s.Store.EnsureProject(path)
	}
	p, err := s.Ctx.ProjectFor(path, s.contextRefs())
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if task := strings.TrimSpace(str(m, "task")); task != "" {
		_, _ = s.Ctx.SaveState(p, ctxstore.StateInput{Task: &task})
	}
	_ = s.Ctx.ProjectFiles(p)
	res, err := s.Ctx.ProjectContext(p, "", nil)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	res["added"] = added && boolVal(m, "add_project", true)
	ok(w, res)
}

func (s *Server) handleContextProjects(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Ctx.ListProjects()
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	ok(w, map[string]any{"projects": rows})
}

func (s *Server) handleGetMemory(w http.ResponseWriter, r *http.Request) {
	p, err := s.contextProject(queryMap(r))
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	mem, _ := s.Ctx.Memory(*p, 100)
	dec, _ := s.Ctx.Decisions(*p, 50)
	ok(w, map[string]any{"project": p.Name, "memory": mem, "decisions": dec})
}

func (s *Server) handleAddMemory(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	p, err := s.contextProject(m)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	files := []string{}
	if arr, okk := m["files"].([]any); okk {
		for i, v := range arr {
			if i >= 20 {
				break
			}
			files = append(files, toStringVal(v))
		}
	}
	kind := "remember"
	typ := str(m, "type")
	if str(m, "kind") == "discover" {
		kind = "discover"
		if typ == "" {
			typ = "discovery"
		}
	}
	if typ == "" {
		typ = "note"
	}
	sid := str(m, "session_id")
	opts := ctxstore.MemoryOpts{
		Kind: kind, Type: typ, Topic: str(m, "topic"), Title: str(m, "title"),
		Files: files, Agent: s.agentForPayload(m), SessionID: sid, Scope: str(m, "scope"),
	}
	k, err := s.Ctx.RecordMemory(*p, str(m, "text"), opts)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	s.projectLater(*p)
	ok(w, k)
}

func toStringVal(v any) string {
	if v == nil {
		return ""
	}
	if s, okk := v.(string); okk {
		return s
	}
	return ""
}

func (s *Server) handleAddDecision(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	p, err := s.contextProject(m)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	d, err := s.Ctx.RecordDecision(*p, str(m, "title"), str(m, "decision"), str(m, "reason"), str(m, "alternatives"), str(m, "consequence"), s.agentForPayload(m))
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	s.projectLater(*p)
	ok(w, d)
}

func (s *Server) handleSaveState(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	p, err := s.contextProject(m)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	var in ctxstore.StateInput
	ptrField := func(key string) *string {
		v, has := m[key]
		if !has || v == nil {
			return nil
		}
		sv := toStringVal(v)
		return &sv
	}
	in.Task = ptrField("task")
	in.Objective = ptrField("objective")
	in.Plan = ptrField("plan")
	in.Status = ptrField("status")
	in.Step = ptrField("step")
	in.NextAction = ptrField("next_action")
	in.LastError = ptrField("last_error")
	in.Tests = ptrField("tests")
	in.Git = true
	if ag := s.agentForPayload(m); ag != "" {
		in.Agent = &ag
	}
	if sid := str(m, "session_id"); sid != "" {
		in.SessionID = &sid
	}
	out, err := s.Ctx.SaveState(*p, in)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	s.projectLater(*p)
	ok(w, out)
}

func (s *Server) handleContextRecall(w http.ResponseWriter, r *http.Request) {
	params := queryMap(r)
	q := strings.TrimSpace(str(params, "q"))
	p, err := s.contextProject(params)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if p == nil {
		// 无项目上下文时也可检索全部
		p = nil
	}
	limit := 10
	if l, err := strconv.Atoi(str(params, "limit")); err == nil && l > 0 {
		limit = l
	}
	if limit > 50 {
		limit = 50
	}
	results, err := s.Ctx.Recall(q, p, limit, nil, true)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	ok(w, map[string]any{"results": results, "expanded": []string{}, "agent": nil, "model": nil})
}

func (s *Server) handleKnowledgeStatus(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	status := str(m, "status")
	if status == "" {
		status = "VERIFIED"
	}
	k, err := s.Ctx.SetKnowledgeStatus(r.PathValue("knowledge_id"), status)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	ok(w, k)
}

func (s *Server) handleAddRelationship(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	p, err := s.contextProject(m)
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	target, err := s.contextProject(map[string]any{"project": str(m, "target")})
	if err != nil {
		s.contextFailure(w, err)
		return
	}
	if p == nil || target == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	relation := str(m, "relation")
	if relation == "" {
		relation = "related-to"
	}
	if err := s.Ctx.Relate(*p, relation, *target); err != nil {
		s.contextFailure(w, err)
		return
	}
	ok(w, map[string]any{"source": p.Name, "relation": relation, "target": target.Name})
}
