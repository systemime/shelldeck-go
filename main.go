// shelldeck-go：按项目组织的多终端工具（Go 重写版）。
// 单二进制，内置 SQLite、PTY 会话管理、HTTP API 与中文 Web 界面。
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"shelldeck/internal/config"
	"shelldeck/internal/server"
)

//go:embed static
var staticEmbed embed.FS

//go:embed all:integration
var integrationEmbed embed.FS

const defaultPort = 5455

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			printHelp()
			return
		case "-v", "--version", "version":
			fmt.Println("shelldeck-go", config.Version)
			return
		}
	}
	// 子命令解析
	cmd := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "serve", "web", "stop", "status", "reset-password", "login-link", "open", "hook", "integration", "recall", "context", "remember", "decide":
			cmd = args[0]
			args = args[1:]
		default:
			// sd <文件夹> 等价于添加项目并打开
			cmd = "web"
		}
	}
	if cmd == "" {
		cmd = "web"
	}
	if cmd == "hook" {
		// Agent 钩子入口：必须轻量且永远以 0 退出，不解析其他参数
		os.Exit(runHook(args))
	}

	fs := flag.NewFlagSet("shelldeck", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	port := fs.Int("port", envPort(), "监听端口（默认 5455）")
	host := fs.String("host", "127.0.0.1", "监听地址（默认 127.0.0.1，仅本机可访问）")
	noBrowser := fs.Bool("no-browser", false, "不自动打开浏览器")
	hwaccel := fs.Bool("hwaccel", true, "启用硬件加速（WebGL 终端渲染）")
	tlsMode := fs.String("tls", "", "TLS 模式：auto（自动生成自签名证书）或 off；非回环地址默认 auto")
	certFile := fs.String("cert", "", "TLS 证书文件（PEM）")
	keyFile := fs.String("key", "", "TLS 私钥文件（PEM）")
	insecureHTTP := fs.Bool("insecure-http", false, "允许非回环地址使用明文 HTTP")
	http3On := fs.Bool("http3", true, "启用 HTTP/3（QUIC，UDP；仅在 TLS 开启时生效）")
	fs.Usage = printHelp
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	rest := fs.Args()
	// 兼容「选项在前、子命令在后」的写法，例如 shelldeck --port 5467 status
	if cmd == "web" && len(rest) > 0 {
		switch rest[0] {
		case "serve", "web", "stop", "status", "reset-password", "login-link", "open", "integration", "recall", "context", "remember", "decide":
			cmd = rest[0]
			rest = rest[1:]
		}
	}

	cfgDir := config.Dir()
	_ = hwaccel
	opts := serveOptions{port: *port, host: *host, tlsMode: *tlsMode, certFile: *certFile, keyFile: *keyFile, insecureHTTP: *insecureHTTP, http3: *http3On}

	switch cmd {
	case "status":
		scheme := schemeFor(cfgDir, *port)
		if healthCheck(cfgDir, *port) {
			fmt.Printf("shelldeck 正在运行：%s://%s:%d\n", scheme, displayHost(*host), *port)
		} else {
			fmt.Printf("shelldeck 未在端口 %d 运行\n", *port)
			os.Exit(1)
		}
	case "stop":
		stopServer(cfgDir, *port)
	case "reset-password":
		resetPassword(cfgDir)
	case "login-link":
		loginLink(cfgDir, *port)
	case "integration":
		os.Exit(runIntegrationCLI(cfgDir, rest))
	case "recall", "context", "remember", "decide":
		os.Exit(runContextCLI(cfgDir, *port, cmd, rest))
	case "serve":
		os.Exit(runServe(cfgDir, opts, false))
	case "web", "open":
		runWeb(cfgDir, opts, *noBrowser, rest)
	}
}

// serveOptions 汇总监听与 TLS 选项。
type serveOptions struct {
	port         int
	host         string
	tlsMode      string
	certFile     string
	keyFile      string
	insecureHTTP bool
	http3        bool
}

