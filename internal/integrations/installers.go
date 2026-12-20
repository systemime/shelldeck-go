package integrations

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type installer interface {
	agentName() string
	filePath() string
	rootPath() string
	events() []string
	state() (bool, bool, error) // (installed, current, error)
	install() (map[string]any, error)
	uninstall() (map[string]any, error)
}

func cmdEntry(exe, agent string, timeout int) func(string) map[string]any {
	return func(string) map[string]any {
		return map[string]any{
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": HookCommand(exe, agent, ""),
				"timeout": timeout,
			}},
		}
	}
}

func claudeEntry(exe string) func(string) map[string]any {
	return func(string) map[string]any {
		return map[string]any{
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": HookCommand(exe, "claude", ""),
				"timeout": 5,
				"async":   true,
			}},
		}
	}
}

func geminiEntry(exe string) func(string) map[string]any {
	return func(string) map[string]any {
		return map[string]any{
			"matcher": "*",
			"hooks": []any{map[string]any{
				"name":    "shelldeck",
				"type":    "command",
				"command": HookCommand(exe, "gemini", ""),
				"timeout": 5000,
			}},
		}
	}
}

func cursorEntry(exe string) func(string) map[string]any {
	return func(string) map[string]any {
		return map[string]any{
			"command": HookCommand(exe, "cursor", ""),
			"timeout": 5,
		}
	}
}

// ------------------------------------------------------------------ JsonHooks

// jsonHooks 合并到共享 JSON 配置：{"hooks": {Event: [entry, ...]}}。
type jsonHooks struct {
	agent string
	file  string
	entry func(event string) map[string]any
	top   map[string]any
	flat  bool // true：事件直接位于顶层（key=nil，目前未使用）
}

func (j *jsonHooks) agentName() string { return j.agent }
func (j *jsonHooks) filePath() string  { return j.file }
func (j *jsonHooks) rootPath() string  { return filepath.Dir(j.file) }

func (j *jsonHooks) events() []string {
	var out []string
	for _, ev := range eventLists[j.agent] {
		if ev.State != "" || ev.Name == "Notification" || ev.Name == "notification" {
			out = append(out, ev.Name)
		}
	}
	return out
}

func (j *jsonHooks) box(cfg map[string]any, create bool) map[string]any {
	if j.flat {
		return cfg
	}
	if create {
		if m, ok := cfg["hooks"].(map[string]any); ok {
			return m
		}
		m := map[string]any{}
		cfg["hooks"] = m
		return m
	}
	m, _ := cfg["hooks"].(map[string]any)
	return m
}

func (j *jsonHooks) isOurs(item any) bool {
	m, ok := item.(map[string]any)
	if !ok {
		return false
	}
	if ours(m["command"], j.agent) {
		return true
	}
	if hooks, ok := m["hooks"].([]any); ok {
		for _, h := range hooks {
			if hm, ok := h.(map[string]any); ok && ours(hm["command"], j.agent) {
				return true
			}
		}
	}
	return false
}

