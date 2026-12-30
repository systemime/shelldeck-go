import { $, $$, api, authError, bus, closeMenu, confirmDialog, dialog, esc, hydrateIcons, icon, menu, promptDialog, store, toast, toastError, topDialog, withEyes } from "./ui.js";
import * as views from "./views.js";
import { startMonitor } from "./monitor.js";
import { searchAllDialog } from "./history.js";
import { showGitGraph } from "./gitgraph.js";
import { openFile } from "./editor.js";
import { scratchChanged } from "./scratch.js";
import { canShare, initShare, setShareState, shareDialog } from "./share.js";
import { radioMenu } from "./radio.js";
import { initTempNote } from "./tempnote.js";

// ------------------------------------------------------------------ state

// `/?sid=<id>&embed=1`: the iOS app's WebView shows that one terminal and nothing else
const EMBED = new URLSearchParams(location.search).get("embed") === "1" ? new URLSearchParams(location.search).get("sid") : null;

export const S = {
  projects: [],
  settings: { default_shell: "pwsh", wsl_distro: "", font_size: "13", theme: "dark", hw_accel: "on" },
  shells: { kinds: [], available: [], wsl_distros: [] },
  terms: new Map(), // sid -> Term
  layout: EMBED ? { sid: EMBED } : store.get("layout", null), // {sid} | {dir, kids, sizes}
  free: EMBED ? {} : store.get("free", {}), // free mode: sid -> {x, y, w, h, z}
  focused: EMBED || store.get("focused", null),
  view: "terminals",
  collapsed: new Set(store.get("collapsed", [])),
  order: store.get("order", []),
  machine: store.get("machine", "local"), // "local" or a remote id: which machine's projects the sidebar shows
  workspace: store.get("workspace", ""), // "" or a workspace name: which group of that machine's projects it shows
  remotes: [], // saved SSH (Linux) machines (/api/remotes)
  desktops: [], // saved RDP (Windows) machines
  unread: new Set(),
  ports: {}, // sid -> listening TCP ports, from the stats poller
  agents: {}, // sid -> {key, label, model, context}: AI coding agent running in it, from the stats poller
  agentState: {}, // sid -> working | waiting | approval (updateAgentStates)
  serverAgentState: {}, // sid -> working | approval | idle, from the server's agent_state broadcasts
  doneUnseen: new Set(), // agents that finished while you weren't looking; cleared when their terminal is shown
  serverStatus: {}, // sid -> {state, source, reason, detail, meta}: server-owned lifecycle (agent_state.py)
  online: true,
};

const SHELL_LABEL = { pwsh: "pwsh", powershell: "PowerShell", cmd: "cmd", wsl: "WSL" };
const mobile = matchMedia("(max-width: 900px)");
const isFree = () => S.settings.layout_mode === "free" && !mobile.matches && !EMBED;

// Project palette slots (db column projects.color). Tuned to read on dark and light.
const PROJECT_COLORS = ["#60a5fa", "#f472b6", "#34d399", "#fbbf24", "#a78bfa", "#f87171", "#22d3ee", "#fb923c"];

export function projectColor(p) {
  return PROJECT_COLORS[(p?.color ?? 0) % PROJECT_COLORS.length];
}

function mix(a, b, t) {
  const n = (h) => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
  const [x, y] = [n(a), n(b)];
  return `#${x.map((v, i) => Math.round(v + (y[i] - v) * t).toString(16).padStart(2, "0")).join("")}`;
}

export function shellLabel(kind) {
  kind = kind || S.settings.default_shell;
  return S.shells.labels?.[kind] || SHELL_LABEL[kind] || kind;
}

export function allSessions() {
  return S.projects.flatMap((p) => p.sessions.map((s) => ({ ...s, project: p })));
}

export function findSession(sid) {
  return allSessions().find((s) => s.id === sid);
}

export function sessionTitle(s) {
  return s.name || `${shellLabel(s.shell)} ${s.id.slice(0, 4)}`;
}

function focusedProject() {
  const s = S.focused && findSession(S.focused);
  return (s && onMachine(s.project) ? s.project : null) || machineProjects()[0] || null;
}

// ------------------------------------------------------------------ machines

/** Does a project belong to the machine (and workspace, if one is picked) shown in the sidebar? */
export function onMachine(p) {
  return (p?.remote_id || "local") === S.machine && (!S.workspace || p?.workspace === S.workspace);
}

/** Is this terminal in a project of the picked machine? (agents list, counts) */
export function sessionOnMachine(sid) {
  return onMachine(findSession(sid)?.project);
}

export function machineProjects() {
  return orderedProjects().filter(onMachine);
}

function machineName(id = S.machine) {
  return id === "local" ? "本机" : S.remotes.find((r) => r.id === id)?.name || "机器";
}

function renderMachine() {
  const b = $("#machine");
  if (!b) return;
  const r = S.remotes.find((x) => x.id === S.machine);
  b.querySelector(".m-name").textContent = machineName();
  b.querySelector(".m-sub").textContent = r ? `${r.user ? `${r.user}@` : ""}${r.host}` : "此电脑";
  b.classList.toggle("remote", !!r);
}

export function setMachine(id) {
  S.machine = id === "local" || S.remotes.some((r) => r.id === id) ? id : "local";
  store.set("machine", S.machine);
  renderMachine();
  setWorkspace(S.workspace); // workspaces are per machine; renders the sidebar
}

async function machineMenu(anchor) {
  const { addMachineDialog, connect } = await import("./remotes.js");
  menu(anchor, [
    { label: "本机（此电脑）", icon: S.machine === "local" ? "play" : "terminal", onClick: () => setMachine("local") },
    ...S.remotes.map((r) => ({ label: r.name, hint: `${r.user ? `${r.user}@` : ""}${r.host}`, icon: S.machine === r.id ? "play" : "share", onClick: () => setMachine(r.id) })),
    ...(S.desktops.length ? ["sep", ...S.desktops.map((r) => ({ label: `${r.name}（远程桌面）`, hint: r.host, icon: "external", onClick: () => connect(r.id) }))] : []),
    "sep",
    { label: "添加机器…", icon: "plus", onClick: () => addMachineDialog(async (r) => { await refreshProjects(); setMachine(r.id); toast({ title: `已添加 ${r.name}`, body: "其根目录 (/) 已作为一个项目；「新建终端」会在其中打开 shell。可用文件夹按钮添加更多文件夹。" }); }) },
    { label: "管理机器", icon: "settings", onClick: () => switchView("remotes") },
  ]);
}

// ---------------------------------------------------------------- workspaces

/** Workspace names used by this machine's projects. A workspace exists while a project is in it. */
function workspaces() {
  return [...new Set(S.projects.filter((p) => (p.remote_id || "local") === S.machine && p.workspace).map((p) => p.workspace))].sort((a, b) => a.localeCompare(b));
}

function renderWorkspace() {
  const b = $("#workspace");
  if (!b) return;
  b.querySelector("span").textContent = S.workspace || "所有项目";
  b.classList.toggle("on", !!S.workspace);
}

export function setWorkspace(name) {
  S.workspace = workspaces().includes(name) ? name : "";
  store.set("workspace", S.workspace);
  renderWorkspace();
  renderSidebar();
  if (S.view === "agents") views.show("agents", $("#view-agents"));
}

function workspaceMenu(anchor) {
  menu(anchor, [
    { label: "所有项目", icon: S.workspace ? "folder" : "play", onClick: () => setWorkspace("") },
    ...workspaces().map((w) => ({ label: w, icon: S.workspace === w ? "play" : "layers", hint: `${S.projects.filter((p) => p.workspace === w && (p.remote_id || "local") === S.machine).length}`, onClick: () => setWorkspace(w) })),
    "sep",
    { label: "添加文件夹或 .code-workspace…", icon: "folder-plus", onClick: addProject },
  ]);
}

async function moveToWorkspace(p) {
  const name = await promptDialog("移动到工作区", p.workspace || S.workspace, { label: "工作区（输入新名称会创建它；留空则移出项目）", ok: "移动", optional: true });
  if (name === null) return;
  try {
    await api(`/api/projects/${p.id}`, { method: "PATCH", body: { workspace: name } });
    await refreshProjects();
  } catch (e) {
    toastError(e);
  }
}

/** Add project: a local folder (folder browser), or a folder path on the picked remote machine. */
async function addProject() {
  if (S.machine === "local") return views.addProjectDialog();
  const path = await promptDialog(`在 ${machineName()} 上添加文件夹`, "~/", { label: "远程机器上的文件夹（例如 ~/code/app 或 /srv/app）", ok: "添加" });
  if (!path) return;
  try {
    const p = await api("/api/projects", { method: "POST", body: { remote_id: S.machine, path } });
    if (S.workspace) await api(`/api/projects/${p.id}`, { method: "PATCH", body: { workspace: S.workspace } });
    await refreshProjects();
    S.collapsed.delete(p.id);
    renderSidebar();
  } catch (e) {
    toastError(e);
  }
}

// ------------------------------------------------------------------ theme

const XTERM_THEMES = {
  dark: {
    background: "#131316", foreground: "#e4e4e7", cursor: "#f4f4f5", cursorAccent: "#131316",
    selectionBackground: "rgba(167,139,250,0.32)",
    black: "#27272a", red: "#f87171", green: "#4ade80", yellow: "#facc15", blue: "#60a5fa", magenta: "#c084fc", cyan: "#22d3ee", white: "#e4e4e7",
    brightBlack: "#71717a", brightRed: "#fca5a5", brightGreen: "#86efac", brightYellow: "#fde047", brightBlue: "#93c5fd", brightMagenta: "#d8b4fe", brightCyan: "#67e8f9", brightWhite: "#fafafa",
  },
  light: {
    background: "#ffffff", foreground: "#27272a", cursor: "#18181b", cursorAccent: "#ffffff",
    selectionBackground: "rgba(124,58,237,0.2)",
    black: "#18181b", red: "#dc2626", green: "#16a34a", yellow: "#ca8a04", blue: "#2563eb", magenta: "#9333ea", cyan: "#0891b2", white: "#d4d4d8",
    brightBlack: "#71717a", brightRed: "#ef4444", brightGreen: "#22c55e", brightYellow: "#eab308", brightBlue: "#3b82f6", brightMagenta: "#a855f7", brightCyan: "#06b6d4", brightWhite: "#f4f4f5",
  },
};

// Terminal color presets (setting terminal_theme; keep names in sync with TERMINAL_THEMES in server.py).
// "default" follows the app theme. Backgrounds must be #rrggbb so project tint can mix in.
const pal = (bg, fg, cursor, sel, c) => {
  const [black, red, green, yellow, blue, magenta, cyan, white, bBlack, bRed, bGreen, bYellow, bBlue, bMagenta, bCyan, bWhite] = c.split(" ");
  return {
    background: bg, foreground: fg, cursor, cursorAccent: bg, selectionBackground: sel,
    black, red, green, yellow, blue, magenta, cyan, white,
    brightBlack: bBlack, brightRed: bRed, brightGreen: bGreen, brightYellow: bYellow, brightBlue: bBlue, brightMagenta: bMagenta, brightCyan: bCyan, brightWhite: bWhite,
  };
};
const PRESETS = {
  dracula: pal("#282a36", "#f8f8f2", "#f8f8f2", "rgba(68,71,90,0.9)", "#21222c #ff5555 #50fa7b #f1fa8c #bd93f9 #ff79c6 #8be9fd #f8f8f2 #6272a4 #ff6e6e #69ff94 #ffffa5 #d6acff #ff92df #a4ffff #ffffff"),
  "one-dark": pal("#282c34", "#abb2bf", "#528bff", "rgba(62,68,81,0.9)", "#3f4451 #e06c75 #98c379 #e5c07b #61afef #c678dd #56b6c2 #abb2bf #4f5666 #ff7b86 #b1e18b #efb074 #67cdff #e48bff #63d4e0 #ffffff"),
  nord: pal("#2e3440", "#d8dee9", "#d8dee9", "rgba(67,76,94,0.9)", "#3b4252 #bf616a #a3be8c #ebcb8b #81a1c1 #b48ead #88c0d0 #e5e9f0 #4c566a #bf616a #a3be8c #ebcb8b #81a1c1 #b48ead #8fbcbb #eceff4"),
  "gruvbox-dark": pal("#282828", "#ebdbb2", "#ebdbb2", "rgba(80,73,69,0.9)", "#282828 #cc241d #98971a #d79921 #458588 #b16286 #689d6a #a89984 #928374 #fb4934 #b8bb26 #fabd2f #83a598 #d3869b #8ec07c #ebdbb2"),
  "solarized-dark": pal("#002b36", "#839496", "#93a1a1", "rgba(7,54,66,0.9)", "#073642 #dc322f #859900 #b58900 #268bd2 #d33682 #2aa198 #eee8d5 #586e75 #cb4b16 #859900 #b58900 #268bd2 #6c71c4 #2aa198 #fdf6e3"),
  "solarized-light": pal("#fdf6e3", "#657b83", "#586e75", "rgba(147,161,161,0.3)", "#073642 #dc322f #859900 #b58900 #268bd2 #d33682 #2aa198 #eee8d5 #586e75 #cb4b16 #859900 #b58900 #268bd2 #6c71c4 #2aa198 #002b36"),
  "github-light": pal("#ffffff", "#24292f", "#0969da", "rgba(84,174,255,0.3)", "#24292f #cf222e #116329 #4d2d00 #0969da #8250df #1b7c83 #6e7781 #57606a #a40e26 #1a7f37 #633c01 #218bff #a475f9 #3192aa #8c959f"),
};
export const TERMINAL_THEMES = ["default", ...Object.keys(PRESETS)];

const DEFAULT_FONT = '"JetBrains Mono", "JetBrainsMono Nerd Font Mono", "JetBrainsMono Nerd Font", "CaskaydiaCove Nerd Font", "MesloLGS NF", "Symbols Nerd Font Mono", "Symbols Nerd Font", "Cascadia Code", "Cascadia Mono", "Fira Code", "Source Code Pro", Hack, Menlo, Consolas, "Courier New", monospace';

function fontFamily() {
  const f = (S.settings.font_family || "").trim();
  if (!f) return DEFAULT_FONT;
  return `${/[,"']/.test(f) ? f : `"${f}"`}, ${DEFAULT_FONT}`;
}

const prefersDark = matchMedia("(prefers-color-scheme: dark)");

function resolvedTheme() {
  const t = S.settings.theme;
  return t === "system" ? (prefersDark.matches ? "dark" : "light") : t === "light" ? "light" : "dark";
}

const isDark = (t) => parseInt(t.background.slice(1, 3), 16) < 0x80;
const PAIR = { "solarized-dark": "solarized-light", "solarized-light": "solarized-dark" };

// A preset is one brightness: in the other app theme use its sibling, else that theme's default colors.
function terminalBase() {
  const mode = resolvedTheme();
  const name = S.settings.terminal_theme;
  for (const p of [PRESETS[name], PRESETS[PAIR[name]]]) if (p && isDark(p) === (mode === "dark")) return p;
  return XTERM_THEMES[mode];
}

