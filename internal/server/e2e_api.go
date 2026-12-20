package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"shelldeck/internal/e2e"
)

func (s *Server) e2eRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /e2e/key", func(w http.ResponseWriter, r *http.Request) {
		pub, err := e2e.Public(s.cfgDir)
		if err != nil {
			fail(w, "e2e_key_failed", http.StatusInternalServerError)
			return
		}
		ok(w, map[string]any{"key": pub})
	})
	mux.HandleFunc("GET /e2e", s.handleE2EWS)
}

var e2eOuterHeaders = map[string]bool{
	"host": true, "x-forwarded-for": true, "cf-connecting-ip": true, "origin": true, "x-shelldeck-token": true,
}

const (
	e2eMaxConns       = 64
	e2eMaxInnerConns  = 32
	e2eMaxResponse    = 16 << 20
	e2eIdleTimeout    = 15 * time.Minute
	e2eInnerDialLimit = 5 * time.Second
)

// handleE2EWS 实现端到端加密通道：握手后所有帧为 AES-256-GCM 密文，
// 内部可承载 HTTP 请求与 WebSocket 连接，复用同一套鉴权与权限检查。
func (s *Server) handleE2EWS(w http.ResponseWriter, r *http.Request) {
	// 限制未认证长连接数量，防止资源耗尽
	if s.e2eActive.Add(1) > e2eMaxConns {
		s.e2eActive.Add(-1)
		fail(w, "too_many_connections", http.StatusTooManyRequests)
		return
	}
	defer s.e2eActive.Add(-1)

	up := websocket.Upgrader{
		CheckOrigin:  func(req *http.Request) bool { return trustedOrigin(req) },
		Subprotocols: websocket.Subprotocols(r),
	}
	c, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	c.SetReadLimit(16 << 20)

	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	mt, clientEph, err := c.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage || len(clientEph) != 32 {
		_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1008, "bad handshake"), time.Now().Add(time.Second))
		return
	}
	static, err := e2e.ServerKey(s.cfgDir)
	if err != nil {
		return
	}
	sess, err := e2e.NewSession(static, clientEph)
	if err != nil {
		return
	}
	if err := c.WriteMessage(websocket.BinaryMessage, sess.Reply); err != nil {
		return
	}

	var writeMu sync.Mutex
	reply := func(msg map[string]any) {
		data, err := json.Marshal(msg)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		frame, err := sess.Seal(data)
		if err != nil {
			return
		}
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = c.WriteMessage(websocket.BinaryMessage, frame)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 每连接的内层并发上限
	sem := make(chan struct{}, e2eMaxInnerConns)
	acquire := func() bool {
		select {
		case sem <- struct{}{}:
			return true
		default:
			return false
		}
	}
	release := func() { <-sem }

	inner := map[int]*e2eInnerWS{}
	var innerMu sync.Mutex
	defer func() {
		innerMu.Lock()
		for _, in := range inner {
			_ = in.conn.Close()
		}
		innerMu.Unlock()
	}()

	for {
		// 空闲连接也会超时关闭，避免长期占用连接槽位
		_ = c.SetReadDeadline(time.Now().Add(e2eIdleTimeout))
		mt, raw, err := c.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.BinaryMessage {
			continue
		}
		plain, err := sess.Open(raw)
		if err != nil {
			// 无法解密的帧（被篡改/重放/乱序）直接关闭通道
			_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1008, "decrypt failed"), time.Now().Add(time.Second))
			return
		}
		var msg map[string]any
		if json.Unmarshal(plain, &msg) != nil {
			continue
		}
		rid := intVal(msg, "id", 0)
		kind := str(msg, "t")
		switch kind {
		case "http":
			if !acquire() {
				reply(map[string]any{"id": rid, "t": "http", "status": 503, "headers": [][]string{}, "body": ""})
				continue
			}
			go func(m map[string]any, id int) {
				defer release()
				s.e2eHTTP(ctx, r, m, id, reply)
			}(msg, rid)
		case "ws":
			if !acquire() {
				reply(map[string]any{"id": rid, "t": "close", "code": 1013})
				continue
			}
			go func(m map[string]any, id int) {
				defer release()
				s.e2eWSBridge(ctx, r, m, id, reply, inner, &innerMu)
			}(msg, rid)
		case "msg":
			innerMu.Lock()
			in := inner[rid]
			innerMu.Unlock()
			if in != nil {
				_ = in.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				_ = in.conn.WriteMessage(websocket.TextMessage, []byte(str(msg, "data")))
			}
		case "close":
			innerMu.Lock()
			in := inner[rid]
			delete(inner, rid)
			innerMu.Unlock()
			if in != nil {
				_ = in.conn.Close()
			}
		}
	}
}

// cappedRecorder 限制内层 HTTP 响应体大小，避免大文件经通道放大占用内存。
type cappedRecorder struct {
	hdr         http.Header
	code        int
	buf         bytes.Buffer
	limit       int
	overflow    bool
	wroteHeader bool
}

func newCappedRecorder(limit int) *cappedRecorder {
	return &cappedRecorder{hdr: make(http.Header), code: http.StatusOK, limit: limit}
}

func (c *cappedRecorder) Header() http.Header { return c.hdr }

func (c *cappedRecorder) WriteHeader(code int) {
	if !c.wroteHeader {
		c.code = code
		c.wroteHeader = true
	}
}

