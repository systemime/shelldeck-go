package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// runContextCLI 提供 `shelldeck recall/context/remember/decide` 命令行入口。
func runContextCLI(cfgDir string, port int, cmd string, rest []string) int {
	cwd, _ := os.Getwd()
	switch cmd {
	case "recall":
		q := strings.TrimSpace(strings.Join(rest, " "))
		if q == "" {
			fmt.Fprintln(os.Stderr, "用法：shelldeck recall <关键词>")
			return 2
		}
		params := url.Values{"q": {q}, "project": {cwd}}
		out, err := cliDo(cfgDir, port, http.MethodGet, "/api/context/recall?"+params.Encode(), nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, "检索失败：", err)
			return 1
		}
		results, _ := out["results"].([]any)
		if len(results) == 0 {
			fmt.Println("未找到匹配的上下文。")
			return 0
		}
		for _, raw := range results {
			r, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			title := fmt.Sprintf("%v", r["title"])
			proj := fmt.Sprintf("%v", r["project"])
			snippet := strings.TrimSpace(fmt.Sprintf("%v", r["snippet"]))
			rel := r["relevance"]
			line := fmt.Sprintf("[%s] %s", proj, title)
			if snippet != "" && snippet != "<nil>" {
				line += " — " + snippet
			}
			fmt.Printf("%s（相关度 %v）\n", line, rel)
		}
		return 0
	case "context":
		project := cwd
		if len(rest) > 0 {
			project = rest[0]
		}
		params := url.Values{"project": {project}}
		out, err := cliDo(cfgDir, port, http.MethodGet, "/api/context?"+params.Encode(), nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, "获取上下文失败：", err)
			return 1
		}
		if text, ok := out["text"].(string); ok && strings.TrimSpace(text) != "" {
			fmt.Println(text)
			return 0
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return 0
	case "remember":
		text := strings.TrimSpace(strings.Join(rest, " "))
		if text == "" {
			fmt.Fprintln(os.Stderr, "用法：shelldeck remember <内容>")
			return 2
		}
		if _, err := cliDo(cfgDir, port, http.MethodPost, "/api/context/memory", map[string]any{"project": cwd, "text": text}); err != nil {
			fmt.Fprintln(os.Stderr, "写入记忆失败：", err)
			return 1
		}
		fmt.Println("已记录到项目记忆。")
		return 0
	case "decide":
		title := strings.TrimSpace(strings.Join(rest, " "))
		if title == "" {
			fmt.Fprintln(os.Stderr, "用法：shelldeck decide <决策标题>")
			return 2
		}
		if _, err := cliDo(cfgDir, port, http.MethodPost, "/api/context/decisions", map[string]any{"project": cwd, "title": title}); err != nil {
			fmt.Fprintln(os.Stderr, "记录决策失败：", err)
			return 1
		}
		fmt.Println("已记录决策。")
		return 0
	}
	return 2
}

// cliDo 以本机 CLI 身份发起带 JSON 的 HTTP 请求。
func cliDo(cfgDir string, port int, method, path string, payload any) (map[string]any, error) {
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, fmt.Sprintf("%s://127.0.0.1:%d%s", schemeFor(cfgDir, port), port, path), body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Shelldeck-Token", readToken(cfgDir))
	resp, err := localClient(10 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode >= 400 {
		if out == nil {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if e, ok := out["error"].(string); ok {
			return out, fmt.Errorf("%s", e)
		}
		if e, ok := out["detail"].(string); ok {
			return out, fmt.Errorf("%s", e)
		}
		return out, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return out, nil
}
