// Package store 封装 SQLite 持久化，表结构与字段对照原版 shelldeck/db.py。
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	mathrand "math/rand/v2"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"shelldeck/internal/model"
)

const (
	timeLayout     = "2006-01-02T15:04:05.000000+00:00"
	projectColors  = 8
	historyLimit   = 20000
	defaultJobRuns = 50
)

// nicks 是每个终端分配的人名，原样取自 db.py 的 NICKS。
var nicks = []string{
	"Ada", "Alan", "Amara", "Anya", "Arjun", "Asha", "Aiko", "Bea", "Bruno", "Chen", "Chiara", "Dara", "Dev", "Diego",
	"Elif", "Emil", "Esme", "Ezra", "Farah", "Felix", "Freya", "Gus", "Hana", "Hugo", "Ines", "Ivan", "Iris", "Jana",
	"Jonas", "Juno", "Kai", "Kamal", "Kenji", "Kira", "Lars", "Leila", "Lena", "Leo", "Lina", "Luca", "Maya", "Mateo",
	"Mei", "Milo", "Mira", "Nadia", "Nia", "Nico", "Noor", "Omar", "Oona", "Otto", "Priya", "Quinn", "Rafa", "Ravi",
	"Rosa", "Rumi", "Sana", "Sami", "Sven", "Tara", "Theo", "Tomas", "Uma", "Vera", "Wen", "Yara", "Yusuf", "Zara",
	"Zoe", "Ari", "Bo", "Cleo", "Dina", "Eli", "Fina", "Gil", "Hiro", "Ida", "Joss", "Kofi", "Lua", "Nell",
}

// Store 包装 *sql.DB。
type Store struct {
	db *sql.DB
}

// Open 打开（或创建）数据库、执行 schema 并返回 Store。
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
	st := &Store{db: db}
	if err := st.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return st, nil
}

