package server

import (
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"shelldeck/internal/integrations"
	"shelldeck/internal/model"
)

var (
	hostRe  = regexp.MustCompile(`^[A-Za-z0-9._:\-\[\]]{1,253}$`)
	userRe  = regexp.MustCompile(`^[A-Za-z0-9._\-\\@]{0,64}$`)
	identRe = regexp.MustCompile(`^[A-Za-z0-9 ./_~:\\-]{0,500}$`)
)

func (s *Server) miscRoutes(mux *http.ServeMux) {
	// 远程机
	mux.HandleFunc("GET /api/remotes", s.handleListRemotes)
	mux.HandleFunc("POST /api/remotes", s.handleSaveRemote)
	mux.HandleFunc("PUT /api/remotes/{remote_id}", s.handleUpdateRemote)
	mux.HandleFunc("DELETE /api/remotes/{remote_id}", s.handleDeleteRemote)
	mux.HandleFunc("POST /api/remotes/test", s.handleTestRemote)
	mux.HandleFunc("POST /api/remotes/{remote_id}/connect", s.handleConnectRemote)

	// AI Agent
	s.agentRoutes(mux)
	mux.HandleFunc("GET /api/agents", s.handleAgents)
	mux.HandleFunc("GET /api/agent-sessions", func(w http.ResponseWriter, r *http.Request) {
		rows, _ := s.Store.ListAgentSessions()
		if rows == nil {
			rows = []model.AgentSession{}
		}
		ok(w, map[string]any{"sessions": rows})
	})
	mux.HandleFunc("GET /api/agent-commands/{agent}", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"commands": []any{}})
	})
	mux.HandleFunc("POST /api/sessions/{session_id}/agent-command", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "unsupported_agent", http.StatusNotImplemented)
	})
	mux.HandleFunc("POST /api/sessions/{session_id}/extract", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "no_agent", http.StatusConflict)
	})
	mux.HandleFunc("POST /api/agent-prompt", func(w http.ResponseWriter, r *http.Request) {
		m := readJSON(r)
		sid, text := str(m, "session_id"), str(m, "text")
		if sid == "" || text == "" {
			fail(w, "text_required")
			return
		}
		if s.Manager.Get(sid) == nil {
			fail(w, "not_running", http.StatusConflict)
			return
		}
		_ = s.Manager.Write(sid, []byte(text))
		time.Sleep(300 * time.Millisecond)
		_ = s.Manager.Write(sid, []byte("\r"))
		ok(w, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("POST /api/agent-start", func(w http.ResponseWriter, r *http.Request) {
		m := readJSON(r)
		agent := str(m, "agent")
		projectID := str(m, "project_id")
		p, err := s.Store.GetProject(projectID)
		if err != nil || p == nil {
			fail(w, "project_not_found", http.StatusNotFound)
			return
		}
		label := agentLabel(agent)
		name := label
		sess, err := s.Store.AddSession(p.ID, p.Path, "", &name, nil)
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		if err := s.attachSession(sess, 120, 30); err == nil {
			modelFlag := str(m, "model")
			parts := []string{agent}
			if modelFlag != "" {
				parts = append(parts, "--model", modelFlag)
			}
			// Claude Code 等支持运行级钩子的 Agent：追加 --settings 等参数
			for _, fl := range integrations.RunFlags(agent, exePath(), s.cfgDir) {
				if strings.ContainsAny(fl, " \t") {
					fl = `"` + fl + `"`
				}
				parts = append(parts, fl)
			}
			cmd := strings.Join(parts, " ")
			s.mu.Lock()
			s.agentKinds[sess.ID] = agent
			s.mu.Unlock()
			go func() {
				time.Sleep(900 * time.Millisecond)
				_ = s.Manager.Write(sess.ID, []byte(cmd+"\r"))
			}()
		}
		out := sessionJSON(sess)
		out["project_path"] = p.Path
		ok(w, map[string]any{"session": out})
	})
	mux.HandleFunc("POST /api/spawn", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "not_supported", http.StatusNotImplemented)
	})
	mux.HandleFunc("POST /api/ask", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "no_answer")
	})
	mux.HandleFunc("GET /api/skills", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"skills": []any{}})
	})
	mux.HandleFunc("POST /api/skills", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"results": []any{}})
	})
	mux.HandleFunc("GET /api/plugins", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"plugins": []any{}, "commands": []any{}})
	})
	mux.HandleFunc("POST /api/plugins/run", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "no_plugins")
	})
	mux.HandleFunc("POST /api/plugins/{name}", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "unknown_plugin", http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if f, okk := w.(http.Flusher); okk {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /api/sessions/{session_id}/resume", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "no_resume", http.StatusConflict)
	})
	mux.HandleFunc("POST /api/push", func(w http.ResponseWriter, r *http.Request) { ok(w, map[string]any{"status": "ok"}) })
	mux.HandleFunc("DELETE /api/push", func(w http.ResponseWriter, r *http.Request) { ok(w, map[string]any{"status": "ok"}) })

	s.contextRoutes(mux)

	// 交接
	mux.HandleFunc("GET /api/handoffs", s.handleListHandoffs)
	mux.HandleFunc("POST /api/handoffs", s.handleAddHandoff)
	mux.HandleFunc("POST /api/handoffs/{handoff_id}/done", s.handleDoneHandoff)
}

