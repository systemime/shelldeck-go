package server

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"shelldeck/internal/agentstate"
	"shelldeck/internal/integrations"
	"shelldeck/internal/model"
)

func (s *Server) agentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/integrations", s.handleListIntegrations)
	mux.HandleFunc("POST /api/integrations/{agent}", s.handleInstallIntegration)
	mux.HandleFunc("DELETE /api/integrations/{agent}", s.handleUninstallIntegration)
	mux.HandleFunc("POST /api/agent-reports", s.handleAgentReport)
	mux.HandleFunc("GET /api/agent-status", s.handleAgentStatus)
	mux.HandleFunc("GET /api/agent-explain/{session_id}", s.handleAgentExplain)
	mux.HandleFunc("POST /api/agent-wait", s.handleAgentWait)
}

func exePath() string {
	if p, err := os.Executable(); err == nil && p != "" {
		return p
	}
	return os.Args[0]
}

func (s *Server) installedAgents() map[string]bool {
	out := map[string]bool{}
	for _, a := range agentCatalog {
		if p, err := lookPath(a.Command); err == nil && p != "" {
			out[a.Key] = true
		}
	}
	return out
}

var lookPath = func(name string) (string, error) {
	return exec.LookPath(name)
}

func (s *Server) handleListIntegrations(w http.ResponseWriter, r *http.Request) {
	installed := s.installedAgents()
	catalog := integrations.Catalog(installed)
	ok(w, map[string]any{"integrations": catalog})
}

func (s *Server) handleInstallIntegration(w http.ResponseWriter, r *http.Request) {
	if !s.isHost(r) {
		fail(w, "host_only", http.StatusForbidden)
		return
	}
	agent := r.PathValue("agent")
	if st, _, _ := integrations.Status(agent); st == "unsupported" {
		fail(w, "unsupported_agent", http.StatusNotFound)
		return
	}
	out, err := integrations.Install(agent, exePath(), s.cfgDir)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "install_failed", "detail": err.Error()})
		return
	}
	status, file, _ := integrations.Status(agent)
	ok(w, map[string]any{"file": out["file"], "agent": agent, "status": status, "path": file})
}

func (s *Server) handleUninstallIntegration(w http.ResponseWriter, r *http.Request) {
	if !s.isHost(r) {
		fail(w, "host_only", http.StatusForbidden)
		return
	}
	agent := r.PathValue("agent")
	if st, _, _ := integrations.Status(agent); st == "unsupported" {
		fail(w, "unsupported_agent", http.StatusNotFound)
		return
	}
	out, err := integrations.Uninstall(agent, exePath(), s.cfgDir)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "uninstall_failed", "detail": err.Error()})
		return
	}
	status, file, _ := integrations.Status(agent)
	ok(w, map[string]any{"file": out["file"], "agent": agent, "status": status, "path": file})
}

// statusFor 计算终端的权威状态并维护 since 时间。
func (s *Server) statusFor(sid string) map[string]any {
	now := time.Now()
	s.mu.Lock()
	live := map[string]*agentstate.Report{}
	list := make([]*agentstate.Report, 0)
	for src, rep := range s.reports[sid] {
		if rep != nil && !rep.Expired(now) {
			live[src] = rep
			list = append(list, rep)
		}
	}
	s.reports[sid] = live
	status := agentstate.Resolve(list, now)
	prev, hasPrev := s.agentStatus[sid]
	since := s.statusSince[sid]
	if !hasPrev || prev["state"] != status.State {
		since = now
		s.statusSince[sid] = now
	}
	out := map[string]any{
		"state":  status.State,
		"source": categoryOf(status.Source),
		"reason": status.BlockedReason,
		"detail": status.Detail,
		"since":  since.UTC().Format(time.RFC3339Nano),
	}
	changed := !hasPrev || prev["state"] != status.State
	if changed {
		s.agentStatus[sid] = out
	}
	kind := s.agentKinds[sid]
	s.mu.Unlock()
	if changed {
		s.notifyStateChanged()
		s.broadcast(map[string]any{"type": "agent_state", "session_id": sid, "state": status.State, "status": out})
		_ = kind
	}
	return out
}

func categoryOf(source string) string {
	if i := strings.IndexByte(source, ':'); i > 0 {
		return source[:i]
	}
	if source == "" {
		return "unknown"
	}
	return source
}

func (s *Server) notifyStateChanged() {
	s.waitMu.Lock()
	close(s.stateChanged)
	s.stateChanged = make(chan struct{})
	s.waitMu.Unlock()
}

