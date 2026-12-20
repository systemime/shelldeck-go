package integrations

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeExe 创建占位可执行文件并返回路径。
func writeExe(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "shelldeck.exe")
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func readJSON(t *testing.T, file string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return v
}

func claudeEvents() []string {
	out := []string{}
	for _, ev := range eventLists["claude"] {
		if ev.State != "" || ev.Name == "Notification" || ev.Name == "notification" {
			out = append(out, ev.Name)
		}
	}
	return out
}

func TestHookCommand(t *testing.T) {
	got := HookCommand(`C:\Tools\shelldeck.exe`, "claude", "")
	want := `"C:/Tools/shelldeck.exe" hook claude`
	if got != want {
		t.Fatalf("want %q, got %q", want, got)
	}
	got = HookCommand(`/usr/bin/sd`, "copilot", "agentStop")
	want = `"/usr/bin/sd" hook copilot agentStop`
	if got != want {
		t.Fatalf("want %q, got %q", want, got)
	}
}

func TestClaudeInstallMergeUninstall(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	exe := writeExe(t)
	file := filepath.Join(cfgDir, "settings.json")

	initial := `{
  "theme": "dark",
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "echo user"}]}
    ],
    "Stop": [
      {"hooks": [{"type": "command", "command": "shelldeck.hook claude old"}]},
      {"hooks": [{"type": "command", "command": "echo user stop"}]}
    ]
  }
}`
	if err := os.WriteFile(file, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := Install("claude", exe, "")
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if out["file"] != file || out["status"] != "installed" || out["agent"] != "claude" || out["available"] != true {
		t.Fatalf("bad install result: %+v", out)
	}
	if st, f, avail := Status("claude"); st != "installed" || f != file || !avail {
		t.Fatalf("bad status: %s %s %v", st, f, avail)
	}

	// 一次性备份保留原始内容
	backup := file + ".shelldeck-backup"
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatalf("missing backup: %v", err)
	}
	if string(data) != initial {
		t.Fatalf("backup content mismatch:\n%s", data)
	}

	cfg := readJSON(t, file)
	if cfg["theme"] != "dark" {
		t.Fatalf("user setting lost: %+v", cfg)
	}
	hooks := cfg["hooks"].(map[string]any)
	for _, ev := range claudeEvents() {
		items, ok := hooks[ev].([]any)
		if !ok || len(items) == 0 {
			t.Fatalf("event %s not hooked: %+v", ev, hooks)
		}
		found := false
		for _, item := range items {
			group := item.(map[string]any)
			for _, h := range group["hooks"].([]any) {
				hm := h.(map[string]any)
				cmd := hm["command"].(string)
				if strings.Contains(cmd, `hook claude`) {
					found = true
					want := HookCommand(exe, "claude", "")
					if cmd != want || hm["type"] != "command" || hm["timeout"].(float64) != 5 || hm["async"] != true {
						t.Fatalf("bad entry: %+v (want %q)", hm, want)
					}
				}
			}
		}
		if !found {
			t.Fatalf("event %s missing our hook", ev)
		}
	}
	if _, ok := hooks["SessionEnd"]; ok {
		t.Fatal("SessionEnd should not be installed")
	}

	// 用户已有条目保留；旧格式条目被剥离
	pre := hooks["PreToolUse"].([]any)
	if len(pre) != 2 {
		t.Fatalf("PreToolUse should have user + ours, got %d", len(pre))
	}
	stop := hooks["Stop"].([]any)
	if len(stop) != 2 {
		t.Fatalf("Stop should have user + ours (old ours stripped), got %d", len(stop))
	}
	for _, item := range stop {
		if strings.Contains(mustJSON(item), "shelldeck.hook claude") {
			t.Fatalf("old entry not stripped: %v", item)
		}
	}

	// 再次安装不应重复，也不覆盖一次性备份
	if _, err := Install("claude", exe, ""); err != nil {
		t.Fatal(err)
	}
	cfg2 := readJSON(t, file)
	hooks2 := cfg2["hooks"].(map[string]any)
	for _, ev := range claudeEvents() {
		count := 0
		for _, item := range hooks2[ev].([]any) {
			group := item.(map[string]any)
			for _, h := range group["hooks"].([]any) {
				if ours(h.(map[string]any)["command"], "claude") {
					count++
				}
			}
		}
		if count != 1 {
			t.Fatalf("event %s has %d our hooks after reinstall", ev, count)
		}
	}
	if data2, _ := os.ReadFile(backup); string(data2) != initial {
		t.Fatal("backup should be one-time")
	}

	// 卸载只删自己的，保留用户条目
	if _, err := Uninstall("claude", exe, ""); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := Status("claude"); st != "not_installed" {
		t.Fatalf("want not_installed, got %s", st)
	}
	cfg3 := readJSON(t, file)
	hooks3 := cfg3["hooks"].(map[string]any)
	if _, ok := hooks3["Notification"]; ok {
		t.Fatal("our-only event should be removed")
	}
	if len(hooks3["PreToolUse"].([]any)) != 1 {
		t.Fatalf("user PreToolUse hook should remain: %+v", hooks3)
	}
	if len(hooks3["Stop"].([]any)) != 1 {
		t.Fatalf("user Stop hook should remain: %+v", hooks3)
	}
}