func envPort() int {
	if v := os.Getenv("SHELLDECK_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultPort
}

func printHelp() {
	fmt.Print(`shelldeck：按项目组织的多终端工具（Go 重写版）

用法：
  shelldeck [选项]              后台启动服务并打开浏览器
  shelldeck <文件夹>            添加项目并打开终端
  shelldeck serve [选项]        前台运行服务
  shelldeck stop                停止正在运行的服务
  shelldeck status              查看服务状态
  shelldeck version             显示版本
  shelldeck reset-password      忘记密码时重置密码（仅限本机）
  shelldeck login-link          生成一次性免密登录链接（仅限本机）
  shelldeck integration list|install <agent>|uninstall <agent>
                                安装/卸载 Agent 生命周期钩子（claude、pi 等）
  shelldeck recall <关键词>     在项目上下文中全文检索（FTS5）
  shelldeck context [--project] 输出当前项目上下文
  shelldeck remember <内容>     写入项目记忆
  shelldeck decide <标题>       记录项目决策
  shelldeck hook <agent> [事件] Agent 钩子入口（由 Agent 自动调用）

选项：
  --port <端口>        监听端口（默认 5455，也可用环境变量 SHELLDECK_PORT）
  --host <地址>        监听地址（默认 127.0.0.1；局域网访问用 0.0.0.0）
  --no-browser         不自动打开浏览器
  --hwaccel            启用硬件加速（WebGL 终端渲染，默认启用）
  --tls <模式>         TLS 模式：auto（自动生成自签名证书）或 off；非回环地址默认 auto
  --cert <文件>        自定义 TLS 证书（PEM，需同时提供 --key）
  --key <文件>         自定义 TLS 私钥（PEM）
  --insecure-http      允许非回环地址使用明文 HTTP（不推荐）
  --http3              启用 HTTP/3（QUIC/UDP，仅在 TLS 开启时生效，默认启用）
  -h, --help           显示帮助
  -v, --version        显示版本

环境变量：
  SHELLDECK_HOME       配置与数据目录（默认 ~/.config/shelldeck）
  SHELLDECK_PORT       默认端口
`)
}

func displayHost(host string) string {
	if host == "0.0.0.0" || host == "::" {
		return "127.0.0.1"
	}
	return host
}

func runServe(cfgDir string, opts serveOptions, background bool) int {
	host, port := opts.host, opts.port
	if !isLoopbackHost(host) {
		fmt.Printf("警告：正在监听非回环地址 %s，请确保已设置强密码并注意网络安全。\n", host)
	}
	// 解析 TLS 配置：自定义证书 > --tls auto/off > 非回环地址默认自动生成自签名证书
	scheme := "http"
	var useCert, useKey string
	if opts.certFile != "" || opts.keyFile != "" {
		if opts.certFile == "" || opts.keyFile == "" {
			fmt.Fprintln(os.Stderr, errTLSConfig.Error()+"：--cert 与 --key 必须同时提供。")
			return 1
		}
		useCert, useKey = opts.certFile, opts.keyFile
		scheme = "https"
	} else {
		mode := strings.ToLower(strings.TrimSpace(opts.tlsMode))
		if mode == "" {
			if !isLoopbackHost(host) {
				mode = "auto"
			} else {
				mode = "off"
			}
		}
		switch mode {
		case "auto", "self", "selfsigned":
			c, k, err := ensureSelfSigned(cfgDir, host)
			if err != nil {
				fmt.Fprintln(os.Stderr, "生成自签名 TLS 证书失败：", err)
				return 1
			}
			useCert, useKey = c, k
			scheme = "https"
		case "off":
			if !isLoopbackHost(host) && !opts.insecureHTTP {
				fmt.Fprintln(os.Stderr, "拒绝在非回环地址上使用明文 HTTP：请使用 --tls auto 自动生成证书，或提供 --cert/--key；确需明文请显式加 --insecure-http。")
				return 1
			}
		default:
			fmt.Fprintf(os.Stderr, "未知 TLS 模式 %q，可用：auto、off。\n", opts.tlsMode)
			return 1
		}
	}
	// 解压内置的 Shell 集成脚本
	integrationDir := filepath.Join(cfgDir, "integration")
	if sub, err := fs.Sub(integrationEmbed, "integration"); err == nil {
		_ = os.MkdirAll(integrationDir, 0o700)
		_ = fs.WalkDir(sub, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			data, err := fs.ReadFile(sub, path)
			if err != nil {
				return nil
			}
			dst := filepath.Join(integrationDir, filepath.FromSlash(path))
			_ = os.MkdirAll(filepath.Dir(dst), 0o700)
			return os.WriteFile(dst, data, 0o600)
		})
	}
	// 写入 server.json 供 CLI 与钩子查找
	info, _ := json.Marshal(map[string]any{"port": port, "scheme": scheme, "host": host, "tls": useCert != ""})
	_ = os.WriteFile(filepath.Join(cfgDir, "server.json"), info, 0o600)

	staticFS, err := fs.Sub(staticEmbed, "static")
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法加载静态资源：", err)
		return 1
	}
	srv, err := server.New(cfgDir, host, port, staticFS, integrationDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "初始化服务失败：", err)
		return 1
	}
	defer srv.Close()
	srv.AutoInstallClaudeHooks()
	srv.EnableAutomation()

	// 认证初始化：迁移旧密码、轮换 CLI token、生成初始设置码
	code := srv.Auth.InitAuth()
	if !srv.Auth.HasPassword() {
		fmt.Printf("shelldeck：尚未设置密码。请打开 %s://%s:%d 创建密码。\n", scheme, displayHost(host), port)
		if code != "" {
			fmt.Printf("远程访问设置码（仅从其他机器访问时需要）：%s\n", code)
		}
	}

	addr := fmt.Sprintf("%s:%d", host, port)
	ln, err := listen(addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "无法监听 %s：%v\n", addr, err)
		return 1
	}
	// 统一处理器：TLS 下通告 HTTP/3（Alt-Svc），浏览器可自动升级到 QUIC
	baseHandler := srv.Handler()
	handler := baseHandler
	var h3Srv *http3.Server
	if useCert != "" && opts.http3 {
		p := port
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Alt-Svc", fmt.Sprintf(`h3=":%d"; ma=86400`, p))
			baseHandler.ServeHTTP(w, r)
		})
	}
	httpSrv := &http.Server{Handler: handler, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second}
	var cert tls.Certificate
	if useCert != "" {
		var certErr error
		cert, certErr = tls.LoadX509KeyPair(useCert, useKey)
		if certErr != nil {
			fmt.Fprintln(os.Stderr, "加载 TLS 证书失败：", certErr)
			return 1
		}
		// 仅启用 TLS 1.2 / 1.3，并支持 HTTP/2（ALPN h2）
		httpSrv.TLSConfig = serverTLSConfig(cert)
	}
	done := make(chan struct{})
	var closeOnce sync.Once
	closeDone := func() { closeOnce.Do(func() { close(done) }) }
	srv.OnShutdown = func() {
		if h3Srv != nil {
			_ = h3Srv.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		closeDone()
	}

	// 后台任务：定时保存回滚缓冲
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				srv.SaveScrollback()
			case <-done:
				return
			}
		}
	}()
	srv.StartBackground()

	// HTTP/3（QUIC）与 HTTP/2/1.1 同时监听：TCP 走 TLS 1.2/1.3 + h2/h1，UDP 走 QUIC + h3
	if useCert != "" && opts.http3 {
		h3Srv = &http3.Server{
			Addr: addr, Port: port, Handler: handler,
			QUICConfig: &quic.Config{MaxIdleTimeout: 60 * time.Second, KeepAlivePeriod: 15 * time.Second},
		}
		go func() {
			if err := h3Srv.ListenAndServeTLS(useCert, useKey); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintf(os.Stderr, "HTTP/3（UDP %s）启动失败，继续使用 HTTP/2 与 HTTP/1.1：%v\n", addr, err)
			}
		}()
	}

	go func() {
		var serveErr error
		if useCert != "" {
			serveErr = httpSrv.ServeTLS(ln, useCert, useKey)
		} else {
			serveErr = httpSrv.Serve(ln)
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "HTTP 服务异常退出：", serveErr)
			closeDone()
		}
	}()
	if !background {
		tlsLabel := "关闭"
		if useCert != "" {
			tlsLabel = "开启（TLS 1.2/1.3，HTTP/2 + HTTP/3）"
		}
		fmt.Printf("shelldeck 已启动：%s://%s:%d（TLS：%s）\n", scheme, displayHost(host), port, tlsLabel)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
	case <-done:
	}
	srv.SaveScrollback()
	fmt.Println("shelldeck 已停止。")
	return 0
}

