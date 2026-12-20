package gitgraph

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testCommit(h string, parents ...string) map[string]any {
	if parents == nil {
		parents = []string{}
	}
	short := h
	if len(short) > 2 {
		short = short[:2]
	}
	return map[string]any{
		"hash": h, "short": short, "parents": parents, "author": "a",
		"date": "2026-01-01", "subject": h, "refs": []string{},
	}
}

func TestBuildGraphLinear(t *testing.T) {
	commits := []map[string]any{
		testCommit("c", "b"),
		testCommit("b", "a"),
		testCommit("a"),
	}
	buildGraph(commits)
	for i, want := range []int{0, 0, 0} {
		if got := commits[i]["column"].(int); got != want {
			t.Errorf("commit %d column = %d, 期望 %d", i, got, want)
		}
	}
	colors := map[any]bool{}
	for _, c := range commits {
		colors[c["color"]] = true
		if th := c["through"].([]map[string]any); len(th) != 0 {
			t.Errorf("线性历史不应有 through: %v", th)
		}
		for _, e := range c["enter"].([]map[string]any) {
			if e["from_col"] != c["column"] {
				t.Errorf("enter 列不匹配: %v", e)
			}
		}
		for _, x := range c["exit"].([]map[string]any) {
			if x["to_col"] != c["column"] {
				t.Errorf("exit 列不匹配: %v", x)
			}
		}
	}
	if len(colors) != 1 {
		t.Errorf("线性历史应使用同一种颜色: %v", colors)
	}
}

func TestBuildGraphMerge(t *testing.T) {
	commits := []map[string]any{
		testCommit("m", "c1", "b1"),
		testCommit("c1", "root"),
		testCommit("b1", "root"),
		testCommit("root"),
	}
	buildGraph(commits)
	m, c1, b1, root := commits[0], commits[1], commits[2], commits[3]
	if m["column"] != 0 || c1["column"] != 0 {
		t.Errorf("m=%v c1=%v 应在 0 列", m["column"], c1["column"])
	}
	if b1["column"] != 1 {
		t.Errorf("第二父提交应在 1 列: %v", b1["column"])
	}
	if root["column"] != 0 {
		t.Errorf("汇合时最左泳道获胜: %v", root["column"])
	}
	fromCols := map[any]bool{}
	for _, e := range root["enter"].([]map[string]any) {
		fromCols[e["from_col"]] = true
	}
	if !fromCols[0] || !fromCols[1] {
		t.Errorf("root enter 应包含 0 与 1 列: %v", root["enter"])
	}
	if len(root["exit"].([]map[string]any)) != 0 {
		t.Errorf("根提交不应有 exit")
	}
}

func TestBuildGraphReusesFreedColumns(t *testing.T) {
	commits := []map[string]any{
		testCommit("m", "c1", "b1"),
		testCommit("c1", "root"),
		testCommit("b1", "root"),
		testCommit("root", "older"),
		testCommit("older"),
	}
	buildGraph(commits)
	maxCol := 0
	for _, c := range commits {
		if c["column"].(int) > maxCol {
			maxCol = c["column"].(int)
		}
	}
	if maxCol != 1 {
		t.Errorf("最大列应为 1，实际 %d", maxCol)
	}
}

func TestParseLogRoundTrip(t *testing.T) {
	text := strings.Join([]string{"deadbeef", "dead", "cafe", "Ada Lovelace", "2026-01-01 00:00", "fix bug", "HEAD -> main, tag: v1"}, fieldSep) + recordSep
	commits := parseLog(text)
	if len(commits) != 1 {
		t.Fatalf("应解析 1 条提交: %v", commits)
	}
	c := commits[0]
	if c["hash"] != "deadbeef" || c["short"] != "dead" || c["author"] != "Ada Lovelace" ||
		c["subject"] != "fix bug" || c["date"] != "2026-01-01 00:00" {
		t.Errorf("字段解析不符: %v", c)
	}
	parents := c["parents"].([]string)
	if len(parents) != 1 || parents[0] != "cafe" {
		t.Errorf("parents 不符: %v", parents)
	}
	refs := c["refs"].([]string)
	if len(refs) != 2 || refs[0] != "HEAD -> main" || refs[1] != "tag: v1" {
		t.Errorf("refs 不符: %v", refs)
	}
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v 失败: %v\n%s", args, err, out)
	}
	return string(out)
}

func initRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "symbolic-ref", "HEAD", "refs/heads/main")
	gitRun(t, dir, "config", "user.email", "t@t")
	gitRun(t, dir, "config", "user.name", "t")
	return dir
}

