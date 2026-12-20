package server

import (
	"bytes"
	"context"
	"log"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"shelldeck/internal/model"
)

// cronScheduler 负责定时任务与任务提醒的调度与执行。
type cronScheduler struct {
	s        *Server
	c        *cron.Cron
	parser   cron.Parser
	mu       sync.Mutex
	entries  map[string]cron.EntryID
	reminded map[string]bool
	running  map[string]bool
	stopCh   chan struct{}
}

func newCronScheduler(s *Server) *cronScheduler {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	return &cronScheduler{
		s:        s,
		c:        cron.New(cron.WithParser(parser), cron.WithChain(cron.SkipIfStillRunning(cron.DefaultLogger))),
		parser:   parser,
		entries:  map[string]cron.EntryID{},
		reminded: map[string]bool{},
		running:  map[string]bool{},
		stopCh:   make(chan struct{}),
	}
}

// parseCron 解析 cron 表达式与时区。
func (c *cronScheduler) parseCron(expr, tz string) (cron.Schedule, error) {
	if tz == "" {
		tz = "UTC"
	}
	spec := "CRON_TZ=" + tz + " " + expr
	return c.parser.Parse(spec)
}

// validateCron 校验表达式是否合法。
func (c *cronScheduler) validateCron(expr, tz string) error {
	_, err := c.parseCron(expr, tz)
	return err
}

func (c *cronScheduler) Start() {
	if jobs, err := c.s.Store.ListJobs(); err == nil {
		for _, j := range jobs {
			if j.Enabled {
				_ = c.sync(j)
			}
		}
	}
	c.c.Start()
	go c.reminderLoop()
}

func (c *cronScheduler) stop() {
	close(c.stopCh)
	ctx := c.c.Stop()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
}

func (c *cronScheduler) reminderLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			c.checkReminders()
		}
	}
}

func (c *cronScheduler) checkReminders() {
	tasks, err := c.s.Store.DueTaskAlarms()
	if err != nil {
		return
	}
	for _, t := range tasks {
		c.mu.Lock()
		seen := c.reminded[t.ID]
		if !seen {
			c.reminded[t.ID] = true
		}
		c.mu.Unlock()
		if !seen {
			c.s.broadcast(map[string]any{"type": "alarm", "task": taskJSON(t)})
		}
	}
}

func (c *cronScheduler) sync(job model.ScheduledJob) error {
	c.remove(job.ID)
	if !job.Enabled {
		return nil
	}
	sched, err := c.parseCron(job.Cron, job.Timezone)
	if err != nil {
		return err
	}
	id := job.ID
	entryID, err := c.c.AddFunc("CRON_TZ="+tzOrUTC(job.Timezone)+" "+job.Cron, func() {
		c.runJob(id)
	})
	if err != nil {
		// 兜底：直接用已解析的调度器添加
		entryID = c.c.Schedule(sched, cron.FuncJob(func() { c.runJob(id) }))
	}
	c.mu.Lock()
	c.entries[job.ID] = entryID
	c.mu.Unlock()
	if next := sched.Next(time.Now()); !next.IsZero() {
		_ = c.s.Store.SetJobNextRun(job.ID, next.UTC().Format(time.RFC3339))
	}
	return nil
}

func tzOrUTC(tz string) string {
	if strings.TrimSpace(tz) == "" {
		return "UTC"
	}
	return tz
}

func (c *cronScheduler) remove(jobID string) {
	c.mu.Lock()
	id, exists := c.entries[jobID]
	if exists {
		delete(c.entries, jobID)
	}
	c.mu.Unlock()
	if exists {
		c.c.Remove(id)
	}
}

func (c *cronScheduler) runNow(jobID string) {
	go c.runJob(jobID)
}

// limitedBuffer 在固定容量内收集命令输出，超出部分丢弃并标记截断，避免长任务输出导致 OOM。
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < b.limit {
		remain := b.limit - b.buf.Len()
		if len(p) > remain {
			b.buf.Write(p[:remain])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	if b.truncated {
		s += "\n...(输出过大，已截断)"
	}
	return s
}

func (c *cronScheduler) runJob(jobID string) {
	// 同一任务同一时间只允许一个实例运行（包括手动 runNow 与 cron 触发）
	c.mu.Lock()
	if c.running[jobID] {
		c.mu.Unlock()
		return
	}
	c.running[jobID] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.running, jobID)
		c.mu.Unlock()
	}()
	job, err := c.s.Store.GetJob(jobID)
	if err != nil || job == nil {
		return
	}
	proj, _ := c.s.Store.GetProject(job.ProjectID)
	cwd := ""
	if proj != nil {
		cwd = proj.Path
	}
	timeout := job.TimeoutSeconds
	if timeout <= 0 {
		timeout = 60
	}
	if timeout > 3600 {
		timeout = 3600
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", job.Command)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", job.Command)
	}
	if cwd != "" {
		cmd.Dir = cwd
	}
	buf := &limitedBuffer{limit: 60 * 1024}
	cmd.Stdout = buf
	cmd.Stderr = buf
	runErr := cmd.Run()
	dur := time.Since(started).Milliseconds()
	status := "success"
	var exitCode *int
	var errText *string
	if runErr != nil {
		status = "failed"
		if ee, okk := runErr.(*exec.ExitError); okk {
			code := ee.ExitCode()
			exitCode = &code
		}
		msg := runErr.Error()
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		errText = &msg
	} else {
		zero := 0
		exitCode = &zero
	}
	output := buf.String()
	if len(output) > 64*1024 {
		output = output[:64*1024]
	}
	_, _ = c.s.Store.RecordJobRun(job.ID, time.Now().UTC().Format(time.RFC3339), status, exitCode, &output, errText, dur)
	if next, err := c.parseCron(job.Cron, job.Timezone); err == nil {
		if !job.Enabled {
			_ = c.s.Store.SetJobNextRun(job.ID, "")
		} else if nt := next.Next(time.Now()); !nt.IsZero() {
			_ = c.s.Store.SetJobNextRun(job.ID, nt.UTC().Format(time.RFC3339))
		}
	}
	log.Printf("定时任务 %s 执行完成：%s（%dms）", job.Name, status, dur)
}
