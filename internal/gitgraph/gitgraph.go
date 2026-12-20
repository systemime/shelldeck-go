// Package gitgraph 解析项目 Git 历史、计算提交泳道布局，并提供工作区改动/差异与检出。
//
// 泳道算法与 tig/gitk/vscode-git-graph 一致：按从新到旧顺序遍历提交，
// 维护若干“等待下一个提交哈希”的泳道；提交优先接管最左侧等待它的泳道，
// 否则新开一条。合并提交为额外父提交新增泳道并复用空闲列以保持图窄。
package gitgraph

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	fieldSep  = "\x1f"
	recordSep = "\x1e"
	// MaxDiff 是发送给 UI 的差异文本上限（字节/字符）。
	MaxDiff = 200_000
)

// LogFormat 是 git log 的自定义格式：哈希、短哈希、父提交、作者、日期、主题、引用。
var LogFormat = strings.Join([]string{"%H", "%h", "%P", "%an", "%ad", "%s", "%D"}, fieldSep) + recordSep

// Palette 与前端 PROJECT_COLORS 对应。
var Palette = []string{"#60a5fa", "#f472b6", "#34d399", "#fbbf24", "#a78bfa", "#f87171", "#22d3ee", "#fb923c"}

var statusName = map[string]string{
	"M": "modified", "A": "added", "D": "deleted", "R": "renamed", "C": "copied",
	"U": "conflict", "?": "untracked", "T": "type changed",
}

var (
	reAhead  = regexp.MustCompile(`ahead (\d+)`)
	reBehind = regexp.MustCompile(`behind (\d+)`)
)

// GitError 表示 git 命令执行失败或不可用。
type GitError struct{ Msg string }

func (e *GitError) Error() string { return e.Msg }

// runGit 在 path 目录执行 git 命令；失败时返回 *GitError。
func runGit(path string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = path
	cmd.SysProcAttr = hiddenAttr()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", &GitError{Msg: fmt.Sprintf("git %s 超时", args[0])}
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = fmt.Sprintf("git %s failed", args[0])
			}
			return "", &GitError{Msg: msg}
		}
		return "", &GitError{Msg: err.Error()}
	}
	return stdout.String(), nil
}

// parseLog 解析 `git log --format=LogFormat` 输出为原始提交列表。
func parseLog(text string) []map[string]any {
	commits := []map[string]any{}
	for _, record := range strings.Split(text, recordSep) {
		record = strings.Trim(record, "\n")
		if strings.TrimSpace(record) == "" {
			continue
		}
		parts := strings.SplitN(record, fieldSep, 7)
		if len(parts) != 7 {
			continue
		}
		parents := []string{}
		if parts[2] != "" {
			parents = strings.Fields(parts[2])
		}
		refs := []string{}
		for _, r := range strings.Split(parts[6], ",") {
			if r = strings.TrimSpace(r); r != "" {
				refs = append(refs, r)
			}
		}
		commits = append(commits, map[string]any{
			"hash":    parts[0],
			"short":   parts[1],
			"parents": parents,
			"author":  parts[3],
			"date":    parts[4],
			"subject": parts[5],
			"refs":    refs,
		})
	}
	return commits
}

type lane struct {
	next  string
	color string
}

func sortedLaneCols(lanes map[int]lane) []int {
	cols := make([]int, 0, len(lanes))
	for c := range lanes {
		cols = append(cols, c)
	}
	sort.Ints(cols)
	return cols
}

