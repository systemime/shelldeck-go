package pty

import (
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"shelldeck/internal/shells"
)

func TestScrollback(t *testing.T) {
	sb := NewScrollback(10)
	for _, chunk := range []string{"abcd", "efgh", "ijkl"} {
		sb.Add(chunk)
	}
	if got := sb.Text(); got != "cdefghijkl" {
		t.Fatalf("滚动缓冲保留尾部错误: %q", got)
	}
	sb.Add(strings.Repeat("x", 25))
	if got := sb.Text(); got != strings.Repeat("x", 10) {
		t.Fatalf("超出上限后应为 10 个 x: %q", got)
	}

	sb = NewScrollback(DefaultScrollback)
	sb.Add("hello from before\r\n")
	sb.SaveSnapshot("rendered screen")
	if got := sb.Persisted(); got != "rendered screen" {
		t.Fatalf("快照新鲜时应返回快照: %q", got)
	}
	sb.Add(strings.Repeat("y", 5000))
	if got := sb.Persisted(); !strings.HasSuffix(got, strings.Repeat("y", 5000)) {
		t.Fatalf("快照过期后应回退到原始输出")
	}
	sb.SetRestored("old\r\n")
	if sb.Restored() != "old\r\n" {
		t.Errorf("Restored() = %q", sb.Restored())
	}
	if got := sb.Persisted(); !strings.HasPrefix(got, "old\r\n") {
		t.Errorf("Persisted 应包含恢复文本: %q", got[:20])
	}
	sb.Reset()
	if sb.Text() != "" || sb.Restored() != "" || sb.Persisted() != "" {
		t.Errorf("Reset 后应清空")
	}
}

func TestScrollbackUnicodeAndDirty(t *testing.T) {
	// 按字节限制但保持 UTF-8 边界：每个汉字 3 字节，上限 6 字节保留最后两个汉字
	sb := NewScrollback(6)
	sb.Add("你好世")
	if got := sb.Text(); got != "好世" {
		t.Fatalf("UTF-8 截断错误: %q", got)
	}
	if !sb.Dirty() {
		t.Fatal("写入后应为 dirty")
	}
	sb.ClearDirty()
	if sb.Dirty() {
		t.Fatal("清除后不应为 dirty")
	}
	sb.Add("界")
	if !sb.Dirty() {
		t.Fatal("再次写入后应为 dirty")
	}
	if got := sb.Text(); got != "世界" {
		t.Fatalf("UTF-8 截断错误: %q", got)
	}
}

func TestCmdRoundTrip(t *testing.T) {
	kind := ""
	if runtime.GOOS == "windows" {
		kind = "cmd"
		if shells.Exe(kind) == "" {
			t.Skip("未找到 cmd")
		}
	} else {
		kind = "sh"
	}

	if runtime.GOOS == "windows" {
		// 父 Agent 变量应在 Spawn 时被过滤
		t.Setenv("CLAUDECODE", "1")
	}
	m := NewManager()
	defer m.KillAll()

	var exitCount atomic.Int32
	outCh := make(chan string, 64)
	exitCh := make(chan string, 4)

	s, err := m.Spawn("test-1", kind, "", t.TempDir(), 80, 24, nil, "")
	if err != nil {
		t.Fatalf("Spawn 失败: %v", err)
	}
	m.SetOutputHandler("test-1", func(sid, data string) {
		select {
		case outCh <- data:
		default:
		}
	})
	m.SetExitHandler("test-1", func(sid string) {
		exitCount.Add(1)
		select {
		case exitCh <- sid:
		default:
		}
	})
	if s.PID() <= 0 {
		t.Fatalf("PID 无效: %d", s.PID())
	}
	if err := s.Resize(100, 30); err != nil {
		t.Fatalf("Resize 失败: %v", err)
	}

	if err := m.Write("test-1", []byte("echo hello\r\n")); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if !waitOutput(outCh, "hello", 10*time.Second) {
		t.Fatalf("未读到 hello 输出；滚动缓冲: %q", s.Scroll.Text())
	}
	if !m.Alive("test-1") || !s.Alive() {
		t.Fatalf("echo 后会话应仍存活")
	}
	if !strings.Contains(s.Scroll.Text(), "hello") {
		t.Errorf("滚动缓冲未记录输出: %q", s.Scroll.Text())
	}

	if runtime.GOOS == "windows" {
		// 确认父 Agent 变量被过滤、TERM_PROGRAM 已注入
		if err := m.Write("test-1", []byte("set\r\necho [%TERM_PROGRAM%]\r\n")); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
		if !waitOutput(outCh, "[shelldeck]", 10*time.Second) {
			t.Fatalf("TERM_PROGRAM 未按预期注入；滚动缓冲: %q", s.Scroll.Text())
		}
		if strings.Contains(strings.ToUpper(s.Scroll.Text()), "CLAUDECODE=") {
			t.Errorf("父 Agent 变量 CLAUDECODE 未被过滤；滚动缓冲: %q", s.Scroll.Text())
		}
	}

	if err := m.Write("test-1", []byte("exit\r\n")); err != nil {
		t.Fatalf("写入 exit 失败: %v", err)
	}
	select {
	case <-exitCh:
	case <-time.After(10 * time.Second):
		t.Fatalf("等待退出超时；滚动缓冲: %q", s.Scroll.Text())
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.Alive("test-1") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if m.Alive("test-1") || s.Alive() {
		t.Errorf("退出后 Alive 应为 false")
	}
	time.Sleep(150 * time.Millisecond)
	if n := exitCount.Load(); n != 1 {
		t.Errorf("OnExit 应只触发一次，实际 %d 次", n)
	}
	if err := m.Write("test-1", []byte("x")); err == nil {
		t.Errorf("退出后写入应返回错误")
	}

	if err := m.Close("test-1"); err != nil {
		t.Errorf("Close 失败: %v", err)
	}
	if m.Get("test-1") != nil {
		t.Errorf("Close 后应移除会话")
	}
}

func waitOutput(ch <-chan string, needle string, timeout time.Duration) bool {
	deadline := time.After(timeout)
	var buf strings.Builder
	for {
		select {
		case chunk := <-ch:
			buf.WriteString(chunk)
			if strings.Contains(buf.String(), needle) {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

func TestPersistedBoundedAcrossRestarts(t *testing.T) {
	sb := NewScrollback(64)
	for i := 0; i < 20; i++ {
		sb.SetRestored(strings.Repeat("旧", 40)) // 每次 120 字节，应截断到上限
		sb.Add(strings.Repeat("新", 40))
		p := sb.Persisted()
		if len(p) > 64 {
			t.Fatalf("第 %d 次持久化超过上限: %d 字节", i, len(p))
		}
	}
}
