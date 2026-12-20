// Package context 移植 shelldeck/context.py 的存储层与检索核心：项目、任务、状态、记忆、决策、
// 事件、项目关系与 FTS5 全文检索。数据库为独立的 <config>/context.db（Open 传入路径）。
package context

import (
	stdctx "context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

// ---------------------------------------------------------------------------------------------- constants

// KnowledgeTypes 对应 context.py 的 KNOWLEDGE_TYPES。
var KnowledgeTypes = map[string]bool{
	"architecture": true, "api": true, "database": true, "authentication": true, "deployment": true,
	"infrastructure": true, "configuration": true, "testing": true, "convention": true, "pattern": true,
	"bug": true, "gotcha": true, "decision": true, "dependency": true, "security": true,
	"performance": true, "domain": true, "workflow": true, "note": true, "discovery": true,
}

// Statuses 对应 context.py 的 STATUSES。
var Statuses = []string{"NEW", "VERIFIED", "STALE", "REVIEWED", "INVALIDATED"}

// TaskStatuses 对应 context.py 的 TASK_STATUSES。
var TaskStatuses = []string{"TODO", "IN_PROGRESS", "BLOCKED", "DONE", "CANCELLED"}

// EventTypes 对应 context.py 的 EVENT_TYPES。
var EventTypes = map[string]bool{
	"SESSION_START": true, "SESSION_STOP": true, "PROMPT": true, "PLAN": true, "PLAN_UPDATE": true,
	"FILE_READ": true, "FILE_EDIT": true, "FILE_CREATE": true, "FILE_DELETE": true, "COMMAND": true,
	"COMMAND_RESULT": true, "TEST": true, "TEST_RESULT": true, "ERROR": true, "DISCOVERY": true,
	"DECISION": true, "NOTE": true, "AGENT_MESSAGE": true, "HANDOFF": true, "HANDOFF_RECEIVED": true,
	"HANDOFF_DONE": true, "TASK_START": true, "TASK_UPDATE": true, "TASK_COMPLETE": true,
}

// Relations 对应 context.py 的 RELATIONS。
var Relations = map[string]bool{
	"related-to": true, "depends-on": true, "uses-pattern": true, "shares-database-with": true,
}

// Confidence 对应 context.py 的 CONFIDENCE。
var Confidence = map[string]float64{"remember": 0.9, "discover": 0.8, "verified": 0.95}

// 兼容 context.py 原名的别名。
var (
	KNOWLEDGE_TYPES = KnowledgeTypes
	STATUSES        = Statuses
	TASK_STATUSES   = TaskStatuses
	EVENT_TYPES     = EventTypes
	RELATIONS       = Relations
	CONFIDENCE      = Confidence
)

const (
	MaxText            = 8000
	MaxEvents          = 500
	DefaultBudgetChars = 6000
)

// Budget 渲染上下文包时各部分的字符预算比例。
var Budget = map[string]float64{"task": 0.10, "state": 0.20, "memory": 0.20, "handoff": 0.20, "knowledge": 0.20, "events": 0.10}

const (
	MAX_TEXT             = MaxText
	MAX_EVENTS           = MaxEvents
	DEFAULT_BUDGET_CHARS = DefaultBudgetChars
)

var BUDGET = Budget

var (
	statusSet       = map[string]bool{"NEW": true, "VERIFIED": true, "STALE": true, "REVIEWED": true, "INVALIDATED": true}
	taskStatusSet   = map[string]bool{"TODO": true, "IN_PROGRESS": true, "BLOCKED": true, "DONE": true, "CANCELLED": true}
	normStop        = map[string]bool{"the": true, "a": true, "an": true, "is": true, "are": true, "contains": true, "includes": true, "has": true, "have": true}
	normWordRE      = regexp.MustCompile(`[\p{L}\p{N}_]+`)
	ftsWordRE       = regexp.MustCompile(`[\p{L}\p{N}_]+`)
	sensitiveFileRE = regexp.MustCompile(`(?i)(^|[\\/])(\.env(\..*)?|.*\.pem|.*\.key|credentials\..*|secrets\..*|id_rsa.*|id_ed25519.*)$`)
	secretREs       = []*regexp.Regexp{
		regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(-----END [A-Z ]*PRIVATE KEY-----|$)`),
		regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
		regexp.MustCompile(`\bsk-(ant-)?[A-Za-z0-9_-]{16,}\b`),
		regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`),
		regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`),
		regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s:/@]+:[^\s@]+@`),
	}
	assignRE = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|cookie|credential)s?)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
)

// ---------------------------------------------------------------------------------------------- secrets