// buildGraph 为每个提交原地写入 column、color、enter、exit、through。
//
// 每行分两半绘制：
//   - enter：从上方汇入本提交节点的泳道（{from_col, color}，from_col != column 时弯曲）。
//   - exit：从本提交节点向下分出的泳道，每个父提交一条（{to_col, color}）。
//   - through：与本行无关、直接穿过的泳道（{col, color}）。
func buildGraph(commits []map[string]any) {
	lanes := map[int]lane{}
	nextColor := 0
	newColor := func() string {
		c := Palette[nextColor%len(Palette)]
		nextColor++
		return c
	}
	freeColumn := func() int {
		for c := 0; c <= len(lanes); c++ {
			if _, ok := lanes[c]; !ok {
				return c
			}
		}
		return 0
	}

	for _, commit := range commits {
		h, _ := commit["hash"].(string)
		matches := []int{}
		for _, col := range sortedLaneCols(lanes) {
			if lanes[col].next == h {
				matches = append(matches, col)
			}
		}
		var col int
		var color string
		if len(matches) > 0 {
			col = matches[0]
			color = lanes[col].color
		} else {
			col = freeColumn()
			color = newColor()
		}

		matchSet := map[int]bool{}
		for _, m := range matches {
			matchSet[m] = true
		}
		enter := []map[string]any{}
		through := []map[string]any{}
		for _, other := range sortedLaneCols(lanes) {
			l := lanes[other]
			if matchSet[other] {
				enter = append(enter, map[string]any{"from_col": other, "color": l.color})
				delete(lanes, other)
			} else if other != col {
				through = append(through, map[string]any{"col": other, "color": l.color})
			}
		}

		exit := []map[string]any{}
		parents := commitParents(commit)
		if len(parents) > 0 {
			lanes[col] = lane{next: parents[0], color: color}
			exit = append(exit, map[string]any{"to_col": col, "color": color})
			for _, parent := range parents[1:] {
				free := freeColumn()
				pcolor := newColor()
				lanes[free] = lane{next: parent, color: pcolor}
				exit = append(exit, map[string]any{"to_col": free, "color": pcolor})
			}
		} else {
			delete(lanes, col)
		}

		commit["column"] = col
		commit["color"] = color
		commit["enter"] = enter
		commit["exit"] = exit
		commit["through"] = through
	}
}

func commitParents(commit map[string]any) []string {
	switch v := commit["parents"].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// GetLog 返回指定仓库的提交图：本地分支 + HEAD。
func GetLog(path string, limit int) (map[string]any, error) {
	if limit <= 0 {
		limit = 300
	}
	branch, err := runGit(path, 5*time.Second, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		// 尚无提交（刚 git init）：返回空日志
		return map[string]any{"commits": []map[string]any{}, "current_branch": "", "has_more": false}, nil
	}
	raw, err := runGit(path, 15*time.Second, "log", "HEAD", "--branches", "--date-order",
		"--format="+LogFormat, "--date=format:%Y-%m-%dT%H:%M:%S", "-n", strconv.Itoa(limit+1))
	if err != nil {
		return nil, err
	}
	commits := parseLog(raw)
	hasMore := len(commits) > limit
	if hasMore {
		commits = commits[:limit]
	}
	buildGraph(commits)
	return map[string]any{
		"commits":        commits,
		"current_branch": strings.TrimSpace(branch),
		"has_more":       hasMore,
	}, nil
}

// Checkout 执行 `git checkout <ref>`；以 - 开头的引用直接拒绝。
func Checkout(path, ref string) (bool, string) {
	if strings.HasPrefix(ref, "-") {
		return false, "invalid ref"
	}
	out, err := runGit(path, 15*time.Second, "checkout", ref)
	if err != nil {
		return false, err.Error()
	}
	return true, strings.TrimSpace(out)
}

// HasGit 判断目录下是否存在 .git。
func HasGit(path string) bool {
	_, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil
}

// Changes 返回未提交改动的概览：当前分支、领先/落后提交数与每个改动文件的行数统计。
func Changes(path string) (map[string]any, error) {
	out, err := runGit(path, 10*time.Second, "status", "--porcelain=v1", "-z", "--branch", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	branch := ""
	ahead, behind := 0, 0
	files := []map[string]any{}
	entries := strings.Split(out, "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if e == "" {
			continue
		}
		if strings.HasPrefix(e, "## ") {
			head := e[3:]
			branch = strings.SplitN(head, "...", 2)[0]
			branch = strings.ReplaceAll(branch, "No commits yet on ", "")
			if m := reAhead.FindStringSubmatch(head); m != nil {
				ahead, _ = strconv.Atoi(m[1])
			}
			if m := reBehind.FindStringSubmatch(head); m != nil {
				behind, _ = strconv.Atoi(m[1])
			}
			continue
		}
		if len(e) < 4 {
			continue
		}
		x, y, name := e[0], e[1], e[3:]
		var oldPath any
		if x == 'R' || y == 'R' || x == 'C' || y == 'C' {
			if i+1 < len(entries) {
				i++
				oldPath = entries[i]
			}
		}
		code := ""
		switch {
		case x == '?':
			code = "?"
		case x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D'):
			code = "U"
		case x != ' ':
			code = string(x)
		default:
			code = string(y)
		}
		status := statusName[code]
		if status == "" {
			status = "modified"
		}
		files = append(files, map[string]any{
			"path":     name,
			"old_path": oldPath,
			"status":   status,
			"staged":   x != ' ' && x != '?',
			"unstaged": y != ' ',
			"added":    nil,
			"deleted":  nil,
		})
	}
	if len(files) > 0 {
		numstat, err := runGit(path, 10*time.Second, "diff", "HEAD", "--numstat", "-z", "--no-renames")
		if err != nil {
			// 尚无提交：比较暂存区与空树
			numstat, err = runGit(path, 10*time.Second, "diff", "--cached", "--numstat", "-z", "--no-renames")
			if err != nil {
				return nil, err
			}
		}
		type counts struct{ added, deleted any }
		byPath := map[string]counts{}
		for _, rec := range strings.Split(numstat, "\x00") {
			parts := strings.SplitN(rec, "\t", 3)
			if len(parts) != 3 {
				continue
			}
			var added, deleted any
			if parts[0] != "-" {
				if n, err := strconv.Atoi(parts[0]); err == nil {
					added = n
				}
			}
			if parts[1] != "-" {
				if n, err := strconv.Atoi(parts[1]); err == nil {
					deleted = n
				}
			}
			byPath[parts[2]] = counts{added, deleted}
		}
		for _, f := range files {
			p, _ := f["path"].(string)
			if c, ok := byPath[p]; ok {
				f["added"], f["deleted"] = c.added, c.deleted
			} else if f["status"] == "untracked" {
				f["added"] = lineCount(filepath.Join(path, p))
				f["deleted"] = 0
			}
		}
	}
	return map[string]any{
		"branch": branch,
		"ahead":  ahead,
		"behind": behind,
		"files":  files,
	}, nil
}

// lineCount 统计未跟踪文件的行数；二进制或读取失败返回 nil。
func lineCount(file string) any {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxDiff))
	if err != nil {
		return nil
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil
	}
	count := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		count++
	}
	return count
}

