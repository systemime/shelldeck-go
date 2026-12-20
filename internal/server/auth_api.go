package server

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"
	"time"
)

const cookieName = "sd_session"

var loginLinks = struct {
	sync.Mutex
	m map[string]float64
}{m: map[string]float64{}}

func (s *Server) authRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("POST /api/auth/setup", s.handleAuthSetup)
	mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("POST /api/auth/login-link", s.handleLoginLink)
	mux.HandleFunc("GET /api/auth/link/{code}", s.handleUseLink)
	mux.HandleFunc("PUT /api/auth/password", s.handleChangePassword)
	mux.HandleFunc("GET /api/devices", s.handleDevices)
	mux.HandleFunc("DELETE /api/devices/{device_id}", s.handleRevokeDevice)
	// 分享/受信设备暂未实现（Go 单机版）
	mux.HandleFunc("GET /api/share", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"sharing": false, "starting": false, "url": nil, "link": nil, "pending": []any{}, "strong_password": s.Auth.StrongPassword(), "cloudflared": false, "terms_accepted": false, "terms": ""})
	})
	mux.HandleFunc("POST /api/share", func(w http.ResponseWriter, r *http.Request) { fail(w, "share_unavailable", http.StatusNotImplemented) })
	mux.HandleFunc("DELETE /api/share", func(w http.ResponseWriter, r *http.Request) { ok(w, map[string]any{"status": "ok"}) })
	mux.HandleFunc("POST /api/share/terms", func(w http.ResponseWriter, r *http.Request) { fail(w, "share_unavailable", http.StatusNotImplemented) })
	mux.HandleFunc("POST /api/share/link", func(w http.ResponseWriter, r *http.Request) { fail(w, "share_unavailable", http.StatusNotImplemented) })
	mux.HandleFunc("POST /api/share/decide", func(w http.ResponseWriter, r *http.Request) { fail(w, "share_unavailable", http.StatusNotImplemented) })
	mux.HandleFunc("GET /api/trusted", func(w http.ResponseWriter, r *http.Request) { ok(w, map[string]any{"devices": []any{}}) })
	mux.HandleFunc("GET /api/trusted/me", func(w http.ResponseWriter, r *http.Request) { fail(w, "not_found", http.StatusNotFound) })
	mux.HandleFunc("POST /api/trusted", func(w http.ResponseWriter, r *http.Request) { fail(w, "share_unavailable", http.StatusNotImplemented) })
	mux.HandleFunc("DELETE /api/trusted/{id}", func(w http.ResponseWriter, r *http.Request) { ok(w, map[string]any{"status": "ok"}) })
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	_, hash, authed := s.who(r)
	if authed && hash != "" {
		s.Auth.Touch(hash)
	}
	active := s.activeHash()
	inUse := authed && hash != "" && !s.Auth.Remote(hash) && hash != active && s.Auth.Alive(active)
	ok(w, map[string]any{
		"has_password":        s.Auth.HasPassword(),
		"setup_code_required": !s.Auth.HasPassword() && !isLocal(r),
		"authenticated":       authed,
		"in_use_elsewhere":    inUse,
		"idle_timeout":        1800,
		"min_length":          8,
	})
}

func (s *Server) tooMany(w http.ResponseWriter, r *http.Request) bool {
	wait := s.Auth.BlockedFor(clientIP(r))
	if wait > 0 {
		w.Header().Set("Retry-After", itoa(wait))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too_many_attempts", "retry_after": wait})
		return true
	}
	return false
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func (s *Server) loginResponse(w http.ResponseWriter, r *http.Request, body map[string]any) {
	if c, err := r.Cookie(cookieName); err == nil {
		if old := s.Auth.SessionHash(c.Value); old != "" {
			s.Auth.EndSession(old)
			s.closeSessionSockets(old, false)
		}
	}
	via := "local"
	if !isLocal(r) {
		via = "network"
	}
	clientDesc := clientIP(r) + " " + r.Header.Get("User-Agent")
	token := s.Auth.NewSession(clientDesc, via, "browser")
	h := s.Auth.SessionHash(token)
	s.setActive(h)
	s.closeOtherSockets(h)
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
		MaxAge:   30 * 24 * 3600,
	})
	ok(w, body)
}