function themeFor(sid) {
  const base = terminalBase();
  const dark = isDark(base);
  const s = findSession(sid);
  if (!s || S.settings.project_tint === "off") return base;
  const bg = mix(base.background, projectColor(s.project), dark ? 0.09 : 0.07);
  return { ...base, background: bg, cursorAccent: bg };
}

let lastMode = null;
export function applySettings() {
  document.documentElement.dataset.theme = resolvedTheme();
  for (const t of S.terms.values()) {
    t.xterm.options.theme = themeFor(t.sid);
    t.xterm.options.fontSize = +S.settings.font_size || 13;
    t.xterm.options.fontFamily = fontFamily();
    t.fit();
  }
  for (const p of $$(".pane[data-sid]")) paintPane(p, p.dataset.sid);
  for (const b of $$("[data-action=split]")) b.hidden = isFree();
  $("[data-action=tile]").hidden = !isFree();
  const mode = S.settings.layout_mode;
  if (lastMode && mode !== lastMode) {
    if (mode === "free" && !Object.keys(S.free).length) {
      for (const sid of leaves(S.layout)) S.free[sid] = {};
      tileAll(false);
    }
    renderLayout();
  }
  lastMode = mode;
  syncTermResources();
}

function paintPane(pane, sid) {
  const s = findSession(sid);
  pane.style.setProperty("--proj", s ? projectColor(s.project) : "transparent");
  pane.style.background = themeFor(sid).background;
}
prefersDark.addEventListener("change", applySettings);

// -------------------------------------------------------------- terminals

// 资源预算：滚动行由所有终端共享，分屏越多单终端越少；WebGL 渲染器仅保留给可见且最近的少量终端，
// 避免多窗格时耗尽浏览器的 GPU 上下文与显存。
const TERM_SCROLLBACK_MAX = 10000;
const TERM_SCROLLBACK_MIN = 1000;
const TERM_SCROLLBACK_BUDGET = 30000;
const GL_TERM_LIMIT = 4;

function syncTermResources() {
  const total = Math.max(1, S.terms.size);
  const budget = Math.max(TERM_SCROLLBACK_MIN, Math.min(TERM_SCROLLBACK_MAX, Math.floor(TERM_SCROLLBACK_BUDGET / total)));
  const visible = S.view === "terminals" && !document.hidden ? leaves() : [];
  const allowGL = S.settings?.hw_accel !== "off" && !matchMedia("(pointer: coarse)").matches;
  const order = S.focused && visible.includes(S.focused) ? [S.focused, ...visible.filter((sid) => sid !== S.focused)] : visible;
  const glSet = new Set(allowGL ? order.slice(0, GL_TERM_LIMIT) : []);
  for (const [sid, t] of S.terms) {
    if (!t.opened) continue;
    if (t.xterm.options.scrollback !== budget) t.xterm.options.scrollback = budget;
    t.setGL(glSet.has(sid) && !t.glLost);
  }
}
document.addEventListener("visibilitychange", syncTermResources);

// 终端内粘贴/拖入文件：上传到服务器临时目录，并把自动生成的绝对路径插入当前输入
function dataTransferFiles(dt) {
  if (!dt) return [];
  const files = [];
  if (dt.files && dt.files.length) files.push(...dt.files);
  if (!files.length && dt.items) {
    for (const it of dt.items) {
      if (it.kind === "file") {
        const f = it.getAsFile();
        if (f) files.push(f);
      }
    }
  }
  return files;
}

async function uploadTerminalFiles(term, files) {
  if (!files.length) return;
  const paths = [];
  try {
    for (const f of files) {
      const generic = !f.name || f.name === "image.png" || f.name === "blob";
      const ext = (f.type.split("/")[1] || "png").replace(/[^a-z0-9]/gi, "") || "png";
      const name = generic ? `paste-${new Date().toISOString().replace(/[:.]/g, "-")}.${ext}` : f.name;
      const fd = new FormData();
      fd.append("file", f, name);
      const res = await fetch("/api/upload", { method: "POST", body: fd });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      paths.push(data.path);
    }
    if (paths.length) {
      const text = paths.map((p) => (/\s/.test(p) ? `"${p}"` : p)).join(" ");
      term.xterm.paste(text);
      toast({ title: `已上传 ${paths.length} 个文件并插入路径`, body: paths.join("\n"), timeout: 3500 });
    }
  } catch (err) {
    toast({ title: "文件上传失败", body: String(err.message || err), kind: "warn" });
  }
}

class Term {
  constructor(sid) {
    this.sid = sid;
    this.el = document.createElement("div");
    this.el.className = "term-host";
    this.el.style.height = "100%";
    this.gl = null;
    this.glLost = false;
    this.xterm = new Terminal({
      fontFamily: fontFamily(),
      fontSize: +S.settings.font_size || 13,
      lineHeight: 1.15,
      cursorBlink: true,
      scrollback: 10000,
      allowProposedApi: true,
      theme: themeFor(sid),
    });
    this.fitAddon = new FitAddon.FitAddon();
    this.xterm.loadAddon(this.fitAddon);
    this.xterm.loadAddon(new WebLinksAddon.WebLinksAddon((e, uri) => window.open(uri, "_blank", "noopener")));
    this.search = new SearchAddon.SearchAddon();
    this.xterm.loadAddon(this.search);
    this.lastSnapshot = "";
    this.changed = false; // output since the last snapshot
    // shell integration (shelldeck/integration): 133 = prompt/command marks, 633 = command line + cwd
    this.integrated = false;
    this.prompts = []; // xterm markers at each prompt, for Ctrl+Shift+Up/Down
    this.running = null; // {cmd, at} from Enter until the shell reports the command finished
    this.xterm.parser.registerOscHandler(133, (data) => this.osc133(data));
    this.xterm.parser.registerOscHandler(633, (data) => this.osc633(data));
    this.opened = false;
    this.ws = null;
    this.connectedOnce = false;
    this.closed = false;
    this.retry = 0;
    this.size = null;
    this.readyWaiters = [];

    // ignore xterm's auto-replies (e.g. to DA queries) while replaying scrollback
    this.replaying = 0; // replay writes still being parsed (a restored block and the scrollback can overlap)
    this.xterm.onData((data) => {
      if (this.replaying) return;
      data = withCtrl(data);
      if (data === "?" && this.atPrompt()) return inlineCommands(this);
      this.track(data);
      this.send({ type: "input", data });
    });
    this.line = "";
    this.edited = false; // arrows/tab used: typed buffer no longer matches the line
    this.cmd = "";
    this.xterm.attachCustomKeyEventHandler((e) => this.keyHandler(e));
  }

  keyHandler(e) {
    if (e.type !== "keydown") return true;
    const k = e.key.toLowerCase();
    if (isAppShortcut(e)) return false;
    if (e.ctrlKey && !e.altKey && !e.shiftKey && k === "i" && this.atPrompt()) {
      e.preventDefault();
      inlineCommands(this, { askOnly: true }); // Ctrl+I: Ask, like Devin's terminal Command (elsewhere it stays Tab)
      return false;
    }
    if (e.ctrlKey && !e.altKey && !e.shiftKey && k === "f") {
      e.preventDefault();
      this.openFind();
      return false;
    }
    if (e.ctrlKey && e.shiftKey && !e.altKey && (k === "arrowup" || k === "arrowdown")) {
      e.preventDefault();
      this.jumpPrompt(k === "arrowup" ? -1 : 1);
      return false;
    }
    if (e.ctrlKey && !e.altKey && (k === "c" || k === "insert") && this.xterm.hasSelection()) {
      navigator.clipboard.writeText(this.xterm.getSelection()).catch(() => {});
      this.xterm.clearSelection();
      e.preventDefault();
      return false;
    }
    if (e.ctrlKey && e.shiftKey && k === "c") {
      if (this.xterm.hasSelection()) navigator.clipboard.writeText(this.xterm.getSelection()).catch(() => {});
      e.preventDefault();
      return false;
    }
    // let the browser fire a paste event; xterm handles it
    if ((e.ctrlKey && !e.altKey && k === "v") || (e.shiftKey && k === "insert")) return false;
    return true;
  }

  /** An empty line at a shell prompt: `?` there opens Ask instead of reaching the shell. Needs shell
   * integration (no WSL), so vim, less, ssh and agents' own input always get the key. */
  atPrompt() {
    return this.integrated && !this.running && !this.line && !this.edited && !S.agents[this.sid] && this.xterm.buffer.active.type === "normal";
  }

  // ponytail: heuristic command tracking from keystrokes; shell integration (OSC 633) if it proves flaky.
  track(data) {
    data = data.replace(TERM_REPLIES, ""); // xterm answering the shell (a new ConPTY asks for the cursor), not typing
    for (const part of data.split(/(\r)/)) {
      if (part === "\r") this.commit();
      else if (part === "\x03") (this.line = ""), (this.edited = false);
      else if (part === "\x7f" || part === "\b") this.line = this.line.slice(0, -1);
      else if (part.startsWith("\x1b") || part.includes("\t")) this.edited = true;
      else if (part >= " ") this.line += part;
    }
  }

  commit() {
    let cmd = this.line;
    if (this.edited || !cmd.trim()) {
      const b = this.xterm.buffer.active;
      // join soft-wrapped rows so long commands read as one line
      let y = b.baseY + b.cursorY;
      let text = b.getLine(y)?.translateToString(true) || "";
      while (y > 0 && b.getLine(y)?.isWrapped) text = (b.getLine(--y)?.translateToString(true) || "") + text;
      cmd = text.match(/[>$#❯➜%]\s+(.+)$/)?.[1] || (this.edited ? "" : cmd);
    }
    this.line = "";
    this.edited = false;
    cmd = cmd.trim().split(/\s{3,}/)[0]; // drop right-aligned prompt segments
    if (!cmd) return;
    this.cmd = cmd;
    if (!this.running) this.running = { cmd, at: Date.now() };
    if (!this.integrated) this.send({ type: "command", cmd, at: new Date().toISOString() });
    this.exit = null;
    this.paintCmd();
  }

  paintCmd() {
    const el = document.querySelector(`.pane[data-sid="${this.sid}"] .title .cmd`);
    if (!el) return;
    el.textContent = shortCmd(this.cmd);
    el.title = this.exit ? `${this.cmd}（退出码 ${this.exit}）` : this.cmd;
    el.classList.toggle("fail", !!this.exit);
  }

  osc133(data) {
    const [kind, code] = data.split(";");
    this.integrated = true;
    if (kind === "A") {
      this.running = null; // a prompt means nothing runs (an empty Enter sets running but gets no D)
      const m = this.xterm.registerMarker(0);
      if (m) this.prompts.push(m);
      if (this.prompts.length > 500) this.prompts.shift().dispose();
    } else if (kind === "D") {
      const r = this.running;
      this.running = null;
      if (!r || this.replaying || r.restored) return true; // restored: started before this page loaded
      this.exit = code ? +code || 0 : null;
      this.paintCmd();
      this.send({ type: "command", cmd: this.cmd || r.cmd, exit: this.exit, ms: Date.now() - r.at, at: new Date(r.at).toISOString() });
      if (Date.now() - r.at >= LONG_CMD_MS) notifyDone(this, this.cmd || r.cmd, Date.now() - r.at);
    }
    return true;
  }

  osc633(data) {
    if (data.startsWith("E;")) {
      this.cmd = data.slice(2).trim() || this.cmd;
      this.paintCmd();
    }
    return true; // P;Cwd= is recorded server-side
  }

  /** Send the terminal's text to the server; it is what comes back after a restart. */
  snapshot() {
    if (!this.changed || this.replaying || this.closed) return;
    this.changed = false;
    const data = this.text();
    if (data === this.lastSnapshot) return;
    this.lastSnapshot = data;
    this.send({ type: "snapshot", data });
  }

  /** Plain lines with wrapped rows joined: scrollback and screen, then an open TUI's screen. */
  text() {
    const lines = [];
    for (const b of new Set([this.xterm.buffer.normal, this.xterm.buffer.active])) {
      for (let i = 0; i < b.length; i++) {
        const line = b.getLine(i);
        const s = line.translateToString(!b.getLine(i + 1)?.isWrapped);
        if (line.isWrapped && lines.length) lines[lines.length - 1] += s;
        else lines.push(s);
      }
    }
    while (lines.length && !lines.at(-1)) lines.pop();
    return lines.join("\r\n");
  }

  jumpPrompt(dir) {
    const top = this.xterm.buffer.active.viewportY;
    const lines = this.prompts.filter((m) => !m.isDisposed && m.line >= 0).map((m) => m.line);
    const target = dir < 0 ? lines.filter((l) => l < top).pop() : lines.find((l) => l > top);
    if (target === undefined) return dir > 0 && this.xterm.scrollToBottom();
    this.xterm.scrollToLine(target);
  }

  openFind(query = "") {
    let bar = this.el.querySelector(".find-bar");
    if (!bar) {
      bar = document.createElement("div");
      bar.className = "find-bar";
      bar.innerHTML = `<input type="text" placeholder="查找" spellcheck="false" aria-label="在终端中查找" />
        <span class="find-count"></span>
        <button class="icon-btn sm" data-find="prev" title="上一个 (Shift+Enter)" aria-label="上一个匹配">${icon("chevron-up")}</button>
        <button class="icon-btn sm" data-find="next" title="下一个 (Enter)" aria-label="下一个匹配">${icon("chevron")}</button>
        <button class="icon-btn sm" data-find="close" title="关闭 (Esc)" aria-label="关闭查找">${icon("x")}</button>`;
      const input = bar.querySelector("input");
      const count = bar.querySelector(".find-count");
      this.search.onDidChangeResults(({ resultIndex, resultCount }) => {
        count.textContent = !input.value ? "" : resultCount ? `${resultIndex + 1}/${resultCount}` : "无结果";
      });
      const go = (dir, incremental = false) => {
        if (!input.value) return this.search.clearDecorations();
        const opts = { incremental, decorations: FIND_DECORATIONS };
        dir < 0 ? this.search.findPrevious(input.value, opts) : this.search.findNext(input.value, opts);
      };
      input.addEventListener("input", () => go(1, true));
      input.addEventListener("keydown", (e) => {
        e.stopPropagation();
        if (e.key === "Enter") go(e.shiftKey ? -1 : 1);
        else if (e.key === "Escape") this.closeFind();
        else if (e.key.toLowerCase() === "f" && e.ctrlKey) {
          e.preventDefault();
          input.select();
        }
      });
      bar.addEventListener("click", (e) => {
        const a = e.target.closest("[data-find]")?.dataset.find;
        if (a === "close") this.closeFind();
        else if (a) go(a === "prev" ? -1 : 1);
      });
      this.el.append(bar);
    }
    const input = bar.querySelector("input");
    const sel = query || this.xterm.getSelection();
    if (sel && !sel.includes("\n")) input.value = sel;
    input.focus();
    input.select();
    if (input.value) this.search.findNext(input.value, { decorations: FIND_DECORATIONS });
  }

  closeFind() {
    this.search.clearDecorations();
    this.el.querySelector(".find-bar")?.remove();
    this.focus();
  }

  mount(container) {
    container.append(this.el);
    if (!this.opened) {
      this.xterm.open(this.el);
      this.xterm.textarea.addEventListener("focus", () => setFocus(this.sid));
      this.xterm.registerLinkProvider(pathLinks(this));
      // 粘贴/拖入图片或文件：上传后自动把临时路径插入终端输入（适配 AI 智能体窗口）
      this.el.addEventListener(
        "paste",
        (e) => {
          const files = dataTransferFiles(e.clipboardData);
          if (!files.length) return;
          e.preventDefault();
          e.stopPropagation();
          uploadTerminalFiles(this, files);
        },
        true,
      );
      this.el.addEventListener(
        "dragover",
        (e) => {
          if (e.dataTransfer?.types?.includes("Files")) {
            e.preventDefault();
            this.el.classList.add("drop-file");
          }
        },
        true,
      );
      this.el.addEventListener("dragleave", () => this.el.classList.remove("drop-file"), true);
      this.el.addEventListener(
        "drop",
        (e) => {
          const files = dataTransferFiles(e.dataTransfer);
          if (!files.length) return;
          e.preventDefault();
          e.stopPropagation();
          this.el.classList.remove("drop-file");
          uploadTerminalFiles(this, files);
        },
        true,
      );
      this.opened = true;
      this.connect();
      syncTermResources();
    }
  }

  ready() {
    if (this.ws?.readyState === WebSocket.OPEN) return Promise.resolve();
    return new Promise((r) => this.readyWaiters.push(r));
  }

  connect() {
    if (this.closed) return;
    const ws = new WebSocket(`${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/ws/${this.sid}`);
    this.ws = ws;
    this.status("");
    this.heard = Date.now();
    ws.onopen = () => {
      this.heard = Date.now();
      if (this.connectedOnce) this.xterm.reset(); // server replays scrollback
      this.connectedOnce = true;
      this.retry = 0;
      this.size = null;
      this.fit(true);
      if (!this.gotOutput) this.status("正在启动 Shell…", true);
      for (const m of (this.queued || []).splice(0)) this.send(m);
      this.readyWaiters.splice(0).forEach((r) => r());
    };
    ws.onmessage = (ev) => {
      this.heard = Date.now();
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }
      if (msg.type === "restored") {
        // 上次运行的输出；保留在滚动区，新 Shell 提示符紧接在后面显示
        this.replaying++;
        const old = msg.data.replace(/\s+$/, "").replace(/\r?\n/g, "\r\n");
        const when = msg.when ? ` ${msg.when}` : "";
        this.xterm.write(`\x1b[0m${old}\r\n\x1b[2m--- 已恢复${when} ---\x1b[0m\r\n`, () => this.replaying--);
      } else if (msg.type === "output") {
        if (!this.gotOutput) {
          this.gotOutput = true;
          this.status("");
        }
        if (msg.replay) {
          this.replaying++;
          this.xterm.write(msg.data, () => this.replaying--);
        } else {
          this.xterm.write(msg.data);
          this.changed = true;
          const now = Date.now();
          if (now - (this.lastOut || 0) > AGENT_QUIET_MS) this.busySince = now; // a new burst of output
          this.lastOut = now;
          markUnread(this.sid);
        }
      }
      else if (msg.type === "exit") this.exited();
      else if (msg.type === "prompt") {
        // the server saw this shell's prompt marks (a replayed screen has none): at a prompt, or running something
        this.integrated = true;
        this.running = msg.at ? null : this.running || { cmd: "", at: Date.now(), restored: true };
      }
      else if (msg.type === "snapshot") { // another terminal's agent is reading this screen (sd peek)
        this.changed = true;
        this.lastSnapshot = null;
        this.snapshot();
      }
      else if (msg.type === "error") this.status(msg.message);
      else if (msg.type === "clipboard") this.send({ type: "input", data: msg.data });
    };
    ws.onclose = (ev) => {
      if (this.closed) return;
      if (ev.code === 4404 || ev.code === 1000) return this.exited();
      if (ev.code === 1008 || ev.code === 4423) return bus.dispatchEvent(new Event("locked")); // logging in reloads the page
      this.status("正在重新连接…", true);
      const delay = Math.min(10000, 500 * 2 ** this.retry++);
      clearTimeout(this.retryTimer);
      this.retryTimer = setTimeout(() => this.connect(), delay);
    };
  }

  /** Heartbeat: a socket silent for 45s is dead (sleep, Wi-Fi switch, VPN drop), so replace it. */
  heartbeat() {
    if (this.closed || this.ws?.readyState !== WebSocket.OPEN) return;
    if (Date.now() - this.heard > 45000) return this.ws.close();
    this.send({ type: "ping" });
  }

  /** Reconnect now instead of waiting out the backoff (network back, tab visible again). */
  reconnectNow() {
    if (this.closed || this.ws?.readyState === WebSocket.OPEN || this.ws?.readyState === WebSocket.CONNECTING) return;
    clearTimeout(this.retryTimer);
    this.retry = 0;
    this.connect();
  }

  status(text, loading = false) {
    let el = this.el.querySelector(".pane-status");
    if (!text) return el?.remove();
    if (!el) {
      el = document.createElement("div");
      el.className = "pane-status";
      this.el.append(el);
    }
    el.innerHTML = loading ? `<span class="spinner sm"></span>` : "";
    el.append(text);
  }

  send(msg) {
    if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify(msg));
    else if (msg.type === "input") (this.queued ||= []).push(msg); // typed while (re)connecting: sent once open
  }

