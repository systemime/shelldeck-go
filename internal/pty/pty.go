// Package pty 封装伪终端会话（Windows ConPTY 与 Unix PTY 均基于 go-pty）。
package pty

import (
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gopty "github.com/aymanbagabas/go-pty"

	"shelldeck/internal/shells"
)

// DefaultScrollback 是滚动缓冲默认保留的字符数（256KB）。
const DefaultScrollback = 256 * 1024

// parentAgentEnv 是从父进程（例如从 Claude Code 启动的服务端）继承的会话级变量前缀；
// 用户配置类变量（如 CLAUDE_CODE_USE_BEDROCK）保留。
var parentAgentEnv = []string{
	"CLAUDECODE", "CLAUDE_PID", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_SESSION_",
	"CLAUDE_CODE_BRIDGE_", "CLAUDE_CODE_MESSAGING_", "CLAUDE_CODE_ENTRYPOINT",
}

// Scrollback 保留终端尾部输出（按字节上限，默认 256KB），按块存储避免大块重复拷贝，
// 并记录 dirty 标记以便只持久化发生变化的会话。
type Scrollback struct {
	mu            sync.Mutex
	limit         int
	chunks        []string
	size          int
	total         int
	dirty         bool
	hasSnapshot   bool
	snapshotTotal int
	snapshotText  string
	restored      string
}

// NewScrollback 创建滚动缓冲；limit <= 0 时使用 256KB。
func NewScrollback(limit int) *Scrollback {
	if limit <= 0 {
		limit = DefaultScrollback
	}
	return &Scrollback{limit: limit}
}

// Add 追加一段输出，并丢弃超出 limit 的最旧字节（保持 UTF-8 边界）。
func (s *Scrollback) Add(data string) {
	if data == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty = true
	s.total += len(data)
	s.chunks = append(s.chunks, data)
	s.size += len(data)
	for len(s.chunks) > 0 && s.size-len(s.chunks[0]) >= s.limit {
		s.size -= len(s.chunks[0])
		s.chunks[0] = ""
		s.chunks = s.chunks[1:]
	}
	if extra := s.size - s.limit; extra > 0 && len(s.chunks) > 0 {
		head := s.chunks[0]
		cut := extra
		// 跳过被截断字符的 UTF-8 续字节，避免留下非法编码
		for cut < len(head) && head[cut]&0xC0 == 0x80 {
			cut++
		}
		if cut >= len(head) {
			s.size -= len(head)
			s.chunks[0] = ""
			s.chunks = s.chunks[1:]
		} else {
			s.chunks[0] = head[cut:]
			s.size -= cut
		}
	}
	if len(s.chunks) == 0 {
		s.chunks = nil
	}
}

// Text 返回当前保留的输出。
func (s *Scrollback) Text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch len(s.chunks) {
	case 0:
		return ""
	case 1:
		return s.chunks[0]
	}
	return strings.Join(s.chunks, "")
}

// truncateTail 保留 UTF-8 字符串尾部最多 limit 字节。
func truncateTail(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := len(text) - limit
	for cut < len(text) && text[cut]&0xC0 == 0x80 {
		cut++
	}
	return text[cut:]
}

// SetRestored 设置上次运行恢复的文本（显示在新 Shell 上方，不属于实时输出流）。
// 长度上限与滚动缓冲一致，防止多次重启后不断累积。
func (s *Scrollback) SetRestored(text string) {
	text = truncateTail(text, s.limit)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.restored != text {
		s.restored = text
		s.dirty = true
	}
}

// Restored 返回上次运行恢复的文本。
func (s *Scrollback) Restored() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restored
}

// SaveSnapshot 保存客户端终端文本（滚动区与屏幕），用于下次重启恢复。
func (s *Scrollback) SaveSnapshot(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(text) > s.limit {
		cut := len(text) - s.limit
		for cut < len(text) && text[cut]&0xC0 == 0x80 {
			cut++
		}
		text = text[cut:]
	}
	s.hasSnapshot = true
	s.snapshotTotal = s.total
	s.snapshotText = text
	s.dirty = true
}

// Persisted 返回应持久化的文本：快照尚新时用快照，否则用恢复文本加原始输出。
func (s *Scrollback) Persisted() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasSnapshot && s.total-s.snapshotTotal < 4096 {
		return s.snapshotText
	}
	if s.restored == "" || len(s.chunks) == 0 {
		if s.restored != "" {
			return s.restored
		}
		return strings.Join(s.chunks, "")
	}
	return truncateTail(s.restored+strings.Join(s.chunks, ""), s.limit)
}

