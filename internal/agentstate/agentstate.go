// Package agentstate 提供 Agent 生命周期状态的统一模型与报告校验。
// 从原版 shelldeck/agent_state.py 移植，不依赖 HTTP、PTY 或数据库。
package agentstate

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	StateUnknown = "unknown"
	StateIdle    = "idle"
	StateWorking = "working"
	StateBlocked = "blocked"
	StateDone    = "done"
	StateExited  = "exited"
)

// ValidBlockedReasons 为允许的阻塞原因集合。
var ValidBlockedReasons = map[string]bool{
	"approval":       true,
	"question":       true,
	"authentication": true,
	"tool_error":     true,
	"external_wait":  true,
	"unknown":        true,
}

// SourcePriority 数字越大优先级越高；同级取最新报告。
var SourcePriority = map[string]int{
	"integration": 60,
	"custom":      50,
	"native":      40,
	"manifest":    30,
	"heuristic":   20,
}

const (
	MaxTTLMS     = 120000
	DefaultTTLMS = 30000
	MaxText      = 120
	MaxTokens    = 8
	MaxArgv      = 16
	MaxArgvBytes = 1024
)

// ResumeExe 为可执行文件名与 agent 名称不一致的映射。
var ResumeExe = map[string]string{
	"cursor":      "cursor-agent",
	"antigravity": "agy",
}

var (
	keyRe     = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)
	exeRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,63}$`)
	sourceRe  = regexp.MustCompile(`^[a-z]+:[a-z0-9_.-]{1,40}$`)
	controlRe = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

// Status 是展示给客户端的服务端生命周期状态。
type Status struct {
	State         string  `json:"state"`
	Source        string  `json:"source,omitempty"`
	BlockedReason *string `json:"blocked_reason,omitempty"`
	Detail        *string `json:"detail,omitempty"`
}

// Report 是某个来源在有限时间内的生命周期断言。
type Report struct {
	Source         string         `json:"source"`
	Agent          string         `json:"agent"`
	Status         Status         `json:"status"`
	ExpiresAt      time.Time      `json:"expires_at"`
	ReportedAt     time.Time      `json:"reported_at"`
	Activity       map[string]any `json:"activity,omitempty"`
	AgentSessionID string         `json:"agent_session_id,omitempty"`
	ResumeArgv     []string       `json:"resume_argv,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

// Category 返回来源类别（冒号前部分）。
func (r *Report) Category() string {
	return categoryOf(r.Source)
}

// Expired 判断报告在 now 时刻是否已过期。
func (r *Report) Expired(now time.Time) bool {
	return !r.ExpiresAt.After(now)
}

func categoryOf(source string) string {
	if i := strings.IndexByte(source, ':'); i >= 0 {
		return source[:i]
	}
	return source
}

// Resolve 返回最高优先级、最新的未过期报告；没有有效报告时返回 unknown。
func Resolve(reports []*Report, now time.Time) Status {
	var selected *Report
	selectedPriority := -1
	for _, r := range reports {
		if r == nil || r.Expired(now) {
			continue
		}
		priority := SourcePriority[r.Category()]
		if selected == nil || priority > selectedPriority ||
			(priority == selectedPriority && r.ReportedAt.After(selected.ReportedAt)) {
			selected = r
			selectedPriority = priority
		}
	}
	if selected == nil {
		return Status{State: StateUnknown}
	}
	return selected.Status
}