// Diff 返回一个改动文件相对 HEAD 的差异（暂存与未暂存合并）；未跟踪文件显示为全新增。
// 仅接受 git status 报告过的路径，避免读取仓库外文件。
func Diff(path, file string) (map[string]any, error) {
	ch, err := Changes(path)
	if err != nil {
		return nil, err
	}
	files, _ := ch["files"].([]map[string]any)
	var entry map[string]any
	for _, f := range files {
		if f["path"] == file {
			entry = f
			break
		}
	}
	if entry == nil {
		return map[string]any{"file": file, "diff": "", "binary": false, "truncated": false, "missing": true}, nil
	}
	if entry["status"] == "untracked" {
		data, err := os.ReadFile(filepath.Join(path, file))
		if err != nil {
			data = []byte{}
		}
		head := data
		if len(head) > 8000 {
			head = head[:8000]
		}
		if bytes.IndexByte(head, 0) >= 0 {
			return map[string]any{"file": file, "diff": "", "binary": true, "truncated": false}, nil
		}
		chunk := data
		truncated := len(data) > MaxDiff
		if truncated {
			chunk = data[:MaxDiff]
		}
		text := strings.ToValidUTF8(string(chunk), "�")
		var body strings.Builder
		for _, line := range splitLines(text) {
			body.WriteString("+")
			body.WriteString(line)
			body.WriteString("\n")
		}
		return map[string]any{
			"file":      file,
			"diff":      "--- /dev/null\n+++ b/" + file + "\n" + body.String(),
			"binary":    false,
			"truncated": truncated,
		}, nil
	}
	out, err := runGit(path, 10*time.Second, "diff", "HEAD", "--no-color", "--no-ext-diff", "--", file)
	if err != nil {
		out, err = runGit(path, 10*time.Second, "diff", "--cached", "--no-color", "--no-ext-diff", "--", file)
		if err != nil {
			return nil, err
		}
	}
	prefix := out
	if len(prefix) > 2000 {
		prefix = prefix[:2000]
	}
	binary := strings.Contains(prefix, "Binary files") && !strings.Contains(out, "@@")
	text, truncated := clip(out, MaxDiff)
	return map[string]any{
		"file":      file,
		"diff":      text,
		"binary":    binary,
		"truncated": truncated,
	}, nil
}

// clip 按字符数截断字符串。
func clip(s string, max int) (string, bool) {
	r := []rune(s)
	if len(r) <= max {
		return s, false
	}
	return string(r[:max]), true
}

// splitLines 类似 Python str.splitlines：按 \n、\r\n、\r 分行且不产生末尾空行。
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			out = append(out, s[start:i])
			start = i + 1
		case '\r':
			out = append(out, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
