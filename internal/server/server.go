// Package server 实现 shelldeck 的 HTTP API、WebSocket 终端与静态资源服务。
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"shelldeck/internal/agentstate"
	"shelldeck/internal/auth"
	"shelldeck/internal/config"
	ctxstore "shelldeck/internal/context"
	"shelldeck/internal/pty"
	"shelldeck/internal/stats"
	"shelldeck/internal/store"
)

// wsConn 为每个 WebSocket 连接提供单一写协程与有界发送队列：
// 慢客户端队列满时直接断开，绝不阻塞 PTY 读循环或其他客户端；
// 写协程每 20 秒发送 Ping 保活，配合读超时清理死连接。
const wsSendQueue = 256

type wsConn struct {
	c         *websocket.Conn
	send      chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

type outputBatch struct {
	data  []byte
	timer *time.Timer
}

func newWSConn(c *websocket.Conn) *wsConn {
	w := &wsConn{c: c, send: make(chan []byte, wsSendQueue), done: make(chan struct{})}
	go w.writeLoop()
	return w
}

func (w *wsConn) writeLoop() {
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case b := <-w.send:
			_ = w.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := w.c.WriteMessage(websocket.TextMessage, b); err != nil {
				w.closeNow()
				return
			}
		case <-ping.C:
			if err := w.c.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				w.closeNow()
				return
			}
		case <-w.done:
			// 尽量把队列里的退出消息发完后再关闭连接
			for {
				select {
				case b := <-w.send:
					_ = w.c.SetWriteDeadline(time.Now().Add(time.Second))
					if err := w.c.WriteMessage(websocket.TextMessage, b); err != nil {
						_ = w.c.Close()
						return
					}
					continue
				default:
				}
				break
			}
			_ = w.c.Close()
			return
		}
	}
}

func (w *wsConn) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return w.enqueue(b)
}

func (w *wsConn) writeText(s string) error {
	return w.enqueue([]byte(s))
}

func (w *wsConn) enqueue(b []byte) error {
	select {
	case <-w.done:
		return errors.New("连接已关闭")
	default:
	}
	select {
	case w.send <- b:
		return nil
	case <-w.done:
		return errors.New("连接已关闭")
	default:
		// 发送队列已满：断开慢客户端，避免拖慢会话输出与其他窗口
		w.closeNow()
		return errors.New("客户端处理过慢，已断开")
	}
}

// closeNow 立即关闭连接；写协程会排空队列后释放底层连接。
func (w *wsConn) closeNow() {
	w.closeOnce.Do(func() { close(w.done) })
}

// closeWith 发送 WebSocket 关闭帧后关闭。
func (w *wsConn) closeWith(code int, reason string) {
	_ = w.c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	w.closeNow()
}

// Server 聚合所有运行时依赖。
type Server struct {
	cfgDir      string
	Host        string
	Port        int
	Store       *store.Store
	Auth        *auth.Manager
	StaticFS    fs.FS
	Integration string
	Manager     *pty.Manager
	Stats       *stats.Collector
	Ctx         *ctxstore.Store
	OnShutdown  func()

	mu               sync.Mutex
	taskMu           sync.Mutex // 串行处理同进程收到的 Agent 钩子任务事件
	extMu            sync.Mutex // 保护外部 Claude 观察集合
	externalObserved map[int]bool
	sockets          map[string]map[*wsConn]bool
	socketOwner      map[*wsConn]string
	alarmSockets     map[*wsConn]string
	active           string
	clipboard        string
	atPrompt         map[string]bool
	outAt            map[string]time.Time
	reportTokens     map[string]string
	agentStatus      map[string]map[string]any
	sessGen          map[string]uint64
	shutting         bool
	// Agent 生命周期报告与状态变化通知
	reports      map[string]map[string]*agentstate.Report
	agentKinds   map[string]string
	statusSince  map[string]time.Time
	stateChanged chan struct{}
	waitMu       sync.Mutex
	// 终端输出合批：短窗口内的多个小块合并为一条 WebSocket 消息，降低高频输出时的消息与渲染压力
	outMu   sync.Mutex
	outBufs map[string]*outputBatch
	// E2E 并发连接上限保护
	e2eActive atomic.Int32

	cron *cronScheduler
	up   websocket.Upgrader
	auto *autoState
}