// ---------------------------------------------------------------- 远程机

func (s *Server) handleListRemotes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListRemotes()
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if rows == nil {
		rows = []model.Remote{}
	}
	ok(w, map[string]any{"remotes": rows, "clients": map[string]string{}})
}

func validateRemote(m map[string]any) (model.Remote, string) {
	name := strings.TrimSpace(str(m, "name"))
	kind := strings.TrimSpace(str(m, "kind"))
	if kind == "" {
		kind = "ssh"
	}
	host := strings.TrimSpace(str(m, "host"))
	user := strings.TrimSpace(str(m, "user"))
	identity := strings.TrimSpace(str(m, "identity"))
	projectID := str(m, "project_id")
	if name == "" || host == "" {
		return model.Remote{}, "name_and_host_required"
	}
	if kind != "ssh" && kind != "rdp" {
		return model.Remote{}, "invalid_kind"
	}
	if !hostRe.MatchString(host) || strings.HasPrefix(host, "-") {
		return model.Remote{}, "invalid_host"
	}
	if !userRe.MatchString(user) || strings.HasPrefix(user, "-") {
		return model.Remote{}, "invalid_user"
	}
	if identity != "" && (!identRe.MatchString(identity) || strings.HasPrefix(identity, "-")) {
		return model.Remote{}, "invalid_identity"
	}
	var port *int
	if v, has := m["port"]; has && v != nil && fmt.Sprintf("%v", v) != "" {
		n := intVal(m, "port", 0)
		if n < 1 || n > 65535 {
			return model.Remote{}, "invalid_port"
		}
		port = &n
	}
	var pid *string
	if projectID != "" {
		pid = &projectID
	}
	return model.Remote{Name: name, Kind: kind, Host: host, User: user, Port: port, Identity: identity, ProjectID: pid}, ""
}

func (s *Server) handleSaveRemote(w http.ResponseWriter, r *http.Request) {
	rem, problem := validateRemote(readJSON(r))
	if problem != "" {
		fail(w, problem)
		return
	}
	saved, err := s.Store.AddRemote(rem)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if saved.Kind == "ssh" {
		if root, err := s.Store.EnsureRemoteProject(saved.ID, "/", saved.Name); err == nil {
			m := remoteJSON(saved)
			m["project_id_root"] = root.ID
			ok(w, m)
			return
		}
	}
	ok(w, remoteJSON(saved))
}

func remoteJSON(r model.Remote) map[string]any {
	return map[string]any{
		"id": r.ID, "name": r.Name, "kind": r.Kind, "host": r.Host, "user": r.User,
		"port": r.Port, "identity": r.Identity, "project_id": r.ProjectID,
		"created_at": r.CreatedAt, "last_used_at": r.LastUsedAt,
	}
}

