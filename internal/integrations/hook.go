// 钩子事件到生命周期报告的映射，从原版 shelldeck/hook.py 移植。
package integrations

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	Working = "working"
	Idle    = "idle"
	Done    = "done"
	Blocked = "blocked"
	// Session 只上报会话 id（用于恢复），不声明生命周期状态。
	Session = "session"
)

// HookEvent 描述一个钩子事件及其默认状态；State 为空表示忽略该事件。
type HookEvent struct {
	Name  string
	State string
}

// Events 为 各 agent 的事件状态表（状态为空 = 忽略）。blocked 默认原因 approval。
var Events = map[string]map[string]string{}
var eventLists = map[string][]HookEvent{}

func init() {
	lists := map[string][]HookEvent{
		"claude": {
			{"SessionStart", Idle}, {"UserPromptSubmit", Working}, {"PreToolUse", Working},
			{"PostToolUse", Working}, {"PostToolUseFailure", Working}, {"PermissionRequest", Blocked},
			{"SubagentStart", Working}, {"SubagentStop", Working}, {"PreCompact", Working}, {"Stop", Done},
			{"SessionEnd", ""}, {"Notification", ""}, // 名称已核对 Claude Code 2.1.289 cli.js
		},
		"gemini": {
			{"SessionStart", Idle}, {"BeforeAgent", Working}, {"BeforeTool", Working},
			{"AfterTool", Working}, {"PreCompress", Working}, {"AfterAgent", Done},
			{"Notification", Blocked}, {"SessionEnd", ""},
		},
		"cursor": {
			{"sessionStart", Idle}, {"beforeSubmitPrompt", Working}, {"afterShellExecution", Working},
			{"afterFileEdit", Working}, {"afterMCPExecution", Working}, {"postToolUse", Working},
			{"postToolUseFailure", Working}, {"subagentStop", Working}, {"afterAgentResponse", Working},
			{"preCompact", Working}, {"stop", Done}, {"sessionEnd", ""},
		},
		// 格式与 herdr 安装的一致（github.com/herdrdev/herdr, src/integration）。
		// codex-rs/hooks/src/events: PermissionRequest 在审批界面前触发。
		"codex": {
			{"SessionStart", Idle}, {"UserPromptSubmit", Working}, {"PreToolUse", Working},
			{"PostToolUse", Working}, {"PermissionRequest", Blocked}, {"PreCompact", Working},
			{"Stop", Done}, {"Interrupt", Idle}, {"SessionEnd", ""},
		},
		"qwen":     {{"SessionStart", Session}},
		"qodercli": {{"SessionStart", Session}},
		"droid":    {{"SessionStart", Session}},
		// Devin 的钩子与 Claude 同形；未知事件会导致整块被拒，因此只安装这些；shell 工具为 exec。
		"devin": {
			{"SessionStart", Idle}, {"UserPromptSubmit", Working}, {"PreToolUse", Working},
			{"PostToolUse", Working}, {"PermissionRequest", Blocked}, {"Stop", Done},
			{"SessionEnd", ""},
		},
		"kimi": {
			{"SessionStart", Session}, {"UserPromptSubmit", Working}, {"PreToolUse", Working},
			{"PostToolUse", Working}, {"PostToolUseFailure", Working}, {"SubagentStart", Working},
			{"PreCompact", Working}, {"PermissionRequest", Blocked}, {"PermissionResult", Working},
			{"Stop", Done}, {"Interrupt", Idle},
		},
		"mastracode": {
			{"SessionStart", Session}, {"UserPromptSubmit", Working}, {"AgentStart", Working},
			{"PreToolUse", Working}, {"PermissionRequest", Blocked}, {"PermissionResult", Working},
			{"SubagentStart", Working}, {"SubagentEnd", Working}, {"Interrupt", Idle},
			{"AgentEnd", Done}, {"Stop", Done},
		},
		"grok":        {{"SessionStart", Session}},
		"letta":       {{"SessionStart", Session}},
		"antigravity": {{"PreInvocation", Session}},
		"copilot": {
			{"sessionStart", Idle}, {"userPromptSubmitted", Working}, {"postToolUse", Working},
			{"postToolUseFailure", Working}, {"notification", ""}, {"errorOccurred", Idle},
			{"agentStop", Done}, {"sessionEnd", ""},
		},
	}
	for agent, list := range lists {
		eventLists[agent] = list
		m := make(map[string]string, len(list))
		for _, ev := range list {
			m[ev.Name] = ev.State
		}
		Events[agent] = m
	}
}