// Dirty 返回自上次清除后是否有变化。
func (s *Scrollback) Dirty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirty
}

// ClearDirty 清除变化标记。
func (s *Scrollback) ClearDirty() {
	s.mu.Lock()
	s.dirty = false
	s.mu.Unlock()
}

// Reset 清空缓冲与快照/恢复状态。
func (s *Scrollback) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chunks = nil
	s.size = 0
	s.total = 0
	s.dirty = false
	s.hasSnapshot = false
	s.snapshotTotal = 0
	s.snapshotText = ""
	s.restored = ""
}

// Session 表示一个 PTY 终端会话。
type Session struct {
	ID, Shell, Cwd string
	Scroll         *Scrollback
	// OnOutput/OnExit 由调用方设置；读协程会并发回调，设置时请通过 Manager 的 Set*Handler。
	OnOutput func(sid, data string)
	OnExit   func(sid string)
	// 指针版回调（供 SpawnWithHandlers 在启动读循环前绑定，回调带会话指针用于身份判断）
	onOutputPtr func(*Session, string)
	onExitPtr   func(*Session)

	mu        sync.RWMutex
	p         gopty.Pty
	cmd       *gopty.Cmd
	pid       int
	ioMu      sync.Mutex
	closeOnce sync.Once
	exitOnce  sync.Once
	exited    atomic.Bool
	done      chan struct{}
}

// PID 返回 Shell 进程号。
func (s *Session) PID() int { return s.pid }

// Alive 返回会话是否仍在运行。
func (s *Session) Alive() bool { return s != nil && !s.exited.Load() }

// Write 向终端写入数据。
func (s *Session) Write(data []byte) error {
	if s == nil || s.exited.Load() {
		return errors.New("会话不存在或已退出")
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	_, err := s.p.Write(data)
	return err
}

// Resize 调整终端大小（cols 列、rows 行）。
func (s *Session) Resize(cols, rows int) error {
	if s == nil {
		return errors.New("会话不存在")
	}
	if cols <= 0 || rows <= 0 {
		return errors.New("无效的终端尺寸")
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	return s.p.Resize(cols, rows)
}

// Close 终止进程并释放 PTY。可重复调用。
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	if !s.exited.Load() {
		s.terminateProcess()
	}
	s.closePTY()
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

// closePTY 幂等地关闭 PTY，用于唤醒阻塞读取的读协程。
func (s *Session) closePTY() {
	s.closeOnce.Do(func() {
		s.ioMu.Lock()
		defer s.ioMu.Unlock()
		if s.p != nil {
			_ = s.p.Close()
		}
	})
}

// finish 标记退出并只触发一次 OnExit。
func (s *Session) finish() {
	s.exited.Store(true)
	s.exitOnce.Do(func() {
		s.mu.RLock()
		cb := s.OnExit
		s.mu.RUnlock()
		if cb != nil {
			safeCall(func() { cb(s.ID) })
		}
		close(s.done)
	})
}

func (s *Session) emitOutput(data string) {
	s.mu.RLock()
	ptrCb := s.onOutputPtr
	cb := s.OnOutput
	s.mu.RUnlock()
	if ptrCb != nil {
		safeCall(func() { ptrCb(s, data) })
	} else if cb != nil {
		safeCall(func() { cb(s.ID, data) })
	}
}

func (s *Session) setOutputHandler(fn func(sid, data string)) {
	s.mu.Lock()
	s.OnOutput = fn
	s.mu.Unlock()
}

func (s *Session) setExitHandler(fn func(sid string)) {
	s.mu.Lock()
	s.OnExit = fn
	s.mu.Unlock()
}

// safeCall 防止回调 panic 杀死读协程导致会话无法收尾。
func safeCall(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("pty 回调 panic: %v", r)
		}
	}()
	fn()
}

// readLoop 阻塞读取 PTY 输出，回调 OnOutput；读错误/EOF 时标记退出并回调 OnExit。
func (s *Session) readLoop() {
	buf := make([]byte, 8192)
	for {
		n, err := s.p.Read(buf)
		if n > 0 {
			data := string(buf[:n])
			// 先回调再写入回滚缓冲：重连快照与实时广播在服务端互斥，可保证每块输出恰好发送一次
			s.emitOutput(data)
			s.Scroll.Add(data)
		}
		if err != nil {
			s.finish()
			return
		}
	}
}

