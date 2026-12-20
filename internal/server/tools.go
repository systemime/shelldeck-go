package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"shelldeck/internal/model"
)

func taskJSON(t model.Task) map[string]any {
	desc := ""
	if t.Description != nil {
		desc = *t.Description
	}
	tags := ""
	if t.Tags != nil {
		tags = *t.Tags
	}
	return map[string]any{
		"id": t.ID, "title": t.Title, "description": desc, "column": t.BoardColumn,
		"priority": t.Priority, "due_at": t.DueAt, "reminder_at": t.ReminderAt,
		"reminder_acknowledged": t.ReminderAcknowledged, "tags": tags,
		"created_at": t.CreatedAt, "updated_at": t.UpdatedAt,
	}
}

func jobJSON(j model.ScheduledJob) map[string]any {
	return map[string]any{
		"id": j.ID, "name": j.Name, "project_id": j.ProjectID, "command": j.Command,
		"cron": j.Cron, "timezone": j.Timezone, "enabled": j.Enabled, "timeout_seconds": j.TimeoutSeconds,
		"next_run_on": j.NextRunOn, "last_run_on": j.LastRunOn, "last_status": j.LastStatus,
		"last_error": j.LastError, "last_duration_ms": j.LastDurationMS,
		"total_runs": j.TotalRuns, "successful_runs": j.SuccessfulRuns, "failed_runs": j.FailedRuns,
		"created_at": j.CreatedAt, "updated_at": j.UpdatedAt,
	}
}

func toUTC(v any) *string {
	if v == nil {
		return nil
	}
	iso := strings.TrimSpace(fmt.Sprintf("%v", v))
	if iso == "" {
		return nil
	}
	layouts := []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, iso, time.Local); err == nil {
			u := t.UTC().Format(time.RFC3339Nano)
			return &u
		}
	}
	// 无法解析的日期直接丢弃，避免原样回传任意字符串到前端
	return nil
}

func (s *Server) taskRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks/alarms", func(w http.ResponseWriter, r *http.Request) {
		tasks, _ := s.Store.DueTaskAlarms()
		out := make([]map[string]any, 0, len(tasks))
		for _, t := range tasks {
			out = append(out, taskJSON(t))
		}
		ok(w, map[string]any{"alarms": out})
	})
	mux.HandleFunc("GET /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		tasks, err := s.Store.ListTasks()
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		out := make([]map[string]any, 0, len(tasks))
		for _, t := range tasks {
			out = append(out, taskJSON(t))
		}
		ok(w, map[string]any{"tasks": out})
	})
	mux.HandleFunc("POST /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		m := readJSON(r)
		title := strings.TrimSpace(str(m, "title"))
		if title == "" {
			fail(w, "title_required")
			return
		}
		column := strings.TrimSpace(str(m, "column"))
		if column == "" {
			column = "backlog"
		}
		priority := strings.TrimSpace(str(m, "priority"))
		if priority == "" {
			priority = "medium"
		}
		desc := strings.TrimSpace(str(m, "description"))
		tags := strings.TrimSpace(str(m, "tags"))
		t, err := s.Store.AddTask(title, desc, column, priority, toUTC(m["due_at"]), toUTC(m["reminder_at"]), &tags)
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		ok(w, taskJSON(t))
	})
	mux.HandleFunc("GET /api/tasks/{task_id}", func(w http.ResponseWriter, r *http.Request) {
		t, err := s.Store.GetTask(r.PathValue("task_id"))
		if err != nil || t == nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		ok(w, taskJSON(*t))
	})
	mux.HandleFunc("PUT /api/tasks/{task_id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("task_id")
		t, err := s.Store.GetTask(id)
		if err != nil || t == nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		m := readJSON(r)
		if v, has := m["title"]; has && v != nil {
			t.Title = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
		if v, has := m["description"]; has && v != nil {
			d := strings.TrimSpace(fmt.Sprintf("%v", v))
			t.Description = &d
		}
		if v, has := m["column"]; has && v != nil {
			t.BoardColumn = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
		if v, has := m["priority"]; has && v != nil {
			t.Priority = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
		if _, has := m["due_at"]; has {
			t.DueAt = toUTC(m["due_at"])
		}
		if _, has := m["reminder_at"]; has {
			t.ReminderAt = toUTC(m["reminder_at"])
		}
		if v, has := m["reminder_acknowledged"]; has {
			if b, okk := v.(bool); okk {
				t.ReminderAcknowledged = b
			}
		}
		if v, has := m["tags"]; has && v != nil {
			tags := strings.TrimSpace(fmt.Sprintf("%v", v))
			t.Tags = &tags
		}
		updated, err := s.Store.UpdateTask(*t)
		if err != nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		ok(w, taskJSON(updated))
	})
	mux.HandleFunc("POST /api/tasks/{task_id}/move", func(w http.ResponseWriter, r *http.Request) {
		column := strings.TrimSpace(str(readJSON(r), "column"))
		if column == "" {
			fail(w, "column_required")
			return
		}
		t, err := s.Store.MoveTask(r.PathValue("task_id"), column)
		if err != nil || t == nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		ok(w, taskJSON(*t))
	})
	mux.HandleFunc("POST /api/tasks/{task_id}/ack", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("task_id")
		if err := s.Store.AckTask(id); err != nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		t, _ := s.Store.GetTask(id)
		if t == nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		ok(w, taskJSON(*t))
	})
	mux.HandleFunc("POST /api/tasks/{task_id}/snooze", func(w http.ResponseWriter, r *http.Request) {
		minutes := intVal(readJSON(r), "minutes", 15)
		if minutes <= 0 {
			minutes = 15
		}
		t, err := s.Store.SnoozeTask(r.PathValue("task_id"), minutes)
		if err != nil || t == nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		ok(w, taskJSON(*t))
	})
	mux.HandleFunc("DELETE /api/tasks/{task_id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("task_id")
		if _, err := s.Store.GetTask(id); err != nil {
			fail(w, "task_not_found", http.StatusNotFound)
			return
		}
		_ = s.Store.DeleteTask(id)
		ok(w, map[string]any{"status": "ok"})
	})
}