  fit(force = false) {
    if (!this.opened || !this.el.offsetParent) return;
    try {
      this.fitAddon.fit();
    } catch {
      return;
    }
    const { rows, cols } = this.xterm;
    if (force || !this.size || this.size.rows !== rows || this.size.cols !== cols) {
      this.size = { rows, cols };
      this.send({ type: "resize", rows, cols });
    }
  }

  focus() {
    this.xterm.focus();
  }

  exited() {
    if (this.closed) return;
    this.dispose();
    removeSessionLocally(this.sid);
    api(`/api/sessions/${this.sid}`, { method: "DELETE" }).catch(() => {});
  }

  /** 按资源预算启用或释放 WebGL 渲染器（释放后回退 DOM 渲染器，不影响终端数据）。 */
  setGL(on) {
    if (on && !this.gl && !this.glLost) {
      try {
        const gl = new WebglAddon.WebglAddon();
        gl.onContextLoss(() => {
          this.glLost = true;
          if (this.gl === gl) this.gl = null;
          gl.dispose();
        });
        this.xterm.loadAddon(gl);
        this.gl = gl;
      } catch {
        this.gl = null;
        this.glLost = true;
      }
    } else if (!on && this.gl) {
      const gl = this.gl;
      this.gl = null;
      try {
        gl.dispose();
      } catch {
        /* 已释放 */
      }
    }
  }

  dispose() {
    this.closed = true;
    this.ws?.close();
    this.gl = null;
    this.xterm.dispose();
    this.el.remove();
    S.terms.delete(this.sid);
  }
}