func TestClaudeUninstallRemovesHooksKey(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	exe := writeExe(t)
	if _, err := Install("claude", exe, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall("claude", exe, ""); err != nil {
		t.Fatal(err)
	}
	cfg := readJSON(t, filepath.Join(cfgDir, "settings.json"))
	if _, ok := cfg["hooks"]; ok {
		t.Fatalf("empty hooks key should be removed: %+v", cfg)
	}
	if st, _, _ := Status("claude"); st != "not_installed" {
		t.Fatalf("want not_installed, got %s", st)
	}
}

func TestClaudeInstallErrors(t *testing.T) {
	exe := writeExe(t)
	// 父目录不存在
	base := t.TempDir()
	missing := filepath.Join(base, "nope")
	t.Setenv("CLAUDE_CONFIG_DIR", missing)
	if _, err := Install("claude", exe, ""); err == nil {
		t.Fatal("expected missing config folder error")
	}

	// 非 JSON
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	file := filepath.Join(cfgDir, "settings.json")
	if err := os.WriteFile(file, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install("claude", exe, ""); err == nil {
		t.Fatal("expected non-JSON error")
	}
	if data, _ := os.ReadFile(file); string(data) != "{not json" {
		t.Fatal("invalid file must be left alone")
	}

	// 非对象
	if err := os.WriteFile(file, []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install("claude", exe, ""); err == nil {
		t.Fatal("expected non-object error")
	}
	if st, _, _ := Status("claude"); st != "not_installed" {
		t.Fatalf("bad status for invalid json: %s", st)
	}
}

func TestRunFlags(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", agentDir)
	sdDir := t.TempDir()
	exe := writeExe(t)

	flags := RunFlags("claude", exe, sdDir)
	wantFile := filepath.Join(sdDir, "agent-hooks", "claude-settings.json")
	if !reflect.DeepEqual(flags, []string{"--settings", wantFile}) {
		t.Fatalf("bad flags: %v", flags)
	}
	cfg := readJSON(t, wantFile)
	hooks := cfg["hooks"].(map[string]any)
	for _, ev := range claudeEvents() {
		items, ok := hooks[ev].([]any)
		if !ok || len(items) != 1 {
			t.Fatalf("event %s missing in per-run settings", ev)
		}
	}
	if _, ok := hooks["SessionEnd"]; ok {
		t.Fatal("SessionEnd should not be in per-run settings")
	}
	cmd := hooks["Stop"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	if !strings.Contains(cmd, "hook claude") {
		t.Fatalf("bad command: %s", cmd)
	}

	// 全局安装后不再生成每轮 flags
	if _, err := Install("claude", exe, ""); err != nil {
		t.Fatal(err)
	}
	if flags := RunFlags("claude", exe, sdDir); len(flags) != 0 {
		t.Fatalf("expected no flags when installed, got %v", flags)
	}
	if flags := RunFlags("pi", exe, sdDir); len(flags) != 0 {
		t.Fatalf("pi should have no run flags, got %v", flags)
	}
}

func TestPiExtensionInstallUninstallRestore(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", root)
	exe := writeExe(t)
	file := filepath.Join(root, "extensions", "shelldeck-agent-state.ts")

	out, err := Install("pi", exe, "")
	if err != nil {
		t.Fatalf("install pi: %v", err)
	}
	if out["status"] != "installed" || out["file"] != file || out["available"] != true {
		t.Fatalf("bad pi install result: %+v", out)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	for _, want := range []string{
		"// shelldeck-pi-extension v1",
		`shelldeck-pi-extension`,
		`source: "integration:pi"`, `agent: "pi"`,
		`body.resume_argv = ["pi", "--session", sessionId]`,
		`ctx?.mode === "tui"`,
		`pi.on("session_start"`, `pi.on("agent_start"`, `pi.on("agent_settled"`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("pi extension missing %q\n%s", want, content)
		}
	}
	if !strings.HasSuffix(content, "  pi.on(\"agent_settled\", (_e, ctx) => { if (root && ctx?.isIdle?.() === true) send(\"done\") })\n}\n") {
		t.Fatalf("pi extension tail mismatch:\n%s", content)
	}
	if st, f, _ := Status("pi"); st != "installed" || f != file {
		t.Fatalf("bad pi status: %s %s", st, f)
	}
	uninstall, err := Uninstall("pi", exe, "")
	if err != nil {
		t.Fatal(err)
	}
	if uninstall["file"] != file {
		t.Fatalf("bad uninstall result: %+v", uninstall)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("pi extension should be removed")
	}
	if st, _, _ := Status("pi"); st != "not_installed" {
		t.Fatalf("want not_installed, got %s", st)
	}

	// 预存用户文件：安装前备份，卸载后恢复
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	mine := "// my own extension\n"
	if err := os.WriteFile(file, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install("pi", exe, ""); err != nil {
		t.Fatal(err)
	}
	bak := file + ".shelldeck-backup"
	if data, err := os.ReadFile(bak); err != nil || string(data) != mine {
		t.Fatalf("backup not created: %v %q", err, data)
	}
	if _, err := Uninstall("pi", exe, ""); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != mine {
		t.Fatalf("original file not restored: %v %q", err, data)
	}

	// 上级目录不存在
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("PI_CODING_AGENT_DIR", missing)
	if _, err := Install("pi", exe, ""); err == nil {
		t.Fatal("expected missing agent folder error")
	}
}

func TestOmpExtension(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", root)
	exe := writeExe(t)
	// 与 Pi 共用目录时拒绝安装
	if _, err := Install("omp", exe, ""); err == nil {
		t.Fatal("expected pi/omp shared folder error")
	}
	// 使用独立目录可安装
	ompDir := t.TempDir()
	inst, ok := newInstaller("omp", exe, ompDir)
	if !ok {
		t.Fatal("omp installer missing")
	}
	if _, err := inst.install(); err != nil {
		t.Fatalf("install omp: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ompDir, "extensions", "shelldeck-omp-agent-state.ts"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	for _, want := range []string{
		"// shelldeck-omp-extension v1",
		`source: "integration:omp"`, `agent: "omp"`,
		`body.resume_argv = ["omp", "--resume=" + sessionId]`,
		`ctx?.hasUI === true`,
		`pi.on("agent_end"`, `pi.on("tool_approval_requested"`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("omp extension missing %q\n%s", want, content)
		}
	}
	if _, err := inst.uninstall(); err != nil {
		t.Fatal(err)
	}
}

func TestReportForClaude(t *testing.T) {
	stop := ReportFor("claude", map[string]any{"hook_event_name": "Stop", "session_id": "abc"}, "")
	if stop == nil {
		t.Fatal("stop report nil")
	}
	if stop["source"] != "integration:claude" || stop["agent"] != "claude" || stop["state"] != "done" {
		t.Fatalf("bad stop report: %+v", stop)
	}
	if stop["ttl_ms"] != int64(120000) {
		t.Fatalf("bad ttl: %v", stop["ttl_ms"])
	}
	if _, ok := stop["blocked_reason"]; !ok || stop["blocked_reason"] != nil {
		t.Fatalf("blocked_reason should be present and nil: %+v", stop)
	}
	if stop["agent_session_id"] != "abc" || !reflect.DeepEqual(stop["resume_argv"], []string{"claude", "--resume", "abc"}) {
		t.Fatalf("bad session: %+v", stop)
	}

	ask := ReportFor("claude", map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "session_id": "abc",
	}, "")
	if ask["state"] != "blocked" || ask["blocked_reason"] != "question" || ask["ttl_ms"] != int64(120000) {
		t.Fatalf("bad ask report: %+v", ask)
	}
	plan := ReportFor("claude", map[string]any{"hook_event_name": "PreToolUse", "tool_name": "ExitPlanMode"}, "")
	if plan["state"] != "blocked" || plan["blocked_reason"] != "approval" {
		t.Fatalf("bad plan report: %+v", plan)
	}

	bash := ReportFor("claude", map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "ls -la"}, "session_id": "abc",
	}, "")
	if bash["state"] != "working" || bash["ttl_ms"] != int64(60000) {
		t.Fatalf("bad bash report: %+v", bash)
	}
	act := bash["activity"].(map[string]any)
	if act["command"] != "ls -la" || act["ok"] != true {
		t.Fatalf("bad bash activity: %+v", act)
	}

	edit := ReportFor("claude", map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": "internal/x.go"},
	}, "")
	act = edit["activity"].(map[string]any)
	if act["file"] != "internal/x.go" || act["change"] != "edit" {
		t.Fatalf("bad edit activity: %+v", act)
	}
	write := ReportFor("claude", map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Write",
		"tool_input": map[string]any{"file_path": "new.go"},
	}, "")
	act = write["activity"].(map[string]any)
	if act["change"] != "write" || act["file"] != "new.go" {
		t.Fatalf("bad write activity: %+v", act)
	}
	fail := ReportFor("claude", map[string]any{
		"hook_event_name": "PostToolUseFailure", "tool_name": "Bash",
		"tool_input": `{"command":"false"}`,
	}, "")
	act = fail["activity"].(map[string]any)
	if act["command"] != "false" || act["ok"] != false {
		t.Fatalf("bad failure activity: %+v", act)
	}

	perm := ReportFor("claude", map[string]any{"hook_event_name": "Notification", "notification_type": "permission_prompt"}, "")
	if perm["state"] != "blocked" || perm["blocked_reason"] != "approval" {
		t.Fatalf("bad permission notification: %+v", perm)
	}
	idle := ReportFor("claude", map[string]any{"hook_event_name": "Notification", "message": "Claude is Waiting for your input"}, "")
	if idle["state"] != "idle" || idle["blocked_reason"] != nil {
		t.Fatalf("bad idle notification: %+v", idle)
	}
	if ReportFor("claude", map[string]any{"hook_event_name": "SessionEnd"}, "") != nil {
		t.Fatal("SessionEnd should be ignored")
	}
	if ReportFor("claude", map[string]any{"hook_event_name": "UnknownEvent"}, "") != nil {
		t.Fatal("unknown event should be ignored")
	}
}