// New 创建服务器。
func New(cfgDir string, host string, port int, staticFS fs.FS, integrationDir string) (*Server, error) {
	st, err := store.Open(filepath.Join(cfgDir, "shelldeck.db"))
	if err != nil {
		return nil, err
	}
	am := auth.New(cfgDir, st)
	ctxs, err := ctxstore.Open(filepath.Join(cfgDir, "context.db"))
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	s := &Server{
		cfgDir:       cfgDir,
		Host:         host,
		Port:         port,
		Store:        st,
		Auth:         am,
		Ctx:          ctxs,
		StaticFS:     staticFS,
		Integration:  integrationDir,
		Manager:      pty.NewManager(),
		Stats:        stats.NewCollector(),
		sockets:      map[string]map[*wsConn]bool{},
		socketOwner:  map[*wsConn]string{},
		alarmSockets: map[*wsConn]string{},
		atPrompt:     map[string]bool{},
		outAt:        map[string]time.Time{},
		reportTokens: map[string]string{},
		agentStatus:  map[string]map[string]any{},
		sessGen:      map[string]uint64{},
		reports:      map[string]map[string]*agentstate.Report{},
		agentKinds:   map[string]string{},
		statusSince:  map[string]time.Time{},
		stateChanged: make(chan struct{}),
		outBufs:      map[string]*outputBatch{},
		up: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return trustedOrigin(r) },
		},
		auto: newAutoState(),
	}
	s.cron = newCronScheduler(s)
	return s, nil
}

// Settings 读取全部设置（带默认值，并校正无效的默认 Shell）。
func (s *Server) Settings() map[string]string {
	out := map[string]string{}
	for k, def := range config.Defaults() {
		out[k] = s.Store.GetSetting(k, def)
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter, v any) {
	writeJSON(w, http.StatusOK, v)
}

func fail(w http.ResponseWriter, code string, status ...int) {
	st := http.StatusBadRequest
	if len(status) > 0 {
		st = status[0]
	}
	writeJSON(w, st, map[string]any{"error": code})
}

func readJSON(r *http.Request) map[string]any {
	var m map[string]any
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return map[string]any{}
	}
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func str(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func strPtr(m map[string]any, key string) *string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		if s == "" {
			return nil
		}
		return &s
	}
	s := fmt.Sprintf("%v", v)
	return &s
}

func boolVal(m map[string]any, key string, def bool) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func intVal(m map[string]any, key string, def int) int {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return def
}

func isLoopback(host string) bool {
	h := strings.Trim(host, "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func remoteHost(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// clientIP 返回请求来源 IP：仅当直接对端是本机反向代理/隧道时才采信转发头，
// 外网直连客户端伪造 X-Forwarded-For 不会影响限流键。
func clientIP(r *http.Request) string {
	rh := remoteHost(r)
	if isLoopback(rh) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); ip != "" {
				return ip
			}
		}
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			return cf
		}
	}
	return rh
}

func isLocal(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("CF-Connecting-IP") != "" {
		return false
	}
	return isLoopback(remoteHost(r))
}

// hostAllowed 限制 Host 头，防止 DNS 重绑定把外部网站伪装成本机来源。
// 监听 0.0.0.0/:: 时允许任意 Host；其余只接受 localhost、回环地址、监听地址或本机主机名。
func (s *Server) hostAllowed(r *http.Request) bool {
	if s.Host == "0.0.0.0" || s.Host == "::" || s.Host == "" {
		return true
	}
	h := r.Host
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if h == "" {
		return false
	}
	if isLoopback(h) || strings.EqualFold(h, "localhost") {
		return true
	}
	if strings.EqualFold(h, strings.Trim(s.Host, "[]")) {
		return true
	}
	if hn, err := os.Hostname(); err == nil && hn != "" && strings.EqualFold(h, hn) {
		return true
	}
	return false
}

func trustedOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	host := r.Host
	if strings.HasPrefix(origin, "http://") || strings.HasPrefix(origin, "https://") {
		u := strings.SplitN(strings.TrimPrefix(strings.TrimPrefix(origin, "http://"), "https://"), "/", 2)[0]
		return strings.EqualFold(u, host)
	}
	return false
}

func (s *Server) isHost(r *http.Request) bool {
	return s.Auth.CLIOk(r.Header.Get("X-Shelldeck-Token")) || (isLocal(r) && r.Header.Get("X-Forwarded-For") == "")
}

// who 返回 (调用者类型, 会话哈希)。CLI 返回 ("cli", "")。
func (s *Server) who(r *http.Request) (string, string, bool) {
	if s.Auth.CLIOk(r.Header.Get("X-Shelldeck-Token")) {
		return "cli", "", true
	}
	c, err := r.Cookie(auth.Cookie)
	if err != nil {
		return "", "", false
	}
	h := s.Auth.SessionHash(c.Value)
	if h == "" {
		return "", "", false
	}
	return "browser", h, true
}

func (s *Server) claim(h string) bool {
	if h == "" || s.Auth.Remote(h) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != h && s.active != "" && s.Auth.Alive(s.active) {
		return false
	}
	s.active = h
	return true
}

func (s *Server) activeHash() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

func (s *Server) setActive(h string) {
	s.mu.Lock()
	s.active = h
	s.mu.Unlock()
}