// ParseReport 校验一个发往 agent 终端的生命周期报告。
// 没有 state 的会话报告仍返回 Report（携带会话与恢复信息），但其 ExpiresAt=now，
// 不会参与状态解析。
func ParseReport(payload map[string]any, agent string, now time.Time) (*Report, error) {
	if payload == nil {
		return nil, errors.New("invalid_payload")
	}
	source, ok := payload["source"].(string)
	if !ok || !sourceRe.MatchString(source) {
		return nil, errors.New("invalid_source")
	}
	category := categoryOf(source)
	if _, ok := SourcePriority[category]; !ok || category == "heuristic" {
		return nil, errors.New("invalid_source")
	}
	a, ok := payload["agent"].(string)
	if !ok || a != agent {
		return nil, errors.New("agent_mismatch")
	}

	stateRaw, hasState := payload["state"]
	sessionOnly := !hasState || stateRaw == nil
	if sessionOnly && payload["agent_session_id"] == nil {
		return nil, errors.New("invalid_state")
	}

	state := StateUnknown
	if !sessionOnly && truthy(stateRaw) {
		s, ok := stateRaw.(string)
		if !ok || !validState(s) {
			return nil, errors.New("invalid_state")
		}
		state = s
	}

	reasonRaw := payload["blocked_reason"]
	var reason *string
	if reasonRaw != nil {
		s, ok := reasonRaw.(string)
		if !ok || state != StateBlocked || !ValidBlockedReasons[s] {
			return nil, errors.New("invalid_blocked_reason")
		}
		reason = &s
	}

	ttl := int64(DefaultTTLMS)
	if v, ok := payload["ttl_ms"]; ok {
		n, ok := toInt(v)
		if !ok || n <= 0 {
			return nil, errors.New("invalid_ttl")
		}
		ttl = n
	}
	if ttl > MaxTTLMS {
		ttl = MaxTTLMS
	}

	detail, err := parseText(payload["detail"], "invalid_detail")
	if err != nil {
		return nil, err
	}

	var sessionID string
	var resumeArgv []string
	nativeRaw := payload["agent_session_id"]
	resumeRaw := payload["resume_argv"]
	if nativeRaw != nil || resumeRaw != nil {
		native, ok := nativeRaw.(string)
		if !ok || utf8.RuneCountInString(native) < 1 || utf8.RuneCountInString(native) > 200 ||
			controlRe.MatchString(native) {
			return nil, errors.New("invalid_agent_session_id")
		}
		if category != "integration" && category != "native" {
			return nil, errors.New("resume_not_allowed")
		}
		argv, err := parseResumeArgv(resumeRaw, agent)
		if err != nil {
			return nil, err
		}
		sessionID, resumeArgv = native, argv
	}

	activity, err := parseActivity(payload["activity"])
	if err != nil {
		return nil, err
	}
	metadata, err := parseMetadata(payload["metadata"])
	if err != nil {
		return nil, err
	}

	rep := &Report{
		Source:         source,
		Agent:          agent,
		ExpiresAt:      now,
		ReportedAt:     now,
		Activity:       activity,
		AgentSessionID: sessionID,
		ResumeArgv:     resumeArgv,
		Metadata:       metadata,
	}
	if !sessionOnly {
		rep.Status = Status{State: state, Source: source, BlockedReason: reason, Detail: detail}
		rep.ExpiresAt = now.Add(time.Duration(ttl) * time.Millisecond)
	}
	return rep, nil
}

func validState(s string) bool {
	switch s {
	case StateUnknown, StateIdle, StateWorking, StateBlocked, StateDone, StateExited:
		return true
	}
	return false
}

// truthy 模拟 Python 的布尔真值判断，用于 `payload.get("state") or "unknown"`。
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
	case int32:
		return x != 0
	case uint64:
		return x != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		return int64(x), true
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint64:
		if x > math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x || x > math.MaxInt64 || x < math.MinInt64 {
			return 0, false
		}
		return int64(x), true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return 0, false
		}
		return int64(f), true
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
		if f, err := x.Float64(); err == nil && math.Trunc(f) == f {
			return int64(f), true
		}
		return 0, false
	}
	// bool 在 Python 中虽为 int 子类，但原版显式排除 isinstance(ttl, bool)。
	return 0, false
}

