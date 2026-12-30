package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"shelldeck/internal/model"
	"shelldeck/internal/pty"
	"shelldeck/internal/shells"
)

var cwdReportRe = regexp.MustCompile("\x1b\\]633;P;Cwd=([^\x07\x1b]+)(?:\x07|\x1b\\\\)")

func (s *Server) wsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /ws/alarms", s.handleAlarmsWS)
	mux.HandleFunc("GET /ws/{session_id}", s.handleTerminalWS)
	mux.HandleFunc("POST /api/sessions/{session_id}/input", s.handleSessionInput)
	mux.HandleFunc("GET /api/sessions/{session_id}/screen", s.handleSessionScreen)
}

func (s *Server) wsAuth(w http.ResponseWriter, r *http.Request) (*websocket.Conn, string, bool) {
	_, hash, authed := s.who(r)
	if !authed {
		fail(w, "locked", http.StatusUnauthorized)
		return nil, "", false
	}
	if hash != "" && !s.claim(hash) {
		fail(w, "in_use", http.StatusLocked)
		return nil, "", false
	}
	c, err := s.up.Upgrade(w, r, nil)
	if err != nil {
		return nil, "", false
	}
	c.SetReadLimit(8 << 20)
	// 读超时 + 自动回复 Ping 的 Pong 处理：清理断网/休眠留下的死连接
	_ = c.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(60 * time.Second)) })
	return c, hash, true
}

func (s *Server) handleAlarmsWS(w http.ResponseWriter, r *http.Request) {
	c, hash, good := s.wsAuth(w, r)
	if !good {
		return
	}
	wc := newWSConn(c)
	s.mu.Lock()
	s.alarmSockets[wc] = hash
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.alarmSockets, wc)
		s.mu.Unlock()
		wc.closeNow()
	}()
	// 当前任务提醒快照
	alarms := []map[string]any{}
	if tasks, err := s.Store.DueTaskAlarms(); err == nil {
		for _, t := range tasks {
			alarms = append(alarms, taskJSON(t))
		}
	}
	_ = wc.writeJSON(map[string]any{"type": "alarm_snapshot", "alarms": alarms})
	s.mu.Lock()
	states := make(map[string]map[string]any, len(s.agentStatus))
	for k, v := range s.agentStatus {
		states[k] = v
	}
	s.mu.Unlock()
	for sid, st := range states {
		_ = wc.writeJSON(map[string]any{"type": "agent_state", "session_id": sid, "state": st["state"], "status": st})
	}
	for {
		_, raw, err := c.ReadMessage()
		if err != nil {
			return
		}
		if strings.Contains(string(raw), `"ping"`) {
			_ = wc.writeText(`{"type":"pong"}`)
		}
	}
}

func (s *Server) broadcast(msg map[string]any) int {
	s.mu.Lock()
	conns := make([]*wsConn, 0, len(s.alarmSockets))
	for wc := range s.alarmSockets {
		conns = append(conns, wc)
	}
	s.mu.Unlock()
	n := 0
	for _, wc := range conns {
		if err := wc.writeJSON(msg); err == nil {
			n++
		}
	}
	return n
}

func (s *Server) closeSessionSockets(owner string, exclusive bool) {
	s.mu.Lock()
	var targets []*wsConn
	for sid, set := range s.sockets {
		for wc := range set {
			o := s.socketOwner[wc]
			if exclusive && o == owner {
				targets = append(targets, wc)
			} else if !exclusive && o == owner {
				targets = append(targets, wc)
			}
		}
		_ = sid
	}
	for wc, o := range s.alarmSockets {
		if (exclusive && o == owner) || (!exclusive && o == owner) {
			targets = append(targets, wc)
		}
	}
	s.mu.Unlock()
	for _, wc := range targets {
		wc.closeWith(1008, "locked")
	}
}

func (s *Server) closeOtherSockets(keep string) {
	s.mu.Lock()
	var targets []*wsConn
	for _, set := range s.sockets {
		for wc := range set {
			if s.socketOwner[wc] != keep {
				targets = append(targets, wc)
			}
		}
	}
	for wc, o := range s.alarmSockets {
		if o != keep {
			targets = append(targets, wc)
		}
	}
	s.mu.Unlock()
	for _, wc := range targets {
		wc.closeWith(4423, "in_use")
	}
}

func (s *Server) sendToSession(sid string, msg map[string]any) {
	s.mu.Lock()
	conns := make([]*wsConn, 0, len(s.sockets[sid]))
	for wc := range s.sockets[sid] {
		conns = append(conns, wc)
	}
	s.mu.Unlock()
	for _, wc := range conns {
		if err := wc.writeJSON(msg); err != nil {
			s.mu.Lock()
			delete(s.sockets[sid], wc)
			delete(s.socketOwner, wc)
			s.mu.Unlock()
			wc.closeNow()
		}
	}
}

