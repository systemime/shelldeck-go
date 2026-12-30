package store

import (
	"database/sql"

	"shelldeck/internal/model"
)

const agentTaskSelect = `SELECT t.id, t.project_id, t.session_id, t.agent, t.agent_session_id, t.title, t.goal, t.status,
	t.note, t.current_activity, t.cwd, t.created_at, t.updated_at, t.started_at, t.finished_at,
	t.parent_task_id, t.origin, t.note_id, t.note_key, t.forked_from_task_id, t.forked_from_node_id, t.fork_kind,
	(SELECT COUNT(*) FROM task_timeline n WHERE n.task_id = t.id),
	(SELECT MAX(n.updated_at) FROM task_timeline n WHERE n.task_id = t.id)
	FROM agent_tasks t`

func scanAgentTask(sc rowScanner) (model.AgentTask, error) {
	var t model.AgentTask
	var pid, asid, cwd, started, finished, lastNode sql.NullString
	var parent, noteID, noteKey, forkTask, forkNode, forkKind sql.NullString
	var count sql.NullInt64
	err := sc.Scan(&t.ID, &pid, &t.SessionID, &t.Agent, &asid, &t.Title, &t.Goal, &t.Status,
		&t.Note, &t.CurrentActivity, &cwd, &t.CreatedAt, &t.UpdatedAt, &started, &finished,
		&parent, &t.Origin, &noteID, &noteKey, &forkTask, &forkNode, &forkKind, &count, &lastNode)
	t.ProjectID = nstr(pid)
	t.AgentSessionID = nstr(asid)
	t.Cwd = nstr(cwd)
	t.StartedAt = nstr(started)
	t.FinishedAt = nstr(finished)
	t.ParentTaskID = nstr(parent)
	if t.Origin == "" {
		t.Origin = "hook"
	}
	t.NoteID = nstr(noteID)
	t.NoteKey = nstr(noteKey)
	t.ForkedFromTaskID = nstr(forkTask)
	t.ForkedFromNodeID = nstr(forkNode)
	t.ForkKind = forkKind.String
	t.NodeCount = int(count.Int64)
	t.LastNodeAt = nstr(lastNode)
	return t, err
}

// CreateAgentTask 新建 Agent 任务。
// 写入 agent_tasks 表。
func (s *Store) CreateAgentTask(t model.AgentTask) (model.AgentTask, error) {
	now := nowISO()
	if t.Status == "" {
		t.Status = "working"
	}
	if t.Origin == "" {
		t.Origin = "hook"
	}
	if t.ID == "" {
		t.ID = shortID()
	}
	if t.CreatedAt == "" {
		t.CreatedAt = now
	}
	if t.UpdatedAt == "" {
		t.UpdatedAt = now
	}
	if t.StartedAt == nil {
		t.StartedAt = &now
	}
	_, err := s.db.Exec(insertAgentTaskSQL, t.ID, valStr(t.ProjectID), t.SessionID, t.Agent,
		valStr(t.AgentSessionID), t.Title, t.Goal, t.Status, t.Note, t.CurrentActivity, valStr(t.Cwd),
		t.CreatedAt, t.UpdatedAt, valStr(t.StartedAt), valStr(t.FinishedAt),
		valStr(t.ParentTaskID), t.Origin, valStr(t.NoteID), valStr(t.NoteKey),
		valStr(t.ForkedFromTaskID), valStr(t.ForkedFromNodeID), t.ForkKind)
	if err != nil {
		return model.AgentTask{}, err
	}
	got, err := s.GetAgentTask(t.ID)
	if err != nil {
		return model.AgentTask{}, err
	}
	if got == nil {
		return model.AgentTask{}, sql.ErrNoRows
	}
	return *got, nil
}

