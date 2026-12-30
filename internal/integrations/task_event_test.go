package integrations

import (
	"strings"
	"testing"
)

func TestTaskEventPromptTruncated(t *testing.T) {
	long := strings.Repeat("中", 4500)
	te := TaskEvent(map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"prompt":          long,
		"cwd":             "/tmp/work",
	})
	if te == nil {
		t.Fatal("expected non-nil")
	}
	got, _ := te["prompt"].(string)
	if len([]rune(got)) != 4000 {
		t.Fatalf("prompt rune len = %d, want 4000", len([]rune(got)))
	}
	if te["cwd"] != "/tmp/work" {
		t.Fatalf("cwd = %v", te["cwd"])
	}
}

func TestTaskEventTodoWrite(t *testing.T) {
	te := TaskEvent(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "TodoWrite",
		"tool_input": map[string]any{
			"todos": []any{
				map[string]any{"content": "任务一", "activeForm": "做任务一", "status": "in_progress", "extra": "drop"},
				map[string]any{"content": "任务二", "status": "pending"},
			},
		},
	})
	if te == nil {
		t.Fatal("expected non-nil")
	}
	todos, ok := te["todos"].([]map[string]any)
	if !ok || len(todos) != 2 {
		t.Fatalf("todos = %#v", te["todos"])
	}
	if todos[0]["content"] != "任务一" || todos[0]["activeForm"] != "做任务一" || todos[0]["status"] != "in_progress" {
		t.Fatalf("todo[0] = %#v", todos[0])
	}
	if _, has := todos[0]["extra"]; has {
		t.Fatalf("unexpected extra field: %#v", todos[0])
	}
}

func TestTaskEventBashCommand(t *testing.T) {
	te := TaskEvent(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": "git status"},
	})
	if te["command"] != "git status" {
		t.Fatalf("command = %v", te["command"])
	}
	list := TaskEvent(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"cmd": []any{"go", "test", "./..."}},
	})
	if list["command"] != "go test ./..." {
		t.Fatalf("joined command = %v", list["command"])
	}
}

func TestTaskEventEditFilePath(t *testing.T) {
	te := TaskEvent(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Edit",
		"tool_input":      map[string]any{"file_path": "/a/b.go", "description": "d"},
	})
	if te["file_path"] != "/a/b.go" || te["description"] != "d" {
		t.Fatalf("event = %#v", te)
	}
	notebook := TaskEvent(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_input":      map[string]any{"notebook_path": "/n.ipynb"},
	})
	if notebook["file_path"] != "/n.ipynb" {
		t.Fatalf("notebook file_path = %v", notebook["file_path"])
	}
}

func TestTaskEventToolInputJSONString(t *testing.T) {
	te := TaskEvent(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      `{"command":"echo hi"}`,
	})
	if te == nil || te["command"] != "echo hi" {
		t.Fatalf("event = %#v", te)
	}
}

func TestTaskEventSubagentStop(t *testing.T) {
	te := TaskEvent(map[string]any{
		"hook_event_name": "SubagentStop",
		"agent_id":        "agent-1",
		"agent_type":      "reviewer",
		"session_id":      "sid",
	})
	if te == nil || te["agent_id"] != "agent-1" || te["agent_type"] != "reviewer" {
		t.Fatalf("event = %#v", te)
	}
	if te["session_id"] != nil {
		t.Fatalf("session_id must not be kept: %#v", te)
	}
}

func TestTaskEventEmpty(t *testing.T) {
	if TaskEvent(map[string]any{}) != nil {
		t.Fatal("empty event should return nil")
	}
	if TaskEvent(map[string]any{"session_id": "s"}) != nil {
		t.Fatal("event with only unkept fields should return nil")
	}
}

func TestReportForIncludesTaskEvent(t *testing.T) {
	before := ReportFor("claude", map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"session_id":      "abc",
	}, "")
	body := ReportFor("claude", map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"session_id":      "abc",
		"prompt":          "hello",
	}, "")
	if body == nil {
		t.Fatal("expected report")
	}
	if body["state"] != before["state"] || body["state"] != Working {
		t.Fatalf("state = %v, want %v", body["state"], Working)
	}
	if body["activity"] != nil {
		t.Fatalf("unexpected activity: %v", body["activity"])
	}
	te, ok := body["task_event"].(map[string]any)
	if !ok || te["prompt"] != "hello" || te["hook_event_name"] != "UserPromptSubmit" {
		t.Fatalf("task_event = %#v", body["task_event"])
	}
	// 原有字段未变。
	for _, k := range []string{"source", "agent", "state", "blocked_reason", "ttl_ms", "agent_session_id"} {
		if body[k] == nil && k != "blocked_reason" {
			t.Fatalf("missing field %s", k)
		}
		if before[k] != nil && body[k] == nil {
			t.Fatalf("field %s lost", k)
		}
	}
}

func TestClaudeSubagentStopWorking(t *testing.T) {
	if Events["claude"]["SubagentStop"] != Working {
		t.Fatalf("SubagentStop state = %q, want %q", Events["claude"]["SubagentStop"], Working)
	}
}