func TestReportForForcedAndOtherAgents(t *testing.T) {
	// Pi 强制状态 + 会话恢复
	pi := ReportFor("pi", map[string]any{"session_id": "p1"}, Working)
	if pi == nil || pi["source"] != "integration:pi" || pi["agent"] != "pi" || pi["state"] != Working || pi["ttl_ms"] != int64(60000) {
		t.Fatalf("bad pi report: %+v", pi)
	}
	if pi["agent_session_id"] != "p1" || !reflect.DeepEqual(pi["resume_argv"], []string{"pi", "--session", "p1"}) {
		t.Fatalf("bad pi resume: %+v", pi)
	}
	// session-only 强制状态
	sess := ReportFor("pi", map[string]any{"sessionId": "p2"}, Session)
	if sess == nil || sess["state"] != nil || sess["ttl_ms"] != nil {
		t.Fatalf("session report should have no state: %+v", sess)
	}
	if sess["agent_session_id"] != "p2" || !reflect.DeepEqual(sess["resume_argv"], []string{"pi", "--session", "p2"}) {
		t.Fatalf("bad session report: %+v", sess)
	}
	if ReportFor("pi", map[string]any{}, Session) != nil {
		t.Fatal("session without session id should be ignored")
	}
	// 以 - 开头的 session id 被忽略
	if ReportFor("pi", map[string]any{"session_id": "--help"}, Session) != nil {
		t.Fatal("dash-leading session id should be ignored")
	}

	omp := ReportFor("omp", map[string]any{"session_id": "o1"}, Blocked)
	if omp["state"] != Blocked || omp["blocked_reason"] != "approval" {
		t.Fatalf("bad omp blocked: %+v", omp)
	}
	if !reflect.DeepEqual(omp["resume_argv"], []string{"omp", "--resume=o1"}) {
		t.Fatalf("bad omp resume: %+v", omp)
	}
	askForced := ReportFor("claude", map[string]any{"tool_name": "AskUserQuestion"}, Blocked)
	if askForced["blocked_reason"] != "question" {
		t.Fatalf("forced blocked with AskUserQuestion should be question: %+v", askForced)
	}

	// Gemimi AfterTool 根据响应判断成功/失败
	ok := ReportFor("gemini", map[string]any{
		"hook_event_name": "AfterTool", "tool_name": "run_shell_command",
		"tool_input": map[string]any{"command": "echo hi"}, "tool_response": map[string]any{},
	}, "")
	if ok["state"] != Working || ok["activity"].(map[string]any)["ok"] != true {
		t.Fatalf("bad gemini ok: %+v", ok)
	}
	bad := ReportFor("gemini", map[string]any{
		"hook_event_name": "AfterTool", "tool_name": "run_shell_command",
		"tool_input": map[string]any{"command": "false"}, "tool_response": map[string]any{"error": "boom"},
	}, "")
	if bad["activity"].(map[string]any)["ok"] != false {
		t.Fatalf("bad gemini failure: %+v", bad)
	}
	if ReportFor("gemini", map[string]any{"hook_event_name": "AfterAgent", "session_id": "g1"}, "")["state"] != Done {
		t.Fatal("gemini AfterAgent should be done")
	}

	// Cursor
	cur := ReportFor("cursor", map[string]any{"hook_event_name": "beforeSubmitPrompt", "session_id": "c1"}, "")
	if cur["state"] != Working || !reflect.DeepEqual(cur["resume_argv"], []string{"cursor-agent", "--resume", "c1"}) {
		t.Fatalf("bad cursor report: %+v", cur)
	}
	// Copilot：事件名来自命令参数
	cp := ReportFor("copilot", map[string]any{}, "postToolUse")
	if cp["state"] != Working {
		t.Fatalf("bad copilot report: %+v", cp)
	}
	cpPerm := ReportFor("copilot", map[string]any{"notification_type": "permission_prompt"}, "notification")
	if cpPerm["state"] != Blocked || cpPerm["blocked_reason"] != "approval" {
		t.Fatalf("bad copilot notification: %+v", cpPerm)
	}
	if ReportFor("copilot", map[string]any{"recoverable": true}, "errorOccurred") != nil {
		t.Fatal("recoverable copilot error should be ignored")
	}
	// Letta default 会话
	letta := ReportFor("letta", map[string]any{"hook_event_name": "SessionStart", "session_id": "default", "agent_id": "a1"}, "")
	if letta == nil || !reflect.DeepEqual(letta["resume_argv"], []string{"letta", "--conversation", "default", "--agent", "a1"}) {
		t.Fatalf("bad letta report: %+v", letta)
	}
}