func (s *Server) scrollFile(sid string) string {
	return filepath.Join(s.cfgDir, "scrollback", sid+".log")
}

func (s *Server) loadRestored(sid string) string {
	data, err := os.ReadFile(s.scrollFile(sid))
	if err != nil {
		return ""
	}
	return string(data)
}

// SaveScrollback 将所有存活会话的当前屏文本写入磁盘，供重启后恢复。
func (s *Server) SaveScrollback() {
	_ = os.MkdirAll(filepath.Join(s.cfgDir, "scrollback"), 0o700)
	for _, id := range s.Manager.ListAlive() {
		sc := s.Manager.Scroll(id)
		if sc == nil || !sc.Dirty() {
			continue
		}
		if data := sc.Persisted(); data != "" {
			_ = os.WriteFile(s.scrollFile(id), []byte(data), 0o600)
		}
		sc.ClearDirty()
	}
}

func (s *Server) attachSession(sess model.Session, cols, rows int) error {
	sid := sess.ID
	if cur := s.Manager.Get(sid); cur != nil {
		if cur.Alive() {
			return s.Manager.Resize(sid, cols, rows)
		}
		// 已退出的旧会话：移除后重新启动
		s.Manager.ForgetSession(cur)
	}
	settings := s.Settings()
	kind := sess.Shell
	if kind == "" {
		kind = settings["default_shell"]
	}
	valid := false
	for _, k := range shells.Kinds() {
		if k == kind {
			valid = true
			break
		}
	}
	if !valid {
		kind = shells.DefaultKind()
	}
	env := map[string]string{
		"SHELLDECK_PORT": fmt.Sprintf("%d", s.Port),
		"SHELLDECK_NICK": sess.Nick,
	}
	if home := os.Getenv("SHELLDECK_HOME"); home != "" {
		if abs, err := filepath.Abs(home); err == nil {
			env["SHELLDECK_HOME"] = abs
		}
	}
	if sess.Parent != nil && *sess.Parent != "" {
		env["SHELLDECK_PARENT"] = *sess.Parent
	}
	s.mu.Lock()
	token, exists := s.reportTokens[sid]
	if !exists {
		token = randToken(24)
		s.reportTokens[sid] = token
	}
	gen := s.sessGen[sid] + 1
	s.sessGen[sid] = gen
	s.mu.Unlock()
	env["SHELLDECK_AGENT_REPORT_TOKEN"] = token

	restored := s.loadRestored(sid)
	// 在读循环启动前绑定回调，避免 Shell 立即输出/退出时丢失回调
	target, err := s.Manager.SpawnWithHandlers(sid, kind, settings["wsl_distro"], sess.Cwd, cols, rows, env, s.Integration,
		func(sp *pty.Session, data string) { s.onOutput(sp, gen, data) },
		func(sp *pty.Session) { s.onExit(sp, gen) },
	)
	if err != nil {
		return err
	}
	if restored != "" && target.Scroll != nil && target.Scroll.Restored() == "" {
		target.Scroll.SetRestored(restored)
	}
	_ = s.Store.UpdateSessionSize(sid, cols, rows)
	return nil
}

func (s *Server) onOutput(sess *pty.Session, gen uint64, data string) {
	if data == "" || sess == nil {
		return
	}
	sid := sess.ID
	hasSockets := false
	s.mu.Lock()
	if s.sessGen[sid] != gen {
		s.mu.Unlock()
		return
	}
	s.outAt[sid] = time.Now()
	if strings.Contains(data, "\x1b]133;B") {
		s.atPrompt[sid] = true
	}
	hasSockets = len(s.sockets[sid]) > 0
	s.mu.Unlock()
	if strings.Contains(data, "633;P;Cwd=") {
		if m := cwdReportRe.FindAllStringSubmatch(data, -1); len(m) > 0 {
			_ = s.Store.UpdateSessionCwd(sid, m[len(m)-1][1])
		}
	}
	// 无浏览器连接时不广播：输出已进入回滚缓冲，重连时会整体回放
	if !hasSockets {
		return
	}
	s.appendOutput(sid, data)
}

