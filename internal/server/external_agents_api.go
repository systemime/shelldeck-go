package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"shelldeck/internal/integrations"
)

func (s *Server) findExternalPID(pid int) *externalClaudeInfo {
	if pid <= 0 {
		return nil
	}
	for _, a := range s.scanExternalClaude() {
		if a.PID == pid {
			cp := a
			return &cp
		}
	}
	return nil
}

func (s *Server) handleExternalObserve(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	pid := intVal(m, "pid", 0)
	info := s.findExternalPID(pid)
	if info == nil {
		fail(w, "external_not_found", http.StatusNotFound)
		return
	}
	s.setObservedPID(pid, true)
	info.Observed = true
	ok(w, map[string]any{"agent": info})
}

func (s *Server) handleExternalUnobserve(w http.ResponseWriter, r *http.Request) {
	pid, _ := strconv.Atoi(r.PathValue("pid"))
	s.setObservedPID(pid, false)
	ok(w, map[string]any{"status": "ok"})
}

// handleExternalAttach 在 shelldeck 新终端里接入外部 Claude 会话：只接管同一会话的 fork 副本，不杀原进程。
func (s *Server) handleExternalAttach(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	pid := intVal(m, "pid", 0)
	info := s.findExternalPID(pid)
	if info == nil {
		fail(w, "external_not_found", http.StatusNotFound)
		return
	}
	if strings.TrimSpace(info.Cwd) == "" {
		fail(w, "cwd_unavailable", http.StatusConflict)
		return
	}
	project, err := s.Store.EnsureProject(info.Cwd)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	name := "Claude 接入"
	sess, err := s.Store.AddSession(project.ID, project.Path, "", &name, nil)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if err := s.attachSession(sess, 120, 30); err != nil {
		fail(w, "start_failed", http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	s.agentKinds[sess.ID] = "claude"
	s.mu.Unlock()
	parts := []string{"claude"}
	if info.SessionID != "" && claudeSessionRe.MatchString(info.SessionID) {
		parts = append(parts, "--resume", info.SessionID, "--fork-session")
	}
	for _, fl := range integrations.RunFlags("claude", exePath(), s.cfgDir) {
		if strings.ContainsAny(fl, " \t") {
			fl = `"` + fl + `"`
		}
		parts = append(parts, fl)
	}
	cmd := strings.Join(parts, " ")
	sid := sess.ID
	go func() {
		time.Sleep(900 * time.Millisecond)
		if s.Manager.Get(sid) != nil {
			_ = s.Manager.Write(sid, []byte(cmd+"\r"))
		}
	}()
	s.setObservedPID(pid, false)
	ok(w, map[string]any{
		"session":      sessionJSON(sess),
		"project_id":   project.ID,
		"attached_pid": info.PID,
		"forked":       info.SessionID != "",
	})
}
