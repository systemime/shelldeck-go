package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// externalClaudeInfo 描述一个运行在 shelldeck 之外的 Claude Code 进程。
type externalClaudeInfo struct {
	PID            int    `json:"pid"`
	PPID           int    `json:"ppid"`
	Label          string `json:"label"`
	Model          string `json:"model"`
	Cwd            string `json:"cwd"`
	Host           string `json:"host"`
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	Background     bool   `json:"background"`
	Observed       bool   `json:"observed"`
	LastActivityAt int64  `json:"last_activity_at,omitempty"`
	Summary        string `json:"summary,omitempty"`
}

var claudeSessionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func (s *Server) externalAgentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/agents/external/scan", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"agents": s.scanExternalClaude()})
	})
	mux.HandleFunc("POST /api/agents/external/observe", s.handleExternalObserve)
	mux.HandleFunc("DELETE /api/agents/external/observe/{pid}", s.handleExternalUnobserve)
	mux.HandleFunc("POST /api/agents/external/attach", s.handleExternalAttach)
}

func (s *Server) observedPID(pid int) bool {
	s.extMu.Lock()
	defer s.extMu.Unlock()
	return s.externalObserved[pid]
}

func (s *Server) setObservedPID(pid int, on bool) {
	s.extMu.Lock()
	defer s.extMu.Unlock()
	if s.externalObserved == nil {
		s.externalObserved = map[int]bool{}
	}
	if on {
		s.externalObserved[pid] = true
	} else {
		delete(s.externalObserved, pid)
	}
}

// observedExternalAgents 返回仍在运行的已观察外部 Claude。
func (s *Server) observedExternalAgents() []externalClaudeInfo {
	out := []externalClaudeInfo{}
	s.extMu.Lock()
	watched := make(map[int]bool, len(s.externalObserved))
	for pid, on := range s.externalObserved {
		if on {
			watched[pid] = true
		}
	}
	s.extMu.Unlock()
	if len(watched) == 0 {
		return out
	}
	seen := map[int]bool{}
	for _, a := range s.scanExternalClaude() {
		if watched[a.PID] {
			out = append(out, a)
			seen[a.PID] = true
		}
	}
	for pid := range watched {
		if !seen[pid] {
			if alive, _ := process.PidExists(int32(pid)); !alive {
				s.setObservedPID(pid, false)
			}
		}
	}
	return out
}

func externalProcBase(cmd0 string) string {
	b := strings.ToLower(filepath.Base(strings.TrimSpace(cmd0)))
	return strings.TrimSuffix(b, ".exe")
}

// parseClaudeArgs 提取 Claude 启动参数中的会话、模型与后台标记。
func parseClaudeArgs(args []string) (sessionID, model string, background bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "--session-id":
			sessionID = next()
		case strings.HasPrefix(a, "--session-id="):
			sessionID = strings.TrimPrefix(a, "--session-id=")
		case a == "--resume":
			if v := next(); v != "" {
				sessionID = v
			}
		case strings.HasPrefix(a, "--resume="):
			sessionID = strings.TrimPrefix(a, "--resume=")
		case a == "--model":
			model = next()
		case strings.HasPrefix(a, "--model="):
			model = strings.TrimPrefix(a, "--model=")
		case a == "--bg" || a == "--background" || a == "-p" || a == "--print":
			background = true
		case a == "--settings" || a == "--agent" || a == "--effort" || a == "--output-format" || a == "--input-format":
			next()
		}
	}
	if !claudeSessionRe.MatchString(sessionID) {
		sessionID = ""
	}
	return sessionID, model, background
}

// claudeProjectDirName 复刻 Claude Code 的 ~/.claude/projects 目录编码。
func claudeProjectDirName(cwd string) string {
	real := cwd
	if r, err := filepath.EvalSymlinks(cwd); err == nil {
		real = r
	}
	var b strings.Builder
	for _, r := range real {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return b.String()
}

func claudeProjectsRoot() string {
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		return filepath.Join(v, "projects")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

// findClaudeTranscript 找到该 Claude 进程对应的会话 JSONL；优先使用命令行里的 session id。
func findClaudeTranscript(cwd, sessionID string) string {
	root := claudeProjectsRoot()
	if root == "" || cwd == "" {
		return ""
	}
	dir := filepath.Join(root, claudeProjectDirName(cwd))
	if sessionID != "" {
		p := filepath.Join(dir, sessionID+".jsonl")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var best string
	var bestMod time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(bestMod) {
			best, bestMod = filepath.Join(dir, e.Name()), info.ModTime()
		}
	}
	return best
}

func contentText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case []any:
		var parts []string
		for _, it := range x {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := m["type"].(string); t == "text" {
				if s, _ := m["text"].(string); strings.TrimSpace(s) != "" {
					parts = append(parts, strings.TrimSpace(s))
				}
			}
		}
		return strings.TrimSpace(strings.Join(parts, " "))
	}
	return ""
}

