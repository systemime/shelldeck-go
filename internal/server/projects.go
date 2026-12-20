package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"shelldeck/internal/gitgraph"
	"shelldeck/internal/model"
	"shelldeck/internal/shells"
)

var gitCountCache = struct {
	sync.Mutex
	m map[string]struct {
		at time.Time
		n  int
		ok bool
	}
}{m: map[string]struct {
	at time.Time
	n  int
	ok bool
}{}}

func gitCount(path string) *int {
	gitCountCache.Lock()
	if e, exists := gitCountCache.m[path]; exists && time.Since(e.at) < 10*time.Second {
		gitCountCache.Unlock()
		if !e.ok {
			return nil
		}
		n := e.n
		return &n
	}
	gitCountCache.Unlock()
	n := 0
	ok := true
	if ch, err := gitgraph.Changes(path); err == nil {
		if files, good := ch["files"].([]any); good {
			n = len(files)
		} else {
			ok = false
		}
	} else {
		ok = false
	}
	gitCountCache.Lock()
	gitCountCache.m[path] = struct {
		at time.Time
		n  int
		ok bool
	}{time.Now(), n, ok}
	gitCountCache.Unlock()
	if !ok {
		return nil
	}
	return &n
}

func (s *Server) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/shells", s.handleShells)
	mux.HandleFunc("GET /api/projects", s.handleListProjects)
	mux.HandleFunc("POST /api/projects", s.handleAddProject)
	mux.HandleFunc("PATCH /api/projects/{project_id}", s.handleUpdateProject)
	mux.HandleFunc("DELETE /api/projects/{project_id}", s.handleDeleteProject)
	mux.HandleFunc("POST /api/projects/{project_id}/open", s.handleOpenProject)
	mux.HandleFunc("POST /api/workspaces/import", s.handleImportWorkspace)
	mux.HandleFunc("GET /api/projects/{project_id}/git/log", s.handleGitLog)
	mux.HandleFunc("GET /api/projects/{project_id}/git/changes", s.handleGitChanges)
	mux.HandleFunc("GET /api/projects/{project_id}/git/diff", s.handleGitDiff)
	mux.HandleFunc("POST /api/projects/{project_id}/git/checkout", s.handleGitCheckout)
	mux.HandleFunc("GET /api/fs/dirs", s.handleFSDirs)
	mux.HandleFunc("POST /api/fs/check", s.handleFSCheck)
	mux.HandleFunc("GET /api/fs/file", s.handleReadFile)
	mux.HandleFunc("PUT /api/fs/file", s.handleWriteFile)
	mux.HandleFunc("GET /api/fs/raw", s.handleRawFile)
	mux.HandleFunc("POST /api/fs/show", s.handleShowFile)
	mux.HandleFunc("POST /api/open", s.handleOpenPath)
}

func (s *Server) handleShells(w http.ResponseWriter, r *http.Request) {
	kinds := shells.Kinds()
	labels := map[string]string{}
	for _, k := range kinds {
		labels[k] = shells.Label(k)
	}
	ok(w, map[string]any{
		"kinds": kinds, "labels": labels, "default": shells.DefaultKind(),
		"available": shells.Available(), "wsl_distros": shells.WSLDistros(),
	})
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.Store.ListProjects()
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	alive := map[string]bool{}
	for _, id := range s.Manager.ListAlive() {
		alive[id] = true
	}
	out := make([]map[string]any, 0, len(projects))
	for _, p := range projects {
		m := projectJSON(p)
		if p.RemoteID != nil && *p.RemoteID != "" {
			m["exists"], m["has_git"], m["git_changes"] = true, false, nil
		} else {
			exists := dirExists(p.Path)
			hasGit := exists && gitgraph.HasGit(p.Path)
			m["exists"] = exists
			m["has_git"] = hasGit
			if hasGit {
				m["git_changes"] = gitCount(p.Path)
			} else {
				m["git_changes"] = nil
			}
		}
		sessions, _ := s.Store.ListSessions(p.ID)
		ss := make([]map[string]any, 0, len(sessions))
		for _, sess := range sessions {
			sm := sessionJSON(sess)
			sm["alive"] = alive[sess.ID]
			ss = append(ss, sm)
		}
		m["sessions"] = ss
		out = append(out, m)
	}
	ok(w, map[string]any{"projects": out})
}