func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	if s.Auth.HasPassword() {
		fail(w, "password_already_set", http.StatusConflict)
		return
	}
	if s.tooMany(w, r) {
		return
	}
	m := readJSON(r)
	if !isLocal(r) {
		code := strings.TrimSpace(str(m, "code"))
		expected := s.Auth.SetupCode()
		good := subtle.ConstantTimeCompare([]byte(strings.ToLower(code)), []byte(strings.ToLower(expected))) == 1
		s.Auth.RecordAttempt(clientIP(r), good)
		if !good {
			fail(w, "invalid_setup_code", http.StatusForbidden)
			return
		}
	}
	password, confirm := str(m, "password"), str(m, "confirm")
	if problem := s.Auth.ValidateNew(password, confirm); problem != "" {
		fail(w, problem)
		return
	}
	if err := s.Auth.SetPassword(password); err != nil {
		fail(w, "password_set_failed", http.StatusInternalServerError)
		return
	}
	s.loginResponse(w, r, map[string]any{"status": "ok"})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if !s.Auth.HasPassword() {
		fail(w, "setup_required", http.StatusUnauthorized)
		return
	}
	if s.tooMany(w, r) {
		return
	}
	m := readJSON(r)
	good := s.Auth.CheckPassword(str(m, "password"))
	s.Auth.RecordAttempt(clientIP(r), good)
	if !good {
		fail(w, "invalid_password", http.StatusUnauthorized)
		return
	}
	s.loginResponse(w, r, map[string]any{"status": "ok"})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		if h := s.Auth.SessionHash(c.Value); h != "" {
			s.Auth.EndSession(h)
			s.closeSessionSockets(h, true)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	ok(w, map[string]any{"status": "locked"})
}

func (s *Server) handleLoginLink(w http.ResponseWriter, r *http.Request) {
	if !s.Auth.CLIOk(r.Header.Get("X-Shelldeck-Token")) {
		fail(w, "host_cli_only", http.StatusForbidden)
		return
	}
	code := randToken(24)
	loginLinks.Lock()
	loginLinks.m[code] = float64(time.Now().Add(5 * time.Minute).Unix())
	loginLinks.Unlock()
	ok(w, map[string]any{"path": "/api/auth/link/" + code})
}

func (s *Server) handleUseLink(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	loginLinks.Lock()
	exp, exists := loginLinks.m[code]
	if exists {
		delete(loginLinks.m, code)
	}
	loginLinks.Unlock()
	if !exists || exp < float64(time.Now().Unix()) || !s.Auth.HasPassword() {
		fail(w, "link_expired", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(cookieName); err == nil {
		if old := s.Auth.SessionHash(c.Value); old != "" {
			s.Auth.EndSession(old)
		}
	}
	via := "local"
	if !isLocal(r) {
		via = "network"
	}
	token := s.Auth.NewSession(clientIP(r)+" "+r.Header.Get("User-Agent"), via, "browser")
	h := s.Auth.SessionHash(token)
	s.setActive(h)
	s.closeOtherSockets(h)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 30 * 24 * 3600})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	_, hash, authed := s.who(r)
	if !authed || hash == "" {
		fail(w, "locked", http.StatusUnauthorized)
		return
	}
	if s.tooMany(w, r) {
		return
	}
	m := readJSON(r)
	good := s.Auth.CheckPassword(str(m, "current"))
	s.Auth.RecordAttempt(clientIP(r), good)
	if !good {
		fail(w, "wrong_current_password", http.StatusForbidden)
		return
	}
	password, confirm := str(m, "password"), str(m, "confirm")
	if problem := s.Auth.ValidateNew(password, confirm); problem != "" {
		fail(w, problem)
		return
	}
	if err := s.Auth.SetPassword(password); err != nil {
		fail(w, "password_set_failed", http.StatusInternalServerError)
		return
	}
	s.Auth.EndOtherSessions(hash)
	s.closeOtherSockets(hash)
	ok(w, map[string]any{"status": "ok"})
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	_, hash, _ := s.who(r)
	_ = hash
	rows, err := s.Store.ListAuthSessions()
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	online := map[string]int{}
	s.mu.Lock()
	for _, owner := range s.socketOwner {
		if owner != "" {
			online[owner]++
		}
	}
	active := s.active
	s.mu.Unlock()
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if !s.Auth.Alive(row.TokenHash) {
			continue
		}
		client := ""
		if row.Client != nil {
			client = *row.Client
		}
		ip, _, agent := cutSpace(client)
		via := "local"
		if row.Via != nil {
			via = *row.Via
		}
		kind := "browser"
		if row.Kind != nil {
			kind = *row.Kind
		}
		out = append(out, map[string]any{
			"id": row.TokenHash, "ip": ip, "agent": agent, "via": via, "kind": kind,
			"created_at": row.CreatedAt, "last_seen": row.LastSeen,
			"active": row.TokenHash == active, "current": row.TokenHash == hash, "sockets": online[row.TokenHash],
		})
	}
	ok(w, map[string]any{"devices": out, "share": nil, "pending": []any{}})
}

func cutSpace(s string) (string, string, string) {
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			return s[:i], " ", s[i+1:]
		}
	}
	return s, "", ""
}

func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("device_id")
	_, cur, _ := s.who(r)
	rows, _ := s.Store.ListAuthSessions()
	var hashes []string
	if id == "others" {
		for _, row := range rows {
			if row.TokenHash != cur {
				hashes = append(hashes, row.TokenHash)
			}
		}
	} else {
		hashes = append(hashes, id)
	}
	for _, h := range hashes {
		s.Auth.EndSession(h)
		if s.activeHash() == h {
			s.setActive("")
		}
		s.closeSessionSockets(h, true)
	}
	ok(w, map[string]any{"revoked": len(hashes)})
}
