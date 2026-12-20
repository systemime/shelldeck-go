// Package integrations 提供内置 Agent 集成能力清单、钩子安装器与每轮启动参数。
// 从原版 shelldeck/integrations.py 移植，重点完整支持 Claude Code 与 Pi。
package integrations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Integration 描述一个 Agent 的集成能力。
type Integration struct {
	Agent          string `json:"agent"`
	Kind           string `json:"kind"` // hook | plugin | native | screen
	Lifecycle      bool   `json:"lifecycle"`
	SessionRestore bool   `json:"session_restore"`
	Notes          string `json:"notes,omitempty"`
	Tier           string `json:"tier"`
	Available      bool   `json:"available"`
	Installable    bool   `json:"installable"`
	ConfigFound    bool   `json:"config_found"`
	Status         string `json:"status"`
}

// Integrations 覆盖 Herdr 列出的内置或自报支持的全部 Agent。
// 只有上游格式已验证的才有安装器；其余以 screen/native 展示。
var Integrations = []Integration{
	{Agent: "claude", Kind: "hook", Lifecycle: true, SessionRestore: true},
	{Agent: "codex", Kind: "hook", Lifecycle: true, SessionRestore: true, Notes: "also reads its session logs without the hook"},
	{Agent: "copilot", Kind: "hook", Lifecycle: true, SessionRestore: true},
	{Agent: "cursor", Kind: "hook", Lifecycle: true, SessionRestore: true},
	{Agent: "opencode", Kind: "plugin", Lifecycle: true, SessionRestore: true},
	{Agent: "pi", Kind: "plugin", Lifecycle: true, SessionRestore: true},
	{Agent: "omp", Kind: "plugin", Lifecycle: true, SessionRestore: true},
	{Agent: "devin", Kind: "hook", Lifecycle: true, SessionRestore: true},
	{Agent: "droid", Kind: "hook", Lifecycle: false, SessionRestore: true, Notes: "session id only; state from the screen"},
	{Agent: "kimi", Kind: "hook", Lifecycle: true, SessionRestore: true, Notes: "needs Kimi Code 0.14+"},
	{Agent: "kilo", Kind: "plugin", Lifecycle: true, SessionRestore: true},
	{Agent: "hermes", Kind: "plugin", Lifecycle: false, SessionRestore: true, Notes: "session id only; state from the screen"},
	{Agent: "qodercli", Kind: "hook", Lifecycle: false, SessionRestore: true, Notes: "session id only; state from the screen"},
	{Agent: "qwen", Kind: "hook", Lifecycle: false, SessionRestore: true, Notes: "session id only; state from the screen"},
	{Agent: "letta", Kind: "hook", Lifecycle: false, SessionRestore: true, Notes: "session id only; experimental upstream"},
	{Agent: "mastracode", Kind: "hook", Lifecycle: true, SessionRestore: true},
	{Agent: "grok", Kind: "hook", Lifecycle: false, SessionRestore: true, Notes: "session id only; state from the screen"},
	{Agent: "antigravity", Kind: "hook", Lifecycle: false, SessionRestore: true, Notes: "session id only; state from the screen"},
	{Agent: "amp", Kind: "screen", Lifecycle: false, SessionRestore: false},
	{Agent: "kiro", Kind: "screen", Lifecycle: false, SessionRestore: false},
	{Agent: "maki", Kind: "screen", Lifecycle: false, SessionRestore: false},
	{Agent: "gemini", Kind: "hook", Lifecycle: true, SessionRestore: true},
	{Agent: "cline", Kind: "screen", Lifecycle: false, SessionRestore: false},
	{Agent: "command", Kind: "native", Lifecycle: true, SessionRestore: false},
	{Agent: "crush", Kind: "native", Lifecycle: true, SessionRestore: false},
	{Agent: "muse", Kind: "native", Lifecycle: true, SessionRestore: false},
	{Agent: "prime", Kind: "native", Lifecycle: true, SessionRestore: false},
}

