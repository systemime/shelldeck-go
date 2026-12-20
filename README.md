# shelldeck-go

按项目组织的多终端工具 —— [shelldeck](../shelldeck) 的 Go 语言重写版。

单二进制、纯 Go 嵌入式 SQLite（无需 CGO）、真实 Shell（Windows ConPTY / Linux PTY）、全中文 Web 界面，内置 WebGL 硬件加速终端、Agent 生命周期钩子、FTS5 上下文检索、端到端加密通道与自动 TLS。

---

## 目录

- [核心特性](#核心特性)
- [快速开始](#快速开始)
- [命令行](#命令行)
- [自动 TLS](#自动-tls)
- [端到端加密通道](#端到端加密通道)
- [Agent 生命周期钩子](#agent-生命周期钩子)
- [上下文与 FTS5 检索](#上下文与-fts5-检索)
- [配置目录与数据文件](#配置目录与数据文件)
- [架构](#架构)
- [测试与验证](#测试与验证)
- [知识图谱](#知识图谱)
- [与 Python 版的差异](#与-python-版的差异)

---

## 核心特性

### 终端与布局

- **真实 Shell**：Windows 支持 PowerShell 7、Windows PowerShell、命令提示符、Git Bash、WSL（任意发行版）；Linux 读取 `/etc/shells`。
- **持久运行**：关闭浏览器标签后终端继续运行；重启服务后恢复上次输出与工作目录。
- **Shell 集成**：通过 OSC 133/633 报告提示符、退出码与当前目录，窗格标题显示最近命令。
- **布局**：平铺分割与自由浮动窗口，最大化、拖拽交换。
- **搜索与恢复**：全终端文本搜索（`Ctrl+Shift+F`）、滚动缓冲快照、后台终端。

### 硬件加速

- 终端默认使用 **xterm.js WebGL 渲染器（GPU 加速）**；WebGL 加载失败或上下文丢失时自动回退 DOM 渲染器，触屏设备保持 DOM。
- 设置中提供「硬件加速（WebGL 终端渲染）」开关（`hw_accel=on|off`）。
- 任务管理器（`Ctrl+Alt+M`）显示 CPU、内存、**NVIDIA GPU** 使用率、监听端口与各终端进程树；支持结束进程。

### 等宽字体

- 内置三款程序员广泛认可的等宽字体（SIL OFL，woff2 随二进制嵌入，无需本机安装）：**JetBrains Mono**（默认）、**Fira Code**、**Source Code Pro**。
- 终端、代码块、编辑器与临时笔记统一使用 `--mono` 字体栈；设置中可选择内置字体或本机其他等宽字体（Cascadia Code / Cascadia Mono / CaskaydiaCove Nerd Font / Consolas / Menlo / Hack 等），留空使用默认。

### 侧边栏临时 Markdown 笔记

- 侧边栏新增可收缩的「临时笔记」面板：点击标题展开/收起，右上角一键清空。
- 输入时**实时渲染 Markdown 预览**（标题、列表、任务项、代码块、表格、引用、链接/图片），复用安全的 `md.js` 渲染器。
- **不持久化**：内容与展开状态仅保存在当前页面内存中，不写入 localStorage 或服务器，刷新即清空，右上角标注「不保存」。

### 文件上传与粘贴路径替换

- 在任意终端（含 AI 智能体窗口）中**粘贴剪贴板图片/文件**，或把文件**拖入终端窗格**，自动上传到服务器临时目录并把绝对路径插入当前输入（多文件以空格分隔；含空格路径自动加引号）。
- 剪贴板截图自动命名为 `paste-<时间戳>.<扩展名>`；文件名会清理路径穿越、空白与控制字符。
- 临时目录：Unix 为 `/tmp/shelldeck-uploads`（符合 `/tmp` 习惯），Windows 为 `%TEMP%\shelldeck-uploads`；可用环境变量 `SHELLDECK_UPLOAD_DIR` 覆盖。
- 单文件上限 25MB；首次上传时自动清理 7 天前的旧文件；上传接口 `POST /api/upload`（需登录）。

### 性能与资源优化

- **分屏内存预算**：所有终端共享滚动行预算（30000 行，单终端 1000–10000 行自适应；分屏越多每终端越少）；同一时间最多 4 个可见终端启用 WebGL，其余自动释放为 DOM 渲染器，切换到后台标签页时全部释放 GPU 上下文，避免多窗格耗尽浏览器显存。
- **多窗口连接**：每个 WebSocket 使用单一写协程 + 有界发送队列（256）；慢客户端队列满时直接断开，不再阻塞 PTY 读循环或其他窗口；20 秒 Ping 保活 + 60 秒读超时自动清理死连接。
- **高频输出合批**：PTY 输出在 3ms 窗口内合并（达到 32KB 立即发送）后再广播，显著减少消息数与前端解析开销；无浏览器连接时跳过广播，输出仅进入回滚缓冲。
- **长执行 Shell 内存**：回滚缓冲按字节上限（256KB）分块存储并保持 UTF-8 边界；退出会话后立即释放内存并落盘，之后搜索/恢复从磁盘读取；滚动快照仅在内容变化（dirty）时写盘，每 15 秒检查一次。
- **代码精简**：清理未使用函数、占位变量与重复定义，保持功能不变。

### 协议支持

- **TLS 1.2 / 1.3**：显式限制 `MinVersion=TLS12`、`MaxVersion=TLS13`，拒绝 TLS 1.0/1.1。
- **HTTP/2**：TLS 下通过 ALPN 自动协商 `h2`（同时支持 HTTP/1.1；WebSocket 仍按协议使用 HTTP/1.1 升级）。
- **HTTP/3（QUIC）**：TLS 开启且未禁用时同时监听 UDP 端口（`--http3=false` 可关闭），响应附带 `Alt-Svc: h3=":<port>"; ma=86400` 供浏览器自动升级；UDP 不可用时自动降级为 HTTP/2/1.1。

### 项目与工具

- **项目与工作区**：文件夹浏览器添加项目、项目配色、工作区分组、导入 VS Code `.code-workspace`。
- **Git**：侧边栏改动计数、提交图（泳道布局）、未提交改动与 diff、一键 checkout。
- **工具**：命令书签、定时任务（cron + 日志）、任务看板与到期提醒、命令历史、草稿便签、内置文件编辑器（Markdown 预览/图片查看）、远程机（SSH/RDP）、设备管理。
- **文件操作**：安全打开文件/路径（`vscode://` 或系统默认程序，拒绝可执行文件）。
- **全中文界面**：所有页面、按钮、提示、错误信息均已中文化。

### 安全

- 首次访问创建密码（PBKDF2-HMAC-SHA256，600,000 轮）；远程首次访问还需终端打印的一次性设置码。
- 每次登录生成随机 Cookie，数据库只存 SHA-256；空闲 30 分钟自动锁定；单设备占用控制（新登录可接管）。
- 密码哈希保存在 `<配置>/password` 私有文件；修改密码会登出其他设备。
- 本机 CLI 使用 `<配置>/cli-token`（每次启动轮换）；请求来源、Host 与安全响应头校验。
- 登录失败指数退避限流；限流来源 IP 仅在本机反向代理场景采信转发头，映射自动清理防止内存增长。
- Host/Origin 校验阻止 DNS 重绑定（回环监听只接受本机 Host）；E2E 通道限制并发连接/内层请求数与响应大小，内层 WebSocket 只拨号本机监听地址（防 SSRF），空闲连接超时回收。
- 上下文投影文件原子写入并拒绝符号链接目录/目标；来源文件哈希流式计算且不持有写事务；任务日期仅接受合法时间格式，前端统一转义渲染。

---

## 快速开始

需要 Go 1.26+（本项目使用 Go 1.27.5 验证）。

```bash
export GOROOT="$HOME/.g/go"
export PATH="$HOME/.g/bin:$GOROOT/bin:$PATH"
export GOPROXY=https://goproxy.cn,direct
go build -o shelldeck.exe .
```

Windows PowerShell：

```powershell
$env:GOROOT="$HOME\.g\go"
$env:Path=-join("$HOME\.g\bin;", "$env:GOROOT\bin;", $env:Path)
$env:GOPROXY="https://goproxy.cn,direct"
go build -o shelldeck.exe .
```

或直接运行 `.\build.ps1`。

启动：

```bash
.\shelldeck.exe                 # 后台启动并打开浏览器
.\shelldeck.exe serve           # 前台运行（默认 http://127.0.0.1:5455）
.\shelldeck.exe .\my-project    # 添加项目并打开终端
```

首次访问创建 8 位以上密码；从其他机器首次访问需要终端打印的设置码。

---

## 命令行

```
shelldeck [选项]                 后台启动服务并打开浏览器
shelldeck <文件夹>               添加项目并打开终端
shelldeck serve [选项]           前台运行服务
shelldeck stop                   停止服务
shelldeck status                 查看服务状态
shelldeck version                显示版本
shelldeck reset-password         重置密码并清除全部登录（仅本机）
shelldeck login-link             生成一次性免密登录链接（仅本机）
shelldeck integration list|install <agent>|uninstall <agent>
                                 安装/卸载 Agent 生命周期钩子
shelldeck recall <关键词>        在项目上下文中全文检索（FTS5）
shelldeck context [项目]         输出当前项目上下文
shelldeck remember <内容>        写入项目记忆
shelldeck decide <标题>          记录项目决策
shelldeck hook <agent> [事件]    Agent 钩子入口（由 Agent 自动调用）
```

### 选项

| 选项 | 说明 |
| --- | --- |
| `--port <端口>` | 监听端口，默认 `5455`（或环境变量 `SHELLDECK_PORT`） |
| `--host <地址>` | 监听地址，默认 `127.0.0.1`；局域网访问用 `0.0.0.0` |
| `--no-browser` | 不自动打开浏览器 |
| `--hwaccel` | 启用硬件加速（默认启用；也可在界面设置中关闭） |
| `--tls <auto\|off>` | TLS 模式；非回环地址默认 `auto` |
| `--cert <文件>` / `--key <文件>` | 指定已有证书与私钥（PEM） |
| `--insecure-http` | 允许非回环地址使用明文 HTTP（不推荐） |
| `--http3` | 启用 HTTP/3（QUIC/UDP，仅 TLS 开启时生效，默认启用；`--http3=false` 关闭） |
| `-h, --help` / `-v, --version` | 帮助 / 版本 |

### 环境变量

| 变量 | 说明 |
| --- | --- |
| `SHELLDECK_HOME` | 配置与数据目录；未设置时使用 `$XDG_CONFIG_HOME/shelldeck`，默认 `~/.config/shelldeck` |
| `SHELLDECK_PORT` | 默认端口，供 CLI 与钩子访问本机服务 |
| `SHELLDECK_AGENT_REPORT_TOKEN` | 由终端注入，供 Agent 钩子上报生命周期 |
| `SHELLDECK_UPLOAD_DIR` | 粘贴/拖入文件的临时存放目录（默认 `/tmp/shelldeck-uploads` 或系统临时目录） |
| `CLAUDE_CONFIG_DIR` | Claude Code 配置目录（安装集成时使用，默认 `~/.claude`） |
| `PI_CODING_AGENT_DIR` | Pi 配置目录（安装集成时使用，默认 `~/.pi/agent`） |

---

## 自动 TLS

- 本机回环地址默认使用 HTTP（浏览器无需信任自签名证书）。
- 监听非回环地址（如 `--host 0.0.0.0`）默认自动启用 TLS；明文 HTTP 会被拒绝，除非显式 `--insecure-http`。
- `--tls auto` 自动生成并复用自签名证书（ECDSA P-256）：
  - 路径：`<配置>/tls/cert.pem`、`<配置>/tls/key.pem`
  - SAN：`localhost`、`127.0.0.1`、`::1`、本机主机名、监听地址、私网网卡 IP
  - 有效期 825 天；过期前 7 天或主机名变化时自动重新生成
- 自定义证书：`--cert fullchain.pem --key privkey.pem`（可使用 Let's Encrypt 等签发证书）。
- TLS 版本仅允许 **TLS 1.2 与 TLS 1.3**；TLS 下同时提供 **HTTP/2**（ALPN `h2`）与 **HTTP/3**（QUIC/UDP，附 `Alt-Svc` 头；`--http3=false` 可关闭）。
- 启动后写入 `<配置>/server.json`（`port`、`scheme`、`host`、`tls`），CLI、钩子与前端自动据此使用 https / wss。

```bash
# 局域网访问（自动 HTTPS）
shelldeck serve --host 0.0.0.0 --port 5455

# 自定义证书
shelldeck serve --host 0.0.0.0 --cert cert.pem --key key.pem
```

---

## 端到端加密通道

用于 iOS App / 远程客户端与服务器之间的加密传输，使 TLS 终端或反向代理只能看到密文。

- **密钥**：服务器长期静态 X25519 密钥保存在 `<配置>/e2e-key`（0600）。
- **公钥分发**：`GET /e2e/key` 返回 base64url（无填充）32 字节静态公钥，用于 `#k=` 片段或首次信任。
- **握手**（`GET /e2e` WebSocket）：
  1. 客户端发送 32 字节临时公钥；
  2. 服务器回复 32 字节临时公钥；
  3. 双方计算 `HKDF-SHA256(ikm = static×client_eph || server_eph×client_eph, salt = client_eph || reply, info = "shelldeck e2e v1")` 得到 64 字节密钥（前 32 字节 C→S，后 32 字节 S→C）。
- **加密帧**：AES-256-GCM，nonce 为每方向独立的 96 位大端计数器；无额外认证数据；解密失败、重放或乱序帧直接关闭通道。
- **通道内容**：JSON 控制消息
  - `{"id":n,"t":"http","method","path","headers","body"（base64）}` → `{"id","t":"http","status","headers","body"}`
  - `{"id":n,"t":"ws","path","headers"}` → `open` / `msg` / `close`，`{"id","t":"msg","data"}` 与 `{"id","t":"close","code"}` 控制内层连接
- 内层 HTTP 与 WebSocket 请求经过与直连完全相同的鉴权、Cookie、单设备与会话逻辑；外层来源头（`X-Forwarded-For`、`CF-Connecting-IP`）会保留给内层。

协议实现与 Python 版 `e2e.py` 完全互通，并有 Go 端到端测试覆盖（握手、加密 HTTP、未登录 401、内层 WebSocket、篡改拒绝）。

---

## Agent 生命周期钩子

Agent 在 shelldeck 终端中运行时，通过钩子/插件上报 `working / idle / blocked / done` 状态、阻塞原因、原生会话 ID 与恢复命令，并可上报已完成的工具活动（命令或文件路径，不含输出与文件内容）。

### 支持级别

| Agent | 方式 | 状态 |
| --- | --- | --- |
| **Claude Code** | `settings.json` hooks 合并 | 完整支持（优先） |
| **Pi** | 扩展 `shelldeck-agent-state.ts` | 完整支持（优先） |
| Codex、Gemini、Devin、Cursor、Copilot、OpenCode、OMP | 钩子文件 / 插件 | 已实现安装器 |
| 其他（Droid、Kimi、Kilo、Qwen 等） | 注册为 screen/native | 不可安装 |

### 安装

```bash
shelldeck integration install claude pi   # 安装 Claude Code 与 Pi
shelldeck integration list                # 查看状态：installed / outdated / not_installed
shelldeck integration uninstall pi        # 卸载并恢复备份
```

Web 界面：「AI 智能体 → 配置」页同样可安装/卸载。

- **Claude Code**：合并写入 `~/.claude/settings.json` 的 `hooks`（遵循 `CLAUDE_CONFIG_DIR`），覆盖事件：
  `SessionStart`、`UserPromptSubmit`、`PreToolUse`、`PostToolUse`、`PostToolUseFailure`、`PermissionRequest`、`SubagentStart`、`PreCompact`、`Stop`、`Notification`。
  命令为 `"<shelldeck.exe>" hook claude`，超时 5 秒、异步执行。
  `AskUserQuestion` / `ExitPlanMode` 映射为 `blocked`（`question` / `approval`）。
  首次安装保留 `.shelldeck-backup`，原子写入，卸载时只移除属于 shelldeck 的条目。
  Claude 启动时若未全局安装钩子，可通过 `--settings <配置>/agent-hooks/claude-settings.json` 使用运行级钩子。
- **Pi**：写入 `<PI_CODING_AGENT_DIR 或 ~/.pi/agent>/extensions/shelldeck-agent-state.ts`，
  监听 `session_start`、`agent_start`、`agent_settled`，仅交互式 TUI 会话上报，
  携带恢复命令 `["pi","--session",sessionId]`。模板与原版逐字一致。
- 钩子在终端外运行时静默退出 0，不阻塞、不改变 Agent 行为；输出格式（Cursor/Gemini 等）保持原样。

### 上报与查询

- `POST /api/agent-reports`：仅本机、由终端专属 `X-Shelldeck-Report-Token` 鉴权；严格校验 source、agent、state、blocked_reason、TTL、resume_argv、activity、metadata。
- `GET /api/agent-status`、`POST /api/agent-wait`、`GET /api/agent-explain/{sid}`、`GET /api/agent-sessions`。
- 状态变化通过 `/ws/alarms` 推送 `agent_state` 消息；工具活动自动写入项目上下文的近期事件。

---

## 上下文与 FTS5 检索

每个项目拥有独立上下文，保存在 `<配置>/context.db`（与主库分离），并同步生成 `<项目>/.shelldeck/*.md` 投影。

- **内容**：任务（标题/目标/计划/状态）、当前状态（步骤/下一步/测试/最后错误/Git 状态）、记忆事实、决策、事件时间线、跨项目关系。
- **FTS5 检索**：`search` 虚表索引 knowledge / decision / task，使用 `bm25` 排序；当前项目与关联项目加权；过滤 `INVALIDATED`；SQLite 不支持 FTS5 时自动回退 LIKE。
- **去重与隔离**：同一项目内规范文本去重更新，跨项目保持独立。
- **脱敏**：写入与索引前自动移除私钥、AWS/GitHub/OpenAI/Slack/Google 密钥、JWT、Bearer Token、URL 凭据与密码赋值；`.env`、`*.pem`、`*.key`、`credentials.*` 等敏感文件不记入来源。
- **过期检测**：来源文件哈希改变后知识自动标记 `STALE`，验证后刷新哈希。
- **投影文件**：`.shelldeck/STATE.md`、`TASK.md`、`MEMORY.md`、`DECISIONS.md` 与 `.gitignore`。
- **命令行**：

```bash
shelldeck remember "JWT 校验必须包含 tenant_id 租户标识"
shelldeck decide "使用 FTS5 做上下文检索"
shelldeck recall tenant_id
shelldeck context
```

- **HTTP API**：`/api/context`、`/api/context/init`、`/api/context/projects`、`/api/context/memory`、`/api/context/decisions`、`/api/context/state`、`/api/context/recall`、`/api/context/recall-agents`、`/api/context/knowledge/{id}/status`、`/api/context/relationships`。
- Web 界面「上下文」页可查看/编辑状态、添加事实与决策、搜索全部项目、关联项目。

---

## 配置目录与数据文件

默认 `~/.config/shelldeck`（可用 `SHELLDECK_HOME` 覆盖）：

| 路径 | 说明 |
| --- | --- |
| `shelldeck.db` | 主库：项目、会话、书签、设置、任务、调度、历史、草稿、远程机、交接、登录会话等 |
| `context.db` | 上下文库：任务/状态/记忆/决策/事件/FTS5 索引 |
| `password` | 密码哈希（私有文件） |
| `cli-token` | 本机 CLI 令牌（每次启动轮换） |
| `server.json` | 当前运行信息：`port`、`scheme`、`host`、`tls` |
| `setup-code` | 首次远程设置码（设置密码后删除） |
| `e2e-key` | 端到端加密静态 X25519 私钥 |
| `tls/cert.pem`、`tls/key.pem` | 自动生成的自签名 TLS 证书 |
| `integration/` | 内置 Shell 集成脚本（启动时解压） |
| `scrollback/` | 终端输出快照（每 15 秒保存） |
| `agent-hooks/` | Claude Code 运行级钩子设置 |

---

## 架构

```
shelldeck-go/
  main.go                  CLI 入口（serve/web/stop/status/hook/integration/context...）
  main_windows.go / main_unix.go   后台进程与监听平台适配
  tls.go                   自签名证书生成/复用与本机 HTTP 客户端
  hook_cli.go              Agent 钩子入口与 integration 子命令
  ctx_cli.go               recall/context/remember/decide 子命令
  dbhelp.go                reset-password 数据清理
  static/                  go:embed 嵌入的中文前端（xterm.js + WebGL + 中文文案）
  integration/             go:embed 的 Shell 集成脚本
  internal/
    model/                 跨包数据结构（JSON 字段与前端一致）
    config/                配置目录与设置项校验
    store/                 SQLite 主库（modernc.org/sqlite，WAL）
    auth/                  PBKDF2 密码、会话、CLI token、限流
    shells/                Shell 探测与启动参数（含集成注入）
    pty/                   ConPTY / Unix PTY、回滚缓冲、快照恢复
    stats/                 CPU/内存/进程树/端口/NVIDIA GPU
    gitgraph/              Git 日志泳道、改动、diff、checkout
    agentstate/            Agent 生命周期状态解析与报告校验
    integrations/          钩子事件映射与 Claude/Pi 等安装器
    context/               context.db：记忆/决策/状态/FTS5/投影
    e2e/                   X25519 + HKDF + AES-256-GCM 通道
    server/                HTTP API、WebSocket 终端、E2E、钩子接口、调度器
  docs/
    开发计划.md            开发步骤与并行分工
    架构契约.md            模块接口约定
```

---

## 测试与验证

```bash
export GOROOT="$HOME/.g/go"
export PATH="$HOME/.g/bin:$GOROOT/bin:$PATH"
export GOPROXY=https://goproxy.cn,direct
go vet ./...
go test -count=1 ./...
```

覆盖范围：

- `auth`：PBKDF2、会话过期、登录限流。
- `store`：全部核心表 CRUD、设置读写。
- `shells` / `pty`：Shell 参数与真实 PTY 读写往返。
- `stats`：系统资源采集；`gitgraph`：真实 Git 仓库日志泳道与改动。
- `agentstate` / `integrations`：报告校验、Claude 合并安装/卸载/备份、Pi 扩展内容、事件映射。
- `context`：FTS5 检索与 bm25 排序、去重隔离、脱敏、STALE、投影文件、LIKE 回退。
- `e2e`：握手互通、多帧收发、篡改/乱序拒绝、密钥持久化。
- `server`：完整 API 流程、真实 PTY WebSocket 往返、E2E 加密 HTTP/WS 通道、FTS5 API、Claude/Pi 集成与生命周期报告。
- `tls`：自签名证书生成、SAN 覆盖与复用。

---

## 知识图谱

使用 graphify 对原 Python 项目建立代码知识图谱，位于 `../shelldeck/graphify-out/`（2917 节点、7347 边、106 个社区，含 `graph.html` 与 `GRAPH_REPORT.md`），可查询模块关系。

---

## 与 Python 版的差异

- **单进程架构**：不再拆分 `sd-pty` / `sd-ui` 双进程；重启服务会关闭终端。
- **云隧道分享**（cloudflared QR 链接与审批流程）未移植；端到端加密 `/e2e` 通道与自动 TLS 已实现，可配合自有反向代理。
- **插件系统**（`sd plugin`）与外部模型关键词扩展（smart recall）未移植。
- 其余核心能力（终端、项目、Git、书签、调度、任务、历史、便签、编辑器、远程机、Agent 钩子、FTS5 上下文）均已实现。
