package server

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"shelldeck/internal/model"
	"shelldeck/internal/shells"
)

func (s *Server) sessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions", s.handleListSessions)
	mux.HandleFunc("GET /api/sessions/{session_id}", s.handleGetSession)
	mux.HandleFunc("POST /api/sessions", s.handleCreateSession)
	mux.HandleFunc("PATCH /api/sessions/{session_id}", s.handleRenameSession)
	mux.HandleFunc("DELETE /api/sessions/{session_id}", s.handleDeleteSession)
	mux.HandleFunc("GET /api/history", s.handleHistory)
	mux.HandleFunc("DELETE /api/history", s.handleClearHistory)
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("POST /api/bookmarks", s.handleAddBookmark)
	mux.HandleFunc("GET /api/bookmarks", s.handleListBookmarks)
	mux.HandleFunc("PUT /api/bookmarks/{bookmark_id}", s.handleUpdateBookmark)
	mux.HandleFunc("DELETE /api/bookmarks/{bookmark_id}", s.handleDeleteBookmark)
	mux.HandleFunc("GET /api/scratch", s.handleListScratch)
	mux.HandleFunc("GET /api/scratch/{note_id}", s.handleGetScratch)
	mux.HandleFunc("POST /api/scratch", s.handleAddScratch)
	mux.HandleFunc("PUT /api/scratch/{note_id}", s.handleSaveScratch)
	mux.HandleFunc("DELETE /api/scratch/{note_id}", s.handleDeleteScratch)
}

type sessionWithProject struct {
	ID          string  `json:"id"`
	Name        *string `json:"name"`
	Nick        string  `json:"nick"`
	Parent      *string `json:"parent"`
	Shell       string  `json:"shell"`
	Cwd         string  `json:"cwd"`
	CreatedAt   string  `json:"created_at"`
	ProjectID   string  `json:"project_id"`
	ProjectName string  `json:"project_name"`
	ProjectPath string  `json:"project_path"`
	Alive       bool    `json:"alive"`
}