// appendOutput 在短时间窗口内合并高频输出块，减少 WebSocket 消息数量与前端解析开销。
func (s *Server) appendOutput(sid, data string) {
	s.outMu.Lock()
	b := s.outBufs[sid]
	if b == nil {
		b = &outputBatch{}
		s.outBufs[sid] = b
	}
	b.data = append(b.data, data...)
	if len(b.data) >= 32*1024 {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		s.outMu.Unlock()
		s.flushOutput(sid)
		return
	}
	if b.timer == nil {
		b.timer = time.AfterFunc(3*time.Millisecond, func() { s.flushOutput(sid) })
	}
	s.outMu.Unlock()
}

func (s *Server) flushOutput(sid string) {
	s.outMu.Lock()
	b := s.outBufs[sid]
	if b == nil || len(b.data) == 0 {
		s.outMu.Unlock()
		return
	}
	data := string(b.data)
	// 限制保留的缓冲容量，避免一次突发输出长期占用内存
	if cap(b.data) > 256*1024 {
		b.data = nil
	} else {
		b.data = b.data[:0]
	}
	b.timer = nil
	s.outMu.Unlock()
	s.sendToSession(sid, map[string]any{"type": "output", "data": data})
}

func (s *Server) onExit(sess *pty.Session, gen uint64) {
	if sess == nil {
		return
	}
	sid := sess.ID
	s.flushOutput(sid)
	// 退出时落盘并释放会话内存（之后搜索/恢复从磁盘读取）
	if sess.Scroll != nil {
		if data := sess.Scroll.Persisted(); data != "" {
			_ = os.MkdirAll(filepath.Join(s.cfgDir, "scrollback"), 0o700)
			_ = os.WriteFile(s.scrollFile(sid), []byte(data), 0o600)
		}
	}
	s.outMu.Lock()
	delete(s.outBufs, sid)
	s.outMu.Unlock()

	s.mu.Lock()
	// 世代不匹配说明该 sid 已被新会话接管，旧会话退出不得清理新会话状态
	if s.sessGen[sid] != gen {
		s.mu.Unlock()
		return
	}
	s.Manager.ForgetSession(sess)
	delete(s.atPrompt, sid)
	delete(s.outAt, sid)
	delete(s.reportTokens, sid)
	delete(s.agentStatus, sid)
	delete(s.agentKinds, sid)
	s.dropPendingPrompt(sid)
	delete(s.statusSince, sid)
	delete(s.reports, sid)
	conns := make([]*wsConn, 0, len(s.sockets[sid]))
	for wc := range s.sockets[sid] {
		conns = append(conns, wc)
	}
	delete(s.sockets, sid)
	for _, wc := range conns {
		delete(s.socketOwner, wc)
	}
	s.mu.Unlock()
	s.notifyStateChanged()
	_ = s.Store.CloseHandoffsForSession(sid, "exited")
	for _, wc := range conns {
		_ = wc.writeJSON(map[string]any{"type": "exit"})
		wc.closeNow()
	}
}