// itemCommands 返回条目内属于我们的所有命令。
func (j *jsonHooks) itemCommands(item any) []string {
	m, ok := item.(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	if ours(m["command"], j.agent) {
		if s, ok := m["command"].(string); ok {
			out = append(out, s)
		}
	}
	if hooks, ok := m["hooks"].([]any); ok {
		for _, h := range hooks {
			if hm, ok := h.(map[string]any); ok && ours(hm["command"], j.agent) {
				if s, ok := hm["command"].(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func (j *jsonHooks) strip(cfg map[string]any) bool {
	hooks := j.box(cfg, false)
	if hooks == nil {
		return false
	}
	changed := false
	for event, items := range hooks {
		list, ok := items.([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(list))
		for _, item := range list {
			if !j.isOurs(item) {
				kept = append(kept, item)
			}
		}
		if len(kept) != len(list) {
			changed = true
			if len(kept) > 0 {
				hooks[event] = kept
			} else {
				delete(hooks, event)
			}
		}
	}
	if changed && len(hooks) == 0 && !j.flat {
		delete(cfg, "hooks")
	}
	return changed
}

func (j *jsonHooks) installedEvents() []string {
	cfg, err := readJSONObject(j.file, map[string]any{})
	if err != nil {
		return nil
	}
	hooks := j.box(cfg, false)
	if hooks == nil {
		return nil
	}
	var out []string
	for event, items := range hooks {
		if list, ok := items.([]any); ok {
			for _, item := range list {
				if j.isOurs(item) {
					out = append(out, event)
					break
				}
			}
		}
	}
	return out
}

func (j *jsonHooks) ourCommands() []string {
	cfg, err := readJSONObject(j.file, map[string]any{})
	if err != nil {
		return nil
	}
	hooks := j.box(cfg, false)
	if hooks == nil {
		return nil
	}
	var out []string
	for _, items := range hooks {
		if list, ok := items.([]any); ok {
			for _, item := range list {
				out = append(out, j.itemCommands(item)...)
			}
		}
	}
	return out
}

func (j *jsonHooks) state() (bool, bool, error) {
	found := j.installedEvents()
	if len(found) == 0 {
		return false, false, nil
	}
	cmds := j.ourCommands()
	exeOK := len(cmds) > 0
	for _, c := range cmds {
		p := exeOf(c)
		if p == "" || !fileExists(p) {
			exeOK = false
			break
		}
	}
	return true, exeOK && sameStringSet(found, j.events()), nil
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		// a 可能因事件条目重复；按集合比较。
	}
	set := make(map[string]bool, len(a))
	for _, s := range a {
		set[s] = true
	}
	if len(set) != len(b) {
		return false
	}
	for _, s := range b {
		if !set[s] {
			return false
		}
	}
	return true
}

func (j *jsonHooks) install() (map[string]any, error) {
	parent := filepath.Dir(j.file)
	if !dirExists(parent) {
		return nil, fmt.Errorf("未找到 %s 配置目录 %s；请先安装 %s", j.agent, parent, j.agent)
	}
	cfg, err := readJSONObject(j.file, j.top)
	if err != nil {
		return nil, err
	}
	if !j.flat {
		if v, exists := cfg["hooks"]; exists && v != nil {
			if _, ok := v.(map[string]any); !ok {
				return nil, fmt.Errorf("%s 中 \"hooks\" 的值格式异常，未做修改", j.file)
			}
		}
	}
	if err := backupFile(j.file); err != nil {
		return nil, err
	}
	j.strip(cfg)
	for k, v := range j.top {
		if _, exists := cfg[k]; !exists {
			cfg[k] = v
		}
	}
	hooks := j.box(cfg, true)
	for _, event := range j.events() {
		entry := j.entry(event)
		if existing, exists := hooks[event]; exists && existing != nil {
			list, ok := existing.([]any)
			if !ok {
				return nil, fmt.Errorf("%s 中事件 %s 的钩子列表格式异常，未做修改", j.file, event)
			}
			hooks[event] = append(list, entry)
		} else {
			hooks[event] = []any{entry}
		}
	}
	text, err := marshalJSON(cfg)
	if err != nil {
		return nil, err
	}
	if err := writeFile(j.file, text); err != nil {
		return nil, err
	}
	return map[string]any{"file": j.file}, nil
}

func (j *jsonHooks) uninstall() (map[string]any, error) {
	if !fileExists(j.file) {
		return map[string]any{"file": j.file}, nil
	}
	cfg, err := readJSONObject(j.file, map[string]any{})
	if err != nil {
		return nil, err
	}
	if j.strip(cfg) {
		text, err := marshalJSON(cfg)
		if err != nil {
			return nil, err
		}
		if err := writeFile(j.file, text); err != nil {
			return nil, err
		}
	}
	return map[string]any{"file": j.file}, nil
}

// ------------------------------------------------------------------ Codex

// codexHooks 在 ~/.codex/hooks.json 基础上，还需要 config.toml 的 [features] hooks = true。
// 卸载保留该特性开关：没有钩子时它不起作用，用户可能依赖它。
type codexHooks struct {
	*jsonHooks
	configPath string
}

func (c *codexHooks) install() (map[string]any, error) {
	out, err := c.jsonHooks.install()
	if err != nil {
		return nil, err
	}
	text := ""
	if data, err := os.ReadFile(c.configPath); err == nil {
		text = string(data)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	newText := enableCodexHooks(text)
	if newText != text {
		if err := backupFile(c.configPath); err != nil {
			return nil, err
		}
		if err := writeFile(c.configPath, newText); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *codexHooks) state() (bool, bool, error) {
	on, current, err := c.jsonHooks.state()
	if err != nil {
		return false, false, err
	}
	text := ""
	if data, err := os.ReadFile(c.configPath); err == nil {
		text = string(data)
	} else if !os.IsNotExist(err) {
		return false, false, err
	}
	return on, current && enableCodexHooks(text) == text, nil
}

var codexHookLineRe = regexp.MustCompile(`^(hooks|codex_hooks)\s*=`)

// enableCodexHooks 在顶层 [features] 表中设置 hooks = true（逐行编辑，保留注释与顺序）。
func enableCodexHooks(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	inFeatures, header, hooksAt := false, -1, -1
	for i, line := range lines {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "[") {
			before := s
			if idx := strings.IndexByte(s, '#'); idx >= 0 {
				before = s[:idx]
			}
			inFeatures = strings.TrimSpace(before) == "[features]"
			if inFeatures && header == -1 {
				header = i
			}
			continue
		}
		if inFeatures && codexHookLineRe.MatchString(s) {
			if hooksAt == -1 {
				hooksAt = i
			}
			if strings.HasPrefix(s, "codex_hooks") {
				lines[i] = "hooks = true"
			}
		}
	}
	if hooksAt != -1 {
		lines[hooksAt] = "hooks = true"
	} else if header != -1 {
		next := make([]string, 0, len(lines)+1)
		next = append(next, lines[:header+1]...)
		next = append(next, "hooks = true")
		next = append(next, lines[header+1:]...)
		lines = next
	} else {
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines, "[features]", "hooks = true")
	}
	return strings.Join(lines, "\n") + "\n"
}

// ------------------------------------------------------------------ OwnFile

// ownFile 是 shelldeck 完全拥有的文件（Copilot 钩子文件、OpenCode 插件、Pi/OMP 扩展）。
type ownFile struct {
	agent  string
	file   string
	marker string
	render func() string
}

func (o *ownFile) agentName() string { return o.agent }
func (o *ownFile) filePath() string  { return o.file }
func (o *ownFile) events() []string  { return nil }

func (o *ownFile) rootPath() string {
	parent := filepath.Dir(o.file)
	switch filepath.Base(parent) {
	case "hooks", "plugins", "plugin", "extensions":
		return filepath.Dir(parent)
	}
	return parent
}

func (o *ownFile) install() (map[string]any, error) {
	root := o.rootPath()
	if !dirExists(root) {
		return nil, fmt.Errorf("未找到 %s 配置目录 %s；请先安装 %s", o.agent, root, o.agent)
	}
	if fileExists(o.file) {
		if data, err := os.ReadFile(o.file); err == nil && !strings.Contains(string(data), o.marker) {
			if err := backupFile(o.file); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
	}
	if err := writeFile(o.file, o.render()); err != nil {
		return nil, err
	}
	return map[string]any{"file": o.file}, nil
}

func (o *ownFile) uninstall() (map[string]any, error) {
	if fileExists(o.file) {
		data, err := os.ReadFile(o.file)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(data), o.marker) {
			if err := os.Remove(o.file); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
	}
	bak := o.file + ".shelldeck-backup"
	if fileExists(bak) && !fileExists(o.file) {
		if err := os.Rename(bak, o.file); err != nil {
			return nil, err
		}
	}
	return map[string]any{"file": o.file}, nil
}

func (o *ownFile) state() (bool, bool, error) {
	if !fileExists(o.file) {
		return false, false, nil
	}
	data, err := os.ReadFile(o.file)
	if err != nil {
		return false, false, err
	}
	text := string(data)
	if !strings.Contains(text, o.marker) {
		return false, false, nil
	}
	return true, text == o.render(), nil
}

// extension 是 Pi/OMP 的扩展文件；安装要求 extensions 的上级目录存在。
type extension struct {
	ownFile
	conflict bool // Pi 与 OMP 共用 extensions 目录时拒绝安装
}

func (e *extension) install() (map[string]any, error) {
	root := filepath.Dir(filepath.Dir(e.file))
	if !dirExists(root) {
		return nil, fmt.Errorf("未找到 %s 配置目录 %s；请先安装 %s", e.agent, root, e.agent)
	}
	if e.conflict {
		return nil, fmt.Errorf("pi 和 omp 使用同一个 extensions 文件夹；请先分别设置各自的 agent 目录")
	}
	if err := os.MkdirAll(filepath.Dir(e.file), 0o755); err != nil {
		return nil, err
	}
	return e.ownFile.install()
}

// ------------------------------------------------------------------ 构建安装器

func devinRoot(cfgDir string) string {
	if cfgDir != "" {
		return cfgDir
	}
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return filepath.Join(v, "devin")
	}
	if platformWindows() {
		if v := os.Getenv("APPDATA"); v != "" {
			return filepath.Join(v, "devin")
		}
	}
	return filepath.Join(home(), ".config", "devin")
}

func xdgConfigDir(cfgDir, agent string) string {
	if cfgDir != "" {
		return cfgDir
	}
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return filepath.Join(v, agent)
	}
	return filepath.Join(home(), ".config", agent)
}

func piRoot(cfgDir string) string {
	return agentRoot(cfgDir, "PI_CODING_AGENT_DIR", ".pi", "agent")
}

func ompRoot(cfgDir string) string {
	if cfgDir != "" {
		return cfgDir
	}
	if v := os.Getenv("PI_CODING_AGENT_DIR"); v != "" {
		return v
	}
	base := os.Getenv("PI_CONFIG_DIR")
	if base == "" {
		base = ".omp"
	}
	return filepath.Join(home(), base, "agent")
}

func copilotFile(root, exe string) func() string {
	return func() string {
		e := exe
		if e == "" {
			if data, err := os.ReadFile(filepath.Join(root, "hooks", "shelldeck.json")); err == nil {
				e = commandExeFromJSON(string(data))
			}
		}
		hooks := map[string]any{}
		for _, ev := range eventLists["copilot"] {
			hooks[ev.Name] = []any{map[string]any{
				"type":       "command",
				"command":    HookCommand(e, "copilot", ev.Name),
				"timeoutSec": 5,
			}}
		}
		text, _ := marshalJSON(map[string]any{"version": 1, "hooks": hooks})
		return text
	}
}

func commandExeFromJSON(text string) string {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return ""
	}
	return findCommandExe(v)
}

func findCommandExe(v any) string {
	switch x := v.(type) {
	case map[string]any:
		if c, ok := x["command"].(string); ok && strings.HasPrefix(strings.TrimSpace(c), `"`) {
			if p := exeOf(c); p != "" {
				return p
			}
		}
		for _, val := range x {
			if p := findCommandExe(val); p != "" {
				return p
			}
		}
	case []any:
		for _, val := range x {
			if p := findCommandExe(val); p != "" {
				return p
			}
		}
	}
	return ""
}

func newInstaller(agent, exePath, cfgDir string) (installer, bool) {
	switch agent {
	case "claude":
		root := agentRoot(cfgDir, "CLAUDE_CONFIG_DIR", ".claude")
		return &jsonHooks{agent: "claude", file: filepath.Join(root, "settings.json"), entry: claudeEntry(exePath)}, true
	case "gemini":
		root := agentRoot(cfgDir, "GEMINI_DIR", ".gemini")
		return &jsonHooks{agent: "gemini", file: filepath.Join(root, "settings.json"), entry: geminiEntry(exePath)}, true
	case "cursor":
		root := agentRoot(cfgDir, "CURSOR_DIR", ".cursor")
		return &jsonHooks{
			agent: "cursor", file: filepath.Join(root, "hooks.json"), entry: cursorEntry(exePath),
			top: map[string]any{"version": 1},
		}, true
	case "codex":
		root := agentRoot(cfgDir, "CODEX_HOME", ".codex")
		base := &jsonHooks{agent: "codex", file: filepath.Join(root, "hooks.json"), entry: cmdEntry(exePath, "codex", 10)}
		return &codexHooks{jsonHooks: base, configPath: filepath.Join(root, "config.toml")}, true
	case "devin":
		root := devinRoot(cfgDir)
		return &jsonHooks{agent: "devin", file: filepath.Join(root, "config.json"), entry: cmdEntry(exePath, "devin", 10)}, true
	case "pi":
		root := piRoot(cfgDir)
		file := filepath.Join(root, "extensions", "shelldeck-agent-state.ts")
		return &extension{ownFile: ownFile{agent: "pi", file: file, marker: "shelldeck-pi-extension", render: func() string { return piExtension("pi") }}}, true
	case "omp":
		root := ompRoot(cfgDir)
		file := filepath.Join(root, "extensions", "shelldeck-omp-agent-state.ts")
		conflict := cfgDir == "" && filepath.Clean(piRoot("")) == filepath.Clean(ompRoot(""))
		return &extension{
			ownFile:  ownFile{agent: "omp", file: file, marker: "shelldeck-omp-extension", render: func() string { return piExtension("omp") }},
			conflict: conflict,
		}, true
	case "copilot":
		root := agentRoot(cfgDir, "COPILOT_HOME", ".copilot")
		file := filepath.Join(root, "hooks", "shelldeck.json")
		if exePath == "" {
			if data, err := os.ReadFile(file); err == nil {
				exePath = commandExeFromJSON(string(data))
			}
		}
		return &ownFile{agent: "copilot", file: file, marker: "hook copilot", render: copilotFile(root, exePath)}, true
	case "opencode":
		root := xdgConfigDir(cfgDir, "opencode")
		file := filepath.Join(root, "plugins", "shelldeck.js")
		return &ownFile{agent: "opencode", file: file, marker: "shelldeck-opencode-plugin", render: func() string { return opencodePlugin("opencode") }}, true
	}
	return nil, false
}
