package store

import (
	"database/sql"
	"testing"

	"shelldeck/internal/model"
)

func TestAgentTaskCreateGetUpdateDelete(t *testing.T) {
	st := openTest(t)
	if got, err := st.GetAgentTask("missing"); err != nil || got != nil {
		t.Fatalf("Get missing = %v, %v", got, err)
	}

	created, err := st.CreateAgentTask(model.AgentTask{
		SessionID:       "s1",
		Agent:           "claude",
		ProjectID:       sptr("p1"),
		Title:           "fix build",
		Goal:            "make tests pass",
		Cwd:             sptr("/tmp/app"),
		CurrentActivity: "running tests",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || len(created.ID) != 8 {
		t.Fatalf("id = %q", created.ID)
	}
	if created.Status != "working" || created.StartedAt == nil || created.CreatedAt == "" || created.UpdatedAt == "" {
		t.Fatalf("defaults not applied: %+v", created)
	}
	if created.ProjectID == nil || *created.ProjectID != "p1" || created.Cwd == nil || *created.Cwd != "/tmp/app" {
		t.Fatalf("nullable fields lost: %+v", created)
	}
	if created.NodeCount != 0 || created.LastNodeAt != nil {
		t.Fatalf("timeline stats = %d, %v", created.NodeCount, created.LastNodeAt)
	}

	created.Title = "fix build v2"
	created.Status = "done"
	created.Note = "all green"
	created.AgentSessionID = sptr("native-1")
	created.FinishedAt = sptr("2026-01-01T00:00:00.000000+00:00")
	updated, err := st.UpdateAgentTask(created)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "fix build v2" || updated.Status != "done" || updated.Note != "all green" ||
		updated.AgentSessionID == nil || *updated.AgentSessionID != "native-1" || updated.FinishedAt == nil {
		t.Fatalf("update did not persist: %+v", updated)
	}
	if updated.UpdatedAt < created.UpdatedAt {
		t.Fatalf("updated_at regressed: %q < %q", updated.UpdatedAt, created.UpdatedAt)
	}

	if _, err := st.UpdateAgentTask(model.AgentTask{ID: "missing"}); err != sql.ErrNoRows {
		t.Fatalf("update missing err = %v", err)
	}

	if err := st.DeleteAgentTask(created.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetAgentTask(created.ID); err != nil || got != nil {
		t.Fatalf("after delete = %v, %v", got, err)
	}
}

func TestListAgentTasksAndActive(t *testing.T) {
	st := openTest(t)
	a, err := st.CreateAgentTask(model.AgentTask{SessionID: "s1", Title: "a", Status: "done", CreatedAt: "2026-01-01T00:00:00.000000+00:00", UpdatedAt: "2026-01-01T00:00:00.000000+00:00", StartedAt: sptr("2026-01-01T00:00:00.000000+00:00")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateAgentTask(model.AgentTask{SessionID: "s1", Title: "b", Status: "working", CreatedAt: "2026-01-02T00:00:00.000000+00:00", UpdatedAt: "2026-01-02T00:00:00.000000+00:00", StartedAt: sptr("2026-01-02T00:00:00.000000+00:00")})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.CreateAgentTask(model.AgentTask{SessionID: "s2", Title: "c", Status: "waiting", CreatedAt: "2026-01-03T00:00:00.000000+00:00", UpdatedAt: "2026-01-03T00:00:00.000000+00:00", StartedAt: sptr("2026-01-03T00:00:00.000000+00:00")})
	if err != nil {
		t.Fatal(err)
	}

	all, err := st.ListAgentTasks(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].ID != c.ID || all[1].ID != b.ID || all[2].ID != a.ID {
		t.Fatalf("list order wrong: %+v", all)
	}
	limited, err := st.ListAgentTasks(1)
	if err != nil || len(limited) != 1 || limited[0].ID != c.ID {
		t.Fatalf("limit 1 = %+v, %v", limited, err)
	}

	if got, err := st.ActiveAgentTask("s1"); err != nil || got == nil || got.ID != b.ID {
		t.Fatalf("active s1 = %+v, %v", got, err)
	}
	if got, err := st.ActiveAgentTask("s2"); err != nil || got == nil || got.ID != c.ID {
		t.Fatalf("active s2 = %+v, %v", got, err)
	}
	if got, err := st.ActiveAgentTask("missing"); err != nil || got != nil {
		t.Fatalf("active missing = %+v, %v", got, err)
	}

	// 更新为结束状态后不再活跃
	b.Status = "done"
	if _, err := st.UpdateAgentTask(b); err != nil {
		t.Fatal(err)
	}
	if got, err := st.ActiveAgentTask("s1"); err != nil || got != nil {
		t.Fatalf("active s1 after done = %+v, %v", got, err)
	}
}

func TestTimelineAddUpdateSortStatsCascade(t *testing.T) {
	st := openTest(t)
	task, err := st.CreateAgentTask(model.AgentTask{SessionID: "s1", Title: "task"})
	if err != nil {
		t.Fatal(err)
	}

	n1, err := st.AddTaskTimelineNode(model.TaskTimelineNode{
		TaskID: task.ID, Kind: "step", Title: "first",
		ExternalID: sptr("ext-1"), CreatedAt: "2026-01-01T00:00:01.000000+00:00",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n1.ID == "" || n1.Status != "info" || n1.CreatedAt == "" || n1.UpdatedAt == "" {
		t.Fatalf("timeline defaults not applied: %+v", n1)
	}
	n2, err := st.AddTaskTimelineNode(model.TaskTimelineNode{
		TaskID: task.ID, Kind: "step", Title: "second", Status: "running",
		ExternalID: sptr("ext-1"), CreatedAt: "2026-01-01T00:00:02.000000+00:00",
	})
	if err != nil {
		t.Fatal(err)
	}
	n3, err := st.AddTaskTimelineNode(model.TaskTimelineNode{
		TaskID: task.ID, Kind: "note", Title: "third",
		CreatedAt: "2026-01-01T00:00:03.000000+00:00",
	})
	if err != nil {
		t.Fatal(err)
	}

	nodes, err := st.ListTaskTimeline(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 || nodes[0].ID != n1.ID || nodes[1].ID != n2.ID || nodes[2].ID != n3.ID {
		t.Fatalf("timeline order wrong: %+v", nodes)
	}

	// 同 external_id 只更新最新节点
	ok, err := st.UpdateTaskTimelineNodeByExternal(task.ID, "ext-1", "second-updated", "detail", "done")
	if err != nil || !ok {
		t.Fatalf("update by external = %v, %v", ok, err)
	}
	ok, err = st.UpdateTaskTimelineNodeByExternal(task.ID, "nope", "x", "", "done")
	if err != nil || ok {
		t.Fatalf("update by missing external = %v, %v", ok, err)
	}
	nodes, err = st.ListTaskTimeline(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if nodes[0].Title != "first" {
		t.Fatalf("older node modified: %+v", nodes[0])
	}
	if nodes[1].Title != "second-updated" || nodes[1].Detail != "detail" || nodes[1].Status != "done" {
		t.Fatalf("latest node not updated: %+v", nodes[1])
	}

	if err := st.UpdateTaskTimelineNode(n3.ID, "third-updated", "d3", "failed"); err != nil {
		t.Fatal(err)
	}
	nodes, err = st.ListTaskTimeline(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if nodes[2].Title != "third-updated" || nodes[2].Detail != "d3" || nodes[2].Status != "failed" {
		t.Fatalf("update by id failed: %+v", nodes[2])
	}

	got, err := st.GetAgentTask(task.ID)
	if err != nil || got == nil {
		t.Fatalf("get task = %v, %v", got, err)
	}
	if got.NodeCount != 3 || got.LastNodeAt == nil || *got.LastNodeAt == "" {
		t.Fatalf("timeline stats = %d, %v", got.NodeCount, got.LastNodeAt)
	}

	if err := st.DeleteAgentTask(task.ID); err != nil {
		t.Fatal(err)
	}
	left, err := st.ListTaskTimeline(task.ID)
	if err != nil || len(left) != 0 {
		t.Fatalf("cascade delete left %d nodes, err=%v", len(left), err)
	}
}