// TTLMS 各状态的报告有效期（毫秒）。
var TTLMS = map[string]int64{
	Working: 60000,
	Blocked: 120000,
	Done:    120000,
	Idle:    120000,
}

// Resume 为各 agent 已知的会话恢复命令。
var Resume = map[string]func(string) []string{
	"claude":      func(i string) []string { return []string{"claude", "--resume", i} },
	"codex":       func(i string) []string { return []string{"codex", "resume", i} },
	"gemini":      func(i string) []string { return []string{"gemini", "--resume", i} },
	"copilot":     func(i string) []string { return []string{"copilot", "--resume=" + i} },
	"devin":       func(i string) []string { return []string{"devin", "--resume", i} },
	"droid":       func(i string) []string { return []string{"droid", "--resume", i} },
	"qwen":        func(i string) []string { return []string{"qwen", "--resume", i} },
	"qodercli":    func(i string) []string { return []string{"qodercli", "--resume", i} },
	"cursor":      func(i string) []string { return []string{"cursor-agent", "--resume", i} },
	"kimi":        func(i string) []string { return []string{"kimi", "--session", i} },
	"mastracode":  func(i string) []string { return []string{"mastracode", "--thread", i} },
	"grok":        func(i string) []string { return []string{"grok", "--resume", i} },
	"antigravity": func(i string) []string { return []string{"agy", "--conversation", i} },
	"hermes":      func(i string) []string { return []string{"hermes", "--resume", i} },
	"pi":          func(i string) []string { return []string{"pi", "--session", i} },
	"omp":         func(i string) []string { return []string{"omp", "--resume=" + i} },
	"letta": func(i string) []string {
		if strings.HasPrefix(i, "default:") {
			return []string{"letta", "--conversation", "default", "--agent", i[len("default:"):]}
		}
		return []string{"letta", "--conversation", i}
	},
}

// States 为已安装命令中可显式指定的状态集合。
var States = map[string]bool{
	Working: true, Idle: true, Done: true, Blocked: true, Session: true,
}

// AsksUser 为会停下来等待用户的 Claude 工具（它们不触发 PermissionRequest）。
var AsksUser = map[string]string{
	"AskUserQuestion": "question",
	"ExitPlanMode":    "approval",
}

// SessionKeys 为各 agent 载荷中可能的会话 id 字段。
var SessionKeys = []string{"session_id", "sessionId", "conversation_id", "conversationId"}

// afterTool 记录工具结束事件：value 为真/假，dynamic 表示由响应判断（Gemini）。
type afterToolRule struct {
	value   bool
	dynamic bool
}

var afterTool = map[string]afterToolRule{
	"PostToolUse":        {value: true},
	"PostToolUseFailure": {value: false},
	"AfterTool":          {dynamic: true},
	"postToolUse":        {value: true},
	"postToolUseFailure": {value: false},
}

var shellTools = map[string]bool{
	"bash": true, "shell": true, "exec": true, "exec_command": true, "local_shell": true,
	"run_shell_command": true, "powershell": true, "run_terminal_cmd": true, "execute": true,
}

var editTools = map[string]bool{
	"edit": true, "write": true, "multiedit": true, "notebookedit": true, "notebook_edit": true,
	"write_file": true, "replace": true, "apply_patch": true, "create": true, "str_replace_editor": true,
}

func stringVal(v any) string {
	s, _ := v.(string)
	return s
}

func stateFor(agent string, event map[string]any, forced string) (string, string) {
	if States[forced] {
		if forced == Blocked {
			if stringVal(event["tool_name"]) == "AskUserQuestion" {
				return forced, "question"
			}
			return forced, "approval"
		}
		return forced, ""
	}
	name := stringVal(event["hook_event_name"])
	var state string
	if table, ok := Events[agent]; ok {
		state = table[name]
	}
	if agent == "claude" && name == "PreToolUse" {
		if reason, ok := AsksUser[stringVal(event["tool_name"])]; ok {
			return Blocked, reason
		}
	}
	if agent == "claude" && name == "Notification" {
		kind := stringVal(event["notification_type"])
		msg := strings.ToLower(fmt.Sprint(eventValue(event, "message")))
		if kind == "permission_prompt" || strings.Contains(msg, "permission") {
			return Blocked, "approval"
		}
		if kind == "idle_prompt" || strings.Contains(msg, "waiting for your input") {
			return Idle, ""
		}
	}
	if agent == "copilot" && name == "notification" && stringVal(event["notification_type"]) == "permission_prompt" {
		return Blocked, "approval"
	}
	if agent == "copilot" && name == "errorOccurred" && truthy(event["recoverable"]) {
		return "", ""
	}
	if state == "" {
		return "", ""
	}
	if state == Blocked {
		return state, "approval"
	}
	return state, ""
}