func (s *Server) handleUpdateRemote(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("remote_id")
	if old, err := s.Store.GetRemote(id); err != nil || old == nil {
		fail(w, "remote_not_found", http.StatusNotFound)
		return
	}
	rem, problem := validateRemote(readJSON(r))
	if problem != "" {
		fail(w, problem)
		return
	}
	updated, err := s.Store.UpdateRemote(id, rem)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	ok(w, remoteJSON(updated))
}

func (s *Server) handleDeleteRemote(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("remote_id")
	if old, err := s.Store.GetRemote(id); err != nil || old == nil {
		fail(w, "remote_not_found", http.StatusNotFound)
		return
	}
	projects, _ := s.Store.ListProjects()
	for _, p := range projects {
		if p.RemoteID != nil && *p.RemoteID == id {
			sessions, _ := s.Store.ListSessions(p.ID)
			for _, sess := range sessions {
				s.endSession(sess.ID)
			}
			_ = s.Store.DeleteProject(p.ID)
		}
	}
	_ = s.Store.DeleteRemoteProjects(id)
	_ = s.Store.DeleteRemote(id)
	ok(w, map[string]any{"status": "ok"})
}

func (s *Server) handleTestRemote(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	m["kind"] = "ssh"
	rem, problem := validateRemote(m)
	if problem != "" {
		fail(w, problem)
		return
	}
	port := 22
	if rem.Port != nil {
		port = *rem.Port
	}
	addr := net.JoinHostPort(rem.Host, fmt.Sprintf("%d", port))
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		ok(w, map[string]any{"ok": false, "step": "network", "message": "无法连接 " + addr + "：" + err.Error()})
		return
	}
	_ = conn.Close()
	ok(w, map[string]any{"ok": true, "step": "done", "message": "网络可达 " + addr + "（SSH 登录将在终端中进行）"})
}

func sshLine(rem model.Remote, folder string) string {
	parts := []string{"ssh"}
	if rem.Port != nil && *rem.Port != 0 {
		parts = append(parts, "-p", fmt.Sprintf("%d", *rem.Port))
	}
	if rem.Identity != "" {
		parts = append(parts, "-i", rem.Identity)
	}
	target := rem.Host
	if rem.User != "" {
		target = rem.User + "@" + rem.Host
	}
	if strings.ContainsAny(rem.User, `\\ `) {
		target = "'" + rem.User + "'@" + rem.Host
	}
	parts = append(parts, target)
	if folder != "" && folder != "/" {
		parts = append(parts, "-t", fmt.Sprintf("'cd %s && exec $SHELL -l'", strings.ReplaceAll(folder, "'", `'\''`)))
	}
	return strings.Join(parts, " ")
}

func (s *Server) handleConnectRemote(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("remote_id")
	rem, err := s.Store.GetRemote(id)
	if err != nil || rem == nil {
		fail(w, "remote_not_found", http.StatusNotFound)
		return
	}
	if rem.Kind == "rdp" {
		if !s.isHost(r) {
			fail(w, "host_only", http.StatusForbidden)
			return
		}
		target := rem.Host
		if err := launchTarget(target); err != nil {
			fail(w, "rdp_failed:"+err.Error(), http.StatusConflict)
			return
		}
		ok(w, map[string]any{"kind": "rdp", "command": "rdp " + target})
		return
	}
	projects, _ := s.Store.ListProjects()
	var project *model.Project
	for i := range projects {
		if projects[i].RemoteID != nil && *projects[i].RemoteID == id {
			project = &projects[i]
			break
		}
	}
	if project == nil {
		root, err := s.Store.EnsureRemoteProject(id, "/", rem.Name)
		if err != nil {
			fail(w, "spawn_failed", http.StatusInternalServerError)
			return
		}
		project = &root
	}
	name := rem.Name
	home, _ := userHome()
	sess, err := s.Store.AddSession(project.ID, home, "", &name, nil)
	if err != nil {
		fail(w, "spawn_failed", http.StatusInternalServerError)
		return
	}
	if err := s.attachSession(sess, 120, 30); err != nil {
		fail(w, "spawn_failed", http.StatusInternalServerError)
		return
	}
	line := sshLine(*rem, "/")
	go func() {
		time.Sleep(900 * time.Millisecond)
		_ = s.Manager.Write(sess.ID, []byte(line+"\r"))
	}()
	ok(w, map[string]any{"kind": "ssh", "session": sessionJSON(sess), "project_id": project.ID, "command": line})
}