func escapeDSNPath(p string) string {
	r := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23", " ", "%20")
	return r.Replace(p)
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// DB 暴露底层连接。调用方负责正确关闭行/语句。
func (s *Store) DB() *sql.DB { return s.db }

const schemaSQL = `
CREATE TABLE IF NOT EXISTS projects (
	id TEXT PRIMARY KEY,
	path TEXT UNIQUE NOT NULL,
	name TEXT NOT NULL,
	created_at TEXT NOT NULL,
	color INTEGER,
	remote_id TEXT,
	remote_path TEXT,
	workspace TEXT
);
CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL,
	cwd TEXT,
	shell TEXT,
	cols INTEGER,
	rows INTEGER,
	created_at TEXT NOT NULL,
	name TEXT,
	nick TEXT,
	parent TEXT,
	FOREIGN KEY (project_id) REFERENCES projects(id)
);
CREATE TABLE IF NOT EXISTS bookmarks (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	command TEXT NOT NULL,
	project_id TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS idx_bookmarks_project ON bookmarks(project_id);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT
);
CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	description TEXT,
	board_column TEXT DEFAULT 'backlog',
	priority TEXT DEFAULT 'medium',
	due_at TEXT,
	reminder_at TEXT,
	reminder_acknowledged INTEGER DEFAULT 0,
	tags TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tasks_column ON tasks(board_column);
CREATE TABLE IF NOT EXISTS agent_tasks (
	id TEXT PRIMARY KEY,
	project_id TEXT,
	session_id TEXT NOT NULL,
	agent TEXT NOT NULL DEFAULT '',
	agent_session_id TEXT,
	title TEXT NOT NULL,
	goal TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'working',
	note TEXT NOT NULL DEFAULT '',
	current_activity TEXT NOT NULL DEFAULT '',
	cwd TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	started_at TEXT,
	finished_at TEXT,
	parent_task_id TEXT,
	origin TEXT NOT NULL DEFAULT 'hook',
	note_id TEXT,
	note_key TEXT,
	forked_from_task_id TEXT,
	forked_from_node_id TEXT,
	fork_kind TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_agent_tasks_session ON agent_tasks(session_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_agent_tasks_status ON agent_tasks(status, updated_at DESC);
CREATE TABLE IF NOT EXISTS note_todo_links (
	id TEXT PRIMARY KEY,
	note_id TEXT NOT NULL,
	item_key TEXT NOT NULL,
	text TEXT NOT NULL DEFAULT '',
	task_id TEXT NOT NULL,
	created_at TEXT NOT NULL,
	UNIQUE(note_id, item_key)
);
CREATE INDEX IF NOT EXISTS idx_note_todo_links_note ON note_todo_links(note_id);
CREATE INDEX IF NOT EXISTS idx_note_todo_links_task ON note_todo_links(task_id);
CREATE TABLE IF NOT EXISTS task_timeline (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'info',
	external_id TEXT,
	subagent_id TEXT,
	agent_session_id TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY (task_id) REFERENCES agent_tasks(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_task_timeline_task ON task_timeline(task_id, created_at ASC);
CREATE TABLE IF NOT EXISTS scheduled_jobs (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	project_id TEXT NOT NULL,
	command TEXT NOT NULL,
	cron TEXT NOT NULL,
	timezone TEXT DEFAULT 'UTC',
	enabled INTEGER DEFAULT 1,
	timeout_seconds INTEGER DEFAULT 60,
	next_run_on TEXT,
	last_run_on TEXT,
	last_status TEXT DEFAULT 'never_run',
	last_error TEXT,
	last_duration_ms INTEGER,
	total_runs INTEGER DEFAULT 0,
	successful_runs INTEGER DEFAULT 0,
	failed_runs INTEGER DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_scheduled_jobs_project ON scheduled_jobs(project_id);
CREATE TABLE IF NOT EXISTS job_runs (
	id TEXT PRIMARY KEY,
	job_id TEXT NOT NULL,
	run_at TEXT NOT NULL,
	status TEXT NOT NULL,
	exit_code INTEGER,
	output TEXT,
	error TEXT,
	duration_ms INTEGER,
	created_at TEXT NOT NULL,
	FOREIGN KEY (job_id) REFERENCES scheduled_jobs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_job_runs_job_id ON job_runs(job_id);
CREATE TABLE IF NOT EXISTS auth_sessions (
	token_hash TEXT PRIMARY KEY,
	created_at REAL NOT NULL,
	last_seen REAL NOT NULL,
	client TEXT,
	via TEXT,
	kind TEXT
);
CREATE TABLE IF NOT EXISTS push_tokens (
	token TEXT PRIMARY KEY,
	session_hash TEXT NOT NULL,
	created_at REAL NOT NULL
);
CREATE TABLE IF NOT EXISTS trusted_devices (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	topic TEXT NOT NULL,
	key TEXT NOT NULL,
	created_at REAL NOT NULL,
	last_seen REAL
);
CREATE TABLE IF NOT EXISTS commands (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT,
	project_id TEXT,
	cwd TEXT,
	command TEXT NOT NULL,
	exit_code INTEGER,
	duration_ms INTEGER,
	started_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_commands_started ON commands(started_at);
CREATE TABLE IF NOT EXISTS remotes (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	kind TEXT NOT NULL,
	host TEXT NOT NULL,
	user TEXT NOT NULL DEFAULT '',
	port INTEGER,
	identity TEXT NOT NULL DEFAULT '',
	project_id TEXT,
	created_at TEXT NOT NULL,
	last_used_at TEXT
);
CREATE TABLE IF NOT EXISTS scratch (
	id TEXT PRIMARY KEY,
	body TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS handoffs (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL,
	from_sid TEXT,
	from_nick TEXT,
	to_sid TEXT,
	to_nick TEXT,
	agent TEXT,
	model TEXT,
	task TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'open',
	result TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_handoffs_project ON handoffs(project_id);
CREATE TABLE IF NOT EXISTS agent_sessions (
	session_id TEXT PRIMARY KEY,
	agent TEXT NOT NULL,
	source TEXT NOT NULL,
	integration_version INTEGER,
	native_session_id TEXT,
	resume_argv_json TEXT,
	metadata_json TEXT,
	last_state TEXT NOT NULL DEFAULT 'unknown',
	last_seen_at TEXT NOT NULL,
	resume_enabled INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
);
`

// migrate 处理旧库缺列与数据回填，对照 db.py 的 init_db()。
func (s *Store) migrate() error {
	if _, err := s.db.Exec(`DELETE FROM auth_sessions WHERE via LIKE 'share:%'`); err != nil {
		return err
	}
	cols := map[string]bool{}
	addCols := func(table string, wanted map[string]string) error {
		rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			return err
		}
		defer rows.Close()
		cols = map[string]bool{}
		for rows.Next() {
			var cid, notnull, pk int
			var name, typ string
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				return err
			}
			cols[name] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for col, ddl := range wanted {
			if !cols[col] {
				if _, err := s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, col, ddl)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := addCols("sessions", map[string]string{"name": "TEXT", "nick": "TEXT", "parent": "TEXT"}); err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT id FROM sessions WHERE nick IS NULL ORDER BY created_at`)
	if err != nil {
		return err
	}
	var missingNicks []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		missingNicks = append(missingNicks, id)
	}
	rows.Close()
	for _, sid := range missingNicks {
		nick, err := s.freeNick()
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE sessions SET nick = ? WHERE id = ?`, nick, sid); err != nil {
			return err
		}
	}
	if err := addCols("auth_sessions", map[string]string{"via": "TEXT", "kind": "TEXT"}); err != nil {
		return err
	}
	if err := addCols("projects", map[string]string{
		"color": "INTEGER", "remote_id": "TEXT", "remote_path": "TEXT", "workspace": "TEXT",
	}); err != nil {
		return err
	}
	if err := addCols("agent_tasks", map[string]string{
		"parent_task_id": "TEXT", "origin": "TEXT DEFAULT 'hook'", "note_id": "TEXT", "note_key": "TEXT",
		"forked_from_task_id": "TEXT", "forked_from_node_id": "TEXT", "fork_kind": "TEXT DEFAULT ''",
	}); err != nil {
		return err
	}
	rows, err = s.db.Query(`SELECT id FROM projects WHERE color IS NULL ORDER BY created_at`)
	if err != nil {
		return err
	}
	var missingColors []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		missingColors = append(missingColors, id)
	}
	rows.Close()
	for _, pid := range missingColors {
		color, err := s.nextColor()
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE projects SET color = ? WHERE id = ?`, color, pid); err != nil {
			return err
		}
	}
	return nil
}

func nowISO() string { return time.Now().UTC().Format(timeLayout) }

func shortID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b)
}

func nstr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

func nint(ns sql.NullInt64) *int {
	if !ns.Valid {
		return nil
	}
	v := int(ns.Int64)
	return &v
}

func nint64(ns sql.NullInt64) *int64 {
	if !ns.Valid {
		return nil
	}
	v := ns.Int64
	return &v
}

func valStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func valInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func valInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func ph(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func (s *Store) nextColor() (int, error) {
	rows, err := s.db.Query(`SELECT color, COUNT(*) FROM projects WHERE color IS NOT NULL GROUP BY color`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	used := map[int]int{}
	for rows.Next() {
		var c, n int
		if err := rows.Scan(&c, &n); err != nil {
			return 0, err
		}
		used[c] = n
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	best, bestCount := 0, used[0]
	for c := 1; c < projectColors; c++ {
		if used[c] < bestCount {
			best, bestCount = c, used[c]
		}
	}
	return best, nil
}

func (s *Store) freeNick() (string, error) {
	rows, err := s.db.Query(`SELECT nick FROM sessions WHERE nick IS NOT NULL`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	used := map[string]bool{}
	for rows.Next() {
		var nick string
		if err := rows.Scan(&nick); err != nil {
			return "", err
		}
		used[strings.ToLower(nick)] = true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	free := make([]string, 0, len(nicks))
	for _, n := range nicks {
		if !used[strings.ToLower(n)] {
			free = append(free, n)
		}
	}
	if len(free) > 0 {
		return free[mathrand.IntN(len(free))], nil
	}
	base := nicks[mathrand.IntN(len(nicks))]
	for i := 2; i < 10000; i++ {
		cand := fmt.Sprintf("%s%d", base, i)
		if !used[strings.ToLower(cand)] {
			return cand, nil
		}
	}
	return base, nil
}

// ---------------------------------------------------------------- 设置

// GetSetting 读取设置；不存在时返回 def。
func (s *Store) GetSetting(key, def string) string {
	var v sql.NullString
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err != nil || !v.Valid {
		return def
	}
	return v.String
}

// SetSetting 写入或更新设置。
func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = ?`, key, value, value)
	return err
}