// waitLoop 回收子进程；进程退出后短暂等待残余输出再关闭 PTY 唤醒读循环
// （Windows ConPTY / 残留子进程持有从端时读端不会自行 EOF）。
func (s *Session) waitLoop() {
	_ = s.cmd.Wait()
	select {
	case <-s.done:
	case <-time.After(100 * time.Millisecond):
	}
	s.closePTY()
}

// Manager 管理所有活动 PTY 会话。
type Manager struct {
	mu       sync.RWMutex
	sessions map[string]*Session
}

// NewManager 创建会话管理器。
func NewManager() *Manager {
	return &Manager{sessions: map[string]*Session{}}
}

// Spawn 启动一个新的交互式 Shell 会话；同 id 且仍存活时直接返回已有会话。
func (m *Manager) Spawn(id, kind, wslDistro, cwd string, cols, rows int, env map[string]string, integrationDir string) (*Session, error) {
	return m.spawn(id, kind, wslDistro, cwd, cols, rows, env, integrationDir, nil, nil)
}

// SpawnWithHandlers 与 Spawn 相同，但在启动读协程之前绑定输出/退出回调（带会话指针），
// 避免 Shell 立即输出或退出时丢失首次回调。
func (m *Manager) SpawnWithHandlers(id, kind, wslDistro, cwd string, cols, rows int, env map[string]string, integrationDir string,
	onOutput func(*Session, string), onExit func(*Session)) (*Session, error) {
	return m.spawn(id, kind, wslDistro, cwd, cols, rows, env, integrationDir, onOutput, onExit)
}

func (m *Manager) spawn(id, kind, wslDistro, cwd string, cols, rows int, env map[string]string, integrationDir string,
	onOutput func(*Session, string), onExit func(*Session)) (*Session, error) {
	if existing := m.Get(id); existing != nil && existing.Alive() {
		return existing, nil
	}
	startDir := ""
	if cwd != "" {
		if st, err := os.Stat(cwd); err == nil && st.IsDir() {
			startDir = cwd
		}
	}
	argv, extra, err := shells.Launch(kind, wslDistro, startDir, integrationDir)
	if err != nil {
		return nil, err
	}
	if len(argv) == 0 {
		return nil, errors.New("Shell 启动参数为空")
	}
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 24
	}
	envList := buildEnv(id, extra, env)

	p, err := gopty.New()
	if err != nil {
		return nil, fmt.Errorf("创建伪终端失败: %w", err)
	}
	if err := p.Resize(cols, rows); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("设置终端尺寸失败: %w", err)
	}
	cmd := p.Command(argv[0], argv[1:]...)
	cmd.Dir = startDir
	cmd.Env = envList
	if err := cmd.Start(); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("启动 Shell 失败: %w", err)
	}

	s := &Session{
		ID:          id,
		Shell:       kind,
		Cwd:         startDir,
		Scroll:      NewScrollback(DefaultScrollback),
		p:           p,
		cmd:         cmd,
		pid:         cmd.Process.Pid,
		done:        make(chan struct{}),
		onOutputPtr: onOutput,
		onExitPtr:   onExit,
	}

	m.mu.Lock()
	if existing := m.sessions[id]; existing != nil && existing.Alive() {
		m.mu.Unlock()
		_ = s.Close()
		return existing, nil
	}
	m.sessions[id] = s
	m.mu.Unlock()

	go s.readLoop()
	go s.waitLoop()
	return s, nil
}

// buildEnv 构造子进程环境变量：过滤父 Agent 变量，注入 TERM/TERM_PROGRAM 等默认值，
// 再合并集成环境与调用方传入的环境变量。
func buildEnv(sessionID string, integrationEnv, userEnv map[string]string) []string {
	base := make([]string, 0, len(os.Environ())+8)
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if isParentAgentVar(key) {
			continue
		}
		base = append(base, kv)
	}

	merged := map[string]string{}
	for k, v := range integrationEnv {
		merged[k] = v
	}
	// 仅在未设置时补默认值（TERM 等），Windows 常缺失
	hasKey := func(list []string, k string) bool {
		for _, kv := range list {
			if i := strings.IndexByte(kv, '='); i >= 0 && keyEqual(kv[:i], k) {
				return true
			}
		}
		return false
	}
	if !hasKey(base, "TERM") {
		if _, ok := lookupKey(merged, "TERM"); !ok {
			merged["TERM"] = "xterm-256color"
		}
	}
	if !hasKey(base, "COLORTERM") {
		if _, ok := lookupKey(merged, "COLORTERM"); !ok {
			merged["COLORTERM"] = "truecolor"
		}
	}
	merged["SHELLDECK_SESSION_ID"] = sessionID
	merged["TERM_PROGRAM"] = "shelldeck"
	for k, v := range userEnv {
		merged[k] = v
	}
	return mergeEnv(base, merged)
}