// Priority 为优先支持并默认安装的 Agent（精确状态 + 恢复）。
var Priority = []string{"claude", "codex", "gemini", "devin"}

func priorityIndex(agent string) int {
	for i, a := range Priority {
		if a == agent {
			return i
		}
	}
	return -1
}

// Catalog 返回可序列化的集成能力列表；installed 标记已安装的 CLI。
func Catalog(installed map[string]bool) []Integration {
	if installed == nil {
		installed = map[string]bool{}
	}
	items := make([]Integration, 0, len(Integrations))
	// 先按 priority 顺序，其余保持 INTEGRATIONS 原顺序（稳定排序）。
	for _, p := range Priority {
		for _, it := range Integrations {
			if it.Agent == p {
				items = append(items, it)
			}
		}
	}
	for _, it := range Integrations {
		if priorityIndex(it.Agent) == -1 {
			items = append(items, it)
		}
	}
	out := make([]Integration, 0, len(items))
	for _, it := range items {
		it.Tier = "later"
		if priorityIndex(it.Agent) >= 0 {
			it.Tier = "priority"
		}
		_, ok := newInstaller(it.Agent, "", "")
		it.Installable = ok
		st, _, avail := statusDefault(it.Agent)
		if !ok {
			st, avail = "unsupported", false
		}
		it.Status = st
		it.ConfigFound = avail
		it.Available = installed[it.Agent] || avail
		out = append(out, it)
	}
	return out
}

// Status 返回 agent 集成状态（installed|outdated|not_installed|unsupported|error）、配置文件路径与配置目录是否存在。
func Status(agent string) (string, string, bool) {
	return statusDefault(agent)
}

func statusDefault(agent string) (string, string, bool) {
	inst, ok := newInstaller(agent, "", "")
	if !ok {
		return "unsupported", "", false
	}
	return statusFor(inst)
}

func statusFor(inst installer) (string, string, bool) {
	file := inst.filePath()
	on, current, err := inst.state()
	if err != nil {
		return "error", file, false
	}
	st := "not_installed"
	if on {
		if current {
			st = "installed"
		} else {
			st = "outdated"
		}
	}
	return st, file, dirExists(inst.rootPath())
}

func withStatus(out map[string]any, inst installer) map[string]any {
	st, file, avail := statusFor(inst)
	if out == nil {
		out = map[string]any{}
	}
	out["agent"] = inst.agentName()
	out["status"] = st
	out["file"] = file
	out["available"] = avail
	return out
}

// Install 安装 agent 的钩子/插件。cfgDir 是 shelldeck 配置目录（与 RunFlags 一致），
// agent 自身配置路径始终由环境变量或默认目录决定，与原版一致。
func Install(agent, exePath, cfgDir string) (map[string]any, error) {
	_ = cfgDir
	inst, ok := newInstaller(agent, exePath, "")
	if !ok {
		return nil, fmt.Errorf("unsupported agent: %s", agent)
	}
	out, err := inst.install()
	if err != nil {
		return nil, err
	}
	return withStatus(out, inst), nil
}

// Uninstall 卸载 agent 的钩子/插件，只移除属于我们的条目或文件。
func Uninstall(agent, exePath, cfgDir string) (map[string]any, error) {
	_ = cfgDir
	inst, ok := newInstaller(agent, exePath, "")
	if !ok {
		return nil, fmt.Errorf("unsupported agent: %s", agent)
	}
	out, err := inst.uninstall()
	if err != nil {
		return nil, err
	}
	return withStatus(out, inst), nil
}