// Redact 按 context.py 的 SENSITIVE_FILE/_SECRETS/_ASSIGN 规则移除敏感信息。
func Redact(text string) string {
	for _, rx := range secretREs {
		text = rx.ReplaceAllString(text, "[REDACTED]")
	}
	return assignRE.ReplaceAllStringFunc(text, func(m string) string {
		g := assignRE.FindStringSubmatch(m)
		if len(g) < 4 {
			return m
		}
		return g[1] + g[2] + "[REDACTED]"
	})
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

func cleanText(text string, limit int) string {
	text = strings.TrimSpace(Redact(text))
	return truncateRunes(text, limit)
}

// ---------------------------------------------------------------------------------------------- storage

// Store 持有 context 数据库连接。
type Store struct {
	db  *sql.DB
	fts bool
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, path TEXT NOT NULL UNIQUE,
	repository TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	agent TEXT, started_at TEXT NOT NULL, ended_at TEXT, status TEXT NOT NULL DEFAULT 'active');
CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	session_id TEXT, title TEXT NOT NULL, objective TEXT, plan TEXT, status TEXT NOT NULL DEFAULT 'IN_PROGRESS',
	created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS state (project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
	step TEXT, next_action TEXT, last_error TEXT, tests TEXT, agent TEXT, session_id TEXT, git_json TEXT,
	updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS knowledge (id TEXT PRIMARY KEY, scope TEXT NOT NULL DEFAULT 'PROJECT',
	project_id TEXT REFERENCES projects(id) ON DELETE CASCADE, type TEXT NOT NULL, topic TEXT, title TEXT NOT NULL,
	content TEXT NOT NULL, norm TEXT NOT NULL, confidence REAL NOT NULL, status TEXT NOT NULL DEFAULT 'NEW',
	created_by TEXT, session_id TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, verified_at TEXT,
	UNIQUE (project_id, norm));
CREATE TABLE IF NOT EXISTS decisions (id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	title TEXT NOT NULL, decision TEXT NOT NULL, reason TEXT, alternatives TEXT, consequence TEXT,
	created_by TEXT, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY AUTOINCREMENT, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	session_id TEXT, agent TEXT, type TEXT NOT NULL, timestamp TEXT NOT NULL, payload TEXT, importance INTEGER NOT NULL DEFAULT 1);
CREATE INDEX IF NOT EXISTS idx_ctx_events ON events(project_id, id);
CREATE TABLE IF NOT EXISTS relationships (id TEXT PRIMARY KEY, source_type TEXT NOT NULL, source_id TEXT NOT NULL,
	relation TEXT NOT NULL, target_type TEXT NOT NULL, target_id TEXT NOT NULL,
	UNIQUE (source_type, source_id, relation, target_type, target_id));
CREATE TABLE IF NOT EXISTS source_references (id TEXT PRIMARY KEY, knowledge_id TEXT NOT NULL REFERENCES knowledge(id) ON DELETE CASCADE,
	project_id TEXT, file_path TEXT NOT NULL, file_hash TEXT, line_start INTEGER, line_end INTEGER);
`

func escapeDSNPath(p string) string {
	r := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23", " ", "%20")
	return r.Replace(p)
}

// Open 打开（或创建）context 数据库，建表并尝试创建 FTS5 虚表；FTS5 不可用时回退 LIKE 模式。
func Open(path string) (*Store, error) {
	dsn := "file:" + escapeDSNPath(filepath.ToSlash(path)) +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db}
	if _, err := db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS search USING fts5(kind UNINDEXED, ref_id UNINDEXED, project_id UNINDEXED, title, body)`); err != nil {
		log.Printf("context: FTS5 unavailable, using LIKE fallback: %v", err)
	} else {
		s.fts = true
	}
	return s, nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// HasFTS 报告 FTS5 是否可用（否则 Recall 使用 LIKE 回退）。
func (s *Store) HasFTS() bool { return s.fts }

func nowISO() string { return time.Now().UTC().Format(time.RFC3339) }

func newID(prefix string) string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return prefix + fmt.Sprintf("%08x", time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(b)
}

// normText 是措辞无关的去重键（"JWT contains tenant_id" == "jwt includes tenant_id."）。
func normText(text string) string {
	words := normWordRE.FindAllString(strings.ToLower(text), -1)
	out := make([]string, 0, len(words))
	for _, w := range words {
		if !normStop[w] {
			out = append(out, w)
		}
	}
	joined := strings.Join(out, " ")
	if joined == "" {
		// 纯符号/表情等无词文本回退到原文小写，避免不同内容共享空规范键互相覆盖
		joined = strings.Join(strings.Fields(strings.ToLower(text)), " ")
	}
	return joined
}

func (s *Store) indexKnowledge(tx *sql.Tx, kind, refID, projectID, title, body string) error {
	if !s.fts {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM search WHERE kind = ? AND ref_id = ?`, kind, refID); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO search (kind, ref_id, project_id, title, body) VALUES (?, ?, ?, ?, ?)`,
		kind, refID, projectID, title, body)
	return err
}

func (s *Store) touch(tx *sql.Tx, projectID string) error {
	_, err := tx.Exec(`UPDATE projects SET updated_at = ? WHERE id = ?`, nowISO(), projectID)
	return err
}

// ---------------------------------------------------------------------------------------------- helpers

func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func pathWithin(child, parent string) bool {
	if child == parent {
		return true
	}
	sep := string(filepath.Separator)
	if strings.HasPrefix(child, parent+sep) {
		return true
	}
	if runtime.GOOS == "windows" {
		c := strings.ToLower(filepath.Clean(child))
		p := strings.ToLower(filepath.Clean(parent))
		return c == p || strings.HasPrefix(c, strings.TrimRight(p, `\/`)+sep)
	}
	return false
}

func gitCmdRaw(root string, args ...string) string {
	ctx, cancel := stdctx.WithTimeout(stdctx.Background(), 3*time.Second)
	defer cancel()
	all := append([]string{"-C", root}, args...)
	cmd := exec.CommandContext(ctx, "git", all...)
	cmd.SysProcAttr = hiddenAttr()
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func gitCmd(root string, args ...string) string {
	return strings.TrimSpace(gitCmdRaw(root, args...))
}

// hashFile 流式计算文件哈希（不把整个文件读入内存）。
func hashFile(file string) *string {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil
	}
	out := hex.EncodeToString(h.Sum(nil)[:8])
	return &out
}

func pyTrimRight(s string) string {
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

func nsToAny(ns sql.NullString) any {
	if ns.Valid {
		return ns.String
	}
	return nil
}

func nsVal(ns sql.NullString) string {
	if ns.Valid {
		return ns.String
	}
	return ""
}

func strVal(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func boolVal(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func stringList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			} else if item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	}
	return nil
}

func mapSlice(v any) []map[string]any {
	switch x := v.(type) {
	case []map[string]any:
		return x
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

// ---------------------------------------------------------------------------------------------- projects

// Project 是 context 项目行（list_projects 会填充 Knowledge/Task）。
type Project struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Path       string         `json:"path"`
	Repository *string        `json:"repository"`
	CreatedAt  string         `json:"created_at"`
	UpdatedAt  string         `json:"updated_at"`
	Knowledge  int            `json:"knowledge,omitempty"`
	Task       map[string]any `json:"task,omitempty"`
}

// ProjectRef 是已知的 shelldeck 项目（供 ProjectFor 匹配 cwd）。
type ProjectRef struct {
	Path string
	Name string
}

func scanProject(sc scanner) (Project, error) {
	var p Project
	var repo sql.NullString
	err := sc.Scan(&p.ID, &p.Name, &p.Path, &repo, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return p, err
	}
	if repo.Valid {
		s := repo.String
		p.Repository = &s
	}
	return p, nil
}

// GitState 返回 branch/commit/dirty/changed/repository；非 git 目录返回空 map。
func (s *Store) GitState(root string) map[string]any {
	branch := gitCmd(root, "rev-parse", "--abbrev-ref", "HEAD")
	if branch == "" {
		return map[string]any{}
	}
	status := gitCmdRaw(root, "status", "--porcelain")
	changed := make([]string, 0)
	for _, line := range strings.Split(status, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if len(line) > 3 {
			changed = append(changed, line[3:])
		}
	}
	filtered := make([]string, 0, min(len(changed), 50))
	for _, c := range changed {
		if sensitiveFileRE.MatchString(c) {
			continue
		}
		filtered = append(filtered, c)
		if len(filtered) >= 50 {
			break
		}
	}
	return map[string]any{
		"branch":     branch,
		"commit":     gitCmd(root, "rev-parse", "--short", "HEAD"),
		"dirty":      len(changed) > 0,
		"changed":    filtered,
		"repository": gitCmd(root, "remote", "get-url", "origin"),
	}
}

// ProjectFor 取包含 cwd 的最深已知项目（refs + 已登记项目），否则 git 顶层或 cwd 本身，首次登记。
func (s *Store) ProjectFor(cwd string, refs []ProjectRef) (Project, error) {
	if strings.TrimSpace(cwd) == "" {
		return Project{}, errors.New("cwd_required")
	}
	here := resolvePath(cwd)
	type knownRef struct{ path, name string }
	known := make([]knownRef, 0, len(refs))
	for _, r := range refs {
		if strings.TrimSpace(r.Path) == "" {
			continue
		}
		known = append(known, knownRef{resolvePath(r.Path), r.Name})
	}
	rows, err := s.db.Query(`SELECT path, name FROM projects`)
	if err != nil {
		return Project{}, err
	}
	for rows.Next() {
		var p, n string
		if err := rows.Scan(&p, &n); err != nil {
			rows.Close()
			return Project{}, err
		}
		known = append(known, knownRef{resolvePath(p), n})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Project{}, err
	}
	rows.Close()

	var hit *knownRef
	hitLen := -1
	for i := range known {
		k := &known[i]
		if (k.path == here || pathWithin(here, k.path)) && len(k.path) > hitLen {
			hit = k
			hitLen = len(k.path)
		}
	}
	var root, label string
	if hit != nil {
		root, label = hit.path, hit.name
	} else {
		top := gitCmd(here, "rev-parse", "--show-toplevel")
		if top != "" {
			root = resolvePath(top)
		} else {
			root = here
		}
		label = filepath.Base(root)
		if label == "" || label == "." || label == string(filepath.Separator) {
			label = root
		}
	}

	row := s.db.QueryRow(`SELECT id, name, path, repository, created_at, updated_at FROM projects WHERE path = ?`, root)
	p, err := scanProject(row)
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Project{}, err
	}
	now := nowISO()
	var repo *string
	if r := gitCmd(root, "remote", "get-url", "origin"); r != "" {
		repo = &r
	}
	p = Project{ID: newID("p"), Name: label, Path: root, Repository: repo, CreatedAt: now, UpdatedAt: now}
	if _, err := s.db.Exec(`INSERT INTO projects (id, name, path, repository, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Path, repo, p.CreatedAt, p.UpdatedAt); err != nil {
		return Project{}, err
	}
	return p, nil
}

// GetProject 按 id 取项目；不存在返回 (nil, nil)。
func (s *Store) GetProject(id string) (*Project, error) {
	row := s.db.QueryRow(`SELECT id, name, path, repository, created_at, updated_at FROM projects WHERE id = ?`, id)
	p, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ListProjects 列出全部项目（按 updated_at 降序），附带 knowledge 数与最新 task。
func (s *Store) ListProjects() ([]Project, error) {
	rows, err := s.db.Query(`SELECT id, name, path, repository, created_at, updated_at FROM projects ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	out := make([]Project, 0)
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range out {
		p := &out[i]
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM knowledge WHERE project_id = ? AND status != 'INVALIDATED'`, p.ID).Scan(&p.Knowledge); err != nil {
			return nil, err
		}
		var title, status string
		err := s.db.QueryRow(`SELECT title, status FROM tasks WHERE project_id = ? ORDER BY updated_at DESC LIMIT 1`, p.ID).Scan(&title, &status)
		if err == nil {
			p.Task = map[string]any{"title": title, "status": status}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------------------------- writes

// MemoryOpts 是 RecordMemory 的选项；Kind 默认 remember，Type 默认 note，Scope 默认 PROJECT。
type MemoryOpts struct {
	Kind, Type, Topic, Title string
	Files                    []string
	Agent, SessionID, Scope  string
}

// RecordMemory 存储事实/发现；同项目同规范文本更新而不重复，跨项目保持独立。
func (s *Store) RecordMemory(project Project, text string, opts MemoryOpts) (map[string]any, error) {
	content := cleanText(text, MaxText)
	if content == "" {
		return nil, errors.New("text_required")
	}
	kind := opts.Kind
	if kind == "" {
		kind = "remember"
	}
	typ := opts.Type
	if typ == "" {
		typ = "note"
	}
	if !KnowledgeTypes[typ] {
		return nil, errors.New("invalid_type")
	}
	scope := strings.ToUpper(opts.Scope)
	if scope != "GLOBAL" && scope != "PROJECT" {
		scope = "PROJECT"
	}
	title := cleanText(opts.Title, 120)
	if title == "" {
		first := content
		if i := strings.IndexAny(content, "\r\n"); i >= 0 {
			first = content[:i]
		}
		title = truncateRunes(first, 80)
	}
	topicClean := cleanText(opts.Topic, 60)
	conf, ok := Confidence[kind]
	if !ok {
		conf = 0.8
	}
	norm, now := normText(content), nowISO()

	// 在开启写事务之前完成文件哈希计算，避免长时间持有 SQLite 写锁
	type fileRef struct {
		rel  string
		hash any
	}
	refs := make([]fileRef, 0, len(opts.Files))
	root := resolvePath(project.Path)
	seenRel := map[string]bool{}
	for _, f := range opts.Files {
		rel := strings.TrimSpace(f)
		if rel == "" || sensitiveFileRE.MatchString(rel) || seenRel[rel] {
			continue // 永不引用敏感文件
		}
		seenRel[rel] = true
		var full string
		if filepath.IsAbs(rel) {
			full = resolvePath(rel)
		} else {
			full = resolvePath(filepath.Join(root, rel))
		}
		if full == root || !pathWithin(full, root) {
			continue
		}
		var fileHash any
		if h := hashFile(full); h != nil {
			fileHash = *h
		}
		refs = append(refs, fileRef{rel: rel, hash: fileHash})
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var kid string
	err = tx.QueryRow(`SELECT id FROM knowledge WHERE project_id = ? AND norm = ?`, project.ID, norm).Scan(&kid)
	switch {
	case err == nil:
		if _, err := tx.Exec(`UPDATE knowledge SET updated_at = ?, confidence = MAX(confidence, ?),
			status = CASE WHEN status IN ('STALE', 'INVALIDATED') THEN 'NEW' ELSE status END WHERE id = ?`,
			now, conf, kid); err != nil {
			return nil, err
		}
	case errors.Is(err, sql.ErrNoRows):
		kid = newID("k")
		var topicVal, agentVal, sessionVal any
		if topicClean != "" {
			topicVal = topicClean
		}
		if opts.Agent != "" {
			agentVal = opts.Agent
		}
		if opts.SessionID != "" {
			sessionVal = opts.SessionID
		}
		if _, err := tx.Exec(`INSERT INTO knowledge (id, scope, project_id, type, topic, title, content, norm, confidence, status, created_by, session_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'NEW', ?, ?, ?, ?)`,
			kid, scope, project.ID, typ, topicVal, title, content, norm, conf, agentVal, sessionVal, now, now); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}

	for _, ref := range refs {
		if _, err := tx.Exec(`DELETE FROM source_references WHERE knowledge_id = ? AND file_path = ?`, kid, ref.rel); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO source_references (id, knowledge_id, project_id, file_path, file_hash) VALUES (?, ?, ?, ?, ?)`,
			newID("s"), kid, project.ID, ref.rel, ref.hash); err != nil {
			return nil, err
		}
	}

	if err := s.indexKnowledge(tx, "knowledge", kid, project.ID, title, fmt.Sprintf("%s %s %s", topicClean, typ, content)); err != nil {
		return nil, err
	}
	if err := s.touch(tx, project.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	evType := "NOTE"
	if kind == "discover" {
		evType = "DISCOVERY"
	}
	if err := s.RecordEvent(project, evType, map[string]any{"knowledge": kid}, opts.Agent, opts.SessionID, 3); err != nil {
		return nil, err
	}
	return s.GetKnowledge(kid)
}

// RecordDecision 记录一条决策。
func (s *Store) RecordDecision(project Project, title, decision, reason, alternatives, consequence, agent string) (map[string]any, error) {
	title = cleanText(title, 200)
	if title == "" {
		return nil, errors.New("title_required")
	}
	dec := cleanText(decision, MaxText)
	if dec == "" {
		dec = title
	}
	reasonClean := cleanText(reason, MaxText)
	altClean := cleanText(alternatives, MaxText)
	consClean := cleanText(consequence, MaxText)
	var reasonVal, altVal, consVal, agentVal any
	if reasonClean != "" {
		reasonVal = reasonClean
	}
	if altClean != "" {
		altVal = altClean
	}
	if consClean != "" {
		consVal = consClean
	}
	if agent != "" {
		agentVal = agent
	}
	id, now := newID("d"), nowISO()

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO decisions (id, project_id, title, decision, reason, alternatives, consequence, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, project.ID, title, dec, reasonVal, altVal, consVal, agentVal, now); err != nil {
		return nil, err
	}
	if err := s.indexKnowledge(tx, "decision", id, project.ID, title, fmt.Sprintf("%s %s %s", dec, reasonClean, altClean)); err != nil {
		return nil, err
	}
	if err := s.touch(tx, project.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if err := s.RecordEvent(project, "DECISION", map[string]any{"decision": id}, agent, "", 4); err != nil {
		return nil, err
	}
	row := map[string]any{
		"id": id, "project_id": project.ID, "title": title, "decision": dec,
		"reason": reasonVal, "alternatives": altVal, "consequence": consVal,
		"created_by": agentVal, "created_at": now,
	}
	return row, nil
}

// StateInput 是 SaveState 的输入；nil 指针表示不修改该字段。
type StateInput struct {
	Task, Objective, Plan, Status, Step, NextAction, LastError, Tests, Agent, SessionID *string
	Git                                                                                 bool
}

// SaveState 更新活动任务与当前状态（检查点）；只更新给出的字段，返回 project_context。
func (s *Store) SaveState(project Project, in StateInput) (map[string]any, error) {
	statusUpper := ""
	if in.Status != nil && *in.Status != "" {
		statusUpper = strings.ToUpper(*in.Status)
		if !taskStatusSet[statusUpper] {
			return nil, errors.New("invalid_status")
		}
	}
	now := nowISO()

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// 活动任务
	var existingID, existingTitle string
	var existingObjective, existingPlan sql.NullString
	err = tx.QueryRow(`SELECT id, title, objective, plan FROM tasks
		WHERE project_id = ? AND status NOT IN ('DONE', 'CANCELLED') ORDER BY updated_at DESC LIMIT 1`, project.ID).
		Scan(&existingID, &existingTitle, &existingObjective, &existingPlan)
	hasActive := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	recordType := "TASK_UPDATE"
	var taskID string
	hasTask := false
	idxTitle := ""
	fallbackTitle := ""
	if hasActive {
		hasTask = true
		taskID = existingID
		idxTitle = existingTitle
		fallbackTitle = existingTitle
	}
	if in.Task != nil && *in.Task != "" {
		cleanedTask := cleanText(*in.Task, 200)
		if !hasActive {
			taskID = newID("t")
			var sid any
			if in.SessionID != nil {
				sid = *in.SessionID
			}
			if _, err := tx.Exec(`INSERT INTO tasks (id, project_id, session_id, title, status, created_at, updated_at)
				VALUES (?, ?, ?, ?, 'IN_PROGRESS', ?, ?)`, taskID, project.ID, sid, cleanedTask, now, now); err != nil {
				return nil, err
			}
			hasTask = true
			fallbackTitle = cleanedTask
			recordType = "TASK_START"
		} else if existingTitle != cleanedTask {
			if _, err := tx.Exec(`UPDATE tasks SET title = ? WHERE id = ?`, cleanedTask, taskID); err != nil {
				return nil, err
			}
			recordType = "TASK_UPDATE"
		}
		idxTitle = cleanedTask
		if idxTitle == "" {
			idxTitle = fallbackTitle
		}
	}

	if hasTask {
		sets := make([]string, 0, 8)
		args := make([]any, 0, 8)
		idxObjective := nsVal(existingObjective)
		idxPlan := nsVal(existingPlan)
		if in.Objective != nil {
			v := cleanText(*in.Objective, MaxText)
			sets = append(sets, "objective = ?")
			args = append(args, v)
			if *in.Objective != "" {
				idxObjective = v
			}
		}
		if in.Plan != nil {
			v := cleanText(*in.Plan, MaxText)
			sets = append(sets, "plan = ?")
			args = append(args, v)
			if *in.Plan != "" {
				idxPlan = v
			}
		}
		if statusUpper != "" {
			sets = append(sets, "status = ?")
			args = append(args, statusUpper)
			if statusUpper == "DONE" {
				recordType = "TASK_COMPLETE"
			}
		}
		sets = append(sets, "updated_at = ?")
		args = append(args, now)
		args = append(args, taskID)
		if _, err := tx.Exec(`UPDATE tasks SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
			return nil, err
		}
		if err := s.indexKnowledge(tx, "task", taskID, project.ID, idxTitle, fmt.Sprintf("%s %s", idxObjective, idxPlan)); err != nil {
			return nil, err
		}
	}

	// 状态
	var stStep, stNext, stError, stTests, stAgent, stSession, stGit sql.NullString
	err = tx.QueryRow(`SELECT step, next_action, last_error, tests, agent, session_id, git_json FROM state WHERE project_id = ?`, project.ID).
		Scan(&stStep, &stNext, &stError, &stTests, &stAgent, &stSession, &stGit)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	setNull := func(dst *sql.NullString, v *string) {
		if v == nil {
			return
		}
		cleaned := cleanText(*v, 2000)
		if cleaned == "" {
			*dst = sql.NullString{}
		} else {
			*dst = sql.NullString{String: cleaned, Valid: true}
		}
	}
	setNull(&stStep, in.Step)
	setNull(&stNext, in.NextAction)
	setNull(&stError, in.LastError)
	setNull(&stTests, in.Tests)
	setNull(&stAgent, in.Agent)
	setNull(&stSession, in.SessionID)
	if in.Git {
		b, err := json.Marshal(s.GitState(project.Path))
		if err != nil {
			return nil, err
		}
		stGit = sql.NullString{String: string(b), Valid: true}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO state (project_id, step, next_action, last_error, tests, agent, session_id, git_json, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		project.ID, nsToAny(stStep), nsToAny(stNext), nsToAny(stError), nsToAny(stTests),
		nsToAny(stAgent), nsToAny(stSession), nsToAny(stGit), now); err != nil {
		return nil, err
	}
	if err := s.touch(tx, project.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	var stepVal, statusVal any
	if in.Step != nil {
		stepVal = *in.Step
	}
	if in.Status != nil {
		statusVal = *in.Status
	}
	agent, session := "", ""
	if in.Agent != nil {
		agent = *in.Agent
	}
	if in.SessionID != nil {
		session = *in.SessionID
	}
	if err := s.RecordEvent(project, recordType, map[string]any{"step": stepVal, "status": statusVal}, agent, session, 2); err != nil {
		return nil, err
	}
	return s.ProjectContext(project, "", nil)
}

func (s *Store) cleanPayload(payload map[string]any) string {
	clean := make(map[string]any, len(payload))
	for k, v := range payload {
		if str, ok := v.(string); ok {
			clean[k] = cleanText(str, 600)
		} else {
			clean[k] = v
		}
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return "{}"
	}
	return truncateRunes(string(b), 4000)
}

// RecordEvent 记录事件；校验 EVENT_TYPES，payload 字符串值先脱敏，保留最近 MAX_EVENTS（importance>=3 长期保留）。
func (s *Store) RecordEvent(project Project, typ string, payload map[string]any, agent, sessionID string, importance int) error {
	if !EventTypes[typ] {
		return errors.New("invalid_event_type")
	}
	if importance < 1 {
		importance = 1
	}
	if importance > 5 {
		importance = 5
	}
	var agentVal, sessionVal any
	if agent != "" {
		agentVal = agent
	}
	if sessionID != "" {
		sessionVal = sessionID
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO events (project_id, session_id, agent, type, timestamp, payload, importance) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		project.ID, sessionVal, agentVal, typ, nowISO(), s.cleanPayload(payload), importance); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM events WHERE project_id = ? AND importance < 3 AND id NOT IN
		(SELECT id FROM events WHERE project_id = ? ORDER BY id DESC LIMIT ?)`, project.ID, project.ID, MaxEvents); err != nil {
		return err
	}
	if err := s.touch(tx, project.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// SetKnowledgeStatus 更新知识生命周期状态；VERIFIED/REVIEWED 时重新哈希来源。
func (s *Store) SetKnowledgeStatus(id, status string) (map[string]any, error) {
	st := strings.ToUpper(status)
	if !statusSet[st] {
		return nil, errors.New("invalid_status")
	}
	k, err := s.GetKnowledge(id)
	if err != nil {
		return nil, err
	}
	if k == nil {
		return nil, errors.New("knowledge_not_found")
	}
	now := nowISO()
	if _, err := s.db.Exec(`UPDATE knowledge SET status = ?, updated_at = ?,
		verified_at = CASE WHEN ? IN ('VERIFIED', 'REVIEWED') THEN ? ELSE verified_at END,
		confidence = CASE WHEN ? = 'VERIFIED' THEN MAX(confidence, 0.95) ELSE confidence END WHERE id = ?`,
		st, now, st, now, st, id); err != nil {
		return nil, err
	}
	if st == "VERIFIED" || st == "REVIEWED" {
		var projPath string
		err := s.db.QueryRow(`SELECT path FROM projects WHERE id = ?`, strVal(k, "project_id")).Scan(&projPath)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			for _, ref := range mapSlice(k["sources"]) {
				fp := strVal(ref, "file_path")
				var h any
				if hv := hashFile(filepath.Join(projPath, fp)); hv != nil {
					h = *hv
				}
				if _, err := s.db.Exec(`UPDATE source_references SET file_hash = ? WHERE knowledge_id = ? AND file_path = ?`, h, id, fp); err != nil {
					return nil, err
				}
			}
		}
	}
	return s.GetKnowledge(id)
}

// CheckStale 把来源文件已变更或消失的知识标为 STALE，返回新标记的 id 列表。
func (s *Store) CheckStale(project *Project) ([]string, error) {
	sqlText := `SELECT k.id, r.file_path, r.file_hash, p.path FROM knowledge k
		JOIN source_references r ON r.knowledge_id = k.id
		JOIN projects p ON p.id = k.project_id
		WHERE k.status IN ('NEW', 'VERIFIED', 'REVIEWED')`
	args := []any{}
	if project != nil {
		sqlText += ` AND k.project_id = ?`
		args = append(args, project.ID)
	}
	rows, err := s.db.Query(sqlText, args...)
	if err != nil {
		return nil, err
	}
	type refRow struct {
		id, filePath, projPath string
		hash                   sql.NullString
	}
	refs := make([]refRow, 0)
	for rows.Next() {
		var r refRow
		if err := rows.Scan(&r.id, &r.filePath, &r.hash, &r.projPath); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	marked := make([]string, 0)
	seen := map[string]bool{}
	for _, r := range refs {
		if seen[r.id] {
			continue
		}
		actual := hashFile(filepath.Join(r.projPath, r.filePath))
		equal := false
		if !r.hash.Valid {
			equal = actual == nil
		} else {
			equal = actual != nil && *actual == r.hash.String
		}
		if !equal {
			seen[r.id] = true
			marked = append(marked, r.id)
		}
	}
	if len(marked) > 0 {
		tx, err := s.db.Begin()
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		now := nowISO()
		for _, kid := range marked {
			if _, err := tx.Exec(`UPDATE knowledge SET status = 'STALE', updated_at = ? WHERE id = ?`, now, kid); err != nil {
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	return marked, nil
}

// Relate 建立项目关系（related-to|depends-on|uses-pattern|shares-database-with），不能自关联。
func (s *Store) Relate(project Project, relation string, target Project) error {
	if !Relations[relation] {
		return errors.New("invalid_relation")
	}
	if target.ID == project.ID {
		return errors.New("self_relation")
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO relationships (id, source_type, source_id, relation, target_type, target_id)
		VALUES (?, 'project', ?, ?, 'project', ?)`, newID("r"), project.ID, relation, target.ID)
	return err
}

// ---------------------------------------------------------------------------------------------- reads

// GetKnowledge 按 id 取知识（含 project 名与 sources）；不存在返回 (nil, nil)。
func (s *Store) GetKnowledge(id string) (map[string]any, error) {
	var kid, scope, typ, title, content, status, createdAt, updatedAt string
	var pid, topic, createdBy, sessionID, verifiedAt, project sql.NullString
	var confidence float64
	err := s.db.QueryRow(`SELECT k.id, k.scope, k.project_id, k.type, k.topic, k.title, k.content, k.confidence, k.status,
		k.created_by, k.session_id, k.created_at, k.updated_at, k.verified_at, p.name AS project
		FROM knowledge k LEFT JOIN projects p ON p.id = k.project_id WHERE k.id = ?`, id).
		Scan(&kid, &scope, &pid, &typ, &topic, &title, &content, &confidence, &status,
			&createdBy, &sessionID, &createdAt, &updatedAt, &verifiedAt, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"id": kid, "scope": scope, "project_id": nsToAny(pid), "type": typ, "topic": nsToAny(topic),
		"title": title, "content": content, "confidence": confidence, "status": status,
		"created_by": nsToAny(createdBy), "session_id": nsToAny(sessionID),
		"created_at": createdAt, "updated_at": updatedAt, "verified_at": nsToAny(verifiedAt),
		"project": nsToAny(project),
	}
	rows, err := s.db.Query(`SELECT file_path, file_hash FROM source_references WHERE knowledge_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sources := make([]map[string]any, 0)
	for rows.Next() {
		var fp string
		var fh sql.NullString
		if err := rows.Scan(&fp, &fh); err != nil {
			return nil, err
		}
		sources = append(sources, map[string]any{"file_path": fp, "file_hash": nsToAny(fh)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out["sources"] = sources
	return out, nil
}

// Memory 返回项目记忆（排除 INVALIDATED），按 confidence/updated_at 降序。
func (s *Store) Memory(project Project, limit int) ([]map[string]any, error) {
	rows, err := s.db.Query(`SELECT id FROM knowledge WHERE project_id = ? AND status != 'INVALIDATED'
		ORDER BY confidence DESC, updated_at DESC LIMIT ?`, project.ID, limit)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		k, err := s.GetKnowledge(id)
		if err != nil {
			return nil, err
		}
		if k != nil {
			out = append(out, k)
		}
	}
	return out, nil
}

func scanDecision(sc scanner) (map[string]any, error) {
	var id, pid, title, decision, createdAt string
	var reason, alt, cons, createdBy sql.NullString
	err := sc.Scan(&id, &pid, &title, &decision, &reason, &alt, &cons, &createdBy, &createdAt)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id": id, "project_id": pid, "title": title, "decision": decision,
		"reason": nsToAny(reason), "alternatives": nsToAny(alt), "consequence": nsToAny(cons),
		"created_by": nsToAny(createdBy), "created_at": createdAt,
	}, nil
}

// Decisions 返回项目决策，按创建时间降序。
func (s *Store) Decisions(project Project, limit int) ([]map[string]any, error) {
	rows, err := s.db.Query(`SELECT id, project_id, title, decision, reason, alternatives, consequence, created_by, created_at
		FROM decisions WHERE project_id = ? ORDER BY created_at DESC LIMIT ?`, project.ID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RelatedProjects 返回项目关系（含反向关系，后缀 " (reverse)"）。
func (s *Store) RelatedProjects(project Project) ([]map[string]any, error) {
	rows, err := s.db.Query(
		`SELECT r.relation, p.name, p.id FROM relationships r JOIN projects p ON p.id = r.target_id
		 WHERE r.source_type = 'project' AND r.source_id = ?
		 UNION
		 SELECT r.relation || ' (reverse)', p.name, p.id FROM relationships r JOIN projects p ON p.id = r.source_id
		 WHERE r.target_type = 'project' AND r.target_id = ?`, project.ID, project.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var relation, name, id string
		if err := rows.Scan(&relation, &name, &id); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"relation": relation, "name": name, "id": id})
	}
	return out, rows.Err()
}

// RecentEvents 返回项目最近事件（按 id 降序）。
func (s *Store) RecentEvents(project Project, limit int) ([]map[string]any, error) {
	rows, err := s.db.Query(`SELECT type, timestamp, agent, payload FROM events WHERE project_id = ? ORDER BY id DESC LIMIT ?`, project.ID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var typ, timestamp string
		var agent, payload sql.NullString
		if err := rows.Scan(&typ, &timestamp, &agent, &payload); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"type": typ, "timestamp": timestamp, "agent": nsToAny(agent), "payload": nsToAny(payload),
		})
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------------------------- recall

func ftsQuery(q string, limit int) string {
	seen := map[string]bool{}
	words := make([]string, 0)
	for _, w := range ftsWordRE.FindAllString(strings.ToLower(q), -1) {
		if seen[w] {
			continue
		}
		seen[w] = true
		words = append(words, w)
		if len(words) >= limit {
			break
		}
	}
	quoted := make([]string, 0, len(words))
	for _, w := range words {
		quoted = append(quoted, `"`+w+`"`)
	}
	return strings.Join(quoted, " OR ")
}

type recallHit struct {
	kind, refID string
	projectID   sql.NullString
	score       float64
}

type recallResult struct {
	m     map[string]any
	score float64
}

// Recall 跨项目检索知识与决策、任务；当前项目 1.5、相关项目 1.25、其他 1.0 加权，结果带 relevance。
// 可选第 5 个参数 includeStale 控制是否保留 STALE 条目（默认 true，对齐 context.py）。
func (s *Store) Recall(query string, project *Project, limit int, extra []string, includeStale ...bool) ([]map[string]any, error) {
	keepStale := true
	if len(includeStale) > 0 {
		keepStale = includeStale[0]
	}
	wordsLimit := 12
	if len(extra) > 0 {
		wordsLimit = 30
	}
	parts := append([]string{query}, extra...)
	q := ftsQuery(strings.Join(parts, " "), wordsLimit)
	if q == "" {
		return []map[string]any{}, nil
	}
	related := map[string]bool{}
	if project != nil {
		rels, err := s.RelatedProjects(*project)
		if err != nil {
			return nil, err
		}
		for _, r := range rels {
			related[strVal(r, "id")] = true
		}
	}

	hits := make([]recallHit, 0)
	if s.fts {
		rows, err := s.db.Query(`SELECT kind, ref_id, project_id, bm25(search) AS score FROM search WHERE search MATCH ? ORDER BY score LIMIT ?`, q, limit*4)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h recallHit
			if err := rows.Scan(&h.kind, &h.refID, &h.projectID, &h.score); err != nil {
				rows.Close()
				return nil, err
			}
			h.score = -h.score
			hits = append(hits, h)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	} else {
		like := "%" + strings.ToLower(query) + "%"
		rows, err := s.db.Query(`SELECT id, project_id FROM knowledge WHERE lower(content) LIKE ? OR lower(title) LIKE ? LIMIT ?`, like, like, limit*4)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h recallHit
			h.kind = "knowledge"
			h.score = 1.0
			if err := rows.Scan(&h.refID, &h.projectID); err != nil {
				rows.Close()
				return nil, err
			}
			hits = append(hits, h)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	names := map[string]string{}
	rows, err := s.db.Query(`SELECT id, name FROM projects`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return nil, err
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	results := make([]recallResult, 0, len(hits))
	for _, h := range hits {
		pid := ""
		if h.projectID.Valid {
			pid = h.projectID.String
		}
		boost := 1.0
		if project != nil && pid == project.ID {
			boost = 1.5
		} else if related[pid] {
			boost = 1.25
		}
		var projName any
		if n, ok := names[pid]; ok {
			projName = n
		}
		switch h.kind {
		case "knowledge":
			k, err := s.GetKnowledge(h.refID)
			if err != nil {
				return nil, err
			}
			if k == nil {
				continue
			}
			status := strVal(k, "status")
			if status == "INVALIDATED" || (status == "STALE" && !keepStale) {
				continue
			}
			conf, _ := k["confidence"].(float64)
			sources := make([]string, 0)
			for _, src := range mapSlice(k["sources"]) {
				sources = append(sources, strVal(src, "file_path"))
			}
			results = append(results, recallResult{
				m: map[string]any{
					"kind": "knowledge", "id": h.refID, "project": projName, "type": k["type"], "title": k["title"],
					"snippet": truncateRunes(strVal(k, "content"), 400), "status": status, "confidence": conf,
					"sources": sources, "created_by": k["created_by"], "updated_at": k["updated_at"],
				},
				score: h.score * boost * conf,
			})
		case "decision":
			row := s.db.QueryRow(`SELECT id, project_id, title, decision, reason, alternatives, consequence, created_by, created_at FROM decisions WHERE id = ?`, h.refID)
			d, err := scanDecision(row)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			results = append(results, recallResult{
				m: map[string]any{
					"kind": "decision", "id": h.refID, "project": projName, "type": "decision", "title": d["title"],
					"snippet": truncateRunes(strVal(d, "decision"), 400), "status": "DECIDED", "confidence": 0.9,
					"sources": []string{}, "created_by": d["created_by"], "updated_at": d["created_at"],
				},
				score: h.score * boost * 0.9,
			})
		case "task":
			var id, pid2, title, status, createdAt, updatedAt string
			var sessionID, objective, plan sql.NullString
			err := s.db.QueryRow(`SELECT id, project_id, session_id, title, objective, plan, status, created_at, updated_at FROM tasks WHERE id = ?`, h.refID).
				Scan(&id, &pid2, &sessionID, &title, &objective, &plan, &status, &createdAt, &updatedAt)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			results = append(results, recallResult{
				m: map[string]any{
					"kind": "task", "id": h.refID, "project": projName, "type": "task", "title": title,
					"snippet": truncateRunes(nsVal(objective), 400), "status": status, "confidence": 0.7,
					"sources": []string{}, "created_by": nil, "updated_at": updatedAt,
				},
				score: h.score * boost * 0.7,
			})
		}
	}

	sort.SliceStable(results, func(i, j int) bool { return results[i].score > results[j].score })
	if limit >= 0 && len(results) > limit {
		results = results[:limit]
	}
	top := 1.0
	if len(results) > 0 && results[0].score > 0 {
		top = results[0].score
	}
	out := make([]map[string]any, 0, len(results))
	for i, r := range results {
		// bm25 在极小索引上接近 0；回退到排名顺序，保证命中不会显示为 0
		if r.score > 0 && r.score/top >= 0.05 {
			r.m["relevance"] = math.Round(r.score/top*100) / 100
		} else {
			r.m["relevance"] = math.Round(1.0/float64(i+2)*100) / 100
		}
		out = append(out, r.m)
	}
	return out, nil
}

// ---------------------------------------------------------------------------------------------- context package

type contextPackage struct {
	project           map[string]any
	task              map[string]any
	state             map[string]any
	memory            []map[string]any
	decisions         []map[string]any
	handoff           map[string]any
	relatedProjects   []map[string]any
	relevantKnowledge []map[string]any
	gitState          map[string]any
	recentEvents      []map[string]any
	stale             []string
}

func (s *Store) buildContext(project Project, query string, handoff map[string]any) (contextPackage, error) {
	var pkg contextPackage
	pkg.project = map[string]any{"id": project.ID, "name": project.Name, "path": project.Path}

	// task：进行中的优先，否则最新
	var tid, pid, title, status, createdAt, updatedAt string
	var sessionID, objective, plan sql.NullString
	err := s.db.QueryRow(`SELECT id, project_id, session_id, title, objective, plan, status, created_at, updated_at FROM tasks
		WHERE project_id = ? ORDER BY CASE WHEN status IN ('DONE', 'CANCELLED') THEN 1 ELSE 0 END, updated_at DESC LIMIT 1`, project.ID).
		Scan(&tid, &pid, &sessionID, &title, &objective, &plan, &status, &createdAt, &updatedAt)
	if err == nil {
		pkg.task = map[string]any{
			"id": tid, "project_id": pid, "session_id": nsToAny(sessionID), "title": title,
			"objective": nsToAny(objective), "plan": nsToAny(plan), "status": status,
			"created_at": createdAt, "updated_at": updatedAt,
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return pkg, err
	}

	// state + git
	pkg.gitState = map[string]any{}
	var stStep, stNext, stError, stTests, stAgent, stSession, stGit sql.NullString
	var stUpdated string
	err = s.db.QueryRow(`SELECT step, next_action, last_error, tests, agent, session_id, git_json, updated_at FROM state WHERE project_id = ?`, project.ID).
		Scan(&stStep, &stNext, &stError, &stTests, &stAgent, &stSession, &stGit, &stUpdated)
	if err == nil {
		pkg.state = map[string]any{
			"project_id": project.ID, "step": nsToAny(stStep), "next_action": nsToAny(stNext),
			"last_error": nsToAny(stError), "tests": nsToAny(stTests), "agent": nsToAny(stAgent),
			"session_id": nsToAny(stSession), "updated_at": stUpdated,
		}
		gitJSON := stGit.String
		if !stGit.Valid || strings.TrimSpace(gitJSON) == "" {
			gitJSON = "{}"
		}
		var g map[string]any
		if err := json.Unmarshal([]byte(gitJSON), &g); err == nil && g != nil {
			pkg.gitState = g
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return pkg, err
	}

	staleIDs, err := s.CheckStale(&project)
	if err != nil {
		return pkg, err
	}
	mem, err := s.Memory(project, 30)
	if err != nil {
		return pkg, err
	}
	dec, err := s.Decisions(project, 10)
	if err != nil {
		return pkg, err
	}
	related, err := s.RelatedProjects(project)
	if err != nil {
		return pkg, err
	}
	relevant := make([]map[string]any, 0)
	if query != "" {
		recs, err := s.Recall(query, &project, 6, nil)
		if err != nil {
			return pkg, err
		}
		for _, r := range recs {
			if strVal(r, "project") != project.Name {
				relevant = append(relevant, r)
			}
		}
	}
	events, err := s.RecentEvents(project, 10)
	if err != nil {
		return pkg, err
	}
	staleTitles := make([]string, 0)
	for _, m := range mem {
		if strVal(m, "status") == "STALE" {
			staleTitles = append(staleTitles, strVal(m, "title"))
		}
	}
	if len(staleTitles) == 0 {
		staleTitles = staleIDs
	}
	if staleTitles == nil {
		staleTitles = make([]string, 0)
	}
	pkg.memory = mem
	pkg.decisions = dec
	pkg.handoff = handoff
	pkg.relatedProjects = related
	pkg.relevantKnowledge = relevant
	pkg.recentEvents = events
	pkg.stale = staleTitles
	return pkg, nil
}

func (pkg contextPackage) toMap(text string) map[string]any {
	return map[string]any{
		"project":            pkg.project,
		"task":               pkg.task,
		"state":              pkg.state,
		"memory":             pkg.memory,
		"decisions":          pkg.decisions,
		"handoff":            pkg.handoff,
		"related_projects":   pkg.relatedProjects,
		"relevant_knowledge": pkg.relevantKnowledge,
		"git_state":          pkg.gitState,
		"recent_events":      pkg.recentEvents,
		"stale":              pkg.stale,
		"text":               text,
	}
}

// ProjectContext 返回任务、状态、记忆、决策、交接、相关项目、相关知识、git 状态、最近事件与预算文本。
func (s *Store) ProjectContext(project Project, query string, handoff map[string]any) (map[string]any, error) {
	pkg, err := s.buildContext(project, query, handoff)
	if err != nil {
		return nil, err
	}
	return pkg.toMap(renderContext(pkg, DefaultBudgetChars)), nil
}

func cutLines(lines []string, budget int) []string {
	out := make([]string, 0, len(lines))
	used := 0
	for _, line := range lines {
		n := utf8.RuneCountInString(line)
		if used+n > budget {
			out = append(out, "  ... (more: sd memory / sd recall)")
			break
		}
		out = append(out, line)
		used += n + 1
	}
	return out
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func handoffNote(event map[string]any) string {
	typ := strVal(event, "type")
	if !strings.HasPrefix(typ, "HANDOFF") {
		return ""
	}
	raw, ok := event["payload"]
	if !ok || raw == nil {
		return ""
	}
	var payloadText string
	switch x := raw.(type) {
	case string:
		payloadText = x
	case map[string]any:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		payloadText = string(b)
	default:
		return ""
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(payloadText), &p); err != nil {
		return ""
	}
	pyVal := func(v any) string {
		if v == nil {
			return "None"
		}
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	text := ""
	if v := p["text"]; v != nil {
		text = pyVal(v)
	}
	note := fmt.Sprintf(": %s %s -> %s [%s] %s", pyVal(p["id"]), pyVal(p["from"]), pyVal(p["to"]), pyVal(p["status"]), truncateRunes(text, 160))
	return pyTrimRight(note)
}

func renderContext(pkg contextPackage, budget int) string {
	share := make(map[string]int, len(Budget))
	for k, v := range Budget {
		share[k] = int(float64(budget) * v)
	}
	out := []string{"SHELLDECK CONTEXT", fmt.Sprintf("Project: %s  (%s)", strVal(pkg.project, "name"), strVal(pkg.project, "path"))}
	if pkg.task != nil {
		t := pkg.task
		lines := []string{fmt.Sprintf("Task [%s]: %s", strVal(t, "status"), strVal(t, "title"))}
		if o := strVal(t, "objective"); o != "" {
			lines = append(lines, "  Objective: "+o)
		}
		if p := strVal(t, "plan"); p != "" {
			lines = append(lines, "  Plan: "+p)
		}
		out = append(out, cutLines(lines, share["task"])...)
	}
	s := pkg.state
	lines := make([]string, 0, 8)
	for _, kv := range [][2]string{
		{"step", "Current step"}, {"next_action", "Next action"}, {"last_error", "Last error"},
		{"tests", "Tests"}, {"agent", "Last agent"}, {"updated_at", "Updated"},
	} {
		if v := strVal(s, kv[0]); v != "" {
			lines = append(lines, fmt.Sprintf("  %s: %s", kv[1], v))
		}
	}
	if len(pkg.gitState) > 0 {
		g := pkg.gitState
		gitLine := fmt.Sprintf("  Git: %s @ %s", strVal(g, "branch"), strVal(g, "commit"))
		if boolVal(g, "dirty") {
			changed := stringList(g["changed"])
			if len(changed) > 8 {
				changed = changed[:8]
			}
			gitLine += " (dirty: " + strings.Join(changed, ", ") + ")"
		}
		lines = append(lines, gitLine)
	}
	if len(lines) > 0 {
		out = append(out, "State:")
		out = append(out, cutLines(lines, share["state"])...)
	}
	if len(pkg.handoff) > 0 {
		h := pkg.handoff
		fromNick := strVal(h, "from_nick")
		if fromNick == "" {
			fromNick = "user"
		}
		task := ""
		if v, ok := h["task"]; ok && v != nil {
			task = squash(fmt.Sprint(v))
		}
		line := fmt.Sprintf("  %v from %s [%v]: %s", pyAny(h["id"]), fromNick, pyAny(h["status"]), task)
		out = append(out, "Hand-off:")
		out = append(out, cutLines([]string{line}, share["handoff"])...)
	}
	if len(pkg.memory) > 0 || len(pkg.decisions) > 0 {
		lines = lines[:0]
		for _, k := range pkg.memory {
			flag := ""
			if strVal(k, "status") == "STALE" {
				flag = " STALE"
			}
			lines = append(lines, fmt.Sprintf("  - [%s%s] %s", strVal(k, "id"), flag, squash(strVal(k, "content"))))
		}
		for _, d := range pkg.decisions {
			line := "  - decision: " + strVal(d, "title")
			if r := strVal(d, "reason"); r != "" {
				line += " (because " + r + ")"
			}
			lines = append(lines, line)
		}
		out = append(out, "Memory and decisions:")
		out = append(out, cutLines(lines, share["memory"])...)
	}
	if len(pkg.relatedProjects) > 0 || len(pkg.relevantKnowledge) > 0 {
		lines = lines[:0]
		for _, r := range pkg.relatedProjects {
			lines = append(lines, fmt.Sprintf("  - %s: %s", strVal(r, "relation"), strVal(r, "name")))
		}
		for _, r := range pkg.relevantKnowledge {
			snippet := truncateRunes(squash(strVal(r, "snippet")), 200)
			lines = append(lines, fmt.Sprintf("  - [%v] %s: %s", pyAny(r["project"]), strVal(r, "title"), snippet))
		}
		out = append(out, "Related (reference only; adapt, don't copy):")
		out = append(out, cutLines(lines, share["knowledge"])...)
	}
	if len(pkg.recentEvents) > 0 {
		lines = lines[:0]
		for _, e := range pkg.recentEvents {
			line := fmt.Sprintf("  %s %s", strVal(e, "timestamp"), strVal(e, "type"))
			if a := strVal(e, "agent"); a != "" {
				line += " by " + a
			}
			line += handoffNote(e)
			lines = append(lines, line)
		}
		out = append(out, "Recent events:")
		out = append(out, cutLines(lines, share["events"])...)
	}
	if len(pkg.stale) > 0 {
		st := pkg.stale
		if len(st) > 5 {
			st = st[:5]
		}
		out = append(out, "Warning: may be stale (source changed): "+strings.Join(st, ", "))
	}
	return strings.Join(out, "\n")
}

func pyAny(v any) any {
	if v == nil {
		return "None"
	}
	return v
}

// writeProjectFile 原子写入投影文件：拒绝写入符号链接目标，先写临时文件再重命名。
func writeProjectFile(folder, name string, data []byte) error {
	target := filepath.Join(folder, name)
	if fi, err := os.Lstat(target); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("拒绝写入符号链接：%s", name)
	}
	tmp, err := os.CreateTemp(folder, "."+name+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, 0o644)
	return os.Rename(tmpName, target)
}

// ProjectFiles 写 <project>/.shelldeck/{STATE,TASK,MEMORY,DECISIONS}.md 与 .gitignore（*）。
// 使用原子写入并拒绝符号链接目录/文件，防止恶意仓库借投影文件覆盖任意文件。
func (s *Store) ProjectFiles(project Project) error {
	if fi, err := os.Stat(project.Path); err != nil || !fi.IsDir() {
		return nil
	}
	folder := filepath.Join(project.Path, ".shelldeck")
	if fi, err := os.Lstat(folder); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝写入符号链接目录：.shelldeck")
		}
		if !fi.IsDir() {
			return fmt.Errorf(".shelldeck 不是目录")
		}
	} else if os.IsNotExist(err) {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return err
		}
	} else {
		return err
	}
	ignore := filepath.Join(folder, ".gitignore")
	if _, err := os.Lstat(ignore); os.IsNotExist(err) {
		if err := writeProjectFile(folder, ".gitignore", []byte("*\n")); err != nil {
			return err
		}
	}
	pkg, err := s.buildContext(project, "", nil)
	if err != nil {
		return err
	}
	t, st, g := pkg.task, pkg.state, pkg.gitState
	head := "<!-- generated by shelldeck from its context database; edit with sd remember/decide/task -->\n"

	state := []string{head, "# Current State\n"}
	for _, kv := range [][2]string{
		{"step", "Current Step"}, {"next_action", "Next Action"}, {"last_error", "Last Error"},
		{"tests", "Tests"}, {"agent", "Active Agent"}, {"session_id", "Session"}, {"updated_at", "Last Updated"},
	} {
		if v := strVal(st, kv[0]); v != "" {
			state = append(state, fmt.Sprintf("## %s\n\n%s\n", kv[1], v))
		}
	}
	if len(g) > 0 {
		gitBody := fmt.Sprintf("## Git\n\nBranch: %s\nCommit: %s\nDirty: %v\n", strVal(g, "branch"), strVal(g, "commit"), boolVal(g, "dirty"))
		for _, c := range stringList(g["changed"]) {
			gitBody += fmt.Sprintf("- %s\n", c)
		}
		state = append(state, gitBody)
	}

	task := []string{head, "# Task\n"}
	if t != nil {
		objective := strVal(t, "objective")
		if objective == "" {
			objective = strVal(t, "title")
		}
		plan := strVal(t, "plan")
		if plan == "" {
			plan = "(none yet)"
		}
		task = append(task,
			fmt.Sprintf("## Objective\n\n%s\n", objective),
			fmt.Sprintf("## Plan\n\n%s\n", plan),
			fmt.Sprintf("## Status\n\n%s\n", strVal(t, "status")),
		)
	} else {
		task = append(task, "No active task.\n")
	}

	mem := []string{head, "# Project Memory\n"}
	for _, k := range pkg.memory {
		src := ""
		if sources := mapSlice(k["sources"]); len(sources) > 0 {
			paths := make([]string, 0, len(sources))
			for _, x := range sources {
				paths = append(paths, strVal(x, "file_path"))
			}
			src = "\n  Sources: " + strings.Join(paths, ", ")
		}
		mem = append(mem, fmt.Sprintf("- **%s** (%s, %s, %s): %s%s\n",
			strVal(k, "title"), strVal(k, "type"), strVal(k, "status"), strVal(k, "id"), strVal(k, "content"), src))
	}

	dec := []string{head, "# Decisions\n"}
	allDecisions, err := s.Decisions(project, 200)
	if err != nil {
		return err
	}
	for _, d := range allDecisions {
		createdAt := strVal(d, "created_at")
		if len(createdAt) > 10 {
			createdAt = createdAt[:10]
		}
		body := fmt.Sprintf("## %s — %s\n\n### Decision\n\n%s\n", createdAt, strVal(d, "title"), strVal(d, "decision"))
		if r := strVal(d, "reason"); r != "" {
			body += fmt.Sprintf("\n### Reason\n\n%s\n", r)
		}
		if a := strVal(d, "alternatives"); a != "" {
			body += fmt.Sprintf("\n### Alternatives Considered\n\n%s\n", a)
		}
		if c := strVal(d, "consequence"); c != "" {
			body += fmt.Sprintf("\n### Consequence\n\n%s\n", c)
		}
		dec = append(dec, body)
	}

	for name, parts := range map[string][]string{
		"STATE.md": state, "TASK.md": task, "MEMORY.md": mem, "DECISIONS.md": dec,
	} {
		if err := writeProjectFile(folder, name, []byte(strings.Join(parts, "\n"))); err != nil {
			return err
		}
	}
	return nil
}