// file paths in output (src/app.py:12:5, C:\x\y.ts(3,4), File "a.py", line 7) that exist become links
const PATH_RE = /(?<![\w/\\.:-])((?:[A-Za-z]:[\\/]|~[\\/]|\.{1,2}[\\/]|[\\/])?(?:[\w.@+-]+[\\/])*[\w@+-][\w.@+-]*\.[A-Za-z][\w]{0,7})(?:(?::|\()(\d+)(?:[:,](\d+))?\)?|", line (\d+))?/g;
// `${sid}\n${raw}` -> {ok, at}; short-lived because relative paths change meaning with `cd`
const pathCache = new Map();
const PATH_TTL = 10000;

async function existing(sid, raws) {
  const now = Date.now();
  const fresh = (r) => now - (pathCache.get(`${sid}\n${r}`)?.at ?? 0) < PATH_TTL;
  const todo = raws.filter((r) => !fresh(r));
  if (todo.length) {
    try {
      const { files } = await api("/api/fs/check", { method: "POST", body: { session_id: sid, paths: todo } });
      for (const r of todo) pathCache.set(`${sid}\n${r}`, { ok: files.includes(r), at: now });
    } catch {
      return new Set();
    }
    if (pathCache.size > 5000) pathCache.clear();
  }
  return new Set(raws.filter((r) => pathCache.get(`${sid}\n${r}`)?.ok));
}

function pathLinks(term) {
  return {
    async provideLinks(y, done) {
      const text = term.xterm.buffer.active.getLine(y - 1)?.translateToString(true) || "";
      const found = [...text.matchAll(PATH_RE)].filter((m) => !/^https?:/i.test(text.slice(Math.max(0, m.index - 8), m.index + 1))).slice(0, 20);
      if (!found.length) return done(undefined);
      const ok = await existing(term.sid, [...new Set(found.map((m) => m[1]))]);
      const links = found
        .filter((m) => ok.has(m[1]))
        .map((m) => ({
          range: { start: { x: m.index + 1, y }, end: { x: m.index + m[0].length, y } },
          text: m[0],
          decorations: { underline: true, pointerCursor: true },
          activate: () =>
            S.settings.editor === "shelldeck"
              ? openFile(m[1], { sid: term.sid, line: +(m[2] || m[4] || 0) })
              : api("/api/open", { method: "POST", body: { session_id: term.sid, path: m[1], line: +(m[2] || m[4] || 0), col: +(m[3] || 0) } })
                  .catch((e) => toastError(e)),
        }));
      done(links.length ? links : undefined);
    },
  };
}

export function portChips(sid) {
  return (S.ports[sid] || []).map((p) => `<button class="port-chip" data-port="${p}" title="打开 http://localhost:${p}">${icon("external")}${p}</button>`).join("");
}

/** "AI · Claude Code · opus" in the pane header while a coding agent runs in the terminal. */
export function agentChip(sid) {
  const a = S.agents[sid];
  if (!a) return "";
  const model = a.model || a.context?.model;
  const state = S.agentState[sid];
  const pct = ctxPct(a);
  const tip = [
    `${a.label} 正在此终端中运行${model ? `（模型 ${model}）` : ""}`,
    S.serverStatus[sid] ? `状态：${S.serverStatus[sid].meta?.state_label || S.serverStatus[sid].state}（来自 ${S.serverStatus[sid].source}）` : "",
    state === "approval" ? (isSubAgent(sid) ? "它正在询问其父智能体（如果父级是普通 Shell，则在询问你）。" : "它正在向你提问。") : state === "working" ? "正在工作。" : "",
    pct === null ? "" : `上下文：${fmtTokens(a.context.used)} / ${fmtTokens(a.context.window)} tokens（${pct}%）${a.context.estimated ? "，窗口为估算值" : ""}`,
  ].filter(Boolean).join("\n");
  return `<span class="ai-chip ${state || ""}" title="${esc(tip)}">${icon("sparkle")}<b>${state !== "approval" ? "AI" : isSubAgent(sid) ? "询问中" : "需要你"}</b>${esc(a.label)}${model ? `<small>${esc(model)}</small>` : ""}${pct === null ? "" : `<small class="ctx" data-level="${pct >= 85 ? "high" : pct >= 60 ? "mid" : ""}">${pct}%</small>`}</span>`;
}

/** Percent of the agent's context window in use, or null when unknown. */
export function ctxPct(a) {
  const c = a?.context;
  return c?.window && c.used != null ? Math.min(100, Math.round((100 * c.used) / c.window)) : null;
}

export function fmtTokens(n) {
  return n >= 1e6 ? `${+(n / 1e6).toFixed(n % 1e6 ? 1 : 0)}M` : n >= 1000 ? `${Math.round(n / 1000)}k` : `${n}`;
}

// ------------------------------------------------ agent needs you: an actual question on screen
const AGENT_QUIET_MS = 2500; // a prompt counts once the screen stops changing
const AGENT_BUSY_MS = 5000; // output for at least this long counts as working (not a redraw or echo)
// Approval menus and questions of Claude Code, Codex and Devin (strings from their binaries), plus [y/n].
// Keep in sync with agents.QUESTION.
const QUESTION_RE = /do you want to (?:proceed|make this edit|create|run|allow)|would you like to (?:proceed|run|make|grant|continue)|yes, allow once|yes, and don't ask|allow (?:once|for this session)|do you trust the files|yes, i trust|enter to (?:select|confirm|approve)|plan needs changes|\[y\/n\]|\(y\/n\)/i;
const AUTHORITATIVE = new Set(["integration", "custom", "native"]); // lifecycle sources that beat screen detection
const PROMPT_LINES = 20; // agents draw their prompts at the bottom; text higher up is conversation
// a sub-agent's question relayed to its parent (server.py _forward_question): on the parent's screen, not asking you
const RELAYED_RE = /\[shelldeck\]\s+Your\s+sub-agent[\s\S]*?really\s+their\s+call/g;

/** The last non-empty lines of the visible screen, wrapped rows joined, relayed questions left out. */
function screenTail(t) {
  const buf = t.xterm.buffer.active;
  const out = [];
  for (let y = buf.viewportY; y < buf.viewportY + t.xterm.rows; y++) {
    const line = buf.getLine(y);
    const text = line?.translateToString(true) || "";
    if (line?.isWrapped && out.length) out[out.length - 1] += text;
    else out.push(text);
  }
  const lines = out.join("\n").replace(RELAYED_RE, "").split("\n");
  return lines.filter((l) => l.trim()).slice(-PROMPT_LINES).join("\n");
}

/** Spawned by another agent: its questions go to that agent (server side), never to you. */
export function isSubAgent(sid) {
  return !!findSession(sid)?.parent;
}

/** working | approval | undefined, per agent terminal. Called by the 2s stats poller.
 * Only a question on screen alerts; an agent that simply finished stays quiet. */
export function updateAgentStates() {
  const now = Date.now();
  for (const [sid, a] of Object.entries(S.agents)) {
    const t = S.terms.get(sid);
    const quiet = !t?.lastOut || now - t.lastOut > AGENT_QUIET_MS;
    const was = S.agentState[sid];
    let state;
    const server = S.serverStatus[sid];
    // an integration's report outranks what this tab can see; the screen heuristic is the fallback
    if (server && AUTHORITATIVE.has(server.source)) state = server.state === "blocked" ? "approval" : server.state === "working" ? "working" : undefined;
    else if (t && quiet && QUESTION_RE.test(screenTail(t))) state = "approval";
    else if (a.context?.state === "busy") state = "working"; // Claude Code reports it
    else if (t && !quiet) state = now - t.busySince > AGENT_BUSY_MS ? "working" : was === "approval" ? undefined : was;
    S.agentState[sid] = state;
    if (state === "approval" && was !== "approval" && !isSubAgent(sid)) {
      const s = findSession(sid);
      if (notify(sid, `${a.label} 正在向你提问`, s ? `${s.nick ? `${s.nick} · ` : ""}${sessionTitle(s)} · ${s.project.name}` : "", "warn")) views.chime();
    }
  }
  for (const sid of Object.keys(S.agentState)) if (!S.agents[sid]) delete S.agentState[sid];
  for (const sid of Object.keys(S.serverStatus)) if (!S.agents[sid]) delete S.serverStatus[sid];
}

const CMD_MAX = 32;
// replies xterm sends on its own: cursor position, device attributes, focus in/out, OSC color answers
const TERM_REPLIES = /\x1b\[[?>]?[\d;]*[RcIO]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g;
const LONG_CMD_MS = 10000; // commands at least this long notify when they finish out of view
// search decorations must be #rrggbb
const FIND_DECORATIONS = { matchBackground: "#3f3f46", activeMatchBackground: "#7c3aed", matchOverviewRuler: "#71717a", activeMatchColorOverviewRuler: "#a78bfa" };

function fmtDur(ms) {
  const s = Math.round(ms / 1000);
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`;
}

function notifyDone(t, cmd, ms) {
  const s = findSession(t.sid);
  const title = `${t.exit ? "失败" : "已完成"}：${shortCmd(cmd) || "命令"}`;
  const body = `${s ? `${sessionTitle(s)} · ` : ""}${fmtDur(ms)}${t.exit ? ` · 退出码 ${t.exit}` : ""}`;
  notify(t.sid, title, body, t.exit ? "error" : "");
}

/** Toast (plus a desktop notification when the window is in the background), unless sid is on screen.
 * Returns whether it alerted. */
export function notify(sid, title, body, kind = "", extra = []) {
  const away = document.hidden || !document.hasFocus();
  if (!away && S.view === "terminals" && S.focused === sid) return false;
  const show = () => {
    window.focus();
    showSession(sid);
  };
  const canAsk = "Notification" in window && Notification.permission === "default";
  toast({
    title,
    body,
    kind,
    timeout: 10000,
    actions: [{ label: "查看", onClick: show }, ...extra, ...(canAsk ? [{ label: "开启桌面通知", onClick: () => Notification.requestPermission() }] : [])],
  });
  if (away && "Notification" in window && Notification.permission === "granted") {
    const n = new Notification(title, { body, icon: "/static/icon-192.png", tag: sid });
    n.onclick = () => {
      show();
      n.close();
    };
  }
  return true;
}

// sessions that printed output while out of view; cleared when shown
function isVisible(sid) {
  return S.view === "terminals" && leaves().includes(sid);
}

function markUnread(sid) {
  if (S.unread.has(sid) || isVisible(sid)) return;
  S.unread.add(sid);
  $(`.sess-row[data-sid="${sid}"]`)?.classList.add("unread");
}

function clearUnread() {
  for (const sid of [...S.unread]) {
    if (!isVisible(sid)) continue;
    S.unread.delete(sid);
    $(`.sess-row[data-sid="${sid}"]`)?.classList.remove("unread");
  }
}

function shortCmd(cmd) {
  if (!cmd) return "";
  return cmd.length > CMD_MAX ? `${cmd.slice(0, CMD_MAX - 1)}…` : cmd;
}

function getTerm(sid) {
  let t = S.terms.get(sid);
  if (!t) {
    t = new Term(sid);
    S.terms.set(sid, t);
  }
  return t;
}

// ----------------------------------------------------------------- layout

const isLeaf = (n) => n && "sid" in n;

export function leaves(n) {
  if (n === undefined) {
    if (isFree()) return Object.keys(S.free);
    n = S.layout;
  }
  if (!n) return [];
  return isLeaf(n) ? [n.sid] : n.kids.flatMap((k) => leaves(k));
}

function mapTree(n, fn) {
  if (!n) return null;
  if (isLeaf(n)) return fn(n);
  const kids = [];
  const sizes = [];
  n.kids.forEach((k, i) => {
    const r = mapTree(k, fn);
    if (r) {
      kids.push(r);
      sizes.push(n.sizes[i]);
    }
  });
  if (!kids.length) return null;
  if (kids.length === 1) return kids[0];
  const total = sizes.reduce((a, b) => a + b, 0);
  return { dir: n.dir, kids, sizes: sizes.map((s) => s / total) };
}

function removeLeaf(sid) {
  delete S.free[sid];
  S.layout = mapTree(S.layout, (l) => (l.sid === sid ? null : l));
}

function replaceLeaf(targetSid, sid) {
  S.layout = mapTree(S.layout, (l) => (l.sid === targetSid ? { sid } : l));
}

/** Put `sid` next to `targetSid`. side: left|right|top|bottom */
function splitAt(targetSid, sid, side) {
  const dir = side === "left" || side === "right" ? "row" : "col";
  const before = side === "left" || side === "top";
  S.layout = mapTree(S.layout, (l) => {
    if (l.sid !== targetSid) return l;
    const kids = before ? [{ sid }, l] : [l, { sid }];
    return { dir, kids, sizes: [0.5, 0.5] };
  });
  // flatten same-direction nesting so gutters stay simple
  S.layout = flatten(S.layout);
}

function flatten(n) {
  if (isLeaf(n)) return n;
  const kids = [];
  const sizes = [];
  n.kids.forEach((k, i) => {
    const f = flatten(k);
    if (!isLeaf(f) && f.dir === n.dir) {
      f.kids.forEach((kk, j) => {
        kids.push(kk);
        sizes.push(n.sizes[i] * f.sizes[j]);
      });
    } else {
      kids.push(f);
      sizes.push(n.sizes[i]);
    }
  });
  return { dir: n.dir, kids, sizes };
}

function saveLayout() {
  if (EMBED) return;
  store.set("layout", S.layout);
  store.set("free", S.free);
  store.set("focused", S.focused);
}

export function renderLayout() {
  const root = $("#layout");
  const hold = $("#term-store");
  for (const t of S.terms.values()) hold.append(t.el);
  root.innerHTML = "";
  if (!leaves().includes(S.focused)) S.focused = leaves()[0] || null;
  // small screens and maximize show only the focused pane
  const single = mobile.matches || $("#app").classList.contains("maximized");
  const free = !single && isFree();
  if (free) root.append(buildFree());
  else if (S.focused) root.append(single ? buildPane(S.focused) : buildNode(S.layout));
  root.classList.toggle("free", free);
  $("#empty").hidden = leaves().length > 0;
  markFocus();
  saveLayout();
  clearUnread();
  syncTermResources();
  fitVisible(true);
}

function buildNode(n) {
  if (isLeaf(n)) return buildPane(n.sid);
  const el = document.createElement("div");
  el.className = `split split-${n.dir}`;
  n.kids.forEach((k, i) => {
    if (i) el.append(buildGutter(n, i, el));
    const child = buildNode(k);
    child.style.flex = `${n.sizes[i]} 1 0`;
    el.append(child);
  });
  return el;
}

function buildGutter(node, i, splitEl) {
  const g = document.createElement("div");
  g.className = "gutter";
  g.addEventListener("pointerdown", (e) => {
    e.preventDefault();
    g.setPointerCapture(e.pointerId);
    g.classList.add("dragging");
    const horizontal = node.dir === "row";
    const kids = [...splitEl.children].filter((c) => !c.classList.contains("gutter"));
    const a = kids[i - 1].getBoundingClientRect();
    const b = kids[i].getBoundingClientRect();
    const start = horizontal ? e.clientX : e.clientY;
    const sizeA = horizontal ? a.width : a.height;
    const sizeB = horizontal ? b.width : b.height;
    const share = node.sizes[i - 1] + node.sizes[i];
    const move = (ev) => {
      const delta = (horizontal ? ev.clientX : ev.clientY) - start;
      const min = 80;
      const na = Math.max(min, Math.min(sizeA + sizeB - min, sizeA + delta));
      node.sizes[i - 1] = (share * na) / (sizeA + sizeB);
      node.sizes[i] = share - node.sizes[i - 1];
      kids[i - 1].style.flex = `${node.sizes[i - 1]} 1 0`;
      kids[i].style.flex = `${node.sizes[i]} 1 0`;
      fitVisible();
    };
    const up = () => {
      g.classList.remove("dragging");
      g.removeEventListener("pointermove", move);
      saveLayout();
      fitVisible();
    };
    g.addEventListener("pointermove", move);
    g.addEventListener("pointerup", up, { once: true });
  });
  g.addEventListener("dblclick", () => {
    node.sizes = node.sizes.map(() => 1 / node.sizes.length);
    renderLayout();
  });
  return g;
}

let fitTimer = 0;
/** Debounced by default for continuous resize (drag); pass true for a one-shot structural
 * change (opening/closing/splitting a pane), where the 60ms coalescing delay just shows up
 * as the terminal snapping to size after the layout already moved. */
function fitVisible(immediate = false) {
  clearTimeout(fitTimer);
  const run = () => requestAnimationFrame(() => {
    for (const sid of leaves()) S.terms.get(sid)?.fit();
  });
  if (immediate) run();
  else fitTimer = setTimeout(run, 60);
}

function buildPane(sid) {
  const s = findSession(sid);
  const pane = document.createElement("div");
  pane.className = S.agents[sid] ? "pane ai" : "pane";
  pane.dataset.sid = sid;
  pane.innerHTML = `<div class="pane-head" draggable="true" title="拖动以移动或拆分">
      ${icon("terminal")}
      <span class="title">${s?.nick ? `<b class="nick" title="终端名称：sd peek/tell ${esc(s.nick)}">${esc(s.nick)}</b>` : ""}${esc(s ? sessionTitle(s) : sid)}<span class="cmd${S.terms.get(sid)?.exit ? " fail" : ""}" title="${esc(S.terms.get(sid)?.cmd || "")}">${esc(shortCmd(S.terms.get(sid)?.cmd))}</span><small>${esc(s?.project.name || "")}${s?.project.remote_id ? ` · ${esc(machineName(s.project.remote_id))}` : ""}</small></span>
      <span class="agent">${agentChip(sid)}</span>
      <span class="ports">${portChips(sid)}</span>
      <button class="icon-btn sm" data-pane="replay" title="重放上一条命令 (Ctrl+Alt+P)" aria-label="重放上一条命令">${icon("refresh")}</button>
      <button class="icon-btn sm" data-pane="bg" title="发送到后台：保持运行，可从侧边栏重新打开 (Ctrl+Alt+W)" aria-label="发送到后台">${icon("eye-off")}</button>
      <button class="icon-btn sm" data-pane="max" title="最大化 (Ctrl+Alt+Enter)" aria-label="最大化">${icon($("#app").classList.contains("maximized") ? "minimize" : "maximize")}</button>
      <button class="icon-btn sm" data-pane="menu" title="更多" aria-label="更多">${icon("more")}</button>
      <button class="icon-btn sm danger" data-pane="kill" title="关闭终端 (Ctrl+Alt+Q)" aria-label="关闭终端">${icon("x")}</button>
    </div><div class="pane-body"></div>`;
  const head = pane.firstElementChild;
  head.addEventListener("click", (e) => {
    const port = e.target.closest("[data-port]")?.dataset.port;
    if (port) return window.open(`http://localhost:${port}`, "_blank", "noopener");
    const b = e.target.closest("[data-pane]");
    setFocus(sid);
    if (!b) return;
    if (b.dataset.pane === "max") toggleMaximize();
    if (b.dataset.pane === "kill") closeTerminal(sid);
    if (b.dataset.pane === "menu") paneMenu(b, sid);
    if (b.dataset.pane === "replay") replayLast(sid);
    if (b.dataset.pane === "bg") hidePane(sid);
  });
  head.addEventListener("dblclick", (e) => {
    if (!e.target.closest("button")) toggleMaximize();
  });
  head.addEventListener("dragstart", (e) => {
    e.dataTransfer.setData("application/x-shelldeck-session", sid);
    e.dataTransfer.effectAllowed = "move";
  });
  pane.addEventListener("mousedown", () => setFocus(sid));
  paintPane(pane, sid);
  if (!isFree()) wireDrop(pane, sid);
  const term = getTerm(sid);
  term.mount(pane.querySelector(".pane-body"));
  new ResizeObserver(() => fitVisible()).observe(pane.querySelector(".pane-body"));
  return pane;
}

// ---------------------------------------------------------- free layout

let topZ = 1;

function buildFree() {
  const canvas = document.createElement("div");
  canvas.className = "free-canvas";
  let maxX = 0;
  let maxY = 0;
  for (const [sid, r] of Object.entries(S.free)) {
    topZ = Math.max(topZ, r.z || 1);
    const pane = buildPane(sid);
    pane.classList.add("floating");
    place(pane, r);
    wireFloating(pane, sid);
    canvas.append(pane);
    maxX = Math.max(maxX, r.x + r.w);
    maxY = Math.max(maxY, r.y + r.h);
  }
  const spacer = document.createElement("div");
  spacer.className = "free-spacer";
  spacer.style.left = `${maxX + 8}px`;
  spacer.style.top = `${maxY + 8}px`;
  canvas.append(spacer);
  return canvas;
}

function place(pane, r) {
  Object.assign(pane.style, { left: `${r.x}px`, top: `${r.y}px`, width: `${r.w}px`, height: `${r.h}px`, zIndex: r.z || 1 });
}

function raise(sid) {
  const r = S.free[sid];
  if (!r) return;
  r.z = ++topZ;
  const pane = $(`.pane.floating[data-sid="${sid}"]`);
  if (pane) pane.style.zIndex = r.z;
}

/** Pointer-drag the title to move, the corner grip to resize. */
function wireFloating(pane, sid) {
  const head = pane.querySelector(".pane-head");
  head.draggable = false;
  const grip = document.createElement("div");
  grip.className = "grip";
  grip.title = "拖动以调整大小";
  pane.append(grip);
  const drag = (el, apply) =>
    el.addEventListener("pointerdown", (e) => {
      if (e.button !== 0 || e.target.closest("button")) return;
      e.preventDefault();
      el.setPointerCapture(e.pointerId);
      raise(sid);
      const r = S.free[sid];
      const start = { x: e.clientX, y: e.clientY, r: { ...r } };
      let frame = 0;
      pane.classList.add("dragging");
      const move = (ev) => {
        apply(r, start.r, ev.clientX - start.x, ev.clientY - start.y);
        cancelAnimationFrame(frame);
        frame = requestAnimationFrame(() => {
          if (r.w === start.r.w && r.h === start.r.h) {
            pane.style.transform = `translate(${r.x - start.r.x}px, ${r.y - start.r.y}px)`;
          } else place(pane, r);
        });
      };
      el.addEventListener("pointermove", move);
      el.addEventListener(
        "pointerup",
        () => {
          el.removeEventListener("pointermove", move);
          cancelAnimationFrame(frame);
          pane.classList.remove("dragging");
          pane.style.transform = "";
          saveLayout();
          renderLayout();
          S.terms.get(sid)?.focus();
        },
        { once: true },
      );
    });
  drag(head, (r, o, dx, dy) => {
    r.x = Math.max(0, o.x + dx);
    r.y = Math.max(0, o.y + dy);
  });
  drag(grip, (r, o, dx, dy) => {
    r.w = Math.max(280, o.w + dx);
    r.h = Math.max(160, o.h + dy);
  });
}

function addFree(sid) {
  const box = $("#layout").getBoundingClientRect();
  const n = Object.keys(S.free).length;
  const w = Math.round(Math.min(760, Math.max(360, box.width * 0.55)));
  const h = Math.round(Math.min(460, Math.max(220, box.height * 0.55)));
  const step = 30;
  S.free[sid] = {
    x: 12 + ((n * step) % Math.max(step, box.width - w - 24)),
    y: 12 + ((n * step) % Math.max(step, box.height - h - 24)),
    w,
    h,
    z: ++topZ,
  };
}