func projectJSON(p model.Project) map[string]any {
	m := map[string]any{
		"id": p.ID, "path": p.Path, "name": p.Name, "created_at": p.CreatedAt,
		"color": p.Color, "remote_id": p.RemoteID, "remote_path": p.RemotePath, "workspace": p.Workspace,
	}
	return m
}

func sessionJSON(s model.Session) map[string]any {
	return map[string]any{
		"id": s.ID, "project_id": s.ProjectID, "cwd": s.Cwd, "shell": s.Shell,
		"cols": s.Cols, "rows": s.Rows, "created_at": s.CreatedAt, "name": s.Name,
		"nick": s.Nick, "parent": s.Parent,
	}
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func normalizeWorkspace(v string) *string {
	name := strings.Join(strings.Fields(v), " ")
	if len(name) > 64 {
		name = name[:64] // 按字节截断后再裁掉非法尾字节
		name = strings.TrimRight(name, "\xc2\x80\xff")
	}
	if name == "" {
		return nil
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return nil
		}
	}
	return &name
}

func cleanPathArg(m map[string]any) string {
	p := strings.TrimSpace(str(m, "path"))
	p = strings.Trim(p, `"`)
	return strings.TrimSpace(p)
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func (s *Server) handleAddProject(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	if rid := strings.TrimSpace(str(m, "remote_id")); rid != "" {
		rem, err := s.Store.GetRemote(rid)
		if err != nil || rem == nil || rem.Kind != "ssh" {
			fail(w, "remote_not_found", http.StatusNotFound)
			return
		}
		path := strings.TrimSpace(str(m, "path"))
		if path == "" || strings.HasPrefix(path, "-") || strings.ContainsAny(path, "\"'`$;&|<>") {
			fail(w, "invalid_remote_path")
			return
		}
		p, err := s.Store.EnsureRemoteProject(rid, path, "")
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		ok(w, projectJSON(p))
		return
	}
	raw := cleanPathArg(m)
	if raw == "" {
		fail(w, "path_required")
		return
	}
	path := expandHome(raw)
	if !dirExists(path) {
		fail(w, "not_a_directory")
		return
	}
	p, err := s.Store.EnsureProject(path)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if rawWs, present := m["workspace"]; present {
		ws := normalizeWorkspace(str(m, "workspace"))
		_ = rawWs
		if err := s.Store.SetProjectWorkspace(p.ID, ws); err == nil {
			if np, _ := s.Store.GetProject(p.ID); np != nil {
				p = *np
			}
		}
	}
	ok(w, projectJSON(p))
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("project_id")
	m := readJSON(r)
	if _, exists := s.Store.GetProject(id); exists != nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	if v, has := m["name"]; has {
		name := strings.TrimSpace(fmt.Sprintf("%v", v))
		if name == "" {
			fail(w, "name_required")
			return
		}
		_ = s.Store.SetProjectName(id, name)
	}
	if v, has := m["workspace"]; has {
		raw := ""
		if v != nil {
			raw = fmt.Sprintf("%v", v)
		}
		_ = s.Store.SetProjectWorkspace(id, normalizeWorkspace(raw))
	}
	p, _ := s.Store.GetProject(id)
	if p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	ok(w, projectJSON(*p))
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("project_id")
	if _, err := s.Store.GetProject(id); err != nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	sessions, _ := s.Store.ListSessions(id)
	for _, sess := range sessions {
		s.endSession(sess.ID)
	}
	if jobs, err := s.Store.ListJobs(); err == nil {
		for _, j := range jobs {
			if j.ProjectID == id {
				s.cron.remove(j.ID)
				_ = s.Store.DeleteJob(j.ID)
			}
		}
	}
	_ = s.Store.DeleteProject(id)
	ok(w, map[string]any{"status": "ok"})
}

type wsFile struct {
	Folders []struct {
		Path string `json:"path"`
		URI  any    `json:"uri"`
	} `json:"folders"`
}

var jsoncStringRe = regexp.MustCompile(`("(?:\\.|[^"\\])*")|//[^\n]*|/\*[\s\S]*?\*/`)
var jsoncTrailingRe = regexp.MustCompile(`("(?:\\.|[^"\\])*")|,(\s*[}\]])`)

func stripJSONC(text string) string {
	text = jsoncStringRe.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasPrefix(m, `"`) {
			return m
		}
		return ""
	})
	return jsoncTrailingRe.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasPrefix(m, `"`) {
			return m
		}
		// 保留右括号，去掉逗号
		i := strings.LastIndexAny(m, "}]")
		if i >= 0 {
			return m[i:]
		}
		return m
	})
}