// GetAgentTask 按 id 查询 Agent 任务；不存在返回 nil, nil。
func (s *Store) GetAgentTask(id string) (*model.AgentTask, error) {
	row := s.db.QueryRow(agentTaskSelect+` WHERE t.id = ?`, id)
	t, err := scanAgentTask(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// UpdateAgentTask 更新任务字段并刷新 updated_at；不存在返回 sql.ErrNoRows。
func (s *Store) UpdateAgentTask(t model.AgentTask) (model.AgentTask, error) {
	now := nowISO()
	res, err := s.db.Exec(updateAgentTaskSQL, t.Title, t.Goal, t.Status, t.Note,
		t.CurrentActivity, t.Agent, valStr(t.AgentSessionID), valStr(t.FinishedAt),
		t.SessionID, valStr(t.ProjectID), valStr(t.Cwd), now, t.ID)
	if err != nil {
		return model.AgentTask{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return model.AgentTask{}, sql.ErrNoRows
	}
	got, err := s.GetAgentTask(t.ID)
	if err != nil {
		return model.AgentTask{}, err
	}
	if got == nil {
		return model.AgentTask{}, sql.ErrNoRows
	}
	return *got, nil
}

// ActiveAgentTask 返回会话当前进行中或等待中的最新任务；不存在返回 nil, nil。
func (s *Store) ActiveAgentTask(sessionID string) (*model.AgentTask, error) {
	row := s.db.QueryRow(agentTaskSelect+` WHERE t.session_id = ? AND t.status IN ('working','waiting') ORDER BY t.updated_at DESC LIMIT 1`, sessionID)
	t, err := scanAgentTask(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListAgentTasks 按 updated_at 降序返回任务；limit<=0 时默认 500。
func (s *Store) ListAgentTasks(limit int) ([]model.AgentTask, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(agentTaskSelect+` ORDER BY t.updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AgentTask{}
	for rows.Next() {
		t, err := scanAgentTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LatestAgentTask 返回会话最近更新的任务（任意状态）；不存在返回 nil,nil。
func (s *Store) LatestAgentTask(sessionID string) (*model.AgentTask, error) {
	row := s.db.QueryRow(agentTaskSelect+` WHERE t.session_id = ? ORDER BY t.updated_at DESC LIMIT 1`, sessionID)
	t, err := scanAgentTask(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// AgentTaskChildCounts 返回 parent_task_id -> 子任务数量。
func (s *Store) AgentTaskChildCounts() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT parent_task_id, COUNT(*) FROM agent_tasks WHERE parent_task_id IS NOT NULL AND parent_task_id != '' GROUP BY parent_task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var pid string
		var n int
		if err := rows.Scan(&pid, &n); err != nil {
			return nil, err
		}
		out[pid] = n
	}
	return out, rows.Err()
}

// DeleteAgentTask 删除任务及其全部子任务、便签关联；时间线节点随外键级联删除。
func (s *Store) DeleteAgentTask(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(`WITH RECURSIVE sub(id) AS (
		SELECT id FROM agent_tasks WHERE id = ?
		UNION ALL
		SELECT t.id FROM agent_tasks t JOIN sub ON t.parent_task_id = sub.id
	) SELECT id FROM sub`, id)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, tid)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, tid := range ids {
		if _, err := tx.Exec(`DELETE FROM note_todo_links WHERE task_id = ?`, tid); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM agent_tasks WHERE id = ?`, tid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scanTaskTimelineNode(sc rowScanner) (model.TaskTimelineNode, error) {
	var n model.TaskTimelineNode
	var ext, sub, asid sql.NullString
	err := sc.Scan(&n.ID, &n.TaskID, &n.Kind, &n.Title, &n.Detail, &n.Status,
		&ext, &sub, &asid, &n.CreatedAt, &n.UpdatedAt)
	n.ExternalID = nstr(ext)
	n.SubagentID = nstr(sub)
	n.AgentSessionID = nstr(asid)
	return n, err
}

// AddTaskTimelineNode 追加时间线节点，自动生成 id 与时间，默认状态 info。
func (s *Store) AddTaskTimelineNode(n model.TaskTimelineNode) (model.TaskTimelineNode, error) {
	now := nowISO()
	if n.ID == "" {
		n.ID = shortID()
	}
	if n.Status == "" {
		n.Status = "info"
	}
	if n.CreatedAt == "" {
		n.CreatedAt = now
	}
	if n.UpdatedAt == "" {
		n.UpdatedAt = now
	}
	_, err := s.db.Exec(insertTaskTimelineNodeSQL, n.ID, n.TaskID, n.Kind, n.Title, n.Detail,
		n.Status, valStr(n.ExternalID), valStr(n.SubagentID), valStr(n.AgentSessionID),
		n.CreatedAt, n.UpdatedAt)
	if err != nil {
		return model.TaskTimelineNode{}, err
	}
	return n, nil
}

// UpdateTaskTimelineNodeByExternal 更新该任务下匹配 external_id 的最新节点；未命中返回 false。
func (s *Store) UpdateTaskTimelineNodeByExternal(taskID, externalID, title, detail, status string) (bool, error) {
	res, err := s.db.Exec(updateTaskTimelineNodeByExternalSQL, title, detail, status, nowISO(), taskID, externalID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// UpdateTaskTimelineNode 按节点 id 更新内容。
func (s *Store) UpdateTaskTimelineNode(id, title, detail, status string) error {
	_, err := s.db.Exec(updateTaskTimelineNodeSQL, title, detail, status, nowISO(), id)
	return err
}

// ListTaskTimeline 按创建时间升序返回任务的时间线节点。
func (s *Store) ListTaskTimeline(taskID string) ([]model.TaskTimelineNode, error) {
	rows, err := s.db.Query(`SELECT id, task_id, kind, title, detail, status, external_id, subagent_id, agent_session_id, created_at, updated_at
		FROM task_timeline WHERE task_id = ? ORDER BY created_at ASC, id ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.TaskTimelineNode{}
	for rows.Next() {
		n, err := scanTaskTimelineNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
