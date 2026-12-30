package store

import (
	"shelldeck/internal/model"
)

func (s *Store) ListChildAgentTasks(parentID string) ([]model.AgentTask, error) {
	rows, err := s.db.Query(agentTaskSelect+` WHERE t.parent_task_id = ? ORDER BY t.created_at ASC`, parentID)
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

func (s *Store) AddNoteTodoLink(noteID, itemKey, text, taskID string) (bool, error) {
	id := shortID()
	now := nowISO()
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO note_todo_links (id, note_id, item_key, text, task_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, noteID, itemKey, text, taskID, now,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ListNoteTodoLinks(noteID string) ([]model.NoteTodoLink, error) {
	rows, err := s.db.Query(
		`SELECT id, note_id, item_key, text, task_id, created_at FROM note_todo_links WHERE note_id = ? ORDER BY created_at ASC, id ASC`,
		noteID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.NoteTodoLink{}
	for rows.Next() {
		var l model.NoteTodoLink
		if err := rows.Scan(&l.ID, &l.NoteID, &l.ItemKey, &l.Text, &l.TaskID, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