// HookCommand 返回安装到配置中的钩子命令：`"<exe>" hook <agent> [event]`（路径转正斜杠并加引号）。
func HookCommand(exePath, agent, event string) string {
	exe := strings.ReplaceAll(exePath, `\`, "/")
	cmd := `"` + exe + `" hook ` + agent
	if event != "" {
		cmd += " " + event
	}
	return cmd
}

// ours 判断命令是否属于我们为 agent 写入的钩子（`hook <agent>` 或旧格式 `shelldeck.hook <agent>`）。
func ours(command any, agent string) bool {
	s, ok := command.(string)
	if !ok || s == "" {
		return false
	}
	re := regexp.MustCompile(`\bhook\s+` + regexp.QuoteMeta(agent) + `\b`)
	return re.MatchString(s)
}

var quotedExeRe = regexp.MustCompile(`^\s*"([^"]+)"`)

// exeOf 从钩子命令开头提取带引号的可执行文件路径。
func exeOf(command string) string {
	m := quotedExeRe.FindStringSubmatch(command)
	if len(m) != 2 {
		return ""
	}
	return m[1]
}

func dirExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return "."
	}
	return h
}

// agentRoot 解析 agent 配置根目录：cfgDir 优先，其次环境变量，最后默认路径。
func agentRoot(cfgDir, envName string, def ...string) string {
	if cfgDir != "" {
		return cfgDir
	}
	if envName != "" {
		if v := os.Getenv(envName); v != "" {
			return v
		}
	}
	return filepath.Join(append([]string{home()}, def...)...)
}

func readJSONObject(file string, fallback map[string]any) (map[string]any, error) {
	if fallback == nil {
		fallback = map[string]any{}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return cloneMap(fallback), nil
		}
		return nil, err
	}
	text := strings.TrimLeft(string(data), "\ufeff")
	if strings.TrimSpace(text) == "" {
		return cloneMap(fallback), nil
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return nil, fmt.Errorf("%s 不是纯 JSON（可能含注释或尾随逗号），未做修改：%v", file, err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s 不是 JSON 对象，未做修改", file)
	}
	return obj, nil
}

func cloneMap(m map[string]any) map[string]any {
	data, err := json.Marshal(m)
	if err != nil {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func marshalJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func backupFile(file string) error {
	if !fileExists(file) {
		return nil
	}
	bak := file + ".shelldeck-backup"
	if _, err := os.Stat(bak); err == nil {
		return nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(file); err == nil {
		mode = st.Mode()
	}
	return os.WriteFile(bak, data, mode)
}

// writeFile 原子写入：先写临时文件再替换，避免半写配置破坏 agent。
func writeFile(file, text string) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := file + ".shelldeck-tmp"
	mode := os.FileMode(0o644)
	if st, err := os.Stat(file); err == nil {
		mode = st.Mode()
	}
	if err := os.WriteFile(tmp, []byte(text), mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func shelldeckConfigDir(cfgDir string) string {
	if cfgDir != "" {
		return cfgDir
	}
	if v := os.Getenv("SHELLDECK_HOME"); v != "" {
		return v
	}
	return filepath.Join(home(), ".config", "shelldeck")
}

// RunFlags 返回每轮启动时追加的参数（目前仅 Claude Code 支持 --settings <file>）。
// 全局钩子已安装时返回空，避免重复上报。
func RunFlags(agent, exePath, cfgDir string) []string {
	if agent != "claude" {
		return []string{}
	}
	inst, ok := newInstaller("claude", exePath, "")
	if !ok {
		return []string{}
	}
	if on, _, _ := inst.state(); on {
		return []string{}
	}
	file := filepath.Join(shelldeckConfigDir(cfgDir), "agent-hooks", "claude-settings.json")
	hooks := map[string]any{}
	for _, ev := range inst.events() {
		hooks[ev] = []any{claudeEntry(exePath)(ev)}
	}
	text, err := marshalJSON(map[string]any{"hooks": hooks})
	if err != nil {
		return []string{}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != text {
		if err := writeFile(file, text); err != nil {
			return []string{}
		}
	}
	return []string{"--settings", file}
}

// platformWindows 便于测试/条件表达式。
func platformWindows() bool { return runtime.GOOS == "windows" }