// Handler 返回带安全头部与鉴权守卫的根处理器。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if !s.hostAllowed(r) || !trustedOrigin(r) {
			fail(w, "forbidden_origin", http.StatusForbidden)
			return
		}
		path := r.URL.Path
		isAPI := strings.HasPrefix(path, "/api/")
		exempt := strings.HasPrefix(path, "/api/auth/") || path == "/api/health"
		reportOnly := path == "/api/agent-reports" && r.Method == http.MethodPost && r.Header.Get("X-Shelldeck-Report-Token") != "" && isLocal(r)
		if isAPI && !exempt && !reportOnly {
			kind, hash, authed := s.who(r)
			if !authed {
				code := "locked"
				if !s.Auth.HasPassword() {
					code = "setup_required"
				}
				fail(w, code, http.StatusUnauthorized)
				return
			}
			_ = kind
			if hash != "" && !s.claim(hash) {
				fail(w, "in_use", http.StatusLocked)
				return
			}
			if hash != "" && r.Method != http.MethodGet {
				s.Auth.Touch(hash)
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) routes(mux *http.ServeMux) {
	// 静态资源与首页
	mux.HandleFunc("GET /", s.index)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.HandlerFunc(s.staticFile)))

	// 基础
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"app": "shelldeck", "version": config.Version})
	})
	mux.HandleFunc("POST /api/shutdown", s.handleShutdown)
	mux.HandleFunc("POST /api/restart", s.handleRestart)
	mux.HandleFunc("GET /api/update", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"available": false, "latest": config.Version, "current": config.Version, "how": "manual", "in_place": false})
	})
	mux.HandleFunc("POST /api/update", func(w http.ResponseWriter, r *http.Request) {
		fail(w, "not_supervised", http.StatusConflict)
	})
	mux.HandleFunc("GET /api/clipboard", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		data := s.clipboard
		s.mu.Unlock()
		ok(w, map[string]any{"data": data})
	})
	mux.HandleFunc("POST /api/clipboard", func(w http.ResponseWriter, r *http.Request) {
		m := readJSON(r)
		s.mu.Lock()
		s.clipboard = str(m, "data")
		s.mu.Unlock()
		ok(w, map[string]any{"status": "ok"})
	})

	s.authRoutes(mux)
	s.settingsRoutes(mux)
	s.projectRoutes(mux)
	s.sessionRoutes(mux)
	s.taskRoutes(mux)
	s.gearRoutes(mux)
	s.wsRoutes(mux)
	s.e2eRoutes(mux)
	s.uploadRoutes(mux)
	s.miscRoutes(mux)
	s.taskboardRoutes(mux)
	s.externalAgentRoutes(mux)
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(s.StaticFS, "index.html")
	if err != nil {
		http.Error(w, "index.html 缺失", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

func (s *Server) staticFile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		http.NotFound(w, r)
		return
	}
	f, err := s.StaticFS.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	// 强制浏览器重新验证，避免升级后仍运行旧脚本
	w.Header().Set("Cache-Control", "no-cache")
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, name, st.ModTime(), rs)
		return
	}
	data, _ := io.ReadAll(f)
	_, _ = w.Write(data)
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if !s.isHost(r) {
		fail(w, "host_only", http.StatusForbidden)
		return
	}
	ok(w, map[string]any{"status": "stopping"})
	go func() {
		time.Sleep(200 * time.Millisecond)
		if s.OnShutdown != nil {
			s.OnShutdown()
		}
	}()
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if !s.isHost(r) {
		fail(w, "host_only", http.StatusForbidden)
		return
	}
	ok(w, map[string]any{"status": "restarting"})
	go func() {
		time.Sleep(300 * time.Millisecond)
		if s.OnShutdown != nil {
			s.OnShutdown()
		}
	}()
}

// StartBackground 启动定时任务与提醒循环。
func (s *Server) StartBackground() {
	if s.cron != nil {
		s.cron.Start()
	}
}

// Close 停止后台任务、PTY 与数据库。
func (s *Server) Close() {
	s.mu.Lock()
	s.shutting = true
	s.mu.Unlock()
	if s.cron != nil {
		s.cron.stop()
	}
	if s.Stats != nil {
		s.Stats.Stop()
	}
	if s.Manager != nil {
		s.Manager.KillAll()
	}
	if s.Ctx != nil {
		_ = s.Ctx.Close()
	}
	if s.Store != nil {
		_ = s.Store.Close()
	}
}

func init() {
	// 避免 Windows 下静态资源 MIME 猜测失败
	_ = mime.AddExtensionType(".js", "application/javascript; charset=utf-8")
	_ = mime.AddExtensionType(".mjs", "application/javascript; charset=utf-8")
	_ = mime.AddExtensionType(".css", "text/css; charset=utf-8")
	_ = mime.AddExtensionType(".svg", "image/svg+xml")
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	_ = mime.AddExtensionType(".woff", "font/woff")
}