func TestGetLogAndCheckout(t *testing.T) {
	repo := initRepo(t)
	// 尚无提交时返回空日志
	empty, err := GetLog(repo, 300)
	if err != nil {
		t.Fatalf("空仓库 GetLog 失败: %v", err)
	}
	if commits := empty["commits"].([]map[string]any); len(commits) != 0 || empty["current_branch"] != "" || empty["has_more"] != false {
		t.Errorf("空仓库结果不符: %v", empty)
	}

	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "commit", "-q", "-am", "second")

	if !HasGit(repo) {
		t.Error("HasGit 应为 true")
	}
	if HasGit(t.TempDir()) {
		t.Error("无 .git 的目录 HasGit 应为 false")
	}

	res, err := GetLog(repo, 300)
	if err != nil {
		t.Fatal(err)
	}
	commits := res["commits"].([]map[string]any)
	if len(commits) != 2 {
		t.Fatalf("应有 2 条提交: %v", commits)
	}
	if commits[0]["subject"] != "second" || commits[1]["subject"] != "first" {
		t.Errorf("提交顺序不符: %v, %v", commits[0]["subject"], commits[1]["subject"])
	}
	if res["current_branch"] != "main" || res["has_more"] != false {
		t.Errorf("分支或有更多标记不符: %v", res)
	}
	if commits[0]["column"] != 0 || commits[1]["column"] != 0 {
		t.Errorf("线性历史 column 应为 0: %v %v", commits[0]["column"], commits[1]["column"])
	}
	for _, key := range []string{"hash", "short", "parents", "author", "date", "subject", "refs", "column", "color", "enter", "exit", "through"} {
		if _, ok := commits[0][key]; !ok {
			t.Errorf("提交缺少字段 %q", key)
		}
	}
	if len(commits[0]["enter"].([]map[string]any)) != 0 || len(commits[0]["exit"].([]map[string]any)) != 1 {
		t.Errorf("最新提交 enter 应为空、exit 一条: %v %v", commits[0]["enter"], commits[0]["exit"])
	}
	if len(commits[1]["enter"].([]map[string]any)) != 1 || len(commits[1]["exit"].([]map[string]any)) != 0 {
		t.Errorf("最早提交 enter 一条、exit 应为空: %v %v", commits[1]["enter"], commits[1]["exit"])
	}

	// limit / has_more
	limited, err := GetLog(repo, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited["commits"].([]map[string]any)) != 1 || limited["has_more"] != true {
		t.Errorf("limit=1 结果不符: %v", limited)
	}

	// checkout
	gitRun(t, repo, "branch", "feature")
	if ok, _ := Checkout(repo, "feature"); !ok {
		t.Fatal("checkout feature 应成功")
	}
	if got, _ := GetLog(repo, 300); got["current_branch"] != "feature" {
		t.Errorf("切换后分支 = %v", got["current_branch"])
	}
	if ok, msg := Checkout(repo, "no-such-branch"); ok || msg == "" {
		t.Errorf("不存在的分支应失败并返回信息: %v %q", ok, msg)
	}
	if ok, msg := Checkout(repo, "--force"); ok || msg != "invalid ref" {
		t.Errorf("以 - 开头的引用应被拒绝: %v %q", ok, msg)
	}
}

func TestChangesAndDiff(t *testing.T) {
	repo := initRepo(t)
	files := map[string]string{
		"a.txt":    "one\ntwo\n",
		"gone.txt": "x\n",
		"old.txt":  strings.Repeat("r\n", 20),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "init")

	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\nTWO\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new file.txt"), []byte("n1\nn2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "mv", "old.txt", "moved.txt")

	got, err := Changes(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got["branch"] != "main" || got["ahead"] != 0 || got["behind"] != 0 {
		t.Errorf("分支/领先落后不符: %v", got)
	}
	by := map[string]map[string]any{}
	for _, f := range got["files"].([]map[string]any) {
		by[f["path"].(string)] = f
	}
	if f := by["a.txt"]; f == nil || f["status"] != "modified" || f["added"] != 2 || f["deleted"] != 1 {
		t.Errorf("a.txt 改动不符: %v", f)
	}
	if f := by["gone.txt"]; f == nil || f["status"] != "deleted" {
		t.Errorf("gone.txt 改动不符: %v", f)
	}
	if f := by["new file.txt"]; f == nil || f["status"] != "untracked" || f["added"] != 2 {
		t.Errorf("new file.txt 改动不符: %v", f)
	}
	if f := by["moved.txt"]; f == nil || f["status"] != "renamed" || f["old_path"] != "old.txt" || f["staged"] != true {
		t.Errorf("moved.txt 改动不符: %v", f)
	}

	d, err := Diff(repo, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	diffText, _ := d["diff"].(string)
	if !strings.Contains(diffText, "+TWO") || !strings.Contains(diffText, "-two") {
		t.Errorf("a.txt diff 不符: %q", diffText)
	}
	du, err := Diff(repo, "new file.txt")
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := du["diff"].(string); !strings.HasSuffix(s, "+n1\n+n2\n") {
		t.Errorf("未跟踪文件 diff 不符: %q", s)
	}
	dm, err := Diff(repo, "../etc/passwd")
	if err != nil {
		t.Fatal(err)
	}
	if dm["missing"] != true {
		t.Errorf("仓库外路径应返回 missing: %v", dm)
	}
}

func TestChangesBeforeFirstCommit(t *testing.T) {
	repo := initRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "x.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Changes(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got["branch"] != "main" {
		t.Errorf("分支应为 main: %v", got["branch"])
	}
	fs := got["files"].([]map[string]any)
	if len(fs) != 1 || fs[0]["status"] != "untracked" {
		t.Errorf("首次提交前应报告未跟踪文件: %v", fs)
	}
}