func (s *Server) sessionsWithProject() []sessionWithProject {
	sessions, _ := s.Store.ListSessions("")
	projects, _ := s.Store.ListProjects()
	pm := map[string]model.Project{}
	for _, p := range projects {
		pm[p.ID] = p
	}
	alive := map[string]bool{}
	for _, id := range s.Manager.ListAlive() {
		alive[id] = true
	}
	out := make([]sessionWithProject, 0, len(sessions))
	for _, sess := range sessions {
		p := pm[sess.ProjectID]
		out = append(out, sessionWithProject{
			ID: sess.ID, Name: sess.Name, Nick: sess.Nick, Parent: sess.Parent, Shell: sess.Shell,
			Cwd: sess.Cwd, CreatedAt: sess.CreatedAt, ProjectID: sess.ProjectID,
			ProjectName: p.Name, ProjectPath: p.Path, Alive: alive[sess.ID],
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ProjectName != out[j].ProjectName {
			return out[i].ProjectName < out[j].ProjectName
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	ok(w, map[string]any{"sessions": s.sessionsWithProject()})
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.Store.GetSession(r.PathValue("session_id"))
	if err != nil || sess == nil {
		fail(w, "session_not_found", http.StatusNotFound)
		return
	}
	out := sessionJSON(*sess)
	p, _ := s.Store.GetProject(sess.ProjectID)
	if p != nil {
		out["project"] = projectJSON(*p)
	} else {
		out["project"] = map[string]any{}
	}
	out["alive"] = s.Manager.Alive(sess.ID)
	ok(w, map[string]any{"session": out})
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	m := readJSON(r)
	projectID := str(m, "project_id")
	var project *model.Project
	if projectID != "" {
		p, err := s.Store.GetProject(projectID)
		if err != nil || p == nil {
			fail(w, "project_not_found", http.StatusNotFound)
			return
		}
		project = p
	} else {
		cwd := strings.TrimSpace(str(m, "cwd"))
		if cwd == "" || !dirExists(cwd) {
			fail(w, "not_a_directory")
			return
		}
		p, err := s.Store.EnsureProject(cwd)
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		project = &p
	}
	shell := strings.TrimSpace(str(m, "shell"))
	if shell != "" {
		valid := false
		for _, k := range shells.Kinds() {
			if k == shell {
				valid = true
				break
			}
		}
		if !valid {
			fail(w, "invalid_shell")
			return
		}
	}
	cwd := str(m, "cwd")
	if project.RemoteID != nil && *project.RemoteID != "" {
		if home, err := userHome(); err == nil {
			cwd = home
		}
	} else if cwd == "" {
		cwd = project.Path
	}
	name := strings.TrimSpace(str(m, "name"))
	if name == "" {
		name = s.defaultSessionName(project.ID, shell)
	}
	var namePtr *string
	if name != "" {
		namePtr = &name
	}
	sess, err := s.Store.AddSession(project.ID, cwd, shell, namePtr, nil)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	out := sessionJSON(sess)
	out["project_path"] = project.Path
	ok(w, out)
}

func userHome() (string, error) {
	return expandHome("~"), nil
}

func (s *Server) defaultSessionName(projectID, shell string) string {
	settings := s.Settings()
	kind := shell
	if kind == "" {
		kind = settings["default_shell"]
	}
	sessions, _ := s.Store.ListSessions(projectID)
	n := 0
	for _, x := range sessions {
		xk := x.Shell
		if xk == "" {
			xk = settings["default_shell"]
		}
		if xk == kind {
			n++
		}
	}
	return shells.Label(kind) + " " + strconv.Itoa(n+1)
}

func (s *Server) handleRenameSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("session_id")
	m := readJSON(r)
	name := strings.TrimSpace(str(m, "name"))
	if name == "" {
		fail(w, "name_required")
		return
	}
	if err := s.Store.UpdateSessionName(id, name); err != nil {
		fail(w, "session_not_found", http.StatusNotFound)
		return
	}
	sess, _ := s.Store.GetSession(id)
	if sess == nil {
		fail(w, "session_not_found", http.StatusNotFound)
		return
	}
	ok(w, sessionJSON(*sess))
}

func (s *Server) endSession(id string) {
	s.Manager.Close(id)
	s.Store.DeleteSession(id)
	_ = removeFile(s.scrollFile(id))
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("session_id")
	s.endSession(id)
	ok(w, map[string]any{"status": "ok"})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 300
	if l, err := strconv.Atoi(q.Get("limit")); err == nil {
		limit = l
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 2000 {
		limit = 2000
	}
	failed := q.Get("failed") == "true" || q.Get("failed") == "1"
	rows, err := s.Store.ListCommands(q.Get("project_id"), "", strings.TrimSpace(q.Get("q")), limit)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if failed {
		filtered := rows[:0]
		for _, row := range rows {
			if row.ExitCode != nil && *row.ExitCode != 0 {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	ok(w, map[string]any{"commands": rows})
}

func (s *Server) handleClearHistory(w http.ResponseWriter, r *http.Request) {
	_ = s.Store.ClearCommands("")
	ok(w, map[string]any{"status": "ok"})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) < 2 {
		ok(w, map[string]any{"results": []any{}})
		return
	}
	if len(q) > 200 {
		q = q[:200]
	}
	needle := strings.ToLower(q)
	results := []map[string]any{}
	total := 400
	for _, sess := range s.sessionsWithProject() {
		text := ""
		if sc := s.Manager.Scroll(sess.ID); sc != nil {
			text = sc.Persisted()
		}
		if text == "" {
			text = s.loadRestored(sess.ID)
		}
		if text == "" {
			continue
		}
		text = plainText(text)
		lines := strings.Split(text, "\n")
		hits := []map[string]any{}
		for i, line := range lines {
			if strings.Contains(strings.ToLower(line), needle) {
				t := strings.TrimSpace(line)
				if len(t) > 300 {
					t = t[:300]
				}
				hits = append(hits, map[string]any{"line": i, "text": t})
			}
		}
		if len(hits) > 0 {
			if len(hits) > 20 {
				hits = hits[len(hits)-20:]
			}
			results = append(results, map[string]any{"session_id": sess.ID, "count": len(hits), "hits": hits})
			total -= len(hits)
			if total <= 0 {
				break
			}
		}
	}
	ok(w, map[string]any{"results": results})
}

// ---------------------------------------------------------------- 书签

func (s *Server) handleListBookmarks(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListBookmarks(r.URL.Query().Get("project_id"))
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if rows == nil {
		rows = []model.Bookmark{}
	}
	ok(w, map[string]any{"bookmarks": rows})
}

func (s *Server) bookmarkFields(m map[string]any) (string, string, *string, string) {
	name := strings.TrimSpace(str(m, "name"))
	command := strings.TrimSpace(str(m, "command"))
	projectID := str(m, "project_id")
	if name == "" || command == "" {
		return "", "", nil, "name_and_command_required"
	}
	var pid *string
	if projectID != "" {
		if p, err := s.Store.GetProject(projectID); err != nil || p == nil {
			return "", "", nil, "project_not_found"
		}
		pid = &projectID
	}
	return name, command, pid, ""
}

func (s *Server) handleAddBookmark(w http.ResponseWriter, r *http.Request) {
	name, command, pid, problem := s.bookmarkFields(readJSON(r))
	if problem != "" {
		status := http.StatusBadRequest
		if problem == "project_not_found" {
			status = http.StatusNotFound
		}
		fail(w, problem, status)
		return
	}
	b, err := s.Store.AddBookmark(name, command, pid)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	ok(w, b)
}

func (s *Server) handleUpdateBookmark(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("bookmark_id")
	name, command, pid, problem := s.bookmarkFields(readJSON(r))
	if problem != "" {
		status := http.StatusBadRequest
		if problem == "project_not_found" {
			status = http.StatusNotFound
		}
		fail(w, problem, status)
		return
	}
	b, err := s.Store.UpdateBookmark(id, name, command)
	if err != nil || b == nil {
		fail(w, "bookmark_not_found", http.StatusNotFound)
		return
	}
	// 同步更新所属项目（允许改为任意项目）
	var pidVal any
	if pid != nil {
		pidVal = *pid
	}
	_, _ = s.Store.DB().Exec(`UPDATE bookmarks SET project_id = ? WHERE id = ?`, pidVal, id)
	if fresh, _ := s.Store.ListBookmarks(""); fresh != nil {
		for _, x := range fresh {
			if x.ID == id {
				b = &x
				break
			}
		}
	}
	ok(w, b)
}

func (s *Server) handleDeleteBookmark(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteBookmark(r.PathValue("bookmark_id")); err != nil {
		fail(w, "bookmark_not_found", http.StatusNotFound)
		return
	}
	ok(w, map[string]any{"status": "ok"})
}

// ---------------------------------------------------------------- 草稿

func (s *Server) handleListScratch(w http.ResponseWriter, r *http.Request) {
	notes, err := s.Store.ListScratch()
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	if notes == nil {
		notes = []model.Scratch{}
	}
	ok(w, map[string]any{"notes": notes})
}

func (s *Server) handleGetScratch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("note_id")
	notes, _ := s.Store.ListScratch()
	for _, n := range notes {
		if n.ID == id {
			ok(w, n)
			return
		}
	}
	fail(w, "note_not_found", http.StatusNotFound)
}

func (s *Server) scratchBroadcast(r *http.Request, id string) {
	if s.Auth.CLIOk(r.Header.Get("X-Shelldeck-Token")) {
		s.broadcast(map[string]any{"type": "scratch", "id": id})
	}
}

func (s *Server) handleAddScratch(w http.ResponseWriter, r *http.Request) {
	body := str(readJSON(r), "body")
	if len(body) > maxEdit {
		body = body[:maxEdit]
	}
	note, err := s.Store.AddScratch(body)
	if err != nil {
		fail(w, "internal_error", http.StatusInternalServerError)
		return
	}
	s.scratchBroadcast(r, note.ID)
	s.syncNoteTodos(note.ID, body)
	ok(w, note)
}

func (s *Server) handleSaveScratch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("note_id")
	body := str(readJSON(r), "body")
	if len(body) > maxEdit {
		body = body[:maxEdit]
	}
	if _, err := s.Store.UpdateScratch(id, body); err != nil {
		fail(w, "note_not_found", http.StatusNotFound)
		return
	}
	s.scratchBroadcast(r, id)
	created := s.syncNoteTodos(id, body)
	ok(w, map[string]any{"status": "ok", "tasks_created": created})
}

func (s *Server) handleDeleteScratch(w http.ResponseWriter, r *http.Request) {
	_ = s.Store.DeleteScratch(r.PathValue("note_id"))
	ok(w, map[string]any{"status": "ok"})
}