func (s *Server) handleImportWorkspace(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	file := expandHome(cleanPathArg(m))
	if !strings.EqualFold(filepath.Ext(file), ".code-workspace") {
		fail(w, "not_a_workspace_file")
		return
	}
	st, err := os.Stat(file)
	if err != nil || st.IsDir() {
		fail(w, "not_a_workspace_file")
		return
	}
	if st.Size() > 1_000_000 {
		fail(w, "workspace_file_too_large")
		return
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fail(w, "workspace_file_unreadable")
		return
	}
	var wf wsFile
	if err := json.Unmarshal([]byte(stripJSONC(strings.TrimPrefix(string(data), "\ufeff"))), &wf); err != nil {
		fail(w, "workspace_file_unreadable")
		return
	}
	wsName := str(m, "workspace")
	if wsName == "" {
		base := filepath.Base(file)
		wsName = strings.TrimSuffix(base, filepath.Ext(base))
	}
	ws := normalizeWorkspace(wsName)
	projects := []map[string]any{}
	skipped := []string{}
	dir := filepath.Dir(file)
	for _, f := range wf.Folders {
		if f.Path == "" {
			continue
		}
		p := expandHome(f.Path)
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		p, _ = filepath.Abs(p)
		if !dirExists(p) {
			skipped = append(skipped, f.Path)
			continue
		}
		proj, err := s.Store.EnsureProject(p)
		if err != nil {
			continue
		}
		_ = s.Store.SetProjectWorkspace(proj.ID, ws)
		if np, _ := s.Store.GetProject(proj.ID); np != nil {
			projects = append(projects, projectJSON(*np))
		}
	}
	if len(projects) == 0 {
		fail(w, "no_local_folders")
		return
	}
	ok(w, map[string]any{"workspace": ws, "projects": projects, "skipped": skipped})
}