/** Arrange free windows in a grid; the canvas scrolls when they don't fit. */
export function tileAll(render = true) {
  const sids = Object.keys(S.free);
  if (!sids.length) return;
  const box = $("#layout").getBoundingClientRect();
  const gap = 10;
  const W = Math.max(400, box.width - gap);
  const H = Math.max(300, box.height - gap);
  const cols = Math.max(1, Math.min(Math.ceil(Math.sqrt(sids.length)), Math.floor(W / 360)));
  const rows = Math.ceil(sids.length / cols);
  const w = Math.floor(W / cols) - gap;
  const h = Math.max(240, Math.floor(H / rows) - gap);
  sids.forEach((sid, i) => {
    S.free[sid] = { x: gap + (i % cols) * (w + gap), y: gap + Math.floor(i / cols) * (h + gap), w, h, z: 1 };
  });
  if (render) renderLayout();
}

function paneMenu(anchor, sid) {
  menu(anchor, [
    { label: "重命名", icon: "pencil", onClick: () => renameSession(sid) },
    { label: "向右拆分", icon: "split-h", hint: "Ctrl+Alt+\\", onClick: () => splitNew("row", sid) },
    { label: "向下拆分", icon: "split-v", hint: "Ctrl+Alt+-", onClick: () => splitNew("col", sid) },
    { label: "重放上一条命令", icon: "refresh", hint: "Ctrl+Alt+P", onClick: () => replayLast(sid) },
    { label: "发送到后台（保持运行）", icon: "eye-off", hint: "Ctrl+Alt+W", onClick: () => hidePane(sid) },
    { label: "粘贴共享剪贴板", icon: "clipboard", onClick: () => S.terms.get(sid)?.send({ type: "clipboard_get" }) },
    { label: "复制选中内容到共享剪贴板", icon: "clipboard", onClick: () => copyToShared(sid) },
    "sep",
    { label: "关闭终端", icon: "trash", danger: true, onClick: () => killSession(sid) },
  ]);
}

function copyToShared(sid) {
  const t = S.terms.get(sid);
  const text = t?.xterm.getSelection() || "";
  if (!text) return toast({ title: "请先在终端中选中文本" });
  t.send({ type: "clipboard_set", data: text });
  toast({ title: "已复制到共享剪贴板" });
}

// Drag a pane head or a sidebar session onto a pane: edges split, centre swaps.
function wireDrop(pane, sid) {
  let hint = null;
  const zoneOf = (e) => {
    const r = pane.getBoundingClientRect();
    const x = (e.clientX - r.left) / r.width;
    const y = (e.clientY - r.top) / r.height;
    const d = { left: x, right: 1 - x, top: y, bottom: 1 - y };
    const [side, dist] = Object.entries(d).sort((a, b) => a[1] - b[1])[0];
    return dist < 0.28 ? side : "center";
  };
  const clear = () => {
    hint?.remove();
    hint = null;
  };
  pane.addEventListener("dragover", (e) => {
    if (!e.dataTransfer.types.includes("application/x-shelldeck-session")) return;
    e.preventDefault();
    const zone = zoneOf(e);
    if (!hint) {
      hint = document.createElement("div");
      hint.className = "drop-hint";
      pane.append(hint);
    }
    const pos = { left: "0 50% 0 0", right: "0 0 0 50%", top: "0 0 50% 0", bottom: "50% 0 0 0", center: "0 0 0 0" }[zone];
    hint.style.inset = pos;
  });
  pane.addEventListener("dragleave", (e) => {
    if (!pane.contains(e.relatedTarget)) clear();
  });
  pane.addEventListener("drop", (e) => {
    const src = e.dataTransfer.getData("application/x-shelldeck-session");
    const zone = zoneOf(e);
    clear();
    if (!src || src === sid) return;
    e.preventDefault();
    const inLayout = leaves().includes(src);
    if (zone === "center") {
      if (inLayout) {
        S.layout = mapTree(S.layout, (l) => (l.sid === sid ? { sid: src } : l.sid === src ? { sid } : l));
      } else replaceLeaf(sid, src);
    } else {
      if (inLayout) removeLeaf(src);
      splitAt(sid, src, zone);
    }
    S.focused = src;
    renderLayout();
    S.terms.get(src)?.focus();
  });
}

function markFocus() {
  for (const p of $$(".pane")) p.classList.toggle("focused", p.dataset.sid === S.focused);
  renderCrumbs();
  renderSidebarActive();
}

export function setFocus(sid) {
  if (S.doneUnseen.delete(sid)) renderSidebar(); // looked at it in place
  if (isFree()) raise(sid);
  if (S.focused === sid) return;
  S.focused = sid;
  markFocus();
  saveLayout();
  syncTermResources();
}

function toggleMaximize(force) {
  const app = $("#app");
  app.classList.toggle("maximized", force);
  renderLayout();
  S.terms.get(S.focused)?.focus();
}

/** Show a session: focus if visible, else open it in the focused pane (or split with `split`). */
export function showSession(sid, { split = null } = {}) {
  S.doneUnseen.delete(sid); // reviewed
  switchView("terminals");
  if (mobile.matches) $("#app").classList.remove("sb-mobile-open");
  if (isFree()) {
    if (!S.free[sid]) addFree(sid);
    raise(sid);
  } else if (leaves().includes(sid)) {
    S.focused = sid;
  } else if (!S.layout) {
    S.layout = { sid };
  } else if (split) {
    splitAt(S.focused || leaves()[0], sid, split === "row" ? "right" : "bottom");
  } else {
    replaceLeaf(S.focused || leaves()[0], sid);
  }
  S.focused = sid;
  renderLayout();
  const t = S.terms.get(sid);
  setTimeout(() => t?.focus(), 0);
  return t;
}

function autoSplitDir() {
  // Split the largest pane on its long side; panes have min sizes, so #layout scrolls past that.
  if (mobile.matches) return null;
  let best = null;
  for (const p of $$("#layout .pane[data-sid]")) {
    const r = p.getBoundingClientRect();
    if (!best || r.width * r.height > best.area) best = { sid: p.dataset.sid, area: r.width * r.height, r };
  }
  if (!best) return null;
  S.focused = best.sid;
  // only split sideways while both halves stay wide; otherwise stack (vertical scroll only)
  return best.r.width >= 760 && best.r.width >= best.r.height * 1.3 ? "row" : "col";
}

export async function newTerminal(projectId, shell = "", { split } = {}) {
  const project = S.projects.find((p) => p.id === projectId) || focusedProject();
  if (!project && S.machine !== "local") {  // a machine with no folders yet: a shell in its home
    try {
      const r = await api(`/api/remotes/${S.machine}/connect`, { method: "POST", body: {} });
      await refreshProjects();
      return showSession(r.session.id, { split: split === undefined ? autoSplitDir() : split });
    } catch (e) {
      return toastError(e);
    }
  }
  if (!project) return views.addProjectDialog();
  try {
    const s = await api("/api/sessions", { method: "POST", body: { project_id: project.id, shell } });
    await refreshProjects();
    S.collapsed.delete(project.id);
    return showSession(s.id, { split: split === undefined ? autoSplitDir() : split });
  } catch (e) {
    toastError(e);
  }
}

function splitNew(dir, sid = S.focused) {
  const s = sid && findSession(sid);
  if (sid) S.focused = sid;
  return newTerminal(s?.project.id, s?.shell || "", { split: dir });
}

/** Take a pane off the screen; its shell and whatever runs in it keep going. The sidebar row brings it back. */
function hidePane(sid) {
  const t = S.terms.get(sid);
  removeLeaf(sid);
  renderLayout();
  renderSidebar();
  const s = findSession(sid);
  toast({ title: t?.running ? `后台运行中：${shortCmd(t.running.cmd)}` : "已发送到后台", body: `${s?.nick || "终端"} 仍保留在侧边栏中，点击可重新显示。`,
    actions: [{ label: "查看", onClick: () => showSession(sid) }] });
}

/** Run the terminal's last command again (refused while one is running or an agent owns the terminal). */
function replayLast(sid) {
  const t = S.terms.get(sid);
  if (!t?.cmd) return toast({ title: "还没有可重放的命令" });
  if (t.running) return toast({ title: "仍有命令正在运行", body: shortCmd(t.running.cmd), kind: "warn" });
  if (S.agents[sid]) return toast({ title: "此处有 AI 智能体正在运行", body: "重放会向它输入内容。", kind: "warn" });
  t.send({ type: "input", data: `${t.cmd}\r` });
  t.focus();
}

/** Close, or offer the background when a command is still running in it. */
async function closeTerminal(sid) {
  const t = S.terms.get(sid);
  if (!t?.running || S.agents[sid]) return killSession(sid);
  const choice = await new Promise((resolve) => {
    let picked = null;
    const d = dialog({
      title: "仍有命令正在运行",
      body: `<p class="muted" style="margin:0"><code>${esc(shortCmd(t.running.cmd))}</code> 正在运行。要在后台继续运行，还是停止并关闭终端？</p>`,
      foot: `<button class="btn" data-close>取消</button><button class="btn danger" data-pick="kill">停止并关闭</button><button class="btn primary" data-pick="bg">保留在后台</button>`,
      onClose: () => resolve(picked),
    });
    d.el.addEventListener("click", (e) => {
      const b = e.target.closest("[data-pick]");
      if (!b) return;
      picked = b.dataset.pick;
      d.close();
    });
    setTimeout(() => $("[data-pick=bg]", d.el)?.focus(), 0);
  });
  if (choice === "bg") hidePane(sid);
  if (choice === "kill") killSession(sid);
}

async function killSession(sid) {
  const t = S.terms.get(sid);
  if (t) t.dispose();
  removeSessionLocally(sid);
  try {
    await api(`/api/sessions/${sid}`, { method: "DELETE" });
  } catch (e) {
    toastError(e);
  }
  refreshProjects();
}

function removeSessionLocally(sid) {
  removeLeaf(sid);
  for (const p of S.projects) p.sessions = p.sessions.filter((s) => s.id !== sid);
  renderLayout();
  renderSidebar();
  S.terms.get(S.focused)?.focus();
}

async function renameSession(sid) {
  const s = findSession(sid);
  const name = await promptDialog("重命名终端", s ? sessionTitle(s) : "");
  if (!name) return;
  try {
    await api(`/api/sessions/${sid}`, { method: "PATCH", body: { name } });
    await refreshProjects();
    renderLayout();
  } catch (e) {
    toastError(e);
  }
}

function focusDirection(dir) {
  const cur = $(`.pane[data-sid="${S.focused}"]`);
  if (!cur) return;
  const a = cur.getBoundingClientRect();
  const ac = { x: a.left + a.width / 2, y: a.top + a.height / 2 };
  let best = null;
  for (const p of $$(".pane")) {
    if (p === cur) continue;
    const b = p.getBoundingClientRect();
    const bc = { x: b.left + b.width / 2, y: b.top + b.height / 2 };
    const dx = bc.x - ac.x;
    const dy = bc.y - ac.y;
    const ok = { left: dx < -1, right: dx > 1, up: dy < -1, down: dy > 1 }[dir];
    if (!ok) continue;
    const dist = Math.hypot(dx, dy);
    if (!best || dist < best.dist) best = { sid: p.dataset.sid, dist };
  }
  if (best) {
    setFocus(best.sid);
    S.terms.get(best.sid)?.focus();
  }
}

// ---------------------------------------------------------------- sidebar

export function orderedProjects() {
  const idx = (id) => {
    const i = S.order.indexOf(id);
    return i < 0 ? Infinity : i;
  };
  return [...S.projects].sort((a, b) => idx(a.id) - idx(b.id) || a.name.localeCompare(b.name));
}

export async function refreshProjects() {
  try {
    const [{ projects }, { remotes }] = await Promise.all([api("/api/projects"), api("/api/remotes").catch(() => ({ remotes: [...S.remotes, ...S.desktops] }))]);
    S.projects = projects;
    S.remotes = remotes.filter((r) => r.kind === "ssh"); // Linux machines: their projects and terminals
    S.desktops = remotes.filter((r) => r.kind === "rdp"); // Windows machines: a remote desktop, opened from the picker
    if (S.machine !== "local" && !S.remotes.some((r) => r.id === S.machine)) setMachine("local");
    if (S.workspace && !workspaces().includes(S.workspace)) setWorkspace(""); // its last project left
    renderMachine();
    renderWorkspace();
    setOnline(true);
  } catch (e) {
    if (e.message !== "locked") setOnline(false);
    return;
  }
  // drop panes whose sessions are gone
  const known = new Set(allSessions().map((s) => s.id));
  const before = leaves().length;
  S.layout = mapTree(S.layout, (l) => (known.has(l.sid) ? l : null));
  for (const sid of Object.keys(S.free)) if (!known.has(sid)) delete S.free[sid];
  for (const [sid, t] of S.terms) if (!known.has(sid)) t.dispose();
  if (leaves().length !== before) renderLayout();
  renderSidebar();
  renderCrumbs();
}

function setOnline(online) {
  S.online = online;
  const c = $("#conn");
  c.classList.toggle("down", !online);
  c.title = online ? "已连接到服务器" : "无法连接服务器";
}

const seenRows = new Set();
const seenPanes = new Set();
let firstSidebar = true;

export function renderSidebar() {
  const nav = $("#projects");
  if (!firstSidebar) nav.classList.add("settled");
  const visible = new Set(leaves());
  const projects = machineProjects();
  if (!projects.length) {
    nav.innerHTML = S.workspace
      ? `<div class="sb-empty">${esc(S.workspace)} 中没有项目。</div>`
      : S.machine === "local"
      ? `<div class="sb-empty">还没有项目。添加一个文件夹即可开始。</div>`
      : `<div class="sb-empty">${esc(machineName())} 上还没有文件夹。<b>新建终端</b>会在其主目录打开 Shell；文件夹按钮可在那里添加项目。</div>`;
    return;
  }
  nav.innerHTML = projects
    .map(
      (p, i) => `<div style="--i:${i}" class="proj ${S.collapsed.has(p.id) ? "collapsed" : ""} ${p.exists ? "" : "missing"}" data-pid="${p.id}">
      <div class="proj-row" draggable="true" data-act="toggle" title="${esc(p.path)}">
        <span class="chev">${icon("chevron")}</span>
        <span class="proj-dot" style="background:${projectColor(p)}"></span>
        <span class="name">${esc(p.name)}</span>
        ${rollupChip(p)}
        ${p.git_changes ? `<button class="git-chg" data-act="changes" title="${p.git_changes} 个已更改文件：显示变更" aria-label="显示 Git 变更">±${p.git_changes}</button>` : ""}
        <span class="count">${p.sessions.length || ""}</span>
        <span class="row-actions">
          ${p.has_git ? `<button class="icon-btn sm" data-act="git" title="Git：变更与历史" aria-label="Git">${icon("git-branch")}</button>` : ""}
          <button class="icon-btn sm" data-act="new" title="新建 ${esc(shellLabel(""))} 终端" aria-label="新建终端">${icon("plus")}</button>
          <button class="icon-btn sm" data-act="menu" title="更多" aria-label="项目操作">${icon("more")}</button>
        </span>
      </div>
      <div class="sessions"><div class="sessions-inner">
        ${p.sessions
          .map(
            (s) => `<div class="sess-row ${S.unread.has(s.id) ? "unread" : ""} ${visible.has(s.id) ? "visible" : ""} ${s.id === S.focused && S.view === "terminals" ? "active" : ""}" data-sid="${s.id}" draggable="true" data-act="open" title="${esc(s.cwd || "")}">
              ${sessionMark(s)}
              <span class="name">${s.nick ? `<b class="nick">${esc(s.nick)}</b>` : ""}${esc(sessionTitle(s))}</span>
              ${!visible.has(s.id) && S.terms.get(s.id)?.running ? `<span class="bg-chip" title="后台运行中：${esc(S.terms.get(s.id).running.cmd)}">运行中</span>` : ""}
              <span class="badge">${esc(shellLabel(s.shell))}</span>
              <span class="row-actions">
                <button class="icon-btn sm" data-act="smenu" title="更多" aria-label="终端操作">${icon("more")}</button>
                <button class="icon-btn sm danger" data-act="kill" title="关闭终端" aria-label="关闭终端">${icon("x")}</button>
              </span>
            </div>`,
          )
          .join("")}
      </div></div>
    </div>`,
    )
    .join("");
  markSeen();
}