func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("session_id")
	sess, err := s.Store.GetSession(sid)
	if err != nil || sess == nil {
		fail(w, "session_not_found", http.StatusNotFound)
		return
	}
	c, hash, good := s.wsAuth(w, r)
	if !good {
		return
	}
	wc := newWSConn(c)
	// 在 s.mu 内完成“快照 + 入队回放 + 注册 socket”，与 onOutput 的广播判断互斥，
	// 保证回放永远先于实时输出入队，且重连期间不会丢块或重复发送。
	s.mu.Lock()
	if sc := s.Manager.Scroll(sid); sc != nil && sc.Restored() != "" {
		_ = wc.writeJSON(map[string]any{"type": "restored", "data": plainText(sc.Restored()), "when": ""})
	}
	if sc := s.Manager.Scroll(sid); sc != nil && sc.Text() != "" {
		_ = wc.writeJSON(map[string]any{"type": "output", "data": sc.Text(), "replay": true})
	}
	if atPrompt, hasPrompt := s.atPrompt[sid]; hasPrompt {
		_ = wc.writeJSON(map[string]any{"type": "prompt", "at": atPrompt})
	}
	if s.sockets[sid] == nil {
		s.sockets[sid] = map[*wsConn]bool{}
	}
	s.sockets[sid][wc] = true
	s.socketOwner[wc] = hash
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if set := s.sockets[sid]; set != nil {
			delete(set, wc)
		}
		delete(s.socketOwner, wc)
		s.mu.Unlock()
		wc.closeNow()
	}()

	for {
		_, raw, err := c.ReadMessage()
		if err != nil {
			return
		}
		if hash != "" && !s.Auth.Alive(hash) {
			wc.closeWith(1008, "locked")
			return
		}
		var msg map[string]any
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		mtype := str(msg, "type")
		switch mtype {
		case "ping":
			_ = wc.writeText(`{"type":"pong"}`)
		case "resize":
			rows := clampInt(msg["rows"], 2, 500, 24)
			cols := clampInt(msg["cols"], 2, 1000, 120)
			existed := false
			if cur := s.Manager.Get(sid); cur != nil && cur.Alive() {
				existed = true
			}
			if err := s.attachSession(*sess, cols, rows); err != nil {
				log.Printf("会话 %s 启动 Shell 失败: %v", sid, err)
				_ = wc.writeJSON(map[string]any{"type": "error", "message": "启动 Shell 失败"})
			} else if !existed {
				// 首次连接会在这里才创建 PTY，补发上次保存的屏幕与当前回滚输出
				if sc := s.Manager.Scroll(sid); sc != nil {
					if sc.Restored() != "" {
						_ = wc.writeJSON(map[string]any{"type": "restored", "data": plainText(sc.Restored()), "when": ""})
					}
					if sc.Text() != "" {
						_ = wc.writeJSON(map[string]any{"type": "output", "data": sc.Text(), "replay": true})
					}
				}
			}
		case "input":
			if hash != "" {
				s.Auth.Touch(hash)
			}
			data := str(msg, "data")
			if strings.Contains(data, "\r") {
				s.mu.Lock()
				if s.atPrompt[sid] {
					s.atPrompt[sid] = false
				}
				s.mu.Unlock()
			}
			if s.Manager.Get(sid) != nil {
				_ = s.Manager.Write(sid, []byte(data))
			}
		case "snapshot":
			if sc := s.Manager.Scroll(sid); sc != nil {
				sc.SaveSnapshot(str(msg, "data"))
			}
		case "command":
			s.recordCommand(sid, msg)
		case "clipboard_set":
			s.mu.Lock()
			s.clipboard = str(msg, "data")
			s.mu.Unlock()
		case "clipboard_get":
			s.mu.Lock()
			data := s.clipboard
			s.mu.Unlock()
			_ = wc.writeJSON(map[string]any{"type": "clipboard", "data": data})
		}
	}
}

func clampInt(v any, lo, hi, def int) int {
	n := def
	switch x := v.(type) {
	case float64:
		n = int(x)
	case int:
		n = x
	}
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

func (s *Server) recordCommand(sid string, msg map[string]any) {
	command := strings.TrimSpace(str(msg, "cmd"))
	if len(command) > 4000 {
		command = command[:4000]
	}
	started := str(msg, "at")
	if len(started) > 40 {
		started = started[:40]
	}
	if command == "" || started == "" {
		return
	}
	var exitCode *int
	if v, ok := msg["exit"].(float64); ok {
		n := int(v)
		exitCode = &n
	}
	var duration *int64
	if v, ok := msg["ms"].(float64); ok && v >= 0 {
		n := int64(v)
		duration = &n
	}
	sess, err := s.Store.GetSession(sid)
	projectID, cwd := "", ""
	if err == nil && sess != nil {
		projectID, cwd = sess.ProjectID, sess.Cwd
	}
	_, _ = s.Store.AddCommand(sid, projectID, cwd, command, exitCode, duration, started)
}

// handleSessionInput 向运行中的终端输入文本（默认回车）。
func (s *Server) handleSessionInput(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("session_id")
	m := readJSON(r)
	text := str(m, "text")
	if len(text) > 20000 {
		text = text[:20000]
	}
	if text == "" {
		fail(w, "text_required")
		return
	}
	if s.Manager.Get(sid) == nil || !s.Manager.Alive(sid) {
		fail(w, "not_running", http.StatusConflict)
		return
	}
	if err := s.Manager.Write(sid, []byte(text)); err != nil {
		fail(w, "not_running", http.StatusConflict)
		return
	}
	if boolVal(m, "enter", true) {
		time.Sleep(300 * time.Millisecond)
		_ = s.Manager.Write(sid, []byte("\r"))
	}
	ok(w, map[string]any{"status": "ok"})
}

func (s *Server) handleSessionScreen(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("session_id")
	sess, err := s.Store.GetSession(sid)
	if err != nil || sess == nil {
		fail(w, "session_not_found", http.StatusNotFound)
		return
	}
	lines := 60
	if l := r.URL.Query().Get("lines"); l != "" {
		fmt.Sscanf(l, "%d", &lines)
	}
	if lines < 1 {
		lines = 1
	}
	text := ""
	sc := s.Manager.Scroll(sid)
	if sc != nil {
		text = sc.Persisted()
	}
	if text == "" {
		text = s.loadRestored(sid)
	}
	text = plainText(text)
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	ok(w, map[string]any{"session_id": sid, "text": strings.Join(parts, "\n"), "alive": s.Manager.Alive(sid)})
}