func TestHookReply(t *testing.T) {
	if got := HookReply("cursor", "beforeSubmitPrompt"); got != `{"continue":true}` {
		t.Fatalf("cursor beforeSubmitPrompt: %q", got)
	}
	if got := HookReply("cursor", "stop"); got != `{}` {
		t.Fatalf("cursor stop: %q", got)
	}
	if got := HookReply("gemini", "AfterAgent"); got != `{}` {
		t.Fatalf("gemini: %q", got)
	}
	if got := HookReply("claude", "Stop"); got != "" {
		t.Fatalf("claude should print nothing: %q", got)
	}
}

func TestCatalogAndStatus(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	exe := writeExe(t)
	if _, err := Install("pi", exe, ""); err != nil {
		t.Fatal(err)
	}

	catalog := Catalog(map[string]bool{"amp": true})
	if len(catalog) != len(Integrations) {
		t.Fatalf("catalog length %d != %d", len(catalog), len(Integrations))
	}
	for i, a := range Priority {
		if catalog[i].Agent != a || catalog[i].Tier != "priority" {
			t.Fatalf("priority order broken at %d: %+v", i, catalog[i])
		}
	}
	byAgent := map[string]Integration{}
	for _, it := range catalog {
		byAgent[it.Agent] = it
	}
	if pi := byAgent["pi"]; pi.Tier != "later" || !pi.Installable || !pi.ConfigFound || !pi.Available || pi.Status != "installed" {
		t.Fatalf("bad pi catalog entry: %+v", pi)
	}
	if cl := byAgent["claude"]; cl.Tier != "priority" || !cl.Installable || !cl.ConfigFound || cl.Status != "not_installed" {
		t.Fatalf("bad claude catalog entry: %+v", cl)
	}
	if amp := byAgent["amp"]; amp.Tier != "later" || amp.Installable || !amp.Available || amp.Status != "unsupported" {
		t.Fatalf("bad amp catalog entry: %+v", amp)
	}
	if kimi := byAgent["kimi"]; kimi.Installable || kimi.Status != "unsupported" {
		t.Fatalf("bad kimi catalog entry: %+v", kimi)
	}
	if st, file, avail := Status("nope"); st != "unsupported" || file != "" || avail {
		t.Fatalf("bad unsupported status: %s %s %v", st, file, avail)
	}
}