func (s *Server) handleGitLog(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetProject(r.PathValue("project_id"))
	if err != nil || p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	limit := 300
	if l := r.URL.Query().Get("limit"); l != "" {
		fmt.Sscanf(l, "%d", &limit)
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 5000 {
		limit = 5000
	}
	res, err := gitgraph.GetLog(p.Path, limit)
	if err != nil {
		fail(w, "git_log_failed:"+err.Error())
		return
	}
	ok(w, res)
}

func (s *Server) handleGitChanges(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetProject(r.PathValue("project_id"))
	if err != nil || p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	res, err := gitgraph.Changes(p.Path)
	if err != nil {
		fail(w, "git_status_failed:"+err.Error())
		return
	}
	ok(w, res)
}

func (s *Server) handleGitDiff(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetProject(r.PathValue("project_id"))
	if err != nil || p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	res, err := gitgraph.Diff(p.Path, r.URL.Query().Get("file"))
	if err != nil {
		fail(w, "git_diff_failed:"+err.Error())
		return
	}
	ok(w, res)
}

func (s *Server) handleGitCheckout(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetProject(r.PathValue("project_id"))
	if err != nil || p == nil {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	m := readJSON(r)
	ref := strings.TrimSpace(str(m, "ref"))
	if ref == "" {
		fail(w, "ref_required")
		return
	}
	good, msg := gitgraph.Checkout(p.Path, ref)
	if !good {
		fail(w, "git_checkout_failed:"+msg)
		return
	}
	ok(w, map[string]any{"status": "ok", "message": msg})
}

func (s *Server) handleOpenProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetProject(r.PathValue("project_id"))
	if err != nil || p == nil || !dirExists(p.Path) {
		fail(w, "project_not_found", http.StatusNotFound)
		return
	}
	target := p.Path
	if s.Settings()["editor"] == "vscode" {
		target = vscodeURL(p.Path, 0, 0)
	}
	if err := launchTarget(target); err != nil {
		fail(w, "open_failed:"+err.Error())
		return
	}
	ok(w, map[string]any{"status": "ok"})
}

func launchTarget(target string) error {
	switch runtime.GOOS {
	case "windows":
		cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
		return cmd.Start()
	case "darwin":
		return exec.Command("open", target).Start()
	default:
		return exec.Command("xdg-open", target).Start()
	}
}

func vscodeURL(path string, line, col int) string {
	p := filepath.ToSlash(path)
	p = strings.TrimPrefix(p, "/")
	u := "vscode://file/" + (&url.URL{Path: p}).EscapedPath()
	if line > 0 {
		u += fmt.Sprintf(":%d", line)
		if col > 0 {
			u += fmt.Sprintf(":%d", col)
		}
	}
	return u
}

func (s *Server) handleFSDirs(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("path")
	if raw == "" {
		home, _ := os.UserHomeDir()
		roots := []string{home}
		if runtime.GOOS == "windows" {
			for c := 'A'; c <= 'Z'; c++ {
				root := string(c) + ":\\"
				if st, err := os.Stat(root); err == nil && st.IsDir() {
					roots = append(roots, root)
				}
			}
		} else {
			roots = append(roots, "/")
		}
		ok(w, map[string]any{"path": "", "parent": nil, "dirs": roots, "files": []string{}, "sep": string(os.PathSeparator)})
		return
	}
	p := expandHome(raw)
	if !dirExists(p) {
		fail(w, "not_a_directory")
		return
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		fail(w, "permission_denied", http.StatusForbidden)
		return
	}
	var dirs, files []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "$") || strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() {
			dirs = append(dirs, name)
		} else if strings.HasSuffix(strings.ToLower(name), ".code-workspace") {
			files = append(files, name)
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i]) < strings.ToLower(dirs[j]) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i]) < strings.ToLower(files[j]) })
	if dirs == nil {
		dirs = []string{}
	}
	if files == nil {
		files = []string{}
	}
	abs, _ := filepath.Abs(p)
	parent := filepath.Dir(abs)
	if parent == abs {
		parent = ""
	}
	ok(w, map[string]any{"path": abs, "parent": parent, "dirs": dirs, "files": files, "sep": string(os.PathSeparator)})
}

func (s *Server) absPath(sessionID, raw string) string {
	raw = strings.TrimSpace(strings.Trim(raw, `"'`))
	if raw == "" || len(raw) > 1000 {
		return ""
	}
	p := expandHome(raw)
	if !filepath.IsAbs(p) {
		base := "."
		if sess, err := s.Store.GetSession(sessionID); err == nil && sess != nil && sess.Cwd != "" {
			base = sess.Cwd
		}
		p = filepath.Join(base, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	return abs
}

func (s *Server) handleFSCheck(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	sid := str(m, "session_id")
	var paths []string
	if arr, okk := m["paths"].([]any); okk {
		for i, v := range arr {
			if i >= 50 {
				break
			}
			if ss, okk := v.(string); okk {
				paths = append(paths, ss)
			}
		}
	}
	files := []string{}
	for _, raw := range paths {
		if p := s.absPath(sid, raw); p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				files = append(files, raw)
			}
		}
	}
	ok(w, map[string]any{"files": files})
}

func (s *Server) handleOpenPath(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	sid := str(m, "session_id")
	p := s.absPath(sid, str(m, "path"))
	if p == "" {
		fail(w, "file_not_found", http.StatusNotFound)
		return
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		fail(w, "file_not_found", http.StatusNotFound)
		return
	}
	line, col := intVal(m, "line", 0), intVal(m, "col", 0)
	var target string
	if s.Settings()["editor"] == "vscode" {
		target = vscodeURL(p, line, col)
	} else {
		if isExecutablePath(p) {
			fail(w, "refusing_to_run_executable")
			return
		}
		target = p
	}
	if err := launchTarget(target); err != nil {
		fail(w, "open_failed:"+err.Error())
		return
	}
	ok(w, map[string]any{"status": "ok", "path": p})
}

var executableExts = map[string]bool{
	".exe": true, ".bat": true, ".cmd": true, ".com": true, ".ps1": true, ".vbs": true, ".vbe": true,
	".js": true, ".jse": true, ".wsf": true, ".wsh": true, ".msi": true, ".msc": true, ".scr": true,
	".hta": true, ".lnk": true, ".url": true, ".reg": true, ".cpl": true, ".jar": true, ".sh": true,
	".app": true, ".desktop": true, ".appimage": true,
}