/** blocked > working > done(unseen) > idle > unknown: what an agent terminal most needs from you, for ordering. */
export const ATTENTION = ["blocked", "done", "exited", "working", "idle", "unknown"];

/** One agent terminal's attention state: needs-you (top-level only) beats everything, then server state. */
export function attentionOf(sid) {
  if (S.agentState[sid] === "approval" && !isSubAgent(sid)) return "blocked";
  const st = S.serverStatus[sid]?.state;
  if (st === "blocked" && !isSubAgent(sid)) return "blocked";
  if (S.doneUnseen.has(sid)) return "done";
  if (S.agentState[sid] === "working" || st === "working") return "working";
  return S.agents[sid] ? st || "idle" : null;
}

/** The project's most urgent agent state as text (not color alone); nothing for idle terminals. */
function rollupChip(p) {
  const states = p.sessions.map((s) => attentionOf(s.id)).filter(Boolean);
  for (const [state, label] of [["blocked", "需要你"], ["working", "工作中"], ["done", "已完成"]]) {
    const n = states.filter((x) => x === state).length;
    if (n) return `<span class="rollup ${state}" title="${n} 个智能体${label}">${label}${n > 1 ? ` ${n}` : ""}</span>`;
  }
  return "";
}

/** Status mark before a sidebar row: the AI icon while an agent runs in it (amber when it needs you), else the alive dot. */
function sessionMark(s) {
  const a = S.agents[s.id];
  if (!a) return `<span class="dot ${s.alive ? "alive" : ""}"></span>`;
  const state = S.agentState[s.id];
  const needs = state === "approval" && !s.parent;
  const tip = `${a.label}${a.model ? ` · ${a.model}` : ""}: ${needs ? "需要你" : state === "working" ? "工作中" : "运行中"}${s.parent ? " · 子智能体" : ""}`;
  return `<span class="ai-mark ${needs ? "needs" : ""}" title="${esc(tip)}">${icon("sparkle")}</span>`;
}

function markSeen() {
  for (const p of S.projects) for (const s of p.sessions) seenRows.add(s.id);
  firstSidebar = false;
}

function renderSidebarActive() {
  const visible = new Set(leaves());
  for (const r of $$(".sess-row")) {
    r.classList.toggle("active", r.dataset.sid === S.focused && S.view === "terminals");
    r.classList.toggle("visible", visible.has(r.dataset.sid));
  }
}

function projectMenu(anchor, p) {
  const shellItems = S.shells.available.map((k) => ({
    label: `新建 ${shellLabel(k)} 终端`,
    icon: "terminal",
    hint: k === S.settings.default_shell ? "默认" : "",
    onClick: () => newTerminal(p.id, k),
  }));
  menu(anchor, [
    ...shellItems,
    "sep",
    { label: S.settings.editor === "vscode" ? "在 VS Code 中打开" : "打开文件夹", icon: "external", onClick: () => api(`/api/projects/${p.id}/open`, { method: "POST" }).catch(toastError) },
    { label: "重命名项目", icon: "pencil", onClick: () => renameProject(p) },
    { label: p.workspace ? `工作区：${p.workspace}…` : "移动到工作区…", icon: "layers", onClick: () => moveToWorkspace(p) },
    { label: "复制路径", icon: "clipboard", onClick: () => navigator.clipboard.writeText(p.path) },
    "sep",
    { label: "移除项目", icon: "trash", danger: true, onClick: () => removeProject(p) },
  ]);
}

async function renameProject(p) {
  const name = await promptDialog("重命名项目", p.name);
  if (!name) return;
  try {
    await api(`/api/projects/${p.id}`, { method: "PATCH", body: { name } });
    refreshProjects();
  } catch (e) {
    toastError(e);
  }
}

async function removeProject(p) {
  const n = p.sessions.length;
  const ok = await confirmDialog(`从 shelldeck 中移除“${p.name}”？${n ? `其 ${n} 个终端将被关闭。` : ""}磁盘上的文件不会被改动。`, { ok: "移除", danger: true });
  if (!ok) return;
  for (const s of p.sessions) S.terms.get(s.id)?.dispose();
  for (const s of p.sessions) removeLeaf(s.id);
  try {
    await api(`/api/projects/${p.id}`, { method: "DELETE" });
  } catch (e) {
    toastError(e);
  }
  renderLayout();
  refreshProjects();
}

function wireSidebar() {
  const nav = $("#projects");
  nav.addEventListener("click", (e) => {
    const act = e.target.closest("[data-act]");
    if (!act) return;
    const pid = e.target.closest(".proj")?.dataset.pid;
    const sid = e.target.closest(".sess-row")?.dataset.sid;
    const p = S.projects.find((x) => x.id === pid);
    switch (act.dataset.act) {
      case "toggle":
        S.collapsed.has(pid) ? S.collapsed.delete(pid) : S.collapsed.add(pid);
        store.set("collapsed", [...S.collapsed]);
        act.closest(".proj").classList.toggle("collapsed");
        break;
      case "new":
        e.stopPropagation();
        newTerminal(pid);
        break;
      case "git":
        e.stopPropagation();
        showGitGraph(p);
        break;
      case "changes":
        e.stopPropagation();
        showGitGraph(p, "changes");
        break;
      case "menu":
        e.stopPropagation();
        projectMenu(act, p);
        break;
      case "open":
        showSession(sid, { split: e.ctrlKey || e.metaKey ? "row" : null });
        break;
      case "smenu":
        e.stopPropagation();
        menu(act, [
          { label: "在拆分中打开", icon: "split-h", onClick: () => showSession(sid, { split: "row" }) },
          { label: "重命名", icon: "pencil", onClick: () => renameSession(sid) },
          "sep",
          { label: "关闭终端", icon: "trash", danger: true, onClick: () => killSession(sid) },
        ]);
        break;
      case "kill":
        e.stopPropagation();
        closeTerminal(sid);
        break;
    }
  });
  nav.addEventListener("auxclick", (e) => {
    const sid = e.target.closest(".sess-row")?.dataset.sid;
    if (e.button === 1 && sid) showSession(sid, { split: "row" });
  });
  nav.addEventListener("contextmenu", (e) => {
    const sid = e.target.closest(".sess-row")?.dataset.sid;
    const pid = e.target.closest(".proj")?.dataset.pid;
    if (!pid) return;
    e.preventDefault();
    if (sid) {
      menu({ x: e.clientX, y: e.clientY }, [
        { label: "在拆分中打开", icon: "split-h", onClick: () => showSession(sid, { split: "row" }) },
        { label: "重命名", icon: "pencil", onClick: () => renameSession(sid) },
        "sep",
        { label: "关闭终端", icon: "trash", danger: true, onClick: () => killSession(sid) },
      ]);
    } else projectMenu({ x: e.clientX, y: e.clientY }, S.projects.find((x) => x.id === pid));
  });

  // drag: sessions onto panes, projects to reorder
  let dragPid = null;
  nav.addEventListener("dragstart", (e) => {
    const sid = e.target.closest(".sess-row")?.dataset.sid;
    if (sid) {
      e.dataTransfer.setData("application/x-shelldeck-session", sid);
      e.dataTransfer.effectAllowed = "move";
      return;
    }
    dragPid = e.target.closest(".proj")?.dataset.pid;
    e.dataTransfer.setData("text/plain", dragPid || "");
    e.dataTransfer.effectAllowed = "move";
  });
  nav.addEventListener("dragover", (e) => {
    if (!dragPid) return;
    e.preventDefault();
    $$(".proj", nav).forEach((p) => p.classList.remove("drop-before"));
    e.target.closest(".proj")?.classList.add("drop-before");
  });
  nav.addEventListener("drop", (e) => {
    if (!dragPid) return;
    e.preventDefault();
    const target = e.target.closest(".proj")?.dataset.pid;
    const ids = orderedProjects().map((p) => p.id).filter((id) => id !== dragPid);
    const at = target ? ids.indexOf(target) : ids.length;
    ids.splice(at < 0 ? ids.length : at, 0, dragPid);
    S.order = ids;
    store.set("order", ids);
    renderSidebar();
  });
  nav.addEventListener("dragend", () => {
    dragPid = null;
    $$(".proj", nav).forEach((p) => p.classList.remove("drop-before"));
  });

  // resizable sidebar
  const handle = $(".sb-resize");
  const app = $("#app");
  const w = store.get("sidebarWidth", 264);
  app.style.setProperty("--sb-w", `${w}px`);
  if (store.get("sidebarHidden", false)) app.classList.add("sb-hidden");
  handle.addEventListener("pointerdown", (e) => {
    e.preventDefault();
    handle.setPointerCapture(e.pointerId);
    handle.classList.add("dragging");
    const move = (ev) => {
      const width = Math.max(200, Math.min(480, ev.clientX));
      app.style.setProperty("--sb-w", `${width}px`);
      fitVisible();
    };
    handle.addEventListener("pointermove", move);
    handle.addEventListener(
      "pointerup",
      () => {
        handle.classList.remove("dragging");
        handle.removeEventListener("pointermove", move);
        store.set("sidebarWidth", parseInt(getComputedStyle(app).getPropertyValue("--sb-w"), 10));
      },
      { once: true },
    );
  });
}

function toggleSidebar() {
  const app = $("#app");
  if (mobile.matches) {
    app.classList.toggle("sb-mobile-open");
    return;
  }
  app.classList.toggle("sb-hidden");
  store.set("sidebarHidden", app.classList.contains("sb-hidden"));
  fitVisible();
}

// ------------------------------------------------------------- top bar/views

const VIEW_TITLES = { bookmarks: "书签", scheduler: "调度", tasks: "任务", monitor: "任务管理器", history: "命令历史", devices: "设备", remotes: "远程系统", agents: "AI 智能体", taskboard: "任务面板", scratch: "便签本", context: "上下文", plugins: "插件" };

export function switchView(view) {
  if (S.view === view) return;
  S.view = view;
  for (const v of ["terminals", "bookmarks", "scheduler", "tasks", "monitor", "history", "devices", "remotes", "agents", "taskboard", "scratch", "context", "plugins"]) $(`#view-${v}`).hidden = v !== view;
  for (const b of $$(".sb-link[data-view]")) b.classList.toggle("active", b.dataset.view === view && view !== "terminals");
  if ($("#sb-more .sb-link.active")) $("#sb-more").open = true; // a view inside "More" keeps it open
  $("#term-actions").hidden = view !== "terminals";
  if (mobile.matches) $("#app").classList.remove("sb-mobile-open");
  if (view === "terminals") {
    clearUnread();
    fitVisible();
    S.terms.get(S.focused)?.focus();
  } else views.show(view, $(`#view-${view}`));
  syncTermResources();
  renderCrumbs();
  renderSidebarActive();
}

function renderCrumbs() {
  const c = $("#crumbs");
  if (S.view !== "terminals") {
    c.innerHTML = `<b>${esc(VIEW_TITLES[S.view])}</b>`;
    return;
  }
  const s = S.focused && findSession(S.focused);
  c.innerHTML = s
    ? `<span>${esc(s.project.name)}</span><span class="sep">/</span><b>${esc(sessionTitle(s))}</b><span class="path">${esc(s.cwd || s.project.path)}</span>`
    : `<b>终端</b>`;
}

// --------------------------------------------------------------- palette

function fuzzy(q, text) {
  if (!q) return 1;
  text = text.toLowerCase();
  let score = 0;
  let pos = 0;
  for (const ch of q.toLowerCase()) {
    const i = text.indexOf(ch, pos);
    if (i < 0) return 0;
    score += i === pos ? 2 : 1;
    pos = i + 1;
  }
  return score + (text.includes(q.toLowerCase()) ? 10 : 0);
}

/** Generic palette. items: {group, label, hint, icon, run(e)} ; multi: allow checking several. */
export function palette({ placeholder = "输入命令或搜索…", items, multi = null, footer = "", at = null, extra = null, onClose = null }) {
  const body = `<input type="search" placeholder="${esc(placeholder)}" autofocus aria-label="搜索" /><div class="palette-list" role="listbox"></div>${footer ? `<div class="palette-foot">${footer}</div>` : ""}`;
  const d = at ? popover(at, body, onClose) : dialog({ cls: "palette", body, onClose });
  const dbody = d.el.querySelector(".dialog-body");
  if (dbody) dbody.style.padding = "0";
  const input = $("input", d.el);
  const list = $(".palette-list", d.el);
  const checked = new Set();
  let shown = [];
  let sel = 0;
  let override = null; // what a `stay` item shows instead of the matches (a spinner, then its result) until the input changes
  const render = () => {
    const q = input.value.trim();
    shown = override || items
      .map((it) => ({ it, score: fuzzy(q, `${it.label} ${it.hint || ""} ${it.group || ""}`) }))
      .filter((x) => x.score > 0)
      .sort((a, b) => (q ? b.score - a.score : 0))
      .map((x) => x.it);
    if (extra && !override) shown = extra(q, shown);
    sel = Math.min(sel, Math.max(0, shown.length - 1));
    let group = null;
    list.innerHTML = shown.length
      ? shown
          .map((it, i) => {
            const head = !q && it.group && it.group !== group ? `<div class="palette-group">${esc((group = it.group))}</div>` : "";
            return `${head}<div class="palette-item ${i === sel ? "sel" : ""}" data-i="${i}" role="option">
              ${multi ? `<input type="checkbox" tabindex="-1" ${checked.has(it) ? "checked" : ""} />` : ""}
              ${it.busy ? `<span class="spinner sm"></span>` : icon(it.icon || "terminal")}<span class="label ${it.mono ? "mono" : ""}">${esc(it.label)}</span><span class="hint">${esc(it.hint || "")}</span></div>`;
          })
          .join("")
      : q ? `<div class="placeholder">无匹配项</div>` : "";
    list.querySelector(".sel")?.scrollIntoView({ block: "nearest" });
  };
  const run = (e) => {
    const picked = multi && checked.size ? [...checked] : shown[sel] ? [shown[sel]] : [];
    if (!picked.length || !picked[0].run) return;
    if (picked[0].stay) {
      // stays open: the item swaps the list for its progress and result; editing the input goes back to matching
      const asked = input.value;
      const show = (list) => {
        if (!d.el.isConnected || input.value !== asked) return false;
        override = list;
        sel = 0;
        render();
        return true;
      };
      // fill: put text in the box to keep typing (a plugin command that still needs its arguments)
      const fill = (text) => {
        input.value = text;
        override = null;
        sel = 0;
        render();
        input.focus();
      };
      return picked[0].run(e, { show, fill, close: d.close });
    }
    d.close();
    if (multi) multi(picked, e);
    else picked[0].run(e);
  };
  input.addEventListener("input", () => {
    sel = 0;
    override = null;
    render();
  });
  input.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      sel = (sel + (e.key === "ArrowDown" ? 1 : -1) + shown.length) % Math.max(1, shown.length);
      render();
    } else if (e.key === "Enter") {
      e.preventDefault();
      run(e); // Ctrl+Enter too (Devin's accept); Shift+Enter is passed on (runs a bookmark or a generated command)
    } else if (e.key === " " && multi && !input.value) {
      e.preventDefault();
      const it = shown[sel];
      if (it) checked.has(it) ? checked.delete(it) : checked.add(it);
      render();
    }
  });
  list.addEventListener("mousemove", (e) => {
    const el = e.target.closest(".palette-item");
    if (el && +el.dataset.i !== sel) {
      sel = +el.dataset.i;
      $$(".palette-item", list).forEach((x) => x.classList.toggle("sel", +x.dataset.i === sel));
    }
  });
  list.addEventListener("click", (e) => {
    const el = e.target.closest(".palette-item");
    if (!el) return;
    sel = +el.dataset.i;
    const it = shown[sel];
    if (multi && (e.ctrlKey || e.metaKey || e.target.type === "checkbox")) {
      checked.has(it) ? checked.delete(it) : checked.add(it);
      render();
      return;
    }
    run(e);
  });
  render();
  return d;
}

