package stats

import (
	"os"
	"testing"
)

func TestCollectEmptySessions(t *testing.T) {
	c := NewCollector()
	defer c.Stop()

	res := c.Collect(map[string]int{})
	sys, ok := res["system"].(map[string]any)
	if !ok {
		t.Fatalf("缺少 system 字段: %#v", res)
	}
	for _, key := range []string{"cpu", "mem_used", "mem_total", "gpu"} {
		if _, ok := sys[key]; !ok {
			t.Errorf("system 缺少字段 %q", key)
		}
	}
	if total, _ := sys["mem_total"].(uint64); total == 0 {
		t.Errorf("mem_total 应大于 0: %v", sys["mem_total"])
	}
	sessions, ok := res["sessions"].(map[string]any)
	if !ok {
		t.Fatalf("sessions 类型错误: %T", res["sessions"])
	}
	if len(sessions) != 0 {
		t.Errorf("空 sessions 应返回空对象，实际: %v", sessions)
	}
}

func TestDetectAgent(t *testing.T) {
	cases := []struct {
		name  string
		argv  []string
		key   string
		model string
	}{
		{"2.1.358", []string{"/Users/u/.local/bin/claude", "--model", "opus"}, "claude", "opus"},
		{"claude.exe", []string{`C:\bin\claude.exe`}, "claude", ""},
		{"node", []string{"node", "/opt/node_modules/.bin/gemini", "--model=flash"}, "gemini", "flash"},
		{"python3", []string{"python3", "/usr/local/bin/aider"}, "aider", ""},
		{"cmux", []string{"/Applications/cmux.app/Contents/MacOS/cmux", "hooks", "claude"}, "", ""},
		{"vim", []string{"vim", "claude"}, "", ""},
		{"zsh", []string{"/bin/zsh"}, "", ""},
	}
	for _, tc := range cases {
		got := detectAgent(tc.name, tc.argv)
		if tc.key == "" {
			if got != nil {
				t.Errorf("%s %v: 不应识别为智能体，得到 %v", tc.name, tc.argv, got)
			}
			continue
		}
		if got == nil || got["key"] != tc.key {
			t.Errorf("%s %v: 期望 %s，得到 %v", tc.name, tc.argv, tc.key, got)
			continue
		}
		if got["model"] != nil && got["model"] != tc.model || tc.model != "" && got["model"] != tc.model {
			t.Errorf("%s %v: 期望 model=%q，得到 %v", tc.name, tc.argv, tc.model, got["model"])
		}
	}
}

func TestCollectCurrentProcess(t *testing.T) {
	c := NewCollector()
	defer c.Stop()

	res := c.Collect(map[string]int{"me": os.Getpid(), "gone": 1 << 30})
	sessions := res["sessions"].(map[string]any)
	me, ok := sessions["me"].(map[string]any)
	if !ok {
		t.Fatalf("当前进程未出现在 sessions: %v", sessions)
	}
	if mem, _ := me["mem"].(uint64); mem == 0 {
		t.Errorf("当前进程内存应大于 0: %v", me["mem"])
	}
	if procs, _ := me["procs"].(int); procs < 1 {
		t.Errorf("当前进程 procs 应 >= 1: %v", me["procs"])
	}
	if _, ok := sessions["gone"]; ok {
		t.Errorf("不存在的进程不应出现在 sessions")
	}
	for _, key := range []string{"cpu", "mem", "procs", "top", "ports", "agent"} {
		if _, ok := me[key]; !ok {
			t.Errorf("session 缺少字段 %q", key)
		}
	}
	ports, ok := me["ports"].([]int)
	if !ok || len(ports) != 0 {
		t.Errorf("ports 应为空数组: %#v", me["ports"])
	}
}