func (c *cappedRecorder) Write(p []byte) (int, error) {
	if !c.wroteHeader {
		c.WriteHeader(http.StatusOK)
	}
	remain := c.limit - c.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			c.buf.Write(p[:remain])
			c.overflow = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.overflow = true
	}
	return len(p), nil
}

func (c *cappedRecorder) Flush() {}

func (s *Server) e2eHTTP(ctx context.Context, outer *http.Request, msg map[string]any, rid int, reply func(map[string]any)) {
	body := []byte{}
	if b64 := str(msg, "body"); b64 != "" {
		if d, err := base64.StdEncoding.DecodeString(b64); err == nil {
			body = d
		}
	}
	method := strings.ToUpper(strings.TrimSpace(str(msg, "method")))
	if method == "" {
		method = http.MethodGet
	}
	path := str(msg, "path")
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	scheme := "http"
	if outer.TLS != nil {
		scheme = "https"
	}
	req, err := http.NewRequestWithContext(ctx, method, scheme+"://"+outer.Host+path, bytes.NewReader(body))
	if err != nil {
		reply(map[string]any{"id": rid, "t": "http", "status": 400, "headers": [][]string{}, "body": ""})
		return
	}
	req.Host = outer.Host
	req.RemoteAddr = outer.RemoteAddr
	req.TLS = outer.TLS
	// 外层连接的真实来源头保留，内部请求头不得覆盖这些头部
	for _, k := range []string{"X-Forwarded-For", "CF-Connecting-IP", "Origin"} {
		if v := outer.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	if headers, okk := msg["headers"].(map[string]any); okk {
		for k, v := range headers {
			lk := strings.ToLower(k)
			if e2eOuterHeaders[lk] {
				continue
			}
			req.Header.Set(k, fmt.Sprintf("%v", v))
		}
	}
	if ct := req.Header.Get("Content-Type"); ct == "" && len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := newCappedRecorder(e2eMaxResponse)
	s.Handler().ServeHTTP(rec, req)
	respHeaders := [][]string{}
	for k, vals := range rec.Header() {
		for _, v := range vals {
			respHeaders = append(respHeaders, []string{k, v})
		}
	}
	reply(map[string]any{
		"id": rid, "t": "http", "status": rec.code, "headers": respHeaders,
		"body": base64.StdEncoding.EncodeToString(rec.buf.Bytes()),
	})
}

type e2eInnerWS struct {
	conn *websocket.Conn
}

// e2eLocalHost 返回本机实际监听地址，禁止按请求 Host 拨号（避免 SSRF）。
func (s *Server) e2eLocalHost(outer *http.Request) string {
	if la, ok := outer.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil && la.String() != "" {
		return la.String()
	}
	host := s.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, fmt.Sprintf("%d", s.Port))
}

func (s *Server) e2eWSBridge(ctx context.Context, outer *http.Request, msg map[string]any, rid int, reply func(map[string]any), inner map[int]*e2eInnerWS, mu *sync.Mutex) {
	path := str(msg, "path")
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u, err := url.Parse("ws://" + s.e2eLocalHost(outer) + path)
	if err != nil {
		reply(map[string]any{"id": rid, "t": "close", "code": 1008})
		return
	}
	if outer.TLS != nil {
		u.Scheme = "wss"
	}
	hdr := http.Header{}
	// 保留外层来源信息，避免内层看起来像本机直连
	for _, k := range []string{"X-Forwarded-For", "CF-Connecting-IP"} {
		if v := outer.Header.Get(k); v != "" {
			hdr.Set(k, v)
		}
	}
	if headers, okk := msg["headers"].(map[string]any); okk {
		for k, v := range headers {
			lk := strings.ToLower(k)
			if lk == "host" || lk == "origin" {
				continue
			}
			if lk == "cookie" {
				hdr.Set("Cookie", fmt.Sprintf("%v", v))
				continue
			}
			hdr.Set(k, fmt.Sprintf("%v", v))
		}
	}
	dialer := websocket.Dialer{
		HandshakeTimeout: e2eInnerDialLimit,
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: true},
	}
	if sp, okk := msg["subprotocols"].([]any); okk {
		for _, x := range sp {
			dialer.Subprotocols = append(dialer.Subprotocols, fmt.Sprintf("%v", x))
		}
	}
	dctx, dcancel := context.WithTimeout(ctx, e2eInnerDialLimit)
	conn, resp, err := dialer.DialContext(dctx, u.String(), hdr)
	dcancel()
	if err != nil {
		code := 1008
		if resp != nil && resp.StatusCode != 0 {
			code = 1011
		}
		reply(map[string]any{"id": rid, "t": "close", "code": code})
		return
	}
	mu.Lock()
	if old := inner[rid]; old != nil && old.conn != conn {
		_ = old.conn.Close()
	}
	inner[rid] = &e2eInnerWS{conn: conn}
	mu.Unlock()
	reply(map[string]any{"id": rid, "t": "open"})
	// 通道/连接结束时主动关闭内层连接
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer close(done)
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if mt == websocket.TextMessage {
			reply(map[string]any{"id": rid, "t": "msg", "data": string(data)})
		} else {
			reply(map[string]any{"id": rid, "t": "msg", "data": base64.StdEncoding.EncodeToString(data)})
		}
	}
	mu.Lock()
	if cur := inner[rid]; cur != nil && cur.conn == conn {
		delete(inner, rid)
	}
	mu.Unlock()
	reply(map[string]any{"id": rid, "t": "close", "code": 1000})
}