// DeleteSetting 删除设置。
func (s *Store) DeleteSetting(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE key = ?`, key)
	return err
}

// ---------------------------------------------------------------- 项目

const projectCols = `id, path, name, created_at, color, remote_id, remote_path, workspace`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProject(sc rowScanner) (model.Project, error) {
	var p model.Project
	var color sql.NullInt64
	var rid, rpath, ws sql.NullString
	err := sc.Scan(&p.ID, &p.Path, &p.Name, &p.CreatedAt, &color, &rid, &rpath, &ws)
	p.Color = nint(color)
	p.RemoteID = nstr(rid)
	p.RemotePath = nstr(rpath)
	p.Workspace = nstr(ws)
	return p, err
}

func resolvePath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p
}

func baseName(p string) string {
	name := filepath.Base(p)
	if name == "." || name == string(filepath.Separator) || filepath.Dir(p) == p {
		return "root"
	}
	return name
}

// EnsureProject 解析绝对路径并确保项目存在。
func (s *Store) EnsureProject(path string) (model.Project, error) {
	p := resolvePath(path)
	name := baseName(p)
	row := s.db.QueryRow(`SELECT `+projectCols+` FROM projects WHERE path = ?`, p)
	if proj, err := scanProject(row); err == nil {
		return proj, nil
	} else if err != sql.ErrNoRows {
		return model.Project{}, err
	}
	pid := shortID()
	color, err := s.nextColor()
	if err != nil {
		return model.Project{}, err
	}
	created := nowISO()
	if _, err := s.db.Exec(
		`INSERT INTO projects (id, path, name, created_at, color) VALUES (?, ?, ?, ?, ?)`,
		pid, p, name, created, color,
	); err != nil {
		return model.Project{}, err
	}
	c := color
	return model.Project{ID: pid, Path: p, Name: name, CreatedAt: created, Color: &c}, nil
}

// EnsureRemoteProject 确保远程机器上的目录项目存在，path 以 ssh://<remote>/<folder> 为键。
func (s *Store) EnsureRemoteProject(remoteID, path, name string) (model.Project, error) {
	key := "ssh://" + remoteID + "/" + path
	row := s.db.QueryRow(`SELECT `+projectCols+` FROM projects WHERE path = ?`, key)
	if proj, err := scanProject(row); err == nil {
		return proj, nil
	} else if err != sql.ErrNoRows {
		return model.Project{}, err
	}
	if name == "" {
		trimmed := strings.TrimRight(path, "/")
		if i := strings.LastIndex(trimmed, "/"); i >= 0 {
			name = trimmed[i+1:]
		} else {
			name = trimmed
		}
		if name == "" {
			name = path
		}
	}
	pid := shortID()
	color, err := s.nextColor()
	if err != nil {
		return model.Project{}, err
	}
	created := nowISO()
	if _, err := s.db.Exec(
		`INSERT INTO projects (id, path, name, created_at, color, remote_id, remote_path) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		pid, key, name, created, color, remoteID, path,
	); err != nil {
		return model.Project{}, err
	}
	c, rid, rp := color, remoteID, path
	return model.Project{
		ID: pid, Path: key, Name: name, CreatedAt: created, Color: &c, RemoteID: &rid, RemotePath: &rp,
	}, nil
}

// ListProjects 按创建时间升序返回全部项目。
func (s *Store) ListProjects() ([]model.Project, error) {
	rows, err := s.db.Query(`SELECT ` + projectCols + ` FROM projects ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetProject 按 id 查询项目；不存在返回 nil, nil。
func (s *Store) GetProject(id string) (*model.Project, error) {
	row := s.db.QueryRow(`SELECT `+projectCols+` FROM projects WHERE id = ?`, id)
	p, err := scanProject(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// SetProjectName 修改项目名称。
func (s *Store) SetProjectName(id, name string) error {
	_, err := s.db.Exec(`UPDATE projects SET name = ? WHERE id = ?`, name, id)
	return err
}

// SetProjectWorkspace 修改项目工作区分组；nil 清空。
func (s *Store) SetProjectWorkspace(id string, workspace *string) error {
	_, err := s.db.Exec(`UPDATE projects SET workspace = ? WHERE id = ?`, valStr(workspace), id)
	return err
}

// SetProjectColor 设置项目调色板槽位。
func (s *Store) SetProjectColor(id string, color int) error {
	_, err := s.db.Exec(`UPDATE projects SET color = ? WHERE id = ?`, color, id)
	return err
}

// DeleteProject 删除项目及其会话与调度任务。
func (s *Store) DeleteProject(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM sessions WHERE project_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM scheduled_jobs WHERE project_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM projects WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------------------------------------------------------- 会话

const sessionCols = `id, project_id, cwd, shell, cols, rows, created_at, name, nick, parent`

func scanSession(sc rowScanner) (model.Session, error) {
	var ss model.Session
	var cwd, shell, nick, name, parent sql.NullString
	var cols, rows sql.NullInt64
	err := sc.Scan(&ss.ID, &ss.ProjectID, &cwd, &shell, &cols, &rows, &ss.CreatedAt, &name, &nick, &parent)
	if cwd.Valid {
		ss.Cwd = cwd.String
	}
	if shell.Valid {
		ss.Shell = shell.String
	}
	if cols.Valid {
		ss.Cols = int(cols.Int64)
	}
	if rows.Valid {
		ss.Rows = int(rows.Int64)
	}
	ss.Name = nstr(name)
	if nick.Valid {
		ss.Nick = nick.String
	}
	ss.Parent = nstr(parent)
	return ss, err
}

// AddSession 新增会话（cols=120, rows=24，nick 自动分配）。
func (s *Store) AddSession(projectID, cwd, shell string, name, parent *string) (model.Session, error) {
	if cwd == "" {
		cwd = "."
	}
	sid := shortID()
	nick, err := s.freeNick()
	if err != nil {
		return model.Session{}, err
	}
	created := nowISO()
	const cols, rows = 120, 24
	if _, err := s.db.Exec(
		`INSERT INTO sessions (id, project_id, cwd, shell, cols, rows, created_at, name, nick, parent) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sid, projectID, cwd, shell, cols, rows, created, valStr(name), nick, valStr(parent),
	); err != nil {
		return model.Session{}, err
	}
	return model.Session{
		ID: sid, ProjectID: projectID, Cwd: cwd, Shell: shell, Cols: cols, Rows: rows,
		CreatedAt: created, Name: name, Nick: nick, Parent: parent,
	}, nil
}

