package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"shelldeck/internal/integrations"
)

// runHook 是 Agent 钩子入口：从 stdin 读取事件 JSON，上报到当前终端所在服务，
// 按 Agent 期望输出继续执行的响应，并且永远返回 0（不阻塞、不改变 Agent 行为）。
func runHook(args []string) int {
	agent := ""
	if len(args) > 0 {
		agent = args[0]
	}
	var event map[string]any
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice == 0 {
		raw, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if len(bytes.TrimSpace(raw)) > 0 {
			_ = json.Unmarshal(raw, &event)
		}
	}
	if event == nil {
		event = map[string]any{}
	}
	forced := ""
	if len(args) > 1 {
		if isHookState(args[1]) {
			forced = args[1]
		} else {
			if _, has := event["hook_event_name"]; !has {
				event["hook_event_name"] = args[1]
			}
		}
	}
	if token := os.Getenv("SHELLDECK_AGENT_REPORT_TOKEN"); token != "" && agent != "" {
		func() {
			defer func() { _ = recover() }()
			body := integrations.ReportFor(agent, event, forced)
			if body == nil {
				return
			}
			data, err := json.Marshal(body)
			if err != nil {
				return
			}
			port := envPort()
			cfgDir := configDirForHook()
			url := fmt.Sprintf("%s://127.0.0.1:%d/api/agent-reports", schemeFor(cfgDir, port), port)
			req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Shelldeck-Report-Token", token)
			resp, err := localClient(1500 * time.Millisecond).Do(req)
			if err == nil {
				resp.Body.Close()
			}
		}()
	}
	if agent != "" {
		eventName := ""
		if v, ok := event["hook_event_name"].(string); ok {
			eventName = v
		}
		fmt.Print(integrations.HookReply(agent, eventName))
	}
	return 0
}

func configDirForHook() string {
	if v := os.Getenv("SHELLDECK_HOME"); v != "" {
		return v
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "shelldeck")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, ".config", "shelldeck")
}

func isHookState(s string) bool {
	switch s {
	case "working", "idle", "done", "blocked", "session":
		return true
	}
	return false
}

// runIntegrationCLI 处理 `shelldeck integration list|install <agent>|uninstall <agent>`。
func runIntegrationCLI(cfgDir string, rest []string) int {
	exe, _ := os.Executable()
	if exe == "" {
		exe = os.Args[0]
	}
	sub := ""
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	switch sub {
	case "list", "":
		catalog := integrations.Catalog(map[string]bool{})
		fmt.Printf("%-12s %-8s %-8s %-14s %s\n", "Agent", "类型", "层级", "状态", "文件")
		for _, it := range catalog {
			status, file, _ := integrations.Status(it.Agent)
			fmt.Printf("%-12s %-8s %-8s %-14s %s\n", it.Agent, it.Kind, it.Tier, status, file)
		}
		return 0
	case "install":
		agents := rest
		if len(agents) == 0 {
			agents = []string{"claude", "pi"}
		}
		failed := false
		for _, a := range agents {
			out, err := integrations.Install(a, exe, cfgDir)
			if err != nil {
				fmt.Fprintf(os.Stderr, "安装 %s 集成失败：%v\n", a, err)
				failed = true
				continue
			}
			status, _, _ := integrations.Status(a)
			fmt.Printf("已安装 %s 集成（状态：%s，文件：%s）\n", a, status, fmt.Sprintf("%v", out["file"]))
		}
		if failed {
			return 1
		}
		return 0
	case "uninstall", "remove":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "用法：shelldeck integration uninstall <agent>")
			return 2
		}
		failed := false
		for _, a := range rest {
			out, err := integrations.Uninstall(a, exe, cfgDir)
			if err != nil {
				fmt.Fprintf(os.Stderr, "卸载 %s 集成失败：%v\n", a, err)
				failed = true
				continue
			}
			status, _, _ := integrations.Status(a)
			fmt.Printf("已卸载 %s 集成（状态：%s，文件：%s）\n", a, status, fmt.Sprintf("%v", out["file"]))
		}
		if failed {
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知子命令：%s（可用：list、install、uninstall）\n", sub)
		return 2
	}
}
