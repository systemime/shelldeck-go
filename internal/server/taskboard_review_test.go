package server

import (
	"testing"

	"shelldeck/internal/agentstate"
)

func TestIngestIgnoresLateToolAfterDone(t *testing.T) {
	f := newTaskboardFixture(t)
	report := &agentstate.Report{AgentSessionID: "c1"}
	f.ingest(report, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "实现功能"})
	f.ingest(report, map[string]any{"hook_event_name": "Stop"})
	f.ingest(report, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "late-1", "command": "ls"})
	f.ingest(report, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "late-1", "command": "ls"})
	tasks, err := f.srv.Store.ListAgentTasks(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Status != "done" {
		t.Fatalf("late tool events created ghost task: %+v", tasks)
	}
}

func TestSessionStartConsumesPendingPrompt(t *testing.T) {
	f := newTaskboardFixture(t)
	f.srv.queuePendingPrompt(f.sid, "task-1", "hello")
	f.ingest(&agentstate.Report{AgentSessionID: "c1"}, map[string]any{"hook_event_name": "SessionStart"})
	if f.srv.peekPendingPrompt(f.sid) {
		t.Fatal("SessionStart did not consume pending prompt")
	}
}