// ---------------------------------------------------------------- Agent 目录

type agentDef struct {
	Key, Label, Command string
}

var agentCatalog = []agentDef{
	{"claude", "Claude Code", "claude"}, {"codex", "Codex", "codex"}, {"devin", "Devin", "devin"},
	{"gemini", "Gemini CLI", "gemini"}, {"copilot", "Copilot", "copilot"}, {"cursor", "Cursor Agent", "cursor-agent"},
	{"opencode", "OpenCode", "opencode"}, {"pi", "Pi", "pi"}, {"omp", "OMP", "omp"},
	{"aider", "Aider", "aider"}, {"amp", "Amp", "amp"},
	{"qwen", "Qwen Code", "qwen"}, {"goose", "Goose", "goose"}, {"droid", "Droid", "droid"},
	{"crush", "Crush", "crush"}, {"kiro", "Kiro", "kiro-cli"},
}

func agentLabel(key string) string {
	for _, a := range agentCatalog {
		if a.Key == key {
			return a.Label
		}
	}
	return key
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	agents := make([]map[string]any, 0, len(agentCatalog))
	for _, a := range agentCatalog {
		_, err := exec.LookPath(a.Command)
		agents = append(agents, map[string]any{
			"key": a.Key, "label": a.Label, "command": a.Command, "installed": err == nil,
			"models": []string{}, "default_model": "",
		})
	}
	// 根据统计层探测到的进程树识别正在运行的 Agent
	running := []map[string]any{}
	byID := map[string]sessionWithProject{}
	for _, sp := range s.sessionsWithProject() {
		byID[sp.ID] = sp
	}
	if collected, okk := s.Stats.Collect(s.shellPIDs())["sessions"].(map[string]any); okk {
		for sid, raw := range collected {
			tree, okk := raw.(map[string]any)
			if !okk {
				continue
			}
			ag, okk := tree["agent"].(map[string]any)
			if !okk || ag == nil {
				continue
			}
			sess, exists := byID[sid]
			if !exists {
				continue
			}
			key := str(ag, "key")
			running = append(running, map[string]any{
				"session_id": sid, "name": sess.Name, "nick": sess.Nick, "parent": sess.Parent,
				"project_id": sess.ProjectID, "project": sess.ProjectName, "cwd": sess.Cwd,
				"agent": key, "label": ag["label"], "model": ag["model"], "state": "idle",
				"status": map[string]any{"state": "unknown"}, "resumable": false,
			})
		}
	}
	ok(w, map[string]any{"agents": agents, "running": running, "outside": s.observedExternalAgents(), "devin_sessions": []any{}})
}

// ---------------------------------------------------------------- 交接

func (s *Server) handleListHandoffs(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListHandoffs(r.URL.Query().Get("project_id"))
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if rows == nil {
		rows = []model.Handoff{}
	}
	ok(w, map[string]any{"handoffs": rows})
}

func (s *Server) handleAddHandoff(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	toSid := str(m, "to")
	task := strings.TrimSpace(str(m, "task"))
	if toSid == "" || task == "" {
		fail(w, "to_and_task_required")
		return
	}
	target, err := s.Store.GetSession(toSid)
	if err != nil || target == nil {
		fail(w, "session_not_found", http.StatusNotFound)
		return
	}
	nick := target.Nick
	h, err := s.Store.AddHandoff(model.Handoff{
		ProjectID: target.ProjectID, ToSid: &toSid, ToNick: &nick, Task: task, Status: "open",
	})
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	ok(w, h)
}

func (s *Server) handleDoneHandoff(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("handoff_id")
	m := readJSON(r)
	status := "done"
	result := str(m, "result")
	if boolVal(m, "cancelled", false) {
		status = "cancelled"
	}
	h, err := s.Store.UpdateHandoffStatus(id, status, result)
	if err != nil || h == nil {
		fail(w, "handoff_not_found", http.StatusNotFound)
		return
	}
	s.broadcast(map[string]any{"type": "handoff", "handoff": h})
	ok(w, h)
}