// ListSessions 列出会话；projectID 为空时返回全部（created_at DESC）。
func (s *Store) ListSessions(projectID string) ([]model.Session, error) {
	var rows *sql.Rows
	var err error
	if projectID != "" {
		rows, err = s.db.Query(`SELECT `+sessionCols+` FROM sessions WHERE project_id = ? ORDER BY created_at`, projectID)
	} else {
		rows, err = s.db.Query(`SELECT ` + sessionCols + ` FROM sessions ORDER BY created_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Session{}
	for rows.Next() {
		ss, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ss)
	}
	return out, rows.Err()
}

// GetSession 按 id 查询会话。
func (s *Store) GetSession(id string) (*model.Session, error) {
	row := s.db.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE id = ?`, id)
	ss, err := scanSession(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ss, nil
}

// UpdateSessionName 修改会话显示名。
func (s *Store) UpdateSessionName(id, name string) error {
	_, err := s.db.Exec(`UPDATE sessions SET name = ? WHERE id = ?`, name, id)
	return err
}

// UpdateSessionCwd 保存会话当前工作目录。
func (s *Store) UpdateSessionCwd(id, cwd string) error {
	_, err := s.db.Exec(`UPDATE sessions SET cwd = ? WHERE id = ?`, cwd, id)
	return err
}

// UpdateSessionSize 保存终端尺寸。
func (s *Store) UpdateSessionSize(id string, cols, rows int) error {
	_, err := s.db.Exec(`UPDATE sessions SET cols = ?, rows = ? WHERE id = ?`, cols, rows, id)
	return err
}

// UpdateSessionShell 保存会话 shell 类型。
func (s *Store) UpdateSessionShell(id, shell string) error {
	_, err := s.db.Exec(`UPDATE sessions SET shell = ? WHERE id = ?`, shell, id)
	return err
}

// DeleteSession 删除会话。
func (s *Store) DeleteSession(id string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	return err
}

// ---------------------------------------------------------------- 书签

const bookmarkCols = `id, name, command, project_id, created_at, updated_at`

func scanBookmark(sc rowScanner) (model.Bookmark, error) {
	var b model.Bookmark
	var pid sql.NullString
	err := sc.Scan(&b.ID, &b.Name, &b.Command, &pid, &b.CreatedAt, &b.UpdatedAt)
	b.ProjectID = nstr(pid)
	return b, err
}

// ListBookmarks 列出书签；projectID 为空时返回全部。
func (s *Store) ListBookmarks(projectID string) ([]model.Bookmark, error) {
	var rows *sql.Rows
	var err error
	if projectID != "" {
		rows, err = s.db.Query(`SELECT `+bookmarkCols+` FROM bookmarks WHERE project_id = ? ORDER BY updated_at DESC`, projectID)
	} else {
		rows, err = s.db.Query(`SELECT ` + bookmarkCols + ` FROM bookmarks ORDER BY updated_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Bookmark{}
	for rows.Next() {
		b, err := scanBookmark(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) getBookmark(id string) (*model.Bookmark, error) {
	row := s.db.QueryRow(`SELECT `+bookmarkCols+` FROM bookmarks WHERE id = ?`, id)
	b, err := scanBookmark(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// AddBookmark 新增书签。
func (s *Store) AddBookmark(name, command string, projectID *string) (model.Bookmark, error) {
	bid := shortID()
	now := nowISO()
	if _, err := s.db.Exec(
		`INSERT INTO bookmarks (id, name, command, project_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		bid, name, command, valStr(projectID), now, now,
	); err != nil {
		return model.Bookmark{}, err
	}
	return model.Bookmark{ID: bid, Name: name, Command: command, ProjectID: projectID, CreatedAt: now, UpdatedAt: now}, nil
}

// UpdateBookmark 更新书签名称与命令；不存在返回 nil, nil。
func (s *Store) UpdateBookmark(id, name, command string) (*model.Bookmark, error) {
	now := nowISO()
	res, err := s.db.Exec(`UPDATE bookmarks SET name = ?, command = ?, updated_at = ? WHERE id = ?`, name, command, now, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	return s.getBookmark(id)
}

// DeleteBookmark 删除书签。
func (s *Store) DeleteBookmark(id string) error {
	_, err := s.db.Exec(`DELETE FROM bookmarks WHERE id = ?`, id)
	return err
}

// ---------------------------------------------------------------- 任务

const taskCols = `id, title, description, board_column, priority, due_at, reminder_at, reminder_acknowledged, tags, created_at, updated_at`

func scanTask(sc rowScanner) (model.Task, error) {
	var t model.Task
	var desc, due, rem, tags sql.NullString
	var ack sql.NullInt64
	err := sc.Scan(&t.ID, &t.Title, &desc, &t.BoardColumn, &t.Priority, &due, &rem, &ack, &tags, &t.CreatedAt, &t.UpdatedAt)
	t.Description = nstr(desc)
	t.DueAt = nstr(due)
	t.ReminderAt = nstr(rem)
	t.ReminderAcknowledged = ack.Valid && ack.Int64 != 0
	t.Tags = nstr(tags)
	return t, err
}

// ListTasks 按 updated_at 降序返回所有任务。
func (s *Store) ListTasks() ([]model.Task, error) {
	rows, err := s.db.Query(`SELECT ` + taskCols + ` FROM tasks ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTask 按 id 查询任务；不存在返回 nil, nil。
func (s *Store) GetTask(id string) (*model.Task, error) {
	row := s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, id)
	t, err := scanTask(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// AddTask 新增任务。
func (s *Store) AddTask(title, description, boardColumn, priority string, dueAt, reminderAt, tags *string) (model.Task, error) {
	if boardColumn == "" {
		boardColumn = "backlog"
	}
	if priority == "" {
		priority = "medium"
	}
	tid := shortID()
	now := nowISO()
	if _, err := s.db.Exec(
		`INSERT INTO tasks (id, title, description, board_column, priority, due_at, reminder_at, tags, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tid, title, description, boardColumn, priority, valStr(dueAt), valStr(reminderAt), valStr(tags), now, now,
	); err != nil {
		return model.Task{}, err
	}
	t, err := s.GetTask(tid)
	if err != nil {
		return model.Task{}, err
	}
	if t == nil {
		return model.Task{}, sql.ErrNoRows
	}
	return *t, nil
}

// UpdateTask 整体更新任务字段并刷新 updated_at。
func (s *Store) UpdateTask(t model.Task) (model.Task, error) {
	now := nowISO()
	ack := 0
	if t.ReminderAcknowledged {
		ack = 1
	}
	res, err := s.db.Exec(
		`UPDATE tasks SET title = ?, description = ?, board_column = ?, priority = ?, due_at = ?, reminder_at = ?, reminder_acknowledged = ?, tags = ?, updated_at = ? WHERE id = ?`,
		t.Title, valStr(t.Description), t.BoardColumn, t.Priority, valStr(t.DueAt), valStr(t.ReminderAt), ack, valStr(t.Tags), now, t.ID,
	)
	if err != nil {
		return model.Task{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return model.Task{}, sql.ErrNoRows
	}
	got, err := s.GetTask(t.ID)
	if err != nil {
		return model.Task{}, err
	}
	if got == nil {
		return model.Task{}, sql.ErrNoRows
	}
	return *got, nil
}

// DeleteTask 删除任务。
func (s *Store) DeleteTask(id string) error {
	_, err := s.db.Exec(`DELETE FROM tasks WHERE id = ?`, id)
	return err
}

// MoveTask 移动任务到指定看板列；不存在返回 nil, nil。
func (s *Store) MoveTask(id, column string) (*model.Task, error) {
	res, err := s.db.Exec(`UPDATE tasks SET board_column = ?, updated_at = ? WHERE id = ?`, column, nowISO(), id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	return s.GetTask(id)
}

// AckTask 确认提醒：清空 reminder_at 并标记已确认。
func (s *Store) AckTask(id string) error {
	_, err := s.db.Exec(
		`UPDATE tasks SET reminder_at = NULL, reminder_acknowledged = 1, updated_at = ? WHERE id = ?`,
		nowISO(), id,
	)
	return err
}

// SnoozeTask 将提醒推迟 minutes 分钟；不存在返回 nil, nil。
func (s *Store) SnoozeTask(id string, minutes int) (*model.Task, error) {
	t, err := s.GetTask(id)
	if err != nil || t == nil {
		return nil, err
	}
	base := time.Now().UTC()
	if t.ReminderAt != nil && *t.ReminderAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, *t.ReminderAt); err == nil {
			base = parsed.UTC()
		}
	}
	next := base.Add(time.Duration(minutes) * time.Minute).Format(timeLayout)
	if _, err := s.db.Exec(
		`UPDATE tasks SET reminder_at = ?, reminder_acknowledged = 0, updated_at = ? WHERE id = ?`,
		next, nowISO(), id,
	); err != nil {
		return nil, err
	}
	return s.GetTask(id)
}

// DueTaskAlarms 返回到期且未确认、未完成的任务，按 reminder_at 升序。
func (s *Store) DueTaskAlarms() ([]model.Task, error) {
	rows, err := s.db.Query(
		`SELECT `+taskCols+` FROM tasks WHERE board_column != 'done' AND reminder_at <= ? AND (reminder_acknowledged = 0 OR reminder_acknowledged IS NULL) ORDER BY reminder_at ASC`,
		nowISO(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- 草稿

const scratchCols = `id, body, created_at, updated_at`

func scanScratch(sc rowScanner) (model.Scratch, error) {
	var n model.Scratch
	err := sc.Scan(&n.ID, &n.Body, &n.CreatedAt, &n.UpdatedAt)
	return n, err
}

// ListScratch 按 updated_at 降序列出草稿。
func (s *Store) ListScratch() ([]model.Scratch, error) {
	rows, err := s.db.Query(`SELECT ` + scratchCols + ` FROM scratch ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Scratch{}
	for rows.Next() {
		n, err := scanScratch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// AddScratch 新增草稿。
func (s *Store) AddScratch(body string) (model.Scratch, error) {
	n := model.Scratch{ID: shortID(), Body: body, CreatedAt: nowISO(), UpdatedAt: nowISO()}
	if _, err := s.db.Exec(`INSERT INTO scratch (id, body, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		n.ID, n.Body, n.CreatedAt, n.UpdatedAt); err != nil {
		return model.Scratch{}, err
	}
	return n, nil
}

// UpdateScratch 更新草稿正文。
func (s *Store) UpdateScratch(id, body string) (model.Scratch, error) {
	now := nowISO()
	if _, err := s.db.Exec(`UPDATE scratch SET body = ?, updated_at = ? WHERE id = ?`, body, now, id); err != nil {
		return model.Scratch{}, err
	}
	var n model.Scratch
	err := s.db.QueryRow(`SELECT `+scratchCols+` FROM scratch WHERE id = ?`, id).Scan(&n.ID, &n.Body, &n.CreatedAt, &n.UpdatedAt)
	if err == sql.ErrNoRows {
		return model.Scratch{}, sql.ErrNoRows
	}
	return n, err
}

// DeleteScratch 删除草稿。
func (s *Store) DeleteScratch(id string) error {
	_, err := s.db.Exec(`DELETE FROM scratch WHERE id = ?`, id)
	return err
}

// ---------------------------------------------------------------- 命令历史

const historyCols = `id, session_id, project_id, cwd, command, exit_code, duration_ms, started_at`

func scanHistory(sc rowScanner) (model.HistoryEntry, error) {
	var h model.HistoryEntry
	var sid, pid, cwd sql.NullString
	var exit, dur sql.NullInt64
	err := sc.Scan(&h.ID, &sid, &pid, &cwd, &h.Command, &exit, &dur, &h.StartedAt)
	h.SessionID = nstr(sid)
	h.ProjectID = nstr(pid)
	h.Cwd = nstr(cwd)
	h.ExitCode = nint(exit)
	h.DurationMS = nint64(dur)
	return h, err
}

// AddCommand 记录一条命令历史（同一会话重复上报会去重），并裁剪到最近 20000 条。
func (s *Store) AddCommand(sessionID, projectID, cwd, command string, exitCode *int, durationMS *int64, startedAt string) (model.HistoryEntry, error) {
	row := s.db.QueryRow(`SELECT `+historyCols+` FROM commands WHERE session_id = ? ORDER BY id DESC LIMIT 1`, sessionID)
	if last, err := scanHistory(row); err == nil && last.Command == command && last.StartedAt == startedAt {
		return last, nil
	} else if err != nil && err != sql.ErrNoRows {
		return model.HistoryEntry{}, err
	}
	res, err := s.db.Exec(
		`INSERT INTO commands (session_id, project_id, cwd, command, exit_code, duration_ms, started_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		sessionID, projectID, cwd, command, valInt(exitCode), valInt64(durationMS), startedAt,
	)
	if err != nil {
		return model.HistoryEntry{}, err
	}
	id, _ := res.LastInsertId()
	if _, err := s.db.Exec(`DELETE FROM commands WHERE id <= (SELECT MAX(id) FROM commands) - ?`, historyLimit); err != nil {
		return model.HistoryEntry{}, err
	}
	sid, pid, cp := sessionID, projectID, cwd
	return model.HistoryEntry{
		ID: id, SessionID: &sid, ProjectID: &pid, Cwd: &cp, Command: command,
		ExitCode: exitCode, DurationMS: durationMS, StartedAt: startedAt,
	}, nil
}

// ListCommands 按 id 降序查询命令历史：按项目/会话过滤，query 为模糊匹配。
func (s *Store) ListCommands(projectID, sessionID, query string, limit int) ([]model.HistoryEntry, error) {
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(query)
	sqlStr := `SELECT ` + historyCols + ` FROM commands WHERE command LIKE ? ESCAPE '\'`
	args := []any{"%" + esc + "%"}
	if projectID != "" {
		sqlStr += ` AND project_id = ?`
		args = append(args, projectID)
	}
	if sessionID != "" {
		sqlStr += ` AND session_id = ?`
		args = append(args, sessionID)
	}
	if limit <= 0 {
		limit = 300
	}
	sqlStr += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.HistoryEntry{}
	for rows.Next() {
		h, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ClearCommands 清空命令历史；projectID 非空时只清该项目。
func (s *Store) ClearCommands(projectID string) error {
	if projectID == "" {
		_, err := s.db.Exec(`DELETE FROM commands`)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM commands WHERE project_id = ?`, projectID)
	return err
}

// AddJob 新增调度任务。
func (s *Store) AddJob(j model.ScheduledJob) (model.ScheduledJob, error) {
	if j.ID == "" {
		j.ID = shortID()
	}
	if j.Timezone == "" {
		j.Timezone = "UTC"
	}
	if j.TimeoutSeconds == 0 {
		j.TimeoutSeconds = 60
	}
	if j.LastStatus == "" {
		j.LastStatus = "never_run"
	}
	return s.insertJob(j)
}

func (s *Store) insertJob(j model.ScheduledJob) (model.ScheduledJob, error) {
	now := nowISO()
	enabled := 0
	if j.Enabled {
		enabled = 1
	}
	q := "INSERT INTO scheduled_jobs (id, name, project_id, command, cron,"
	q += " timezone, enabled, timeout_seconds, next_run_on, last_run_on,"
	q += " last_status, last_error, last_duration_ms, created_at, updated_at)"
	q += " VALUES (" + ph(15) + ")"
	_, err := s.db.Exec(q, j.ID, j.Name, j.ProjectID, j.Command, j.Cron,
		j.Timezone, enabled, j.TimeoutSeconds, valStr(j.NextRunOn),
		valStr(j.LastRunOn), j.LastStatus, valStr(j.LastError),
		valInt(j.LastDurationMS), now, now)
	if err != nil {
		return model.ScheduledJob{}, err
	}
	return s.jobOrErr(j.ID)
}

func (s *Store) jobOrErr(id string) (model.ScheduledJob, error) {
	j, err := s.GetJob(id)
	if err != nil {
		return model.ScheduledJob{}, err
	}
	if j == nil {
		return model.ScheduledJob{}, sql.ErrNoRows
	}
	return *j, nil
}

const jobCols = "id, name, project_id, command, cron, timezone, enabled," +
	" timeout_seconds, next_run_on, last_run_on, last_status, last_error," +
	" last_duration_ms, total_runs, successful_runs, failed_runs, created_at, updated_at"

// ListJobs 按名称列出调度任务。
func (s *Store) ListJobs() ([]model.ScheduledJob, error) {
	return s.queryJobs("SELECT " + jobCols + " FROM scheduled_jobs ORDER BY name")
}

// GetJob 按 id 查询调度任务。
func (s *Store) GetJob(id string) (*model.ScheduledJob, error) {
	return s.scanJobOne("SELECT "+jobCols+" FROM scheduled_jobs WHERE id = ?", id)
}

func (s *Store) queryJobs(q string, args ...any) ([]model.ScheduledJob, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.ScheduledJob{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) scanJobOne(q string, args ...any) (*model.ScheduledJob, error) {
	j, err := scanJob(s.db.QueryRow(q, args...))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func scanJob(sc rowScanner) (model.ScheduledJob, error) {
	var j model.ScheduledJob
	var tz, lastStatus, next, last, lastErr sql.NullString
	var enabled, timeout, total, succ, fail, lastDur sql.NullInt64
	err := sc.Scan(&j.ID, &j.Name, &j.ProjectID, &j.Command, &j.Cron,
		&tz, &enabled, &timeout, &next, &last, &lastStatus,
		&lastErr, &lastDur, &total, &succ, &fail, &j.CreatedAt, &j.UpdatedAt)
	j.Timezone = tz.String
	j.Enabled = enabled.Int64 != 0
	j.TimeoutSeconds = int(timeout.Int64)
	j.NextRunOn = nstr(next)
	j.LastRunOn = nstr(last)
	j.LastStatus = lastStatus.String
	j.LastError = nstr(lastErr)
	j.LastDurationMS = nint(lastDur)
	j.TotalRuns = int(total.Int64)
	j.SuccessfulRuns = int(succ.Int64)
	j.FailedRuns = int(fail.Int64)
	return j, err
}

// UpdateJob 更新调度任务的可编辑字段（不重置运行计数）。
func (s *Store) UpdateJob(id string, j model.ScheduledJob) (model.ScheduledJob, error) {
	enabled := 0
	if j.Enabled {
		enabled = 1
	}
	q := "UPDATE scheduled_jobs SET name=?, project_id=?, command=?, cron=?,"
	q += " timezone=?, enabled=?, timeout_seconds=?, next_run_on=?,"
	q += " last_run_on=?, last_status=?, last_error=?, last_duration_ms=?,"
	q += " updated_at=? WHERE id=?"
	res, err := s.db.Exec(q, j.Name, j.ProjectID, j.Command, j.Cron,
		j.Timezone, enabled, j.TimeoutSeconds, valStr(j.NextRunOn),
		valStr(j.LastRunOn), j.LastStatus, valStr(j.LastError),
		valInt(j.LastDurationMS), nowISO(), id)
	if err != nil {
		return model.ScheduledJob{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return model.ScheduledJob{}, sql.ErrNoRows
	}
	return s.jobOrErr(id)
}

// DeleteJob 删除调度任务及其运行记录。
func (s *Store) DeleteJob(id string) error {
	if _, err := s.db.Exec("DELETE FROM job_runs WHERE job_id = ?", id); err != nil {
		return err
	}
	_, err := s.db.Exec("DELETE FROM scheduled_jobs WHERE id = ?", id)
	return err
}

// SetJobEnabled 启用或停用调度任务。
func (s *Store) SetJobEnabled(id string, enabled bool) error {
	e := 0
	if enabled {
		e = 1
	}
	_, err := s.db.Exec("UPDATE scheduled_jobs SET enabled=?, updated_at=? WHERE id=?", e, nowISO(), id)
	return err
}

// SetJobNextRun 设置下次运行时间；next 为空存 NULL。
func (s *Store) SetJobNextRun(id string, next string) error {
	var v any
	if next != "" {
		v = next
	}
	_, err := s.db.Exec("UPDATE scheduled_jobs SET next_run_on=?, updated_at=? WHERE id=?", v, nowISO(), id)
	return err
}

// RecordJobRun 记录一次运行，并更新任务的运行统计。
func (s *Store) RecordJobRun(jobID, runAt, status string, exitCode *int,
	output, errText *string, durationMS int64) (model.JobRun, error) {
	rid, now := shortID(), nowISO()
	tx, err := s.db.Begin()
	if err != nil {
		return model.JobRun{}, err
	}
	defer tx.Rollback()
	q := "INSERT INTO job_runs (id, job_id, run_at, status, exit_code,"
	q += " output, error, duration_ms, created_at) VALUES (" + ph(9) + ")"
	if _, err := tx.Exec(q, rid, jobID, runAt, status, valInt(exitCode),
		valStr(output), valStr(errText), durationMS, now); err != nil {
		return model.JobRun{}, err
	}
	col := "failed_runs"
	if status == "success" {
		col = "successful_runs"
	}
	u := "UPDATE scheduled_jobs SET last_status=?, last_run_on=?,"
	u += " last_duration_ms=?, last_error=?, total_runs=total_runs+1,"
	u += " " + col + "=" + col + "+1, updated_at=? WHERE id=?"
	if _, err := tx.Exec(u, status, runAt, durationMS, valStr(errText), now, jobID); err != nil {
		return model.JobRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.JobRun{}, err
	}
	dur := int(durationMS)
	return model.JobRun{ID: rid, JobID: jobID, RunAt: runAt, Status: status,
		ExitCode: exitCode, Output: output, Error: errText,
		DurationMS: &dur, CreatedAt: now}, nil
}

const runCols = "id, job_id, run_at, status, exit_code, output, error, duration_ms, created_at"

func scanRun(sc rowScanner) (model.JobRun, error) {
	var r model.JobRun
	var exit, dur sql.NullInt64
	var out, errText sql.NullString
	err := sc.Scan(&r.ID, &r.JobID, &r.RunAt, &r.Status, &exit, &out, &errText, &dur, &r.CreatedAt)
	r.ExitCode = nint(exit)
	r.Output = nstr(out)
	r.Error = nstr(errText)
	r.DurationMS = nint(dur)
	return r, err
}

// ListJobRuns 返回指定任务最近的运行记录，按 run_at 降序。
func (s *Store) ListJobRuns(jobID string, limit int) ([]model.JobRun, error) {
	if limit <= 0 {
		limit = defaultJobRuns
	}
	q := "SELECT " + runCols + " FROM job_runs WHERE job_id = ?"
	q += " ORDER BY run_at DESC LIMIT ?"
	rows, err := s.db.Query(q, jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.JobRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- 远程机

const remoteCols = "id, name, kind, host, user, port, identity, project_id, created_at, last_used_at"

func scanRemote(sc rowScanner) (model.Remote, error) {
	var r model.Remote
	var port sql.NullInt64
	var pid, last sql.NullString
	err := sc.Scan(&r.ID, &r.Name, &r.Kind, &r.Host, &r.User, &port,
		&r.Identity, &pid, &r.CreatedAt, &last)
	r.Port = nint(port)
	r.ProjectID = nstr(pid)
	r.LastUsedAt = nstr(last)
	return r, err
}

// ListRemotes 按最近使用时间降序列出远程机。
func (s *Store) ListRemotes() ([]model.Remote, error) {
	q := "SELECT " + remoteCols + " FROM remotes"
	q += " ORDER BY COALESCE(last_used_at, created_at) DESC"
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Remote{}
	for rows.Next() {
		r, err := scanRemote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRemote 按 id 查询远程机。
func (s *Store) GetRemote(id string) (*model.Remote, error) {
	r, err := scanRemote(s.db.QueryRow("SELECT "+remoteCols+" FROM remotes WHERE id = ?", id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// AddRemote 新增远程机。
func (s *Store) AddRemote(r model.Remote) (model.Remote, error) {
	if r.ID == "" {
		r.ID = shortID()
	}
	r.CreatedAt = nowISO()
	q := "INSERT INTO remotes (id, name, kind, host, user, port,"
	q += " identity, project_id, created_at, last_used_at) VALUES (" + ph(10) + ")"
	_, err := s.db.Exec(q, r.ID, r.Name, r.Kind, r.Host, r.User,
		valInt(r.Port), r.Identity, valStr(r.ProjectID), r.CreatedAt, valStr(r.LastUsedAt))
	if err != nil {
		return model.Remote{}, err
	}
	got, err := s.GetRemote(r.ID)
	if err != nil {
		return model.Remote{}, err
	}
	if got == nil {
		return model.Remote{}, sql.ErrNoRows
	}
	return *got, nil
}

// UpdateRemote 更新远程机可编辑字段（保留 last_used_at）。
func (s *Store) UpdateRemote(id string, r model.Remote) (model.Remote, error) {
	q := "UPDATE remotes SET name=?, kind=?, host=?, user=?, port=?,"
	q += " identity=?, project_id=? WHERE id=?"
	res, err := s.db.Exec(q, r.Name, r.Kind, r.Host, r.User,
		valInt(r.Port), r.Identity, valStr(r.ProjectID), id)
	if err != nil {
		return model.Remote{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return model.Remote{}, sql.ErrNoRows
	}
	got, err := s.GetRemote(id)
	if err != nil {
		return model.Remote{}, err
	}
	return *got, nil
}

// DeleteRemote 删除远程机。
func (s *Store) DeleteRemote(id string) error {
	_, err := s.db.Exec("DELETE FROM remotes WHERE id = ?", id)
	return err
}

// DeleteRemoteProjects 删除远程机下的项目及其会话与调度任务。
func (s *Store) DeleteRemoteProjects(remoteID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := "DELETE FROM sessions WHERE project_id IN"
	q += " (SELECT id FROM projects WHERE remote_id = ?)"
	if _, err := tx.Exec(q, remoteID); err != nil {
		return err
	}
	q = "DELETE FROM scheduled_jobs WHERE project_id IN"
	q += " (SELECT id FROM projects WHERE remote_id = ?)"
	if _, err := tx.Exec(q, remoteID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM projects WHERE remote_id = ?", remoteID); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------------------------------------------------------- 登录会话

const authSessionCols = "token_hash, created_at, last_seen, client, via, kind"

func scanAuthSession(sc rowScanner) (model.AuthSession, error) {
	var a model.AuthSession
	var client, via, kind sql.NullString
	err := sc.Scan(&a.TokenHash, &a.CreatedAt, &a.LastSeen, &client, &via, &kind)
	a.Client = nstr(client)
	a.Via = nstr(via)
	a.Kind = nstr(kind)
	return a, err
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// AddAuthSession 记录登录会话（只存 token 哈希）。
func (s *Store) AddAuthSession(hash string, now float64, client, via, kind string) error {
	if via == "" {
		via = "local"
	}
	if kind == "" {
		kind = "browser"
	}
	q := "INSERT INTO auth_sessions (token_hash, created_at, last_seen,"
	q += " client, via, kind) VALUES (" + ph(6) + ")"
	_, err := s.db.Exec(q, hash, now, now, truncRunes(client, 200), via, kind)
	return err
}

// GetAuthSession 按哈希查询登录会话。
func (s *Store) GetAuthSession(hash string) (*model.AuthSession, error) {
	q := "SELECT " + authSessionCols + " FROM auth_sessions WHERE token_hash = ?"
	a, err := scanAuthSession(s.db.QueryRow(q, hash))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// TouchAuthSession 更新会话最后活跃时间。
func (s *Store) TouchAuthSession(hash string, now float64) error {
	_, err := s.db.Exec("UPDATE auth_sessions SET last_seen = ? WHERE token_hash = ?", now, hash)
	return err
}

// DeleteAuthSessions 删除登录会话：only 非空删该哈希；keep 非空删其余；都空删全部。
func (s *Store) DeleteAuthSessions(only, keep string) error {
	if only != "" {
		_, err := s.db.Exec("DELETE FROM auth_sessions WHERE token_hash = ?", only)
		return err
	}
	if keep != "" {
		_, err := s.db.Exec("DELETE FROM auth_sessions WHERE token_hash != ?", keep)
		return err
	}
	_, err := s.db.Exec("DELETE FROM auth_sessions")
	return err
}

// ListAuthSessions 按 last_seen 降序列出登录会话。
func (s *Store) ListAuthSessions() ([]model.AuthSession, error) {
	q := "SELECT " + authSessionCols + " FROM auth_sessions ORDER BY last_seen DESC"
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AuthSession{}
	for rows.Next() {
		a, err := scanAuthSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteShareAuthSessions 删除所有通过 share: 建立的登录会话。
func (s *Store) DeleteShareAuthSessions() error {
	_, err := s.db.Exec("DELETE FROM auth_sessions WHERE via LIKE 'share:%'")
	return err
}

// ---------------------------------------------------------------- 交接

const handoffCols = "id, project_id, from_sid, from_nick, to_sid, to_nick," +
	" agent, model, task, status, result, created_at, updated_at"

func scanHandoff(sc rowScanner) (model.Handoff, error) {
	var h model.Handoff
	var fromSid, fromNick, toSid, toNick, agent, m, result sql.NullString
	err := sc.Scan(&h.ID, &h.ProjectID, &fromSid, &fromNick, &toSid,
		&toNick, &agent, &m, &h.Task, &h.Status, &result,
		&h.CreatedAt, &h.UpdatedAt)
	h.FromSid = nstr(fromSid)
	h.FromNick = nstr(fromNick)
	h.ToSid = nstr(toSid)
	h.ToNick = nstr(toNick)
	h.Agent = nstr(agent)
	h.Model = nstr(m)
	h.Result = nstr(result)
	return h, err
}

// ListHandoffs 列出交接记录；projectID 非空时按项目过滤。
func (s *Store) ListHandoffs(projectID string) ([]model.Handoff, error) {
	q := "SELECT " + handoffCols + " FROM handoffs"
	var rows *sql.Rows
	var err error
	if projectID != "" {
		q += " WHERE project_id = ?"
		rows, err = s.db.Query(q+" ORDER BY created_at DESC", projectID)
	} else {
		rows, err = s.db.Query(q + " ORDER BY created_at DESC")
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Handoff{}
	for rows.Next() {
		h, err := scanHandoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// GetHandoff 按 id 查询交接记录。
func (s *Store) GetHandoff(id string) (*model.Handoff, error) {
	q := "SELECT " + handoffCols + " FROM handoffs WHERE id = ?"
	h, err := scanHandoff(s.db.QueryRow(q, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

// AddHandoff 新增交接记录；空 ID 生成 h+6 位十六进制，状态默认 open。
func (s *Store) AddHandoff(h model.Handoff) (model.Handoff, error) {
	if h.ID == "" {
		h.ID = "h" + shortID()[:6]
	}
	if h.Status == "" {
		h.Status = "open"
	}
	now := nowISO()
	h.CreatedAt, h.UpdatedAt = now, now
	q := "INSERT INTO handoffs (" + handoffCols + ") VALUES (" + ph(13) + ")"
	_, err := s.db.Exec(q, h.ID, h.ProjectID, valStr(h.FromSid), valStr(h.FromNick),
		valStr(h.ToSid), valStr(h.ToNick), valStr(h.Agent), valStr(h.Model),
		h.Task, h.Status, valStr(h.Result), now, now)
	if err != nil {
		return model.Handoff{}, err
	}
	got, err := s.GetHandoff(h.ID)
	if err != nil {
		return model.Handoff{}, err
	}
	if got == nil {
		return model.Handoff{}, sql.ErrNoRows
	}
	return *got, nil
}

// UpdateHandoffStatus 更新交接状态与结果（空结果存 NULL）。
func (s *Store) UpdateHandoffStatus(id, status, result string) (*model.Handoff, error) {
	var res any
	if result != "" {
		res = result
	}
	_, err := s.db.Exec("UPDATE handoffs SET status=?, result=?, updated_at=? WHERE id=?",
		status, res, nowISO(), id)
	if err != nil {
		return nil, err
	}
	return s.GetHandoff(id)
}

// CloseHandoffsForSession 把发给该会话的 open 交接全部关闭为指定状态。
func (s *Store) CloseHandoffsForSession(sid, status string) error {
	q := "UPDATE handoffs SET status=?, updated_at=? WHERE to_sid=? AND status='open'"
	_, err := s.db.Exec(q, status, nowISO(), sid)
	return err
}

// ---------------------------------------------------------------- Agent 原生会话

const agentSessionCols = "session_id, agent, source, integration_version," +
	" native_session_id, resume_argv_json, metadata_json, last_state," +
	" last_seen_at, resume_enabled"

// UpsertAgentSession 保存或更新一个 Agent 原生会话。
func (s *Store) UpsertAgentSession(a model.AgentSession) error {
	if a.LastState == "" {
		a.LastState = "unknown"
	}
	if a.LastSeenAt == "" {
		a.LastSeenAt = nowISO()
	}
	enabled := 0
	if a.ResumeEnabled {
		enabled = 1
	}
	q := "INSERT INTO agent_sessions (" + agentSessionCols + ") VALUES (" + ph(10) + ")"
	q += " ON CONFLICT(session_id) DO UPDATE SET agent=excluded.agent,"
	q += " source=excluded.source, integration_version=excluded.integration_version,"
	q += " native_session_id=excluded.native_session_id,"
	q += " resume_argv_json=excluded.resume_argv_json,"
	q += " metadata_json=excluded.metadata_json, last_state=excluded.last_state,"
	q += " last_seen_at=excluded.last_seen_at, resume_enabled=excluded.resume_enabled"
	_, err := s.db.Exec(q, a.SessionID, a.Agent, a.Source, valInt(a.IntegrationVersion),
		valStr(a.NativeSessionID), valStr(a.ResumeArgvJSON), valStr(a.MetadataJSON),
		a.LastState, a.LastSeenAt, enabled)
	return err
}

// ListAgentSessions 按 last_seen_at 降序列出 Agent 原生会话。
func (s *Store) ListAgentSessions() ([]model.AgentSession, error) {
	q := "SELECT " + agentSessionCols + " FROM agent_sessions ORDER BY last_seen_at DESC"
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AgentSession{}
	for rows.Next() {
		var a model.AgentSession
		var ver, enabled sql.NullInt64
		var native, argv, meta sql.NullString
		err := rows.Scan(&a.SessionID, &a.Agent, &a.Source, &ver, &native,
			&argv, &meta, &a.LastState, &a.LastSeenAt, &enabled)
		if err != nil {
			return nil, err
		}
		a.IntegrationVersion = nint(ver)
		a.NativeSessionID = nstr(native)
		a.ResumeArgvJSON = nstr(argv)
		a.MetadataJSON = nstr(meta)
		a.ResumeEnabled = enabled.Int64 != 0
		out = append(out, a)
	}
	return out, rows.Err()
}