func (s *Server) gearRoutes(mux *http.ServeMux) {
	// 调度任务
	mux.HandleFunc("GET /api/schedule/jobs", func(w http.ResponseWriter, r *http.Request) {
		jobs, err := s.Store.ListJobs()
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		out := make([]map[string]any, 0, len(jobs))
		for _, j := range jobs {
			out = append(out, jobJSON(j))
		}
		ok(w, map[string]any{"jobs": out})
	})
	mux.HandleFunc("POST /api/schedule/jobs", func(w http.ResponseWriter, r *http.Request) {
		m := readJSON(r)
		name := strings.TrimSpace(str(m, "name"))
		projectID := str(m, "project_id")
		command := strings.TrimSpace(str(m, "command"))
		expr := strings.TrimSpace(str(m, "cron"))
		tz := strings.TrimSpace(str(m, "timezone"))
		if tz == "" {
			tz = "UTC"
		}
		if name == "" || command == "" || expr == "" {
			fail(w, "name_command_cron_required")
			return
		}
		if p, err := s.Store.GetProject(projectID); err != nil || p == nil {
			fail(w, "project_not_found", http.StatusNotFound)
			return
		}
		if err := s.cron.validateCron(expr, tz); err != nil {
			fail(w, "invalid_cron:"+err.Error())
			return
		}
		timeout := intVal(m, "timeout_seconds", 60)
		if timeout <= 0 {
			timeout = 60
		}
		sched, _ := s.cron.parseCron(expr, tz)
		nextStr := ""
		if nt := sched.Next(time.Now()); !nt.IsZero() {
			nextStr = nt.UTC().Format(time.RFC3339)
		}
		job, err := s.Store.AddJob(model.ScheduledJob{
			Name: name, ProjectID: projectID, Command: command, Cron: expr, Timezone: tz,
			Enabled: boolVal(m, "enabled", true), TimeoutSeconds: timeout, NextRunOn: &nextStr,
		})
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		_ = s.cron.sync(job)
		if fresh, _ := s.Store.GetJob(job.ID); fresh != nil {
			job = *fresh
		}
		ok(w, jobJSON(job))
	})
	mux.HandleFunc("GET /api/schedule/jobs/{job_id}", func(w http.ResponseWriter, r *http.Request) {
		job, err := s.Store.GetJob(r.PathValue("job_id"))
		if err != nil || job == nil {
			fail(w, "job_not_found", http.StatusNotFound)
			return
		}
		ok(w, jobJSON(*job))
	})
	mux.HandleFunc("PUT /api/schedule/jobs/{job_id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		job, err := s.Store.GetJob(id)
		if err != nil || job == nil {
			fail(w, "job_not_found", http.StatusNotFound)
			return
		}
		m := readJSON(r)
		if v, has := m["name"]; has && v != nil {
			job.Name = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
		if v, has := m["project_id"]; has && v != nil {
			pid := fmt.Sprintf("%v", v)
			if p, err := s.Store.GetProject(pid); err != nil || p == nil {
				fail(w, "project_not_found", http.StatusNotFound)
				return
			}
			job.ProjectID = pid
		}
		if v, has := m["command"]; has && v != nil {
			job.Command = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
		if v, has := m["cron"]; has && v != nil {
			job.Cron = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
		if v, has := m["timezone"]; has && v != nil {
			job.Timezone = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
		if v, has := m["enabled"]; has {
			if b, okk := v.(bool); okk {
				job.Enabled = b
			}
		}
		if v, has := m["timeout_seconds"]; has && v != nil {
			if n, okk := v.(float64); okk && int(n) > 0 {
				job.TimeoutSeconds = int(n)
			}
		}
		if err := s.cron.validateCron(job.Cron, job.Timezone); err != nil {
			fail(w, "invalid_cron:"+err.Error())
			return
		}
		updated, err := s.Store.UpdateJob(id, *job)
		if err != nil {
			fail(w, "job_not_found", http.StatusNotFound)
			return
		}
		_ = s.cron.sync(updated)
		if fresh, _ := s.Store.GetJob(id); fresh != nil {
			updated = *fresh
		}
		ok(w, jobJSON(updated))
	})
	mux.HandleFunc("DELETE /api/schedule/jobs/{job_id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		if _, err := s.Store.GetJob(id); err != nil {
			fail(w, "job_not_found", http.StatusNotFound)
			return
		}
		s.cron.remove(id)
		_ = s.Store.DeleteJob(id)
		ok(w, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("POST /api/schedule/jobs/{job_id}/run", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		if _, err := s.Store.GetJob(id); err != nil {
			fail(w, "job_not_found", http.StatusNotFound)
			return
		}
		s.cron.runNow(id)
		ok(w, map[string]any{"status": "queued", "job_id": id})
	})
	mux.HandleFunc("POST /api/schedule/jobs/{job_id}/toggle", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		job, err := s.Store.GetJob(id)
		if err != nil || job == nil {
			fail(w, "job_not_found", http.StatusNotFound)
			return
		}
		_ = s.Store.SetJobEnabled(id, !job.Enabled)
		if fresh, _ := s.Store.GetJob(id); fresh != nil {
			_ = s.cron.sync(*fresh)
			ok(w, jobJSON(*fresh))
			return
		}
		fail(w, "job_not_found", http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/schedule/jobs/{job_id}/runs", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		if _, err := s.Store.GetJob(id); err != nil {
			fail(w, "job_not_found", http.StatusNotFound)
			return
		}
		limit := 50
		if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
			limit = l
		}
		runs, err := s.Store.ListJobRuns(id, limit)
		if err != nil {
			fail(w, "internal_error", http.StatusInternalServerError)
			return
		}
		if runs == nil {
			runs = []model.JobRun{}
		}
		ok(w, map[string]any{"runs": runs})
	})

	// 系统与终端资源统计（含 GPU）
	mux.HandleFunc("GET /api/stats", func(w http.ResponseWriter, r *http.Request) {
		ok(w, s.Stats.Collect(s.shellPIDs()))
	})
	mux.HandleFunc("GET /api/sessions/{session_id}/processes", func(w http.ResponseWriter, r *http.Request) {
		sess := s.Manager.Get(r.PathValue("session_id"))
		if sess == nil || !sess.Alive() || sess.PID() == 0 {
			fail(w, "not_running", http.StatusConflict)
			return
		}
		pid := sess.PID()
		ok(w, map[string]any{"shell_pid": pid, "processes": s.Stats.Processes(pid)})
	})
	mux.HandleFunc("POST /api/sessions/{session_id}/processes/{pid}/end", func(w http.ResponseWriter, r *http.Request) {
		sess := s.Manager.Get(r.PathValue("session_id"))
		if sess == nil || !sess.Alive() || sess.PID() == 0 {
			fail(w, "not_running", http.StatusConflict)
			return
		}
		pid, err := strconv.Atoi(r.PathValue("pid"))
		if err != nil || pid <= 0 {
			fail(w, "not_in_terminal", http.StatusNotFound)
			return
		}
		m := readJSON(r)
		result := s.Stats.End(sess.PID(), pid, boolVal(m, "force", false))
		if result == "not_in_terminal" || result == "gone" {
			fail(w, result, http.StatusNotFound)
			return
		}
		ok(w, map[string]any{"status": result})
	})
}

func (s *Server) shellPIDs() map[string]int {
	out := map[string]int{}
	for _, id := range s.Manager.ListAlive() {
		if sess := s.Manager.Get(id); sess != nil && sess.PID() > 0 {
			out[id] = sess.PID()
		}
	}
	return out
}