func listen(addr string) (net.Listener, error) {
	return netListen(addr)
}

func runWeb(cfgDir string, opts serveOptions, noBrowser bool, rest []string) {
	host, port := opts.host, opts.port
	if !healthCheck(cfgDir, port) {
		exe, err := os.Executable()
		if err != nil {
			exe = os.Args[0]
		}
		args := []string{"serve", "--port", strconv.Itoa(port), "--host", host}
		if opts.tlsMode != "" {
			args = append(args, "--tls", opts.tlsMode)
		}
		if opts.certFile != "" {
			args = append(args, "--cert", opts.certFile)
		}
		if opts.keyFile != "" {
			args = append(args, "--key", opts.keyFile)
		}
		if opts.insecureHTTP {
			args = append(args, "--insecure-http")
		}
		if !opts.http3 {
			args = append(args, "--http3=false")
		}
		cmd := exec.Command(exe, args...)
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		setDetached(cmd)
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "无法后台启动服务：", err)
			os.Exit(1)
		}
		_ = cmd.Process.Release()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if healthCheck(cfgDir, port) {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !healthCheck(cfgDir, port) {
			fmt.Fprintf(os.Stderr, "服务启动超时，请检查端口 %d 是否被占用或查看日志。\n", port)
			os.Exit(1)
		}
	}
	scheme := schemeFor(cfgDir, port)
	base := fmt.Sprintf("%s://%s:%d", scheme, displayHost(host), port)
	if len(rest) > 0 {
		// 添加文件夹为项目并创建终端：与原版 `sd <文件夹>` 一致
		abs, err := filepath.Abs(rest[0])
		if err == nil {
			var project map[string]any
			if strings.HasSuffix(strings.ToLower(abs), ".code-workspace") {
				r, err := cliPost(cfgDir, port, "/api/workspaces/import", map[string]any{"path": abs})
				if err != nil {
					fmt.Fprintln(os.Stderr, "导入工作区失败：", err)
				} else if arr, okk := r["projects"].([]any); okk && len(arr) > 0 {
					project, _ = arr[0].(map[string]any)
				}
			} else {
				project, err = cliPost(cfgDir, port, "/api/projects", map[string]any{"path": abs})
				if err != nil {
					fmt.Fprintln(os.Stderr, "添加项目失败：", err)
				}
			}
			if project != nil {
				if sid, okk := project["id"].(string); okk && sid != "" {
					if sess, err := cliPost(cfgDir, port, "/api/sessions", map[string]any{"project_id": sid}); err == nil {
						if id, okk := sess["id"].(string); okk && id != "" {
							base += "/?session=" + url.QueryEscape(id)
						}
					}
				}
			}
		}
	}
	fmt.Printf("shelldeck 已就绪：%s\n", base)
	if !noBrowser {
		openBrowser(base)
	}
}