func eventValue(event map[string]any, key string) any {
	v := event[key]
	if !truthy(v) {
		return ""
	}
	return v
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// Activity 从工具结束事件中提取 {command, ok} 或 {file, change}；没有则返回 nil。
// 只保留命令或编辑路径，不携带工具输出或文件内容。
func Activity(event map[string]any) map[string]any {
	name := stringVal(event["hook_event_name"])
	rule, ok := afterTool[name]
	if !ok {
		return nil
	}
	tool := stringVal(event["tool_name"])
	if tool == "" {
		tool = stringVal(event["toolName"])
	}
	rawArgs := event["tool_input"]
	if !truthy(rawArgs) {
		rawArgs = event["toolArgs"]
	}
	if rawArgs == nil {
		rawArgs = map[string]any{}
	}
	var args map[string]any
	if s, isStr := rawArgs.(string); isStr {
		var decoded any
		if err := json.Unmarshal([]byte(s), &decoded); err == nil {
			if m, isMap := decoded.(map[string]any); isMap {
				args = m
			}
		}
		if args == nil {
			args = map[string]any{"command": s}
		}
	} else if m, isMap := rawArgs.(map[string]any); isMap {
		args = m
	} else if m, isMap := rawArgs.(map[string]string); isMap {
		args = make(map[string]any, len(m))
		for k, v := range m {
			args[k] = v
		}
	} else {
		return nil
	}
	okVal := rule.value
	if rule.dynamic {
		if resp, isMap := event["tool_response"].(map[string]any); isMap && truthy(resp["error"]) {
			okVal = false
		} else {
			okVal = true
		}
	}
	lt := strings.ToLower(tool)
	if shellTools[lt] || (tool == "" && args["command"] != nil) {
		cmd := args["command"]
		if !truthy(cmd) {
			cmd = args["cmd"]
		}
		if list, isList := cmd.([]any); isList {
			parts := make([]string, len(list))
			for i, c := range list {
				parts[i] = fmt.Sprint(c)
			}
			cmd = strings.Join(parts, " ")
		} else if list, isList := cmd.([]string); isList {
			cmd = strings.Join(list, " ")
		}
		if s, isStr := cmd.(string); isStr && strings.TrimSpace(s) != "" {
			return map[string]any{"command": truncate(strings.TrimSpace(s), 500), "ok": okVal}
		}
	}
	if editTools[lt] {
		path := args["file_path"]
		if !truthy(path) {
			path = args["path"]
		}
		if !truthy(path) {
			path = args["notebook_path"]
		}
		if s, isStr := path.(string); isStr && s != "" {
			change := "edit"
			if lt == "write" || lt == "write_file" || lt == "create" {
				change = "write"
			}
			return map[string]any{"file": truncate(s, 300), "change": change}
		}
	}
	return nil
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func toolInput(event map[string]any) map[string]any {
	raw := event["tool_input"]
	if s, ok := raw.(string); ok {
		var decoded any
		if err := json.Unmarshal([]byte(s), &decoded); err == nil {
			raw = decoded
		}
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	return nil
}

func todoList(v any) []map[string]any {
	list, ok := v.([]any)
	if !ok {
		if typed, isTyped := v.([]map[string]any); isTyped {
			list = make([]any, len(typed))
			for i, m := range typed {
				list[i] = m
			}
		} else {
			return nil
		}
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if len(out) >= 50 {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		row := map[string]any{}
		for _, k := range []string{"content", "activeForm", "status"} {
			if s, isStr := m[k].(string); isStr && s != "" {
				row[k] = truncate(s, 300)
			}
		}
		if len(row) > 0 {
			out = append(out, row)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var taskEventStringKeys = []string{
	"hook_event_name", "cwd", "tool_name", "tool_use_id", "notification_type",
	"message", "agent_id", "agent_type", "subagent_type", "stop_hook_active", "transcript_path",
}

// TaskEvent 返回发往 /api/agent-reports 的任务事件载荷，只保留非空字段；空事件返回 nil。
func TaskEvent(event map[string]any) map[string]any {
	if len(event) == 0 {
		return nil
	}
	out := map[string]any{}
	for _, k := range taskEventStringKeys {
		switch v := event[k].(type) {
		case string:
			if v != "" {
				out[k] = v
			}
		case bool:
			if k == "stop_hook_active" {
				out[k] = fmt.Sprint(v)
			}
		}
	}
	if s, ok := event["prompt"].(string); ok && s != "" {
		out["prompt"] = truncate(s, 4000)
	}
	if s, ok := event["error"].(string); ok && s != "" {
		out["error"] = truncate(s, 500)
	} else if event["error"] != nil {
		if s := fmt.Sprint(event["error"]); s != "" {
			out["error"] = truncate(s, 500)
		}
	}
	args := toolInput(event)
	if args != nil {
		var cmd any
		if truthy(args["command"]) {
			cmd = args["command"]
		} else if truthy(args["cmd"]) {
			cmd = args["cmd"]
		}
		switch c := cmd.(type) {
		case string:
			if strings.TrimSpace(c) != "" {
				out["command"] = truncate(strings.TrimSpace(c), 500)
			}
		case []any:
			parts := make([]string, len(c))
			for i, p := range c {
				parts[i] = fmt.Sprint(p)
			}
			if s := strings.TrimSpace(strings.Join(parts, " ")); s != "" {
				out["command"] = truncate(s, 500)
			}
		case []string:
			if s := strings.TrimSpace(strings.Join(c, " ")); s != "" {
				out["command"] = truncate(s, 500)
			}
		}
		for _, k := range []string{"file_path", "path", "notebook_path"} {
			if s, ok := args[k].(string); ok && s != "" {
				out["file_path"] = truncate(s, 500)
				break
			}
		}
		if s, ok := args["description"].(string); ok && s != "" {
			out["description"] = truncate(s, 300)
		}
		if todos := todoList(args["todos"]); todos != nil {
			out["todos"] = todos
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Report 由单个事件构建发往 /api/agent-reports 的 body；忽略的事件返回 nil。
func report(agent string, event map[string]any, forced string) map[string]any {
	state, reason := stateFor(agent, event, forced)
	if state == "" {
		return nil
	}
	body := map[string]any{
		"source": "integration:" + agent,
		"agent":  agent,
	}
	if state != Session {
		body["state"] = state
		if reason != "" {
			body["blocked_reason"] = reason
		} else {
			body["blocked_reason"] = nil
		}
		body["ttl_ms"] = TTLMS[state]
	}
	sid := ""
	for _, k := range SessionKeys {
		if v, ok := event[k].(string); ok && v != "" && !strings.HasPrefix(v, "-") {
			sid = v
			break
		}
	}
	if agent == "letta" && sid == "default" {
		if aid, ok := event["agent_id"].(string); ok && aid != "" && !strings.HasPrefix(aid, "-") {
			sid = "default:" + aid
		} else {
			sid = ""
		}
	}
	if sid != "" {
		if fn, ok := Resume[agent]; ok {
			body["agent_session_id"] = sid
			body["resume_argv"] = fn(sid)
		}
	} else if state == Session {
		return nil
	}
	if act := Activity(event); act != nil {
		body["activity"] = act
	}
	if te := TaskEvent(event); te != nil {
		body["task_event"] = te
	}
	return body
}

// ReportFor 返回事件对应的报告 body（忽略返回 nil）。
// forced 为 working/idle/done/blocked/session；其他非空值视作 Copilot 的事件名。
func ReportFor(agent string, event map[string]any, forced string) map[string]any {
	if event == nil {
		event = map[string]any{}
	}
	if forced != "" && !States[forced] {
		if _, exists := event["hook_event_name"]; !exists {
			event["hook_event_name"] = forced
		}
	}
	return report(agent, event, forced)
}

// HookReply 返回 agent 期望的 stdout 回复（使其像没有钩子一样继续）。
func HookReply(agent, eventName string) string {
	switch agent {
	case "cursor":
		if eventName == "beforeSubmitPrompt" {
			return `{"continue":true}`
		}
		return `{}`
	case "gemini":
		return `{}`
	}
	return ""
}