/** The palette as a small menu at a point (the terminal cursor) instead of a dialog. */
function popover(at, body, onClose) {
  const el = document.createElement("div");
  el.className = "palette inline";
  el.innerHTML = body;
  el.style.left = `${Math.max(8, Math.min(at.left, innerWidth - 428))}px`;
  if (at.bottom + 340 < innerHeight) el.style.top = `${at.bottom + 4}px`;
  else el.style.bottom = `${innerHeight - at.top + 4}px`; // no room below: grow upward from the cursor
  document.body.append(el);
  const close = () => {
    if (!el.isConnected) return;
    el.remove();
    removeEventListener("mousedown", outside, true);
    onClose?.();
  };
  const outside = (e) => !el.contains(e.target) && close();
  addEventListener("mousedown", outside, true);
  const input = $("input", el);
  input.addEventListener("keydown", (e) => {
    if (e.key === "Escape" || (e.key === "Backspace" && !input.value)) {
      e.preventDefault();
      close();
    }
  });
  setTimeout(() => input.focus(), 0);
  return { el, close };
}

/** `?` at an empty shell prompt: shelldeck's commands right at the cursor, plus Ask for anything typed. */
/** `?` at an empty prompt: the command menu at the cursor. `askOnly` (Ctrl+I) is just the Ask box, like Devin's. */
function inlineCommands(term, { askOnly = false } = {}) {
  // the cursor cell on screen (xterm's own textarea lags behind in a pane that was just opened)
  const x = term.xterm;
  const screen = x.element.querySelector(".xterm-screen").getBoundingClientRect();
  const row = screen.height / x.rows;
  const b = x.buffer.active;
  const top = screen.top + (b.baseY + b.cursorY - b.viewportY) * row;
  palette({
    at: { left: screen.left + b.cursorX * (screen.width / x.cols), top, bottom: top + row },
    placeholder: askOnly ? `描述一条 ${shellLabel(findSession(term.sid)?.shell)} 命令…` : "提问，或选择命令…",
    items: askOnly ? [] : paletteItems().filter((it) => it.group !== "终端"),
    // ponytail: a space means a sentence, so Ask goes first; one word prefers a matching command
    extra: (q, shown) => {
      if (!q) return shown;
      const words = q.split(/\s+/);
      const plugin = !askOnly && pluginMatch(q);
      if (plugin) return [plugin, ...shown];
      const ask = { group: "提问", label: `提问：${q}`, hint: askWho(), icon: "sparkle", stay: true, run: (e, ctl) => askInto(term, q, ctl) };
      // a name being typed (`docker restart`) keeps its command first; otherwise a sentence goes to Ask
      const named = shown.findIndex((it) => it.label.toLowerCase().startsWith(q.toLowerCase()));
      if (named >= 0) return [shown[named], ...shown.filter((_, i) => i !== named), ask];
      return q.includes(" ") || !shown.length ? [ask, ...shown] : [...shown, ask];
    },
    onClose: () => term.focus(),
    footer: askOnly ? "Enter 提问并插入答案 · Shift+Enter 运行 · Esc" : "输入以提问或筛选 · ↑↓ · Enter · Esc",
  });
}

function askWho() {
  const a = S.settings.ask_agent && S.settings.ask_agent !== "auto" ? S.settings.ask_agent : "";
  return [a, S.settings.ask_model].filter(Boolean).join(" · ") || "AI";
}

function paletteItems() {
  const items = [];
  for (const s of allSessions()) {
    items.push({ group: "终端", label: sessionTitle(s), hint: s.project.name, icon: "terminal", run: () => showSession(s.id) });
  }
  for (const p of orderedProjects()) {
    items.push({ group: "新建终端", label: `在 ${p.name} 中新建终端`, hint: shellLabel(""), icon: "plus", run: () => newTerminal(p.id) });
  }
  for (const b of views.bookmarkCache()) {
    items.push({ group: "书签", label: b.name, hint: b.command, icon: "bookmark", run: (e) => views.runBookmarks([b], { execute: e?.shiftKey }) });
  }
  const cmds = [
    ["添加项目…", "folder-plus", () => views.addProjectDialog()],
    ["向右拆分", "split-h", () => splitNew("row"), "Ctrl+Alt+\\"],
    ["向下拆分", "split-v", () => splitNew("col"), "Ctrl+Alt+-"],
    ["切换窗格最大化", "maximize", () => toggleMaximize(), "Ctrl+Alt+Enter"],
    ["重放上一条命令", "refresh", () => S.focused && replayLast(S.focused), "Ctrl+Alt+P"],
    ["将终端发送到后台", "eye-off", () => S.focused && hidePane(S.focused), "Ctrl+Alt+W"],
    ["Git 变更", "git-branch", () => gitOfFocused()],
    ["远程系统", "share", () => switchView("remotes")],
    ["布局：平铺（适应窗口）", "split-h", () => views.saveSettings({ layout_mode: "tiled" })],
    ["布局：自由窗口", "grid", () => views.saveSettings({ layout_mode: "free" })],
    ["平铺所有窗口", "grid", () => (isFree() ? tileAll() : toast({ title: "平铺仅适用于自由布局" }))],
    ["切换侧边栏", "panel", () => toggleSidebar(), "Ctrl+Alt+E"],
    ["搜索所有终端", "search", () => searchAllDialog(), "Ctrl+Shift+F"],
    ["命令历史", "history", () => switchView("history"), "Ctrl+Alt+R"],
    ["任务管理器", "activity", () => switchView("monitor"), "Ctrl+Alt+M"],
    ["设备", "devices", () => switchView("devices")],
    ["插件", "grid", () => switchView("plugins")],
    ...(canShare() ? [["共享…", "share", () => shareDialog()]] : []),
    ["AI 智能体", "sparkle", () => switchView("agents")],
    ["便签本", "note", () => switchView("scratch")],
    ["上下文", "sparkle", () => switchView("context")],
    ["打开文件…", "note", () => openFileDialog()],
    ["询问一条命令…", "sparkle", () => (S.terms.get(S.focused) ? inlineCommands(S.terms.get(S.focused)) : toast({ title: "请先聚焦一个终端" })), "?"],
    ["打开终端", "terminal", () => switchView("terminals")],
    ["打开书签", "bookmark", () => switchView("bookmarks")],
    ["打开调度", "clock", () => switchView("scheduler"), "Ctrl+Alt+S"],
    ["打开任务", "kanban", () => switchView("tasks"), "Ctrl+Alt+T"],
    ["设置", "settings", () => views.settingsDialog(), "Ctrl+Alt+,"],
    ["切换浅色/深色主题", "sun", () => views.saveSettings({ theme: resolvedTheme() === "dark" ? "light" : "dark" })],
    ["键盘快捷键", "keyboard", () => shortcutsDialog(), "Ctrl+Alt+H"],
    ["锁定", "lock", () => lockNow(), "Ctrl+Alt+L"],
  ];
  for (const [label, ic, run, hint] of cmds) items.push({ group: "命令", label, icon: ic, run, hint });
  for (const c of Array.isArray(S.pluginCommands) ? S.pluginCommands : []) items.push(pluginItem(c));
  return items;
}

/** A plugin command as a menu item. One whose usage names a required `<argument>` and has none yet fills the
 * box with `docker logs ` instead of running, so the arguments are typed right there. */
function pluginItem(c, args = []) {
  const words = [...c.name.split(" "), ...args];
  if (!args.length && c.usage?.includes("<")) {
    return { group: "插件", label: `${c.name} ${c.usage}`, hint: c.description, icon: "grid", stay: true, run: (e, ctl) => ctl.fill(`${c.name} `) };
  }
  return { group: "插件", label: words.join(" "), hint: c.usage && !args.length ? `${c.usage} · ${c.description}` : c.description, icon: "grid", run: () => runPlugin(words) };
}

/** `docker logs web` typed in a menu: that plugin command with its arguments, ready to run. */
function pluginMatch(q) {
  const words = q.split(/\s+/);
  const c = (Array.isArray(S.pluginCommands) ? S.pluginCommands : []).find((x) => x.name === words.slice(0, 2).join(" "));
  return c && words.length > 2 ? pluginItem(c, words.slice(2)) : null;
}

/** A plugin command for the focused terminal: `input` is typed at its prompt (never run), text is shown. */
export async function runPlugin(words) {
  const term = S.terms.get(S.focused);
  try {
    const out = await api("/api/plugins/run", { method: "POST", body: { words, session_id: term?.sid || "" } });
    if (out.input && term) {
      switchView("terminals"); // run from the Plugins page: show where it was typed
      term.send({ type: "input", data: out.input });
      term.line += out.input;
      return term.focus();
    }
    const text = out.input || out.text;
    if (text) dialog({ title: words.join(" "), wide: true, body: `<pre class="mono plugin-out">${esc(text)}</pre>` });
    else term?.focus();
  } catch (e) {
    toast({ title: `${words.slice(0, 2).join(" ")} 执行失败`, body: e.data?.detail || e.message, kind: "error" });
  }
}

function commandPalette() {
  const extra = (q, shown) => {
    const plugin = q && pluginMatch(q);
    return plugin ? [plugin, ...shown] : shown;
  };
  palette({ items: paletteItems(), extra, footer: "↑↓ 导航 · Enter 打开 · Shift+Enter 运行书签 · Esc 关闭" });
}

/** Ask inside the open menu: a spinner while the agent writes, then the command to accept (Enter types it,
 * Shift+Enter runs it). Editing the question drops the answer, so a new Enter asks again. */
async function askInto(term, q, ctl) {
  ctl.show([{ label: `正在询问 ${askWho()}…`, hint: q, busy: true }]);
  try {
    const { command, plugin } = await api("/api/ask", { method: "POST", body: { q, session_id: term.sid } });
    if (plugin) return ctl.show([{ label: plugin.join(" "), mono: true, icon: "grid", hint: "插件命令 · Enter 运行", run: () => runPlugin(plugin) }]);
    const insert = (e) => {
      term.send({ type: "input", data: command + (e?.shiftKey ? "\r" : "") }); // typed; it runs only on Shift+Enter
      if (!e?.shiftKey) term.line += command; // a later `?` on this line is text, not Ask
    };
    ctl.show([{ label: command, mono: true, icon: "terminal", hint: "Enter 插入 · Shift+Enter 运行", run: insert }]);
  } catch (e) {
    const why = { no_agent_installed: "请先安装 Claude、Codex、Gemini 或 Devin。", no_answer: "智能体没有给出命令。" }[e.message] || e.message;
    ctl.show([{ label: why, icon: "x", hint: "修改问题后重试" }]);
  }
}

function gitOfFocused() {
  const p = findSession(S.focused)?.project || orderedProjects().find((x) => x.has_git);
  if (!p?.has_git) return toast({ title: "此处没有 Git 项目" });
  showGitGraph(p, "changes");
}

async function openFileDialog() {
  const path = await promptDialog("打开文件", "", { label: "路径（相对于当前聚焦终端的文件夹）", ok: "打开" });
  if (path) openFile(path, { sid: S.focused || "" });
}

function shortcutsDialog() {
  const rows = [
    ["Ctrl+Shift+P", "命令面板（在终端外也可按 Ctrl+K）"],
    ["Ctrl+Alt+N", "在当前项目中新建终端"],
    ["Ctrl+Alt+\\  /  Ctrl+Alt+-", "向右 / 向下拆分"],
    ["Ctrl+Alt+Arrows", "聚焦指定方向的窗格"],
    ["Ctrl+Alt+1…9", "聚焦第 1–9 个窗格"],
    ["Ctrl+Alt+Enter", "最大化 / 还原窗格"],
    ["Ctrl+Alt+Q", "关闭当前终端（有命令运行时询问是否转入后台）"],
    ["Ctrl+Alt+P", "重放上一条命令"],
    ["Ctrl+Alt+W", "将终端发送到后台（保持运行）"],
    ["Ctrl+Alt+B", "书签选择器（空格多选）"],
    ["Ctrl+Alt+E", "切换侧边栏"],
    ["Ctrl+Alt+S  /  Ctrl+Alt+T", "调度 / 任务"],
    ["Ctrl+Alt+M", "任务管理器（各终端 CPU、内存、GPU）"],
    ["Ctrl+Alt+R", "命令历史"],
    ["Ctrl+Shift+F", "搜索所有终端"],
    ["Ctrl+Alt+,", "设置"],
    ["Ctrl+Alt+L", "锁定"],
    ["Ctrl+C  /  Ctrl+V", "复制选中内容 / 粘贴"],
    ["Ctrl+F", "在终端中查找（Enter / Shift+Enter：下一个 / 上一个）"],
    ["Ctrl+Shift+Up  /  Down", "跳转到上一个 / 下一个提示符"],
    ["拖动窗格标题", "移动窗格；拖到边缘可拆分"],
    ["Ctrl+点击终端", "在拆分中打开（侧边栏）"],
  ];
  dialog({
    title: "键盘快捷键",
    body: `<table style="width:100%;border-collapse:collapse">${rows
      .map(([k, v]) => `<tr><td style="padding:5px 12px 5px 0;white-space:nowrap"><kbd>${esc(k)}</kbd></td><td class="muted">${esc(v)}</td></tr>`)
      .join("")}</table>`,
  });
}

// -------------------------------------------------------------- keyboard