// readClaudeTranscriptMeta 从 JSONL 尾部提取模型、最近用户指令与活动时间。
func readClaudeTranscriptMeta(path string) (model, summary string, lastAt int64) {
	st, err := os.Stat(path)
	if err != nil {
		return "", "", 0
	}
	lastAt = st.ModTime().Unix()
	f, err := os.Open(path)
	if err != nil {
		return "", "", lastAt
	}
	defer f.Close()
	const tail = 256 * 1024
	size := st.Size()
	start := int64(0)
	if size > tail {
		start = size - tail
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", "", lastAt
	}
	raw, _ := io.ReadAll(io.LimitReader(f, tail))
	lines := strings.Split(string(raw), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		typ, _ := rec["type"].(string)
		msg, _ := rec["message"].(map[string]any)
		if msg == nil {
			continue
		}
		if m, _ := msg["model"].(string); m != "" {
			model = m
		}
		if typ == "user" {
			if t := contentText(msg["content"]); t != "" {
				summary = clipRunes(t, 200)
			}
		}
	}
	return model, summary, lastAt
}

// scanExternalClaude 枚举本机所有不在 shelldeck 终端树内的 Claude Code 进程。
func (s *Server) scanExternalClaude() []externalClaudeInfo {
	procs, err := process.Processes()
	if err != nil {
		return []externalClaudeInfo{}
	}
	managed := map[int]bool{}
	if s.Manager != nil {
		for _, pid := range s.shellPIDs() {
			managed[pid] = true
		}
	}
	selfPID := os.Getpid()
	ppids := make(map[int]int, len(procs))
	cmds := make(map[int][]string, len(procs))
	for _, p := range procs {
		pid := int(p.Pid)
		if ppid, err := p.Ppid(); err == nil {
			ppids[pid] = int(ppid)
		}
		if cmd, err := p.CmdlineSlice(); err == nil && len(cmd) > 0 {
			cmds[pid] = cmd
		}
	}
	isManaged := func(pid int) bool {
		seen := map[int]bool{}
		for cur := pid; cur > 0 && !seen[cur]; {
			seen[cur] = true
			if managed[cur] || cur == selfPID {
				return true
			}
			next := ppids[cur]
			if next <= 0 || next == cur {
				break
			}
			cur = next
		}
		return false
	}
	out := []externalClaudeInfo{}
	for _, p := range procs {
		pid := int(p.Pid)
		cmd := cmds[pid]
		if len(cmd) == 0 || externalProcBase(cmd[0]) != "claude" || isManaged(pid) {
			continue
		}
		cwd, _ := p.Cwd()
		sid, model, bg := parseClaudeArgs(cmd[1:])
		transcript := findClaudeTranscript(cwd, sid)
		lastAt := int64(0)
		summary := ""
		if transcript != "" {
			tm, ts, ta := readClaudeTranscriptMeta(transcript)
			if model == "" {
				model = tm
			}
			summary = ts
			lastAt = ta
			if sid == "" {
				sid = strings.TrimSuffix(filepath.Base(transcript), ".jsonl")
				if !claudeSessionRe.MatchString(sid) {
					sid = ""
				}
			}
		}
		host := "外部终端"
		if bg {
			host = "后台进程"
		}
		out = append(out, externalClaudeInfo{
			PID: pid, PPID: ppids[pid], Label: "Claude Code", Model: model, Cwd: cwd, Host: host,
			SessionID: sid, TranscriptPath: transcript, Background: bg,
			Observed: s.observedPID(pid), LastActivityAt: lastAt, Summary: summary,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastActivityAt != out[j].LastActivityAt {
			return out[i].LastActivityAt > out[j].LastActivityAt
		}
		return out[i].PID < out[j].PID
	})
	return out
}