func (s *Server) handleAgentReport(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Shelldeck-Report-Token")
	sid := ""
	s.mu.Lock()
	for k, v := range s.reportTokens {
		if token != "" && subtle.ConstantTimeCompare([]byte(v), []byte(token)) == 1 {
			sid = k
			break
		}
	}
	s.mu.Unlock()
	if sid == "" || s.Manager.Get(sid) == nil {
		fail(w, "invalid_report_token", http.StatusForbidden)
		return
	}
	payload := readJSON(r)
	if p := str(payload, "session_id"); p != "" && p != sid {
		fail(w, "session_mismatch", http.StatusForbidden)
		return
	}
	agent := strings.TrimSpace(str(payload, "agent"))
	if agent == "" {
		s.mu.Lock()
		agent = s.agentKinds[sid]
		s.mu.Unlock()
	}
	if agent == "" {
		fail(w, "no_agent_running", http.StatusConflict)
		return
	}
	now := time.Now()
	report, err := agentstate.ParseReport(payload, agent, now)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error()})
		return
	}
	s.mu.Lock()
	s.agentKinds[sid] = agent
	s.mu.Unlock()
	if te, isMap := payload["task_event"].(map[string]any); isMap {
		s.ingestTaskEvent(sid, agent, te, report)
	}
	if report != nil {
		if report.Activity != nil {
			s.captureActivity(sid, agent, report.Activity, report.AgentSessionID)
		}
		if report.Status.State != "" {
			s.mu.Lock()
			if s.reports[sid] == nil {
				s.reports[sid] = map[string]*agentstate.Report{}
			}
			s.reports[sid][report.Source] = report
			s.mu.Unlock()
		}
	}
	status := s.statusFor(sid)
	if report != nil && report.AgentSessionID != "" {
		resumeJSON, _ := json.Marshal(report.ResumeArgv)
		native := report.AgentSessionID
		resume := string(resumeJSON)
		_ = s.Store.UpsertAgentSession(model.AgentSession{
			SessionID: sid, Agent: agent, Source: report.Source, NativeSessionID: &native,
			ResumeArgvJSON: &resume, LastState: status["state"].(string), LastSeenAt: now.UTC().Format(time.RFC3339),
		})
	}
	ok(w, map[string]any{"status": status})
}

// captureActivity 将钩子上报的工具活动写入项目上下文（只记录命令/文件，不含输出与内容）。
func (s *Server) captureActivity(sid, agent string, activity map[string]any, nativeSession string) {
	sess, err := s.Store.GetSession(sid)
	if err != nil || sess == nil {
		return
	}
	project := s.contextProjectForSession(sess)
	if project == nil {
		return
	}
	if cmd := str(activity, "command"); cmd != "" {
		okFlag := true
		if b, exists := activity["ok"].(bool); exists {
			okFlag = b
		}
		typ := "COMMAND"
		if !okFlag {
			typ = "ERROR"
		}
		_ = s.Ctx.RecordEvent(*project, typ, map[string]any{"command": cmd, "ok": okFlag}, agent, "<"+sid+">", 1)
	} else if file := str(activity, "file"); file != "" {
		change := str(activity, "change")
		typ := "FILE_EDIT"
		if change == "write" {
			typ = "FILE_CREATE"
		}
		_ = s.Ctx.RecordEvent(*project, typ, map[string]any{"file": file}, agent, "<"+sid+">", 1)
	}
}

func (s *Server) handleAgentStatus(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("target")
	now := time.Now()
	s.mu.Lock()
	sids := make([]string, 0, len(s.reports))
	for sid := range s.reports {
		sids = append(sids, sid)
	}
	s.mu.Unlock()
	rows := []map[string]any{}
	for _, sid := range sids {
		if target != "" && sid != target {
			continue
		}
		status := s.statusFor(sid)
		_ = now
		s.mu.Lock()
		agent := s.agentKinds[sid]
		s.mu.Unlock()
		row := map[string]any{"session_id": sid, "agent": agent}
		for k, v := range status {
			row[k] = v
		}
		rows = append(rows, row)
	}
	ok(w, map[string]any{"agents": rows})
}

func (s *Server) handleAgentExplain(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("session_id")
	now := time.Now()
	status := s.statusFor(sid)
	s.mu.Lock()
	reps := s.reports[sid]
	rows := []map[string]any{}
	for src, rep := range reps {
		row := map[string]any{
			"source": src, "state": rep.Status.State, "reason": rep.Status.BlockedReason,
			"age_s":        round1(now.Sub(rep.ReportedAt).Seconds()),
			"expires_in_s": round1(rep.ExpiresAt.Sub(now).Seconds()), "expired": rep.Expired(now),
		}
		rows = append(rows, row)
	}
	s.mu.Unlock()
	ok(w, map[string]any{"session_id": sid, "state": status["state"], "reports": rows, "status": status})
}

func round1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

// handleAgentWait 等待终端状态变化或进入指定状态；超时返回当前状态。
func (s *Server) handleAgentWait(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	sid := str(m, "session_id")
	if sid == "" {
		sid = str(m, "target")
	}
	timeout := 10.0
	if v, exists := m["timeout"]; exists {
		if f, okk := v.(float64); okk && f > 0 {
			timeout = f
		}
	}
	if timeout > 120 {
		timeout = 120
	}
	want := map[string]bool{}
	switch v := m["states"].(type) {
	case []any:
		for _, x := range v {
			if sx, ok := x.(string); ok && sx != "" {
				want[sx] = true
			}
		}
	case string:
		if v != "" {
			want[v] = true
		}
	}
	deadline := time.Now().Add(time.Duration(timeout * float64(time.Second)))
	for {
		cur := s.statusFor(sid)
		if len(want) == 0 {
			returnWait := s.waitForChange(deadline)
			if !returnWait {
				cur = s.statusFor(sid)
				ok(w, map[string]any{"status": cur, "timed_out": true})
				return
			}
			continue
		}
		if st, _ := cur["state"].(string); want[st] {
			ok(w, map[string]any{"status": cur})
			return
		}
		if !s.waitForChange(deadline) {
			ok(w, map[string]any{"status": cur, "timed_out": true})
			return
		}
	}
}

func (s *Server) waitForChange(deadline time.Time) bool {
	s.waitMu.Lock()
	ch := s.stateChanged
	s.waitMu.Unlock()
	remain := time.Until(deadline)
	if remain <= 0 {
		return false
	}
	timer := time.NewTimer(remain)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}
