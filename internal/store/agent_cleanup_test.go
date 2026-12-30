package store

import (
	"testing"

	"shelldeck/internal/model"
)

func TestDeleteAgentTaskCascadesChildrenAndNoteLinks(t *testing.T) {
	st := openTest(t)
	parent, err := st.CreateAgentTask(model.AgentTask{SessionID: "s1", Title: "parent", Origin: "note"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.CreateAgentTask(model.AgentTask{SessionID: "s1", ParentTaskID: &parent.ID, Title: "child", Origin: "subtask"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.AddNoteTodoLink("n1", "k1", "todo", parent.ID); err != nil || !ok {
		t.Fatalf("link: %v %v", ok, err)
	}
	if _, err := st.AddTaskTimelineNode(model.TaskTimelineNode{TaskID: parent.ID, Kind: "goal", Title: "g"}); err != nil {
		t.Fatal(err)
	}
	if counts, err := st.AgentTaskChildCounts(); err != nil || counts[parent.ID] != 1 {
		t.Fatalf("counts: %v %v", counts, err)
	}
	if err := st.DeleteAgentTask(parent.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{parent.ID, child.ID} {
		if got, err := st.GetAgentTask(id); err != nil || got != nil {
			t.Fatalf("task %s still exists: %v %v", id, got, err)
		}
	}
	if links, err := st.ListNoteTodoLinks("n1"); err != nil || len(links) != 0 {
		t.Fatalf("links left: %v %v", links, err)
	}
	if nodes, err := st.ListTaskTimeline(parent.ID); err != nil || len(nodes) != 0 {
		t.Fatalf("nodes left: %v %v", nodes, err)
	}
}