func isExecutablePath(p string) bool {
	if executableExts[strings.ToLower(filepath.Ext(p))] {
		return true
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(p); err == nil && st.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

const maxEdit = 2 * 1024 * 1024

var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".bmp": "image/bmp", ".ico": "image/x-icon",
}

func (s *Server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	p := s.absPath(r.URL.Query().Get("session_id"), r.URL.Query().Get("path"))
	if p == "" {
		fail(w, "invalid_path")
		return
	}
	st, err := os.Stat(p)
	if err == nil && st.IsDir() {
		fail(w, "is_a_directory", http.StatusBadRequest)
		return
	}
	if err != nil {
		if dirExists(filepath.Dir(p)) {
			ok(w, map[string]any{"path": p, "text": "", "mtime": nil, "new": true})
		} else {
			fail(w, "file_not_found", http.StatusNotFound)
		}
		return
	}
	if ct, isImg := imageTypes[strings.ToLower(filepath.Ext(p))]; isImg {
		_ = ct
		ok(w, map[string]any{"path": p, "image": true, "size": st.Size(), "mtime": fmt.Sprintf("%d", st.ModTime().UnixNano())})
		return
	}
	if st.Size() > maxEdit {
		fail(w, "file_too_large")
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		fail(w, "file_not_found", http.StatusNotFound)
		return
	}
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	for _, b := range head {
		if b == 0 {
			fail(w, "binary_file")
			return
		}
	}
	bom := len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF
	body := data
	if bom {
		body = data[3:]
	}
	text, readonly := string(body), false
	if !utf8.Valid(body) {
		text, readonly = strings.ToValidUTF8(string(body), "�"), true
	}
	crlf := strings.Contains(string(body), "\r\n")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	ok(w, map[string]any{
		"path": p, "text": text, "mtime": fmt.Sprintf("%d", st.ModTime().UnixNano()), "size": st.Size(),
		"crlf": crlf, "bom": bom, "readonly": readonly,
	})
}

func (s *Server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	p := s.absPath(str(m, "session_id"), str(m, "path"))
	text, hasText := m["text"].(string)
	if p == "" || !hasText || len(text) > maxEdit*2 {
		fail(w, "invalid_file")
		return
	}
	if dirExists(p) || !dirExists(filepath.Dir(p)) {
		fail(w, "invalid_path")
		return
	}
	if st, err := os.Stat(p); err == nil {
		if !boolVal(m, "force", false) && fmt.Sprintf("%d", st.ModTime().UnixNano()) != str(m, "mtime") {
			fail(w, "changed_on_disk", http.StatusConflict)
			return
		}
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if boolVal(m, "crlf", false) {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	data := []byte(text)
	if boolVal(m, "bom", false) {
		data = append([]byte{0xEF, 0xBB, 0xBF}, data...)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		fail(w, "write_failed:"+err.Error())
		return
	}
	st, _ := os.Stat(p)
	mt := ""
	if st != nil {
		mt = fmt.Sprintf("%d", st.ModTime().UnixNano())
	}
	ok(w, map[string]any{"path": p, "mtime": mt})
}

func (s *Server) handleRawFile(w http.ResponseWriter, r *http.Request) {
	p := s.absPath(r.URL.Query().Get("session_id"), r.URL.Query().Get("path"))
	if p == "" {
		fail(w, "not_an_image", http.StatusUnsupportedMediaType)
		return
	}
	ct, isImg := imageTypes[strings.ToLower(filepath.Ext(p))]
	if !isImg {
		fail(w, "not_an_image", http.StatusUnsupportedMediaType)
		return
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		fail(w, "not_an_image", http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("Content-Type", ct)
	http.ServeFile(w, r, p)
}

func (s *Server) handleShowFile(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	path := str(m, "path")
	if path == "" {
		fail(w, "path_required")
		return
	}
	mode := str(m, "mode")
	if mode != "edit" && mode != "view" {
		mode = "edit"
	}
	delivered := s.broadcast(map[string]any{"type": "open_file", "path": path, "mode": mode})
	ok(w, map[string]any{"delivered": delivered})
}