func TestJsonHooksOtherAgents(t *testing.T) {
	exe := writeExe(t)

	t.Run("cursor", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("CURSOR_DIR", dir)
		if _, err := Install("cursor", exe, ""); err != nil {
			t.Fatal(err)
		}
		cfg := readJSON(t, filepath.Join(dir, "hooks.json"))
		if cfg["version"].(float64) != 1 {
			t.Fatalf("version missing: %+v", cfg)
		}
		hooks := cfg["hooks"].(map[string]any)
		if _, ok := hooks["stop"]; !ok {
			t.Fatal("cursor stop not hooked")
		}
		item := hooks["stop"].([]any)[0].(map[string]any)
		if item["timeout"].(float64) != 5 || !strings.Contains(item["command"].(string), "hook cursor") {
			t.Fatalf("bad cursor entry: %+v", item)
		}
		if st, _, _ := Status("cursor"); st != "installed" {
			t.Fatalf("cursor status: %s", st)
		}
		if _, err := Uninstall("cursor", exe, ""); err != nil {
			t.Fatal(err)
		}
		if st, _, _ := Status("cursor"); st != "not_installed" {
			t.Fatalf("cursor status after uninstall: %s", st)
		}
	})

	t.Run("gemini", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("GEMINI_DIR", dir)
		if _, err := Install("gemini", exe, ""); err != nil {
			t.Fatal(err)
		}
		cfg := readJSON(t, filepath.Join(dir, "settings.json"))
		hooks := cfg["hooks"].(map[string]any)
		group := hooks["Notification"].([]any)[0].(map[string]any)
		if group["matcher"] != "*" {
			t.Fatalf("bad gemini matcher: %+v", group)
		}
		h := group["hooks"].([]any)[0].(map[string]any)
		if h["name"] != "shelldeck" || h["timeout"].(float64) != 5000 {
			t.Fatalf("bad gemini entry: %+v", h)
		}
		if _, ok := hooks["SessionEnd"]; ok {
			t.Fatal("gemini SessionEnd should not be hooked")
		}
		if st, _, _ := Status("gemini"); st != "installed" {
			t.Fatalf("gemini status: %s", st)
		}
	})

	t.Run("devin", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", root)
		dir := filepath.Join(root, "devin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := Install("devin", exe, ""); err != nil {
			t.Fatal(err)
		}
		cfg := readJSON(t, filepath.Join(dir, "config.json"))
		hooks := cfg["hooks"].(map[string]any)
		for _, forbidden := range []string{"Notification", "PreCompact", "PostToolUseFailure", "SubagentStart"} {
			if _, ok := hooks[forbidden]; ok {
				t.Fatalf("devin must not hook %s", forbidden)
			}
		}
		if _, ok := hooks["Stop"]; !ok {
			t.Fatal("devin Stop missing")
		}
		if st, _, _ := Status("devin"); st != "installed" {
			t.Fatalf("devin status: %s", st)
		}
	})

	t.Run("codex", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("CODEX_HOME", dir)
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[features]\ncodex_hooks = false\n\n# keep\n[other]\nx = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Install("codex", exe, ""); err != nil {
			t.Fatal(err)
		}
		tomlData, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		toml := string(tomlData)
		if !strings.Contains(toml, "[features]\nhooks = true\n") || !strings.Contains(toml, "# keep") {
			t.Fatalf("bad config.toml:\n%s", toml)
		}
		cfg := readJSON(t, filepath.Join(dir, "hooks.json"))
		hooks := cfg["hooks"].(map[string]any)
		if _, ok := hooks["PermissionRequest"]; !ok {
			t.Fatal("codex PermissionRequest missing")
		}
		group := hooks["Stop"].([]any)[0].(map[string]any)
		h := group["hooks"].([]any)[0].(map[string]any)
		if h["timeout"].(float64) != 10 {
			t.Fatalf("bad codex timeout: %+v", h)
		}
		if st, _, _ := Status("codex"); st != "installed" {
			t.Fatalf("codex status: %s", st)
		}
		if _, err := Uninstall("codex", exe, ""); err != nil {
			t.Fatal(err)
		}
		// 卸载保留 feature flag
		tomlData, _ = os.ReadFile(filepath.Join(dir, "config.toml"))
		if !strings.Contains(string(tomlData), "hooks = true") {
			t.Fatal("codex uninstall should leave hooks feature flag")
		}
		if st, _, _ := Status("codex"); st != "not_installed" {
			t.Fatalf("codex status after uninstall: %s", st)
		}
	})

	t.Run("copilot", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("COPILOT_HOME", dir)
		if _, err := Install("copilot", exe, ""); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "hooks", "shelldeck.json")
		cfg := readJSON(t, file)
		if cfg["version"].(float64) != 1 {
			t.Fatalf("bad copilot version: %+v", cfg)
		}
		hooks := cfg["hooks"].(map[string]any)
		for _, ev := range []string{"sessionStart", "userPromptSubmitted", "postToolUse", "notification", "agentStop", "sessionEnd"} {
			items, ok := hooks[ev].([]any)
			if !ok || len(items) != 1 {
				t.Fatalf("copilot event %s missing", ev)
			}
			h := items[0].(map[string]any)
			cmd := h["command"].(string)
			if !strings.Contains(cmd, "hook copilot "+ev) || h["timeoutSec"].(float64) != 5 {
				t.Fatalf("bad copilot hook %s: %+v", ev, h)
			}
		}
		if st, _, _ := Status("copilot"); st != "installed" {
			t.Fatalf("copilot status: %s", st)
		}
		if _, err := Uninstall("copilot", exe, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("copilot hook file should be removed")
		}
	})

	t.Run("opencode", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", dir)
		if err := os.MkdirAll(filepath.Join(dir, "opencode"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := Install("opencode", exe, ""); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "opencode", "plugins", "shelldeck.js")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		content := string(data)
		for _, want := range []string{
			"shelldeck-opencode-plugin", `source: "integration:opencode"`, `agent: "opencode"`,
			`body.resume_argv = ["opencode", "--session", sessionID]`,
			`"permission.asked"`, `"session.idle"`,
		} {
			if !strings.Contains(content, want) {
				t.Errorf("opencode plugin missing %q", want)
			}
		}
		if st, _, _ := Status("opencode"); st != "installed" {
			t.Fatalf("opencode status: %s", st)
		}
		if _, err := Uninstall("opencode", exe, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("opencode plugin should be removed")
		}
	})
}

func TestEnableCodexHooks(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "[features]\nhooks = true\n"},
		{"[features]\nhooks = false\n", "[features]\nhooks = true\n"},
		{"[features]\ncodex_hooks = true\n", "[features]\nhooks = true\n"},
		{"# top\n[features] # c\nfoo = 1\n[other]\n", "# top\n[features] # c\nhooks = true\nfoo = 1\n[other]\n"},
		{"[other]\nx = 1\n", "[other]\nx = 1\n\n[features]\nhooks = true\n"},
		{"[features]\n", "[features]\nhooks = true\n"},
		{"[features]\nfoo = 1\n", "[features]\nhooks = true\nfoo = 1\n"},
	}
	for _, tc := range cases {
		if got := enableCodexHooks(tc.in); got != tc.want {
			t.Errorf("enableCodexHooks(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
