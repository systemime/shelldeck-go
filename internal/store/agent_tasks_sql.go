package store

import (
	"fmt"
	"strings"
)

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

var insertAgentTaskSQL = fmt.Sprintf(`INSERT INTO agent_tasks
	(id, project_id, session_id, agent, agent_session_id, title, goal, status, note, current_activity, cwd, created_at, updated_at, started_at, finished_at,
	parent_task_id, origin, note_id, note_key, forked_from_task_id, forked_from_node_id, fork_kind)
	VALUES (%s)`, placeholders(22))

const updateAgentTaskSQL = `UPDATE agent_tasks SET title = ?, goal = ?, status = ?, note = ?, current_activity = ?, agent = ?, agent_session_id = ?, finished_at = ?, session_id = ?, project_id = ?, cwd = ?, updated_at = ? WHERE id = ?`

const insertTaskTimelineNodeSQL = `INSERT INTO task_timeline
	(id, task_id, kind, title, detail, status, external_id, subagent_id, agent_session_id, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

const updateTaskTimelineNodeByExternalSQL = `UPDATE task_timeline SET title = ?, detail = ?, status = ?, updated_at = ?
	WHERE id = (
		SELECT id FROM task_timeline
		WHERE task_id = ? AND external_id = ?
		ORDER BY updated_at DESC, created_at DESC, id DESC LIMIT 1
	)`

const updateTaskTimelineNodeSQL = `UPDATE task_timeline SET title = ?, detail = ?, status = ?, updated_at = ? WHERE id = ?`