func parseText(raw any, code string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	s, ok := raw.(string)
	if !ok {
		return nil, errors.New(code)
	}
	s = strings.TrimSpace(controlRe.ReplaceAllString(s, " "))
	s = truncateRunes(s, MaxText)
	if s == "" {
		return nil, nil
	}
	return &s, nil
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

func parseResumeArgv(raw any, agent string) ([]string, error) {
	var args []string
	switch x := raw.(type) {
	case []string:
		args = x
	case []any:
		args = make([]string, 0, len(x))
		for _, v := range x {
			s, ok := v.(string)
			if !ok {
				return nil, errors.New("invalid_resume_argv")
			}
			args = append(args, s)
		}
	default:
		return nil, errors.New("invalid_resume_argv")
	}
	if len(args) < 1 || len(args) > MaxArgv {
		return nil, errors.New("invalid_resume_argv")
	}
	if !exeRe.MatchString(args[0]) {
		return nil, errors.New("invalid_resume_argv")
	}
	totalBytes := 0
	for _, a := range args {
		if controlRe.MatchString(a) {
			return nil, errors.New("invalid_resume_argv")
		}
		totalBytes += len(a)
	}
	if totalBytes > MaxArgvBytes {
		return nil, errors.New("invalid_resume_argv")
	}
	// 与原版一致：先去掉 .exe，再去掉 .cmd。
	base := strings.ToLower(args[0])
	base = strings.TrimSuffix(base, ".exe")
	base = strings.TrimSuffix(base, ".cmd")
	if base != agent {
		if mapped, ok := ResumeExe[agent]; !ok || base != mapped {
			return nil, errors.New("resume_agent_mismatch")
		}
	}
	return args, nil
}

func parseActivity(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("invalid_activity")
	}
	if cmd, ok := m["command"].(string); ok && strings.TrimSpace(cmd) != "" {
		cmd = strings.TrimSpace(controlRe.ReplaceAllString(cmd, " "))
		okVal := true
		if v, exists := m["ok"]; exists {
			okVal = truthy(v)
		}
		return map[string]any{"command": truncateRunes(cmd, 500), "ok": okVal}, nil
	}
	if file, ok := m["file"].(string); ok && strings.TrimSpace(file) != "" {
		file = strings.TrimSpace(controlRe.ReplaceAllString(file, ""))
		change := "edit"
		if m["change"] == "write" {
			change = "write"
		}
		return map[string]any{"file": truncateRunes(file, 300), "change": change}, nil
	}
	return nil, errors.New("invalid_activity")
}

func parseMetadata(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("invalid_metadata")
	}
	out := map[string]any{}

	var tokens map[string]any
	if rawTokens, exists := m["tokens"]; exists && rawTokens != nil {
		switch tm := rawTokens.(type) {
		case map[string]any:
			if len(tm) > MaxTokens {
				return nil, errors.New("invalid_tokens")
			}
			tokens = tm
		case map[string]string:
			if len(tm) > MaxTokens {
				return nil, errors.New("invalid_tokens")
			}
			tokens = make(map[string]any, len(tm))
			for k, v := range tm {
				tokens[k] = v
			}
		default:
			return nil, errors.New("invalid_tokens")
		}
	}
	if len(tokens) > 0 {
		outTokens := make(map[string]string, len(tokens))
		for k, v := range tokens {
			if !keyRe.MatchString(k) {
				return nil, errors.New("invalid_tokens")
			}
			s, ok := tokenString(v)
			if !ok {
				return nil, errors.New("invalid_tokens")
			}
			outTokens[k] = truncateRunes(controlRe.ReplaceAllString(s, " "), 40)
		}
		out["tokens"] = outTokens
	}

	for _, field := range []string{"title", "display_agent", "state_label"} {
		v, err := parseText(m[field], "invalid_metadata")
		if err != nil {
			return nil, err
		}
		if v != nil {
			out[field] = *v
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func tokenString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		if x {
			return "True", true
		}
		return "False", true
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64), true
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32), true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case int32:
		return strconv.FormatInt(int64(x), 10), true
	}
	return "", false
}