// lookupKey 在 map 中按平台规则（Windows 不区分大小写）查找键。
func lookupKey(m map[string]string, key string) (string, bool) {
	for k := range m {
		if keyEqual(k, key) {
			return k, true
		}
	}
	return "", false
}

func keyEqual(a, b string) bool {
	if isWindows() {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func isWindows() bool { return os.PathSeparator == '\\' }

// mergeEnv 用 set 覆盖 list 中的同名变量（Windows 不区分大小写），再追加新变量。
func mergeEnv(list []string, set map[string]string) []string {
	out := make([]string, 0, len(list)+len(set))
	applied := map[string]bool{}
	for _, kv := range list {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		matched := ""
		found := false
		for k := range set {
			if keyEqual(k, key) {
				matched, found = k, true
				break
			}
		}
		if found {
			if !applied[matched] {
				out = append(out, matched+"="+set[matched])
				applied[matched] = true
			}
			continue
		}
		out = append(out, kv)
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		if !applied[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+set[k])
	}
	return out
}

func isParentAgentVar(key string) bool {
	u := strings.ToUpper(key)
	for _, p := range parentAgentEnv {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// Get 返回指定会话（即使已退出）；不存在时返回 nil。
func (m *Manager) Get(id string) *Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[id]
}

// Alive 返回指定会话是否仍存活。
func (m *Manager) Alive(id string) bool {
	s := m.Get(id)
	return s != nil && s.Alive()
}

// ListAlive 返回所有存活会话的 id。
func (m *Manager) ListAlive() []string {
	m.mu.RLock()
	out := make([]string, 0, len(m.sessions))
	for id, s := range m.sessions {
		if s.Alive() {
			out = append(out, id)
		}
	}
	m.mu.RUnlock()
	sort.Strings(out)
	return out
}

// Write 向指定会话写入数据。
func (m *Manager) Write(id string, data []byte) error {
	s := m.Get(id)
	if s == nil || !s.Alive() {
		return errors.New("会话不存在或已退出")
	}
	return s.Write(data)
}

// Resize 调整指定会话的终端大小。
func (m *Manager) Resize(id string, cols, rows int) error {
	s := m.Get(id)
	if s == nil {
		return errors.New("会话不存在")
	}
	return s.Resize(cols, rows)
}

// Close 关闭并移除指定会话。
func (m *Manager) Close(id string) error {
	m.mu.Lock()
	s := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	if s == nil {
		return nil
	}
	return s.Close()
}

// Forget 仅从映射中移除已退出的会话，不等待或终止进程，用于释放已结束会话占用的内存。
func (m *Manager) Forget(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

// ForgetSession 仅当映射中的会话正是 s 时移除，避免旧会话的退出回调误删同 id 的新会话。
func (m *Manager) ForgetSession(s *Session) {
	if s == nil {
		return
	}
	m.mu.Lock()
	if m.sessions[s.ID] == s {
		delete(m.sessions, s.ID)
	}
	m.mu.Unlock()
}

// KillAll 关闭并移除所有会话。
func (m *Manager) KillAll() {
	m.mu.Lock()
	list := make([]*Session, 0, len(m.sessions))
	for id, s := range m.sessions {
		list = append(list, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range list {
		_ = s.Close()
	}
}

// Scroll 返回指定会话的滚动缓冲。
func (m *Manager) Scroll(id string) *Scrollback {
	s := m.Get(id)
	if s == nil {
		return nil
	}
	return s.Scroll
}

// SetOutputHandler 设置会话的输出回调。
func (m *Manager) SetOutputHandler(id string, fn func(sid, data string)) {
	if s := m.Get(id); s != nil {
		s.setOutputHandler(fn)
	}
}

// SetExitHandler 设置会话的退出回调。
func (m *Manager) SetExitHandler(id string, fn func(sid string)) {
	if s := m.Get(id); s != nil {
		s.setExitHandler(fn)
	}
}
