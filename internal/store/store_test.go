package store

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"shelldeck/internal/model"
)

func sptr(s string) *string { return &s }
func iptr(i int) *int       { return &i }
func i64ptr(i int64) *int64 { return &i }

func openTest(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

var timeRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}\+00:00$`)

func TestSettings(t *testing.T) {
	st := openTest(t)
	if got := st.GetSetting("missing", "def"); got != "def" {
		t.Fatalf("default = %q", got)
	}
	if err := st.SetSetting("k", "v1"); err != nil {
		t.Fatal(err)
	}
	if got := st.GetSetting("k", "def"); got != "v1" {
		t.Fatalf("got %q", got)
	}
	if err := st.SetSetting("k", "v2"); err != nil {
		t.Fatal(err)
	}
	if got := st.GetSetting("k", ""); got != "v2" {
		t.Fatalf("upsert got %q", got)
	}
	if err := st.DeleteSetting("k"); err != nil {
		t.Fatal(err)
	}
	if got := st.GetSetting("k", "def"); got != "def" {
		t.Fatalf("after delete got %q", got)
	}
}

func TestProjects(t *testing.T) {
	st := openTest(t)
	dir := t.TempDir()
	p, err := st.EnsureProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == "" || len(p.ID) != 8 || p.Path != filepath.Clean(dir) {
		t.Fatalf("unexpected project: %+v", p)
	}
	if p.Color == nil || *p.Color != 0 {
		t.Fatalf("first color = %v", p.Color)
	}
	if !timeRE.MatchString(p.CreatedAt) {
		t.Fatalf("bad time %q", p.CreatedAt)
	}
	same, err := st.EnsureProject(dir)
	if err != nil || same.ID != p.ID {
		t.Fatalf("EnsureProject existing: %+v err=%v", same, err)
	}
	seen := map[int]bool{*p.Color: true}
	for i := 1; i < projectColors; i++ {
		q, err := st.EnsureProject(filepath.Join(dir, "sub", string(rune('a'+i))))
		if err != nil {
			t.Fatal(err)
		}
		if q.Color == nil || seen[*q.Color] {
			t.Fatalf("color not distinct: %v", q.Color)
		}
		seen[*q.Color] = true
	}
	if len(seen) != projectColors {
		t.Fatalf("colors = %v", seen)
	}
	rp, err := st.EnsureRemoteProject("r1", "/srv/app/", "")
	if err != nil {
		t.Fatal(err)
	}
	if rp.Name != "app" || rp.Path != "ssh://r1//srv/app/" {
		t.Fatalf("remote project: %+v", rp)
	}
	if err := st.SetProjectName(p.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectWorkspace(p.ID, sptr("work")); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectColor(p.ID, 5); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetProject(p.ID)
	if got.Name != "renamed" || got.Workspace == nil || *got.Workspace != "work" || *got.Color != 5 {
		t.Fatalf("updated project: %+v", got)
	}
	if err := st.SetProjectWorkspace(p.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetProject(p.ID)
	if got.Workspace != nil {
		t.Fatalf("workspace not cleared: %v", *got.Workspace)
	}
	all, err := st.ListProjects()
	if err != nil || len(all) != projectColors+1 {
		t.Fatalf("list = %d, err=%v", len(all), err)
	}
	if err := st.DeleteRemoteProjects("r1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetProject(rp.ID); got != nil {
		t.Fatalf("remote project not deleted")
	}
}

func TestSessions(t *testing.T) {
	st := openTest(t)
	p, _ := st.EnsureProject(t.TempDir())
	s1, err := st.AddSession(p.ID, "", "pwsh", sptr("main"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if s1.Cwd != "." || s1.Cols != 120 || s1.Rows != 24 || s1.Nick == "" {
		t.Fatalf("session defaults: %+v", s1)
	}
	s2, err := st.AddSession(p.ID, "/tmp", "bash", nil, &s1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Nick == s1.Nick {
		t.Fatalf("duplicate nick %q", s1.Nick)
	}
	list, err := st.ListSessions(p.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v err=%v", list, err)
	}
	all, err := st.ListSessions("")
	if err != nil || len(all) != 2 {
		t.Fatalf("all: %v err=%v", all, err)
	}
	if err := st.UpdateSessionName(s1.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateSessionCwd(s1.ID, "/work"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateSessionSize(s1.ID, 200, 50); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateSessionShell(s1.ID, "cmd"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetSession(s1.ID)
	if got == nil || got.Name == nil || *got.Name != "renamed" || got.Cwd != "/work" ||
		got.Cols != 200 || got.Rows != 50 || got.Shell != "cmd" {
		t.Fatalf("updated session: %+v", got)
	}
	if missing, err := st.GetSession("nope"); err != nil || missing != nil {
		t.Fatalf("missing: %+v %v", missing, err)
	}
	if err := st.DeleteSession(s2.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetSession(s2.ID); got != nil {
		t.Fatalf("session not deleted")
	}
	if err := st.DeleteProject(p.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetSession(s1.ID); got != nil {
		t.Fatalf("project delete left session")
	}
}

func TestBookmarksTasksScratch(t *testing.T) {
	st := openTest(t)
	p, _ := st.EnsureProject(t.TempDir())
	b, err := st.AddBookmark("ls", "ls -la", &p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b.ProjectID == nil || *b.ProjectID != p.ID {
		t.Fatalf("bookmark: %+v", b)
	}
	if list, _ := st.ListBookmarks(p.ID); len(list) != 1 {
		t.Fatalf("bookmarks filter: %v", list)
	}
	if list, _ := st.ListBookmarks(""); len(list) != 1 {
		t.Fatalf("bookmarks all: %v", list)
	}
	upd, err := st.UpdateBookmark(b.ID, "list", "ls")
	if err != nil || upd == nil || upd.Name != "list" || upd.ProjectID == nil || *upd.ProjectID != p.ID {
		t.Fatalf("bookmark update: %+v err=%v", upd, err)
	}
	if miss, err := st.UpdateBookmark("nope", "x", "y"); err != nil || miss != nil {
		t.Fatalf("bookmark missing update: %v %v", miss, err)
	}
	if err := st.DeleteBookmark(b.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListBookmarks(""); len(list) != 0 {
		t.Fatalf("bookmark not deleted")
	}
	past := time.Now().UTC().Add(-time.Minute).Format(timeLayout)
	tk, err := st.AddTask("write tests", "desc", "", "", nil, &past, sptr("go"))
	if err != nil {
		t.Fatal(err)
	}
	if tk.BoardColumn != "backlog" || tk.Priority != "medium" || tk.DueAt != nil || tk.Tags == nil || *tk.Tags != "go" {
		t.Fatalf("task defaults: %+v", tk)
	}
	alarms, err := st.DueTaskAlarms()
	if err != nil || len(alarms) != 1 || alarms[0].ID != tk.ID {
		t.Fatalf("alarms: %+v err=%v", alarms, err)
	}
	if _, err := st.MoveTask(tk.ID, "doing"); err != nil {
		t.Fatal(err)
	}
	snoozed, err := st.SnoozeTask(tk.ID, 15)
	if err != nil || snoozed == nil || snoozed.ReminderAt == nil {
		t.Fatalf("snooze: %+v err=%v", snoozed, err)
	}
	parsed, err := time.Parse(timeLayout, *snoozed.ReminderAt)
	if err != nil || time.Until(parsed) < 10*time.Minute {
		t.Fatalf("snoozed time %v err=%v", snoozed.ReminderAt, err)
	}
	if err := st.AckTask(tk.ID); err != nil {
		t.Fatal(err)
	}
	acked, _ := st.GetTask(tk.ID)
	if acked.ReminderAt != nil || !acked.ReminderAcknowledged {
		t.Fatalf("ack: %+v", acked)
	}
	if alarms, _ := st.DueTaskAlarms(); len(alarms) != 0 {
		t.Fatalf("alarms after ack: %v", alarms)
	}
	acked.Title = "edited"
	acked.Description = sptr("new desc")
	acked.BoardColumn = "done"
	acked.Priority = "high"
	updated, err := st.UpdateTask(*acked)
	if err != nil || updated.Title != "edited" || updated.Description == nil || *updated.Description != "new desc" || updated.BoardColumn != "done" {
		t.Fatalf("update task: %+v err=%v", updated, err)
	}
	if list, _ := st.ListTasks(); len(list) != 1 {
		t.Fatalf("list tasks: %v", list)
	}
	if moved, err := st.MoveTask("nope", "done"); err != nil || moved != nil {
		t.Fatalf("move missing: %v %v", moved, err)
	}
	if err := st.DeleteTask(tk.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetTask(tk.ID); got != nil {
		t.Fatalf("task not deleted")
	}
	n, err := st.AddScratch("hello")
	if err != nil || n.Body != "hello" || n.ID == "" {
		t.Fatalf("scratch: %+v err=%v", n, err)
	}
	updN, err := st.UpdateScratch(n.ID, "world")
	if err != nil || updN.Body != "world" {
		t.Fatalf("scratch update: %+v err=%v", updN, err)
	}
	if list, _ := st.ListScratch(); len(list) != 1 {
		t.Fatalf("scratch list: %v", list)
	}
	if err := st.DeleteScratch(n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateScratch(n.ID, "x"); err != sql.ErrNoRows {
		t.Fatalf("missing scratch update err=%v", err)
	}
}

func TestJobsCommandsRemotes(t *testing.T) {
	st := openTest(t)
	p, _ := st.EnsureProject(t.TempDir())
	job, err := st.AddJob(model.ScheduledJob{
		Name: "backup", ProjectID: p.ID, Command: "echo hi", Cron: "0 * * * *", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if job.ID == "" || job.Timezone != "UTC" || job.TimeoutSeconds != 60 || job.LastStatus != "never_run" {
		t.Fatalf("job defaults: %+v", job)
	}
	job.Name = "backup2"
	job.TimeoutSeconds = 90
	updJob, err := st.UpdateJob(job.ID, job)
	if err != nil || updJob.Name != "backup2" || updJob.TimeoutSeconds != 90 {
		t.Fatalf("update job: %+v err=%v", updJob, err)
	}
	if err := st.SetJobEnabled(job.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobNextRun(job.ID, "2026-01-01T00:00:00.000000+00:00"); err != nil {
		t.Fatal(err)
	}
	out := "ok"
	run, err := st.RecordJobRun(job.ID, time.Now().UTC().Format(timeLayout), "success", iptr(0), &out, nil, 123)
	if err != nil || run.ID == "" || run.DurationMS == nil || *run.DurationMS != 123 {
		t.Fatalf("record run: %+v err=%v", run, err)
	}
	e := "boom"
	if _, err := st.RecordJobRun(job.ID, time.Now().UTC().Format(timeLayout), "failed", iptr(2), nil, &e, 45); err != nil {
		t.Fatal(err)
	}
	gotJob, _ := st.GetJob(job.ID)
	if gotJob == nil || gotJob.Enabled || gotJob.TotalRuns != 2 || gotJob.SuccessfulRuns != 1 ||
		gotJob.FailedRuns != 1 || gotJob.LastStatus != "failed" || gotJob.LastError == nil ||
		*gotJob.LastError != "boom" || gotJob.LastDurationMS == nil || *gotJob.LastDurationMS != 45 ||
		gotJob.NextRunOn == nil || gotJob.LastRunOn == nil {
		t.Fatalf("job stats: %+v", gotJob)
	}
	runs, err := st.ListJobRuns(job.ID, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs: %+v err=%v", runs, err)
	}
	if jobs, _ := st.ListJobs(); len(jobs) != 1 {
		t.Fatalf("list jobs: %v", jobs)
	}
	if err := st.DeleteJob(job.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetJob(job.ID); got != nil {
		t.Fatalf("job not deleted")
	}
	if runs, _ := st.ListJobRuns(job.ID, 10); len(runs) != 0 {
		t.Fatalf("runs not deleted: %v", runs)
	}
	started := time.Now().UTC().Format(timeLayout)
	cmd, err := st.AddCommand("s1", p.ID, "/w", "git status", iptr(0), i64ptr(12), started)
	if err != nil || cmd.ID == 0 || cmd.SessionID == nil || *cmd.SessionID != "s1" {
		t.Fatalf("add command: %+v err=%v", cmd, err)
	}
	dup, err := st.AddCommand("s1", p.ID, "/w", "git status", iptr(0), i64ptr(12), started)
	if err != nil || dup.ID != cmd.ID {
		t.Fatalf("dedup command: %+v err=%v", dup, err)
	}
	if _, err := st.AddCommand("s1", p.ID, "/w", "echo 100%_done", nil, nil, started); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListCommands(p.ID, "s1", "%_", 10)
	if err != nil || len(list) != 1 || list[0].Command != "echo 100%_done" {
		t.Fatalf("search commands: %+v err=%v", list, err)
	}
	if filtered, _ := st.ListCommands("other", "", "", 10); len(filtered) != 0 {
		t.Fatalf("project filter: %v", filtered)
	}
	if err := st.ClearCommands(p.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := st.ListCommands("", "", "", 10); len(all) != 0 {
		t.Fatalf("clear commands: %v", all)
	}
	r, err := st.AddRemote(model.Remote{Name: "box", Kind: "ssh", Host: "h", User: "u", Port: iptr(22)})
	if err != nil || r.ID == "" || r.CreatedAt == "" {
		t.Fatalf("add remote: %+v err=%v", r, err)
	}
	r.Name = "box2"
	ur, err := st.UpdateRemote(r.ID, r)
	if err != nil || ur.Name != "box2" || ur.Port == nil || *ur.Port != 22 {
		t.Fatalf("update remote: %+v err=%v", ur, err)
	}
	if list, _ := st.ListRemotes(); len(list) != 1 {
		t.Fatalf("list remotes: %v", list)
	}
	if err := st.DeleteRemote(r.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetRemote(r.ID); got != nil {
		t.Fatalf("remote not deleted")
	}
}

func TestAuthSessionsHandoffsAgents(t *testing.T) {
	st := openTest(t)
	p, _ := st.EnsureProject(t.TempDir())
	now := float64(time.Now().Unix())
	if err := st.AddAuthSession("h1", now, "browser", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.AddAuthSession("h2", now+1, "phone", "share:x", "remote"); err != nil {
		t.Fatal(err)
	}
	a, err := st.GetAuthSession("h1")
	if err != nil || a == nil || a.Via == nil || *a.Via != "local" || a.Kind == nil || *a.Kind != "browser" {
		t.Fatalf("auth session: %+v err=%v", a, err)
	}
	if err := st.TouchAuthSession("h1", now+5); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListAuthSessions(); len(list) != 2 || list[0].TokenHash != "h1" {
		t.Fatalf("list auth: %+v", list)
	}
	if err := st.DeleteShareAuthSessions(); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListAuthSessions(); len(list) != 1 {
		t.Fatalf("share delete: %+v", list)
	}
	if err := st.AddAuthSession("h3", now, "c", "local", "browser"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteAuthSessions("", "h3"); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListAuthSessions(); len(list) != 1 || list[0].TokenHash != "h3" {
		t.Fatalf("keep delete: %+v", list)
	}
	if err := st.DeleteAuthSessions("", ""); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListAuthSessions(); len(list) != 0 {
		t.Fatalf("delete all: %+v", list)
	}
	h, err := st.AddHandoff(model.Handoff{
		ProjectID: p.ID, FromSid: sptr("a"), ToSid: sptr("b"), Task: "fix it",
		Agent: sptr("claude"),
	})
	if err != nil || len(h.ID) != 7 || h.ID[0] != 'h' || h.Status != "open" {
		t.Fatalf("add handoff: %+v err=%v", h, err)
	}
	if list, _ := st.ListHandoffs(p.ID); len(list) != 1 {
		t.Fatalf("list handoffs: %v", list)
	}
	if list, _ := st.ListHandoffs("other"); len(list) != 0 {
		t.Fatalf("handoff filter: %v", list)
	}
	if err := st.CloseHandoffsForSession("b", "exited"); err != nil {
		t.Fatal(err)
	}
	closed, err := st.UpdateHandoffStatus(h.ID, "done", "fixed")
	if err != nil || closed == nil || closed.Status != "done" || closed.Result == nil || *closed.Result != "fixed" {
		t.Fatalf("update handoff: %+v err=%v", closed, err)
	}
	if got, _ := st.GetHandoff("missing"); got != nil {
		t.Fatalf("missing handoff: %v", got)
	}
	sess, err := st.AddSession(p.ID, ".", "bash", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ag := model.AgentSession{
		SessionID: sess.ID, Agent: "claude", Source: "native:claude",
		IntegrationVersion: iptr(2), NativeSessionID: sptr("abc"),
		ResumeArgvJSON: sptr(`["claude"]`), MetadataJSON: sptr(`{}`),
		LastState: "working", ResumeEnabled: true,
	}
	if err := st.UpsertAgentSession(ag); err != nil {
		t.Fatal(err)
	}
	ag.LastState = "done"
	if err := st.UpsertAgentSession(ag); err != nil {
		t.Fatal(err)
	}
	agents, err := st.ListAgentSessions()
	if err != nil || len(agents) != 1 || agents[0].LastState != "done" ||
		!agents[0].ResumeEnabled || agents[0].IntegrationVersion == nil || *agents[0].IntegrationVersion != 2 {
		t.Fatalf("agent sessions: %+v err=%v", agents, err)
	}
}
