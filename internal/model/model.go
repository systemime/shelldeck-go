// Package model 定义跨包共享的数据结构与接口约定。
// JSON 字段名与前端 static/*.js 保持一致（沿用原 Python 版的蛇形命名）。
package model

type Project struct {
	ID         string  `json:"id"`
	Path       string  `json:"path"`
	Name       string  `json:"name"`
	CreatedAt  string  `json:"created_at"`
	Color      *int    `json:"color"`
	RemoteID   *string `json:"remote_id"`
	RemotePath *string `json:"remote_path"`
	Workspace  *string `json:"workspace"`
}

type Session struct {
	ID        string  `json:"id"`
	ProjectID string  `json:"project_id"`
	Cwd       string  `json:"cwd"`
	Shell     string  `json:"shell"`
	Cols      int     `json:"cols"`
	Rows      int     `json:"rows"`
	CreatedAt string  `json:"created_at"`
	Name      *string `json:"name"`
	Nick      string  `json:"nick"`
	Parent    *string `json:"parent"`
}

type Bookmark struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Command   string  `json:"command"`
	ProjectID *string `json:"project_id"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

type Task struct {
	ID                   string  `json:"id"`
	Title                string  `json:"title"`
	Description          *string `json:"description"`
	BoardColumn          string  `json:"board_column"`
	Priority             string  `json:"priority"`
	DueAt                *string `json:"due_at"`
	ReminderAt           *string `json:"reminder_at"`
	ReminderAcknowledged bool    `json:"reminder_acknowledged"`
	Tags                 *string `json:"tags"`
	CreatedAt            string  `json:"created_at"`
	UpdatedAt            string  `json:"updated_at"`
}

type ScheduledJob struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	ProjectID      string  `json:"project_id"`
	Command        string  `json:"command"`
	Cron           string  `json:"cron"`
	Timezone       string  `json:"timezone"`
	Enabled        bool    `json:"enabled"`
	TimeoutSeconds int     `json:"timeout_seconds"`
	NextRunOn      *string `json:"next_run_on"`
	LastRunOn      *string `json:"last_run_on"`
	LastStatus     string  `json:"last_status"`
	LastError      *string `json:"last_error"`
	LastDurationMS *int    `json:"last_duration_ms"`
	TotalRuns      int     `json:"total_runs"`
	SuccessfulRuns int     `json:"successful_runs"`
	FailedRuns     int     `json:"failed_runs"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
}

type JobRun struct {
	ID         string  `json:"id"`
	JobID      string  `json:"job_id"`
	RunAt      string  `json:"run_at"`
	Status     string  `json:"status"`
	ExitCode   *int    `json:"exit_code"`
	Output     *string `json:"output"`
	Error      *string `json:"error"`
	DurationMS *int    `json:"duration_ms"`
	CreatedAt  string  `json:"created_at"`
}

type Scratch struct {
	ID        string `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type HistoryEntry struct {
	ID         int64   `json:"id"`
	SessionID  *string `json:"session_id"`
	ProjectID  *string `json:"project_id"`
	Cwd        *string `json:"cwd"`
	Command    string  `json:"command"`
	ExitCode   *int    `json:"exit_code"`
	DurationMS *int64  `json:"duration_ms"`
	StartedAt  string  `json:"started_at"`
}

type Remote struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Kind       string  `json:"kind"`
	Host       string  `json:"host"`
	User       string  `json:"user"`
	Port       *int    `json:"port"`
	Identity   string  `json:"identity"`
	ProjectID  *string `json:"project_id"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
}

type AuthSession struct {
	TokenHash string  `json:"token_hash"`
	CreatedAt float64 `json:"created_at"`
	LastSeen  float64 `json:"last_seen"`
	Client    *string `json:"client"`
	Via       *string `json:"via"`
	Kind      *string `json:"kind"`
}

type Handoff struct {
	ID        string  `json:"id"`
	ProjectID string  `json:"project_id"`
	FromSid   *string `json:"from_sid"`
	FromNick  *string `json:"from_nick"`
	ToSid     *string `json:"to_sid"`
	ToNick    *string `json:"to_nick"`
	Agent     *string `json:"agent"`
	Model     *string `json:"model"`
	Task      string  `json:"task"`
	Status    string  `json:"status"`
	Result    *string `json:"result"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

type AgentSession struct {
	SessionID          string  `json:"session_id"`
	Agent              string  `json:"agent"`
	Source             string  `json:"source"`
	IntegrationVersion *int    `json:"integration_version"`
	NativeSessionID    *string `json:"native_session_id"`
	ResumeArgvJSON     *string `json:"resume_argv_json"`
	MetadataJSON       *string `json:"metadata_json"`
	LastState          string  `json:"last_state"`
	LastSeenAt         string  `json:"last_seen_at"`
	ResumeEnabled      bool    `json:"resume_enabled"`
}