// cliPost 以本机 CLI 身份调用 API。
func cliPost(cfgDir string, port int, path string, payload any) (map[string]any, error) {
	b, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s://127.0.0.1:%d%s", schemeFor(cfgDir, port), port, path), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Shelldeck-Token", readToken(cfgDir))
	resp, err := localClient(10 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode >= 400 {
		if e, okk := out["error"].(string); okk {
			return out, errors.New(e)
		}
		return out, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return out, nil
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}

func stopServer(cfgDir string, port int) {
	if !healthCheck(cfgDir, port) {
		fmt.Println("shelldeck 未在运行。")
		return
	}
	token := readToken(cfgDir)
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s://127.0.0.1:%d/api/shutdown", schemeFor(cfgDir, port), port), nil)
	req.Header.Set("X-Shelldeck-Token", token)
	resp, err := localClient(3 * time.Second).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "停止失败：", err)
		os.Exit(1)
	}
	resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !healthCheck(cfgDir, port) {
			fmt.Println("shelldeck 已停止。")
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	fmt.Println("已发送停止请求。")
}

func loginLink(cfgDir string, port int) {
	token := readToken(cfgDir)
	scheme := schemeFor(cfgDir, port)
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s://127.0.0.1:%d/api/auth/login-link", scheme, port), nil)
	req.Header.Set("X-Shelldeck-Token", token)
	resp, err := localClient(5 * time.Second).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "请求失败（服务是否在运行？）：", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	var out struct {
		Path string `json:"path"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if out.Path == "" {
		fmt.Fprintln(os.Stderr, "生成登录链接失败。")
		os.Exit(1)
	}
	fmt.Printf("一次性登录链接（5 分钟内有效）：%s://127.0.0.1:%d%s\n", scheme, port, out.Path)
}

func resetPassword(cfgDir string) {
	// 直接操作文件与数据库，无需服务运行
	pwFile := filepath.Join(cfgDir, "password")
	_ = os.Remove(pwFile)
	_ = os.Remove(filepath.Join(cfgDir, "setup-code"))
	// 删除设置表中的密码与历史登录会话
	if dbPath := filepath.Join(cfgDir, "shelldeck.db"); fileExists(dbPath) {
		removePasswordSettings(dbPath)
	}
	fmt.Println("已重置密码并清除全部登录会话，请重启 shelldeck 后重新设置密码。")
}

func readToken(cfgDir string) string {
	data, err := os.ReadFile(filepath.Join(cfgDir, "cli-token"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// schemeFor 从 server.json 读取当前端口的协议（http/https）。
func schemeFor(cfgDir string, port int) string {
	data, err := os.ReadFile(filepath.Join(cfgDir, "server.json"))
	if err != nil {
		return "http"
	}
	var info struct {
		Port   int    `json:"port"`
		Scheme string `json:"scheme"`
	}
	if json.Unmarshal(data, &info) == nil && info.Port == port && (info.Scheme == "https" || info.Scheme == "http") {
		return info.Scheme
	}
	return "http"
}

func healthCheck(cfgDir string, port int) bool {
	resp, err := localClient(1500 * time.Millisecond).Get(fmt.Sprintf("%s://127.0.0.1:%d/api/health", schemeFor(cfgDir, port), port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var out struct {
		App string `json:"app"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.App == "shelldeck"
}

func isLoopbackHost(h string) bool {
	h = strings.Trim(h, "[]")
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	return strings.HasPrefix(h, "127.")
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