function isAppShortcut(e) {
  const k = e.key.toLowerCase();
  if (e.ctrlKey && e.shiftKey && !e.altKey && (k === "p" || k === "f")) return true;
  if (e.ctrlKey && e.altKey && !e.shiftKey) return /^(n|b|e|s|t|m|r|l|h|q|p|w|,|\\|-|enter|arrow(left|right|up|down)|[1-9])$/.test(k);
  return false;
}

function onKey(e) {
  if (!$("#lock").hidden) return;
  const k = e.key.toLowerCase();
  const inTerm = !!e.target.closest?.(".xterm");
  if (e.ctrlKey && !e.altKey && !e.shiftKey && k === "k" && !inTerm && !topDialog()) {
    e.preventDefault();
    return commandPalette();
  }
  if (!isAppShortcut(e) || topDialog()) return;
  e.preventDefault();
  e.stopPropagation();
  if (e.shiftKey && k === "p") return commandPalette();
  if (e.shiftKey && k === "f") return searchAllDialog();
  const map = {
    n: () => newTerminal(),
    b: () => views.bookmarkPicker(),
    e: () => toggleSidebar(),
    s: () => switchView("scheduler"),
    t: () => switchView("tasks"),
    m: () => switchView(S.view === "monitor" ? "terminals" : "monitor"),
    r: () => switchView(S.view === "history" ? "terminals" : "history"),
    l: () => lockNow(),
    h: () => shortcutsDialog(),
    q: () => S.focused && closeTerminal(S.focused),
    p: () => S.focused && replayLast(S.focused),
    w: () => S.focused && hidePane(S.focused),
    ",": () => views.settingsDialog(),
    "\\": () => splitNew("row"),
    "-": () => splitNew("col"),
    enter: () => toggleMaximize(),
    arrowleft: () => focusDirection("left"),
    arrowright: () => focusDirection("right"),
    arrowup: () => focusDirection("up"),
    arrowdown: () => focusDirection("down"),
  };
  if (/^[1-9]$/.test(k)) {
    const sid = leaves()[+k - 1];
    if (sid) {
      switchView("terminals");
      setFocus(sid);
      S.terms.get(sid)?.focus();
    }
    return;
  }
  closeMenu();
  map[k]?.();
}

// ------------------------------------------------------------- lock/alarms

async function lockNow() {
  try {
    await api("/api/auth/logout", { method: "POST" });
  } catch (e) {
    return toastError(e);
  }
  showAuth();
}

let authMode = null; // "login" | "setup" while the lock screen is up

/** Lock screen: log in, or create the first password. */
async function showAuth(status = null) {
  status ||= await api("/api/auth/status").catch(() => ({ has_password: true }));
  const mode = !status.has_password ? "setup" : status.in_use_elsewhere ? "inuse" : "login";
  if (!$("#lock").hidden && authMode === mode) return;
  authMode = mode;
  const form = $("#lock-form");
  form.innerHTML =
    mode === "setup"
      ? `<img src="/static/icon.svg" alt="" width="40" height="40" />
      <h2>创建密码</h2>
      <p class="muted">shelldeck 打开前需要设置密码。你将在任何浏览器（包括通过网络）中使用它解锁应用。</p>
      <input type="password" name="password" placeholder="新密码（至少 8 个字符）" autocomplete="new-password" minlength="${status.min_length || 8}" required />
      <input type="password" name="confirm" placeholder="确认密码" autocomplete="new-password" required />
      ${status.setup_code_required ? `<input type="text" name="code" placeholder="来自主机的设置码" autocomplete="off" spellcheck="false" required />
      <p class="faint small">你正在从另一台机器连接。设置码打印在 shelldeck 运行的位置，并保存在其数据文件夹的 <code>setup-code</code> 文件中。</p>` : ""}
      <div class="error" id="lock-error"></div>
      <button class="btn primary" type="submit">创建密码</button>`
      : mode === "inuse"
      ? `<img src="/static/icon.svg" alt="" width="40" height="40" />
      <h2>正在另一台设备上使用</h2>
      <p class="muted">shelldeck 同一时间只能在一台设备上使用。输入密码以在此设备上使用；另一台设备将变为空闲。</p>
      <input type="password" name="password" placeholder="密码" autocomplete="current-password" required />
      <div class="error" id="lock-error"></div>
      <button class="btn primary" type="submit">在此使用</button>`
      : `<img src="/static/icon.svg" alt="" width="40" height="40" />
      <h2>shelldeck 已锁定</h2>
      <input type="password" name="password" placeholder="密码" autocomplete="current-password" required />
      <div class="error" id="lock-error"></div>
      <button class="btn primary" type="submit">解锁</button>
      <p class="faint small">忘记了？在运行 shelldeck 的机器上运行 <code>shelldeck login-link</code> 或 <code>shelldeck reset-password</code>。</p>`;
  withEyes(form);
  $("#lock").hidden = false;
  form.querySelector("input").focus();
}

function wireLock() {
  bus.addEventListener("locked", () => showAuth());
  $("#lock-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const f = e.target;
    const btn = f.querySelector("button[type=submit]");
    btn.disabled = true;
    try {
      if (authMode === "setup") {
        await api("/api/auth/setup", { method: "POST", body: { password: f.password.value, confirm: f.confirm.value, code: f.code?.value || "" } });
      } else {
        await api("/api/auth/login", { method: "POST", body: { password: f.password.value } });
      }
      location.reload();
    } catch (err) {
      $("#lock-error").textContent = authError(err);
      btn.disabled = false;
    }
  });
}

let alarmSocket = null;
let serverVersion = null;
function connectAlarms() {
  const ws = new WebSocket(`${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/ws/alarms`);
  alarmSocket = ws;
  // after an update sd-ui comes back as a new version: load its page (terminals keep running in sd-pty)
  ws.onopen = () => api("/api/health").then((h) => {
    if (serverVersion && h.version !== serverVersion) location.reload();
    serverVersion = h.version;
  }).catch(() => {});
  ws.onmessage = (ev) => {
    const msg = JSON.parse(ev.data);
    if (msg.type === "alarm") views.showAlarm(msg.task, true);
    if (msg.type === "alarm_snapshot") msg.alarms.forEach((t) => views.showAlarm(t, false));
    if (msg.type === "open_file") openFile(msg.path, { mode: msg.mode });
    if (msg.type === "spawned") openSpawned(msg.session_id);
    if (msg.type === "share_state") setShareState(msg.state);
    if (msg.type === "trusted") {
      // a device that skips share approval from now on: say so, so a stranger's isn't missed
      toast({ title: `新的受信任设备：${msg.device.name}`, body: "它可以通过共享访问 shelldeck 而无需审批（仍需密码）。",
        kind: "alarm", timeout: 0, actions: [{ label: "查看", onClick: () => switchView("devices") }] });
      views.chime();
      bus.dispatchEvent(new Event("trusted"));
    }
    if (msg.type === "scratch") scratchChanged();
    if (msg.type === "taskboard") views.refreshTaskboard?.();
    if (msg.type === "update") offerUpdate(msg);
    if (msg.type === "agent_state") {
      S.serverAgentState[msg.session_id] = msg.state;
      if (msg.status) {
        S.serverStatus[msg.session_id] = msg.status;
        const watching = !document.hidden && document.hasFocus() && S.view === "terminals" && S.focused === msg.session_id;
        if (msg.status.state === "done" && !watching) S.doneUnseen.add(msg.session_id);
        if (msg.status.state === "exited") S.doneUnseen.delete(msg.session_id);
        renderSidebar();
      }
    }
    // a sub-agent's question whose parent isn't an agent (a plain shell): then it is yours
    if (msg.type === "question" && notify(msg.session_id, `${msg.nick} 正在向你提问`, msg.text.slice(0, 200), "warn")) views.chime();
    if (msg.type === "handoff") {
      const h = msg.handoff;
      // done: offer to close the sub-agent's terminal right from the toast
      const close = h.status === "done" && findSession(h.to_sid)?.parent ? [{ label: `关闭 ${h.to_nick}`, onClick: () => killSession(h.to_sid) }] : [];
      if (notify(h.from_sid || h.to_sid, `交接 ${h.id}：${{ done: "已完成", cancelled: "已取消" }[h.status] || h.status}`, msg.text.replace(/^\[shelldeck\] /, ""), h.status === "done" ? "" : h.status === "cancelled" ? "warn" : "error", close)) views.chime();
    }
  };
  ws.onclose = (ev) => {
    if (ev.code !== 1008 && ev.code !== 4423) setTimeout(connectAlarms, 3000);
  };
}

/** A newer shelldeck is out: the standalone build installs it in place (terminals keep running); a PyPI install gets the command. */
function offerUpdate(u) {
  if (!u.in_place) {
    toast({ title: `shelldeck ${u.latest} 有可用更新`, body: "更新方式：先运行 uv tool upgrade shelldeck，再运行 sd stop; sd", timeout: 0, actions: [{ label: "好的" }] });
    return;
  }
  toast({
    title: `shelldeck ${u.latest} 有可用更新`,
    body: `当前版本为 ${u.current}。更新会重启应用；你的终端会继续运行。`,
    timeout: 0,
    actions: [
      {
        label: "立即更新",
        onClick: async () => {
          const t = toast({ title: `正在更新到 ${u.latest}…`, timeout: 0 });
          try {
            await api("/api/update", { method: "POST", body: {} });
          } catch (err) {
            t.close();
            toastError(err);
          }
        },
      },
      { label: "稍后" },
    ],
  });
}

/** A sub-agent started by `sd spawn`: show it next to the others without taking the keyboard. */
async function openSpawned(sid) {
  await refreshProjects();
  if (!findSession(sid) || leaves().includes(sid)) return;
  const prev = S.focused;
  showSession(sid, { split: S.view === "terminals" && S.layout ? autoSplitDir() : null });
  if (prev && prev !== sid) {
    setFocus(prev);
    S.terms.get(prev)?.focus();
  }
}

// ----------------------------------------------------------------- phone keys

// keys a phone keyboard lacks; Ctrl applies to the next typed letter
const KEYS = { esc: "", tab: "	", up: "[A", down: "[B", right: "[C", left: "[D" };
let ctrlNext = false;

function setCtrl(on) {
  ctrlNext = on;
  $("#keybar [data-key=ctrl]").setAttribute("aria-pressed", String(on));
}

function withCtrl(data) {
  if (!ctrlNext || data.length !== 1) return data;
  setCtrl(false);
  const c = data.toUpperCase().charCodeAt(0);
  return c >= 64 && c < 96 ? String.fromCharCode(c - 64) : data;
}

function wireKeybar() {
  const bar = $("#keybar");
  bar.addEventListener("pointerdown", (e) => e.preventDefault()); // keep the soft keyboard open
  bar.addEventListener("click", (e) => {
    const k = e.target.closest("[data-key]")?.dataset.key;
    const t = S.terms.get(S.focused);
    if (!k || !t) return;
    if (k === "ctrl") return setCtrl(!ctrlNext);
    const data = withCtrl(KEYS[k] ?? k);
    t.track(data);
    t.send({ type: "input", data });
  });
}

// ----------------------------------------------------------------- init

function wireGlobal() {
  wireKeybar();
  document.addEventListener("keydown", onKey, true);
  document.addEventListener("click", (e) => {
    const a = e.target.closest("[data-action]");
    if (!a) return;
    const act = a.dataset.action;
    if (act === "toggle-sidebar") toggleSidebar();
    else if (act === "new-terminal") newTerminal();
    else if (act === "palette") commandPalette();
    else if (act === "add-project") addProject();
    else if (act === "machine") machineMenu(a);
    else if (act === "workspace") workspaceMenu(a);
    else if (act === "view") switchView(S.view === a.dataset.view ? "terminals" : a.dataset.view);
    else if (act === "settings") views.settingsDialog();
    else if (act === "split") splitNew(a.dataset.dir);
    else if (act === "bookmark-picker") views.bookmarkPicker();
    else if (act === "tile") tileAll();
    else if (act === "share") shareDialog();
    else if (act === "radio") radioMenu(a);
  });
  window.addEventListener("resize", () => fitVisible());
  const snapshotAll = () => S.terms.forEach((t) => t.snapshot());
  setInterval(() => S.terms.forEach((t) => t.heartbeat()), 15000);
  const reconnectAll = () => S.terms.forEach((t) => t.reconnectNow());
  window.addEventListener("online", reconnectAll);
  document.addEventListener("visibilitychange", () => !document.hidden && reconnectAll());
  setInterval(snapshotAll, 15000);
  document.addEventListener("visibilitychange", () => document.hidden && snapshotAll());
  window.addEventListener("pagehide", snapshotAll);
  mobile.addEventListener("change", () => {
    $("#app").classList.remove("sb-mobile-open");
    renderLayout();
  });
}

const bootStart = performance.now();

/** Resolves when the boot animation has had its time; heavy DOM work waits for this. */
function finishBoot() {
  const boot = $("#boot");
  if (!boot) return Promise.resolve();
  // the name's reveal ends at 0.75s (app.css); hold the full mark briefly before fading
  const wait = Math.max(0, 1000 - (performance.now() - bootStart));
  return new Promise((resolve) =>
    setTimeout(() => {
      boot.classList.add("done");
      setTimeout(() => boot.remove(), 600);
      requestAnimationFrame(() => resolve());
    }, wait),
  );
}

async function init() {
  if (EMBED) {
    document.body.classList.add("embed");
    $("#boot").remove();
  }
  hydrateIcons();
  initTempNote();
  wireGlobal();
  wireSidebar();
  wireLock();
  views.init();
  const status = await api("/api/auth/status").catch(() => null);
  if (!status?.authenticated || status.in_use_elsewhere) {
    await finishBoot();
    return showAuth(status);
  }
  try {
    [S.settings, S.shells] = await Promise.all([api("/api/settings"), api("/api/shells")]);
  } catch (e) {
    toastError(e);
  }
  applySettings();
  await refreshProjects();
  if (!EMBED) startMonitor();
  await finishBoot();
  // `?session=<id>` from `shelldeck open`
  const params = new URLSearchParams(location.search);
  const want = params.get("session");
  if (want && findSession(want)) {
    history.replaceState(null, "", "/");
    showSession(want, { split: S.layout && !leaves().includes(want) ? autoSplitDir() : null });
  } else {
    renderLayout();
    S.terms.get(S.focused)?.focus();
  }
  // `?file=<path>` from `sd edit` / `sd view` when no browser was open
  if (params.get("file")) {
    history.replaceState(null, "", "/");
    openFile(params.get("file"), { mode: params.get("mode") === "view" ? "view" : "edit" });
  }
  views.loadBookmarks();
  api("/api/plugins").then((r) => (S.pluginCommands = Array.isArray(r.commands) ? r.commands : [])).catch(() => {});
  const refreshVisible = () => !document.hidden && refreshProjects();
  if (EMBED) return setInterval(refreshVisible, 5000);
  connectAlarms();
  initShare();
  setInterval(refreshVisible, 5000);
}

init();

// sidebar "More" group: remember open/closed per browser
{
  const more = document.getElementById("sb-more");
  if (more) {
    more.open = store.get("sbMore", false) || !!more.querySelector(".sb-link.active");
    more.addEventListener("toggle", () => store.set("sbMore", more.open));
  }
}
