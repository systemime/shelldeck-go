// AI agents page: coding agents running in terminals, every known agent CLI with its models, and launch.
import { ATTENTION, S, attentionOf, machineProjects, projectColor, refreshProjects, sessionOnMachine, showSession } from "./app.js";
import { $, api, dialog, esc, icon, promptDialog, store, toast, toastError } from "./ui.js";

// pasted into an agent so it knows how to reach the others in its project
const TEAM_PROMPT = `你是本项目多名 AI 编程 Agent 中的一员，每个 Agent 都在各自的 shelldeck 终端中，并有一个人类名字（$SHELLDECK_NICK）。
- \`sd agents\` 列出这里的其他 Agent（名字、工具、模型、文件夹）。
- \`sd peek <name> -n 60\` 查看另一个 Agent 的屏幕，以了解其进度。
- \`sd tell <name> "message"\` 向另一个 Agent 的终端输入消息；消息会带上你的名字，以便它回复。
- \`sd spawn "task" --model small|medium|large\` 为任务启动一个子 Agent；\`sd handoff <name> "task"\` 将任务交给正在运行的 Agent；\`sd done <id> "summary"\` 关闭你收到的交接。
分工协作，开始前说明你负责什么，避免同时编辑相同文件，并在完成交接时使用 sd done。`;

let data = null;
let extScan = null; // 外部 Claude 扫描结果；跨 5 秒刷新保留
let extScanning = false;
// one thing at a time: what runs, who handed what to whom, starting an agent, one-time setup
const TABS = [["running", "运行中"], ["handoffs", "交接"], ["launch", "启动"], ["setup", "配置"]];
let tab = store.get("agentsTab", "running");

export async function renderAgents(el) {
  if (!el.dataset.wired) {
    el.dataset.wired = "1";
    el.addEventListener("click", (e) => onClick(e, el));
    el.addEventListener("change", (e) => onCommand(e, el));
    el.addEventListener("input", (e) => {
      const key = e.target.dataset?.tq;
      if (!key) return;
      Object.assign(tables[key], { q: e.target.value, limit: PAGE });
      redrawTable(el, key, 0);
    });
    // lazy loading: scrolling near the end of a history table shows the next page
    el.addEventListener("scroll", (e) => {
      const box = e.target.closest?.("[data-tbl]");
      if (box && box.scrollTop + box.clientHeight > box.scrollHeight - 40 && box.querySelector("[data-more]")) moreRows(el, box.dataset.tbl);
    }, true);
  }
  const kept = keep(el);
  try {
    const [agents, skills, handoffs, ints, stored] = await Promise.all([api("/api/agents"), api("/api/skills"), api("/api/handoffs"), api("/api/integrations"), api("/api/agent-sessions")]);
    data = { ...agents, skills: Object.fromEntries(skills.skills.map((x) => [x.agent, x.installed])), handoffs: handoffs.handoffs, stored: stored.sessions, integrations: ints.integrations.filter((i) => i.installable) };
    for (const key of new Set(data.running.map((r) => r.agent))) {
      if (!(key in COMMANDS)) COMMANDS[key] = (await api(`/api/agent-commands/${key}`)).commands;
    }
  } catch (e) {
    return toastError(e);
  }
  const rank = (r) => ATTENTION.indexOf(attentionOf(r.session_id) || r.status?.state || "unknown");
  // the machine picked in the sidebar: its terminals' agents only
  const ordered = data.running.filter((r) => sessionOnMachine(r.session_id)).sort((a, b) => rank(a) - rank(b));
  const blocked = ordered.filter((r) => attentionOf(r.session_id) === "blocked");
  const done = ordered.filter((r) => attentionOf(r.session_id) === "done");
  const banner = blocked.length || done.length
    ? `<div class="card attn-banner" role="status">${blocked.length ? `<b>${blocked.length} 个需要你处理</b>` : ""}${done.length ? `<span>${done.length} 个已完成，尚未查看</span>` : ""}
        <button class="btn sm primary" data-open-next="${(blocked[0] || done[0]).session_id}">${icon("sparkle")}打开下一个</button></div>`
    : "";
  const running = ordered.length
    ? ordered
        .map((r) => {
          const p = S.projects.find((x) => x.id === r.project_id);
          const parent = r.parent && S.projects.flatMap((x) => x.sessions).find((x) => x.id === r.parent);
          return `<tr data-sid="${r.session_id}" title="打开终端">
            <td><b>${esc(r.nick || "")}</b>${parent ? `<br><span class="faint">子 Agent · 上级 ${esc(parent.nick || parent.id)}</span>` : ""}</td>
            <td><span class="ai-chip">${icon("sparkle")}<b>AI</b>${esc(r.label)}</span></td>
            <td>${statusCell({ ...r.status, ...(S.serverStatus[r.session_id] || {}) }, attentionOf(r.session_id))}</td>
            <td class="mono">${esc(r.model || "") || '<span class="faint">默认</span>'}</td>
            <td><span class="proj-dot" style="background:${p ? projectColor(p) : "var(--faint)"}"></span>${esc(r.project || "")}</td>
            <td>${esc(r.name || "")} <span class="faint mono">${esc(r.session_id)}</span></td>
            <td>${commandMenu(r)}</td>
          </tr>`;
        })
        .join("")
    : S.machine === "local"
      ? `<tr><td colspan="7" class="faint empty-row">没有正在运行的 Agent。在下方启动一个，或在任意终端中运行 claude、codex、devin 等。</td></tr>`
      : `<tr><td colspan="7" class="faint empty-row">此机器上未检测到 Agent。SSH 会话中运行的 Agent 暂无法检测（进程检测只能看到本机）。</td></tr>`;

  const projects = machineProjects().filter((p) => !p.remote_id); // launching is local-only for now
  const current = S.focused && projects.find((p) => p.sessions.some((s) => s.id === S.focused));
  const projectOpts = projects.map((p) => `<option value="${p.id}" ${p === current ? "selected" : ""}>${esc(p.name)}</option>`).join("");
  const known = [...data.agents].sort((a, b) => b.installed - a.installed);
  const card = (a) => {
      const launch = a.installed
        ? `<div class="ag-launch">
            ${a.models.length ? `<select data-model aria-label="模型"><option value="">默认模型${a.default_model ? `（${esc(a.default_model)}）` : ""}</option>${a.models.map((m) => `<option>${esc(m)}</option>`).join("")}</select>` : ""}
            <button class="btn primary sm" data-launch="${a.key}" ${projects.length ? "" : "disabled"}>${icon("play")}启动</button>
          </div>`
        : `<p class="faint">未安装（PATH 中未找到 <code>${esc(a.command)}</code>）。</p>`;
      const skill = a.key in data.skills
        ? data.skills[a.key]
          ? `<span class="ag-skill on" title="它已学会 sd agents、peek、tell、spawn、handoff 和 done">技能已安装</span>`
          : `<button class="btn sm" data-skill="${a.key}" title="教它 sd 团队命令">安装技能</button>`
        : "";
      return `<div class="card ag-card ${a.installed ? "" : "missing"}" data-key="${a.key}">
        <div class="ag-title">${icon("sparkle")}<b>${esc(a.label)}</b><code class="faint">${esc(a.command)}</code>${a.installed ? skill : ""}</div>
        ${launch}
      </div>`;
  };
  const missing = known.filter((a) => !a.installed);

  if (!TABS.some(([k]) => k === tab)) tab = "running";
  const openHandoffs = (data.handoffs || []).filter((h) => h.status === "open" && machineProjects().some((p) => p.id === h.project_id)).length;
  const counts = { running: ordered.length, handoffs: openHandoffs };
  const panes = {
    running: () => `<div class="card mon-table"><table>
        <thead><tr><th>名称</th><th>Agent</th><th>状态</th><th>模型</th><th>项目</th><th>终端</th><th></th></tr></thead>
        <tbody>${running}</tbody></table></div>
      ${resumeSection()}${externalScanSection()}${outsideSection()}`,
    handoffs: () => handoffSection() || `<div class="card ag-empty"><b>还没有交接</b>
        <p class="faint">Agent 之间通过 <code>sd spawn</code> 和 <code>sd handoff</code> 交接工作。你也可以：在「运行中」页，选择「操作」，再选「交接任务」。</p></div>`,
    launch: () => `<div class="ag-head"><h2>启动 Agent</h2>
        ${projects.length ? `<label class="muted">在 <select data-project>${projectOpts}</select></label>` : `<span class="faint">请先添加项目才能启动 Agent。</span>`}</div>
      <div class="ag-grid">${known.filter((a) => a.installed).map(card).join("") || `<p class="faint">PATH 中未找到 Agent CLI。</p>`}</div>
      ${missing.length ? `<details class="ag-later"><summary class="faint">另有 ${missing.length} 个未安装</summary><div class="ag-grid">${missing.map(card).join("")}</div></details>` : ""}
      ${devinSection()}`,
    setup: () => `<div class="card ag-intro"><p>每个终端都有一个名字。同一项目中的 Agent 可以通过 <code>sd agents</code>、<code>peek</code>、<code>tell</code>、<code>spawn</code>、<code>handoff</code> 和 <code>done</code> 互相查看、发消息和交接工作；技能（位于「启动」标签页）会教它们这些。</p>
        <button class="btn" data-copy-prompt>${icon("clipboard")}复制团队提示词</button></div>
      ${integrationSection()}`,
  };
  el.innerHTML = `<div class="page-head ag-top"><h1>AI Agent</h1>
      <div class="seg ag-tabs" role="tablist">${TABS.map(([k, label]) => `<button role="tab" data-tab="${k}" aria-selected="${k === tab}" class="${k === tab ? "on" : ""}">${label}${counts[k] ? `<span>${counts[k]}</span>` : ""}</button>`).join("")}</div></div>
    ${banner}
    ${panes[tab]()}`;
  restore(el, kept);
}

/** Tasks handed between terminals (sd spawn / handoff / done), newest first. */
function handoffSection() {
  // the picked machine and workspace, like the agents above
  const shown = new Set(machineProjects().map((p) => p.id));
  const all = (data.handoffs || []).filter((h) => shown.has(h.project_id));
  if (!all.length) return "";
  const count = (s) => all.filter((h) => h.status === s).length;
  // a hand-off hangs under the task its sender was given (the newest earlier hand-off to that terminal): a chain.
  // The rest start at their sender, grouped per project. `all` is newest first.
  const parentOf = (h) => h.from_sid && all.find((x) => x.to_sid === h.from_sid && x.id !== h.id && x.created_at <= h.created_at);
  const kids = new Map();
  const groups = new Map();
  for (const h of all) {
    const up = parentOf(h);
    const [map, key] = up ? [kids, up.id] : [groups, `${h.project_id} ${h.from_sid || ""}`];
    map.set(key, [...(map.get(key) || []), h]);
  }
  const byAge = (x, y) => x.created_at.localeCompare(y.created_at); // drawn in the order the work was given
  const branch = (h) => `<div class="ho-branch">${handoffCard(h)}${kids.has(h.id) ? `<div class="ho-kids">${kids.get(h.id).sort(byAge).map(branch).join("")}</div>` : ""}</div>`;
  // groups with open work first; closed history folds to HO_RECENT per sender until "Show all"
  const open = (list) => list.some((h) => h.status === "open");
  const html = [...groups.values()].sort((a, b) => open(b) - open(a)).map((list) => {
    const first = list[0];
    const p = S.projects.find((x) => x.id === first.project_id);
    const visible = hoAll ? list : [...list.filter((h) => h.status === "open"), ...list.filter((h) => h.status !== "open").slice(0, HO_RECENT)];
    const who = first.from_nick || "你";
    return `<div class="ho-group">
      <div class="ho-node ${first.from_sid ? "" : "me"}"><span class="ho-avatar" style="${p && first.from_sid ? `background:${projectColor(p)}` : ""}">${esc(who[0].toUpperCase())}</span>
        <div><b>${esc(who)}</b><span class="faint">${esc(p?.name || "")}</span><span class="faint">${list.length} 项交接</span></div></div>
      <div class="ho-kids">${visible.sort(byAge).map(branch).join("")}${list.length > visible.length ? `<div class="ho-branch"><button class="btn sm ho-older" data-ho-all>更早的 ${list.length - visible.length} 项…</button></div>` : ""}</div>
    </div>`;
  }).join("");
  return `<div class="ag-head"><h2>交接</h2>
      <span class="faint tbl-sub">谁把什么交给了谁。点击卡片查看完整任务和结果；每个项目的 .shelldeck/handoff.md 中也有记录</span>
      <span class="ho-counts">${["open", "done", "failed", "exited", "cancelled"].filter(count).map((s) => `<span class="ho-status" data-status="${s}">${count(s)} ${HO_WORD[s] || s}</span>`).join("")}
        ${hoAll ? `<button class="btn sm" data-ho-all>只看最近</button>` : ""}</span></div>
    <div class="ho-flow">${html}</div>`;
}

const HO_RECENT = 3;
let hoAll = false; // show every closed hand-off, not just the latest per sender
const HO_WORD = { open: "进行中", done: "已完成", failed: "失败", exited: "终端已关闭", cancelled: "已取消" };

function handoffCard(h) {
  const label = data.agents.find((a) => a.key === h.agent)?.label || h.agent || "";
  return `<button type="button" class="ho-card" data-ho="${esc(h.id)}" data-status="${esc(h.status)}" aria-label="交接 ${esc(h.id)} 给 ${esc(h.to_nick || "")}：${esc(HO_WORD[h.status] || h.status)}">
    <span class="ho-top"><span class="ho-status" data-status="${esc(h.status)}">${esc(HO_WORD[h.status] || h.status)}</span>
      <span class="faint mono">${esc(h.id)}</span><span class="faint ho-when">${ago(Date.parse(h.updated_at) / 1000)}前</span></span>
    <span class="ho-to"><span class="ho-arrow" aria-hidden="true">→</span><b>${esc(h.to_nick || "")}</b>${label ? `<span class="ai-chip">${icon("sparkle")}${esc(label)}</span>` : ""}${h.model ? `<span class="faint mono">${esc(h.model)}</span>` : ""}</span>
    <span class="ho-task">${esc(h.task)}</span>
    ${h.result ? `<span class="ho-result">${esc(h.result)}</span>` : ""}
  </button>`;
}

/** One hand-off in full: the task, the result, its terminal, and Cancel while it is open. */
function handoffDialog(h, el) {
  const p = S.projects.find((x) => x.id === h.project_id);
  const alive = S.projects.some((x) => x.sessions.some((s) => s.id === h.to_sid));
  const d = dialog({
    title: `交接 ${h.id}`,
    wide: true,
    body: `<p><span class="ho-status" data-status="${esc(h.status)}">${esc(HO_WORD[h.status] || h.status)}</span>
        ${esc(h.from_nick || "你")} → <b>${esc(h.to_nick || "")}</b> <span class="faint">· ${esc(p?.name || "")}${h.model ? ` · ${esc(h.model)}` : ""} · ${esc(new Date(h.created_at).toLocaleString())}</span></p>
      <h3>任务</h3><div class="ho-text">${esc(h.task)}</div>
      <h3>结果</h3><div class="ho-text">${esc(h.result || "") || '<span class="faint">等待中：Agent 会用 sd done 关闭它。</span>'}</div>
      ${p ? `<p class="faint mono">${esc(p.path)}/.shelldeck/handoffs/${esc(h.id)}.md</p>` : ""}`,
    foot: `${h.status === "open" ? `<button class="btn danger" data-ho-cancel>取消交接</button>` : ""}
      ${alive ? `<button class="btn" data-ho-open>打开 ${esc(h.to_nick || "终端")}</button>` : ""}<button class="btn primary" data-close>关闭</button>`,
  });
  $("[data-ho-open]", d.el)?.addEventListener("click", () => {
    d.close();
    showSession(h.to_sid);
  });
  $("[data-ho-cancel]", d.el)?.addEventListener("click", async () => {
    try {
      await api(`/api/handoffs/${h.id}/done`, { method: "POST", body: { cancelled: true } });
      d.close();
      renderAgents(el);
    } catch (err) {
      toastError(err);
    }
  });
}

/** Agents found elsewhere on this machine: desktop apps, other terminal windows. */
function outsideSection() {
  if (!data.outside?.length) return "";
  const rows = data.outside
    .map((a) => `<tr>
      <td><span class="ai-chip">${icon("sparkle")}<b>AI</b>${esc(a.label)}</span> <span class="badge scope">观察中</span></td>
      <td class="mono">${esc(a.model || "") || '<span class="faint">默认</span>'}</td>
      <td class="mono">${esc(a.cwd || "")}</td>
      <td class="faint">${esc(a.host || "")} <span class="mono">pid ${a.pid}</span>${a.background ? " · 后台" : ""}</td>
      <td class="nowrap">
        <button class="btn sm" data-ext-unobserve="${a.pid}">停止观察</button>
        <button class="btn sm primary" data-ext-attach="${a.pid}">接入</button>
      </td>
    </tr>`)
    .join("");
  return `<div class="ag-head"><h2>正在观察的外部 Claude</h2><span class="faint">只读观察，不会修改或占用原终端。</span></div>
    <div class="card mon-table"><table><thead><tr><th>Agent</th><th>模型</th><th>文件夹</th><th>启动来源</th><th></th></tr></thead><tbody>${rows}</tbody></table></div>`;
}

/** 扫描本机所有在 shelldeck 之外运行的 Claude Code 进程。 */
function externalScanSection() {
  const rows = (extScan || [])
    .map(
      (a) => `<tr>
      <td><span class="ai-chip">${icon("sparkle")}<b>AI</b>${esc(a.label)}</span>${a.observed ? ' <span class="badge scope">观察中</span>' : ""}</td>
      <td class="mono">${esc(a.model || "") || '<span class="faint">默认</span>'}</td>
      <td class="mono">${esc(a.cwd || "")}</td>
      <td class="faint">${esc(a.host || "")} <span class="mono">pid ${a.pid}</span>${a.background ? " · 后台" : ""}<br>${a.session_id ? `<span class="mono">${esc(a.session_id)}</span>` : ""}</td>
      <td>${a.summary ? esc(a.summary) : `<span class="faint">${a.last_activity_at ? `${ago(a.last_activity_at)}前` : "无会话记录"}</span>`}</td>
      <td class="nowrap">
        ${a.observed ? `<button class="btn sm" data-ext-unobserve="${a.pid}">停止观察</button>` : `<button class="btn sm" data-ext-observe="${a.pid}">观察</button>`}
        <button class="btn sm primary" data-ext-attach="${a.pid}">接入</button>
      </td>
    </tr>`,
    )
    .join("");
  return `<div class="ag-head"><h2>外部 Claude Code</h2>
      <span class="faint">扫描本机所有在 shelldeck 之外运行或后台的 Claude Code；可只读观察，或在新终端中以分叉会话接入（不杀原进程）。</span>
      <button class="btn sm" data-ext-scan ${extScanning ? "disabled" : ""}>${icon("refresh")}${extScanning ? "扫描中…" : "扫描外部 Claude"}</button></div>
    ${
      extScan === null
        ? ""
        : `<div class="card mon-table"><table>
      <thead><tr><th>Agent</th><th>模型</th><th>文件夹</th><th>进程 / 会话</th><th>最近活动</th><th></th></tr></thead>
      <tbody>${rows || `<tr><td colspan="6" class="faint empty-row">未发现外部 Claude Code 进程。</td></tr>`}</tbody></table></div>`
    }`;
}

const SESSION_ID = /^[\w.-]+$/;

/** Every Devin session (CLI, or hosted by an app), resumable in a terminal in its folder. */
function devinSection() {
  if (!data.devin_sessions?.length) return "";
  return pagedTable("devin", {
    title: "Devin 会话",
    sub: "来自 Devin 自身的会话存储，最新的在前",
    cols: ["会话", "模型", "文件夹", "后端", "最后活动", ""],
    items: data.devin_sessions,
    text: (d) => [d.title, d.id, d.model, d.cwd, d.backend].join(" "),
    row: (d) => `<tr>
      <td class="ag-clip" title="${esc(d.title || "")}">${esc(d.title || "未命名")}<br><span class="faint mono">${esc(d.id)}</span></td>
      <td class="mono">${esc(d.model || "")}</td>
      <td class="mono">${esc(d.cwd || "")}</td>
      <td class="faint">${esc(d.backend || "")}</td>
      <td class="faint">${new Date(d.last_activity_at * 1000).toLocaleString()}</td>
      <td>${SESSION_ID.test(d.id) ? `<button class="btn sm" data-resume="${esc(d.id)}">${icon("play")}恢复</button>` : ""}</td>
    </tr>`,
  });
}

// the page re-renders every 5s: keep picked models, the project and open model lists
function keep(el) {
  return {
    project: el.querySelector("[data-project]")?.value,
    models: Object.fromEntries([...el.querySelectorAll(".ag-card")].map((c) => [c.dataset.key, c.querySelector("[data-model]")?.value])),
    open: new Set([...el.querySelectorAll(".ag-card details[open]")].map((d) => d.closest(".ag-card").dataset.key)),
    search: el.contains(document.activeElement) && document.activeElement.dataset.tq ? [document.activeElement.dataset.tq, document.activeElement.selectionStart] : null,
    scroll: Object.fromEntries([...el.querySelectorAll("[data-tbl]")].map((b) => [b.dataset.tbl, b.scrollTop])),
  };
}

function restore(el, k) {
  const project = el.querySelector("[data-project]");
  if (project && k.project && [...project.options].some((o) => o.value === k.project)) project.value = k.project;
  for (const c of el.querySelectorAll(".ag-card")) {
    const sel = c.querySelector("[data-model]");
    if (sel && k.models[c.dataset.key]) sel.value = k.models[c.dataset.key];
    const det = c.querySelector("details");
    if (det && k.open.has(c.dataset.key)) det.open = true;
  }
  for (const b of el.querySelectorAll("[data-tbl]")) b.scrollTop = k.scroll[b.dataset.tbl] || 0;
  const input = k.search && el.querySelector(`[data-tq="${k.search[0]}"]`);
  if (input) {
    input.focus();
    input.setSelectionRange(k.search[1], k.search[1]);
  }
}

const COMMANDS = {}; // agent -> its native commands (/api/agent-commands)

/** The agent's own slash commands, by shelldeck action name (compact -> /compress in Gemini). */
function commandMenu(r) {
  const cmds = (COMMANDS[r.agent] || []).filter((c) => !c.takes_arg);
  const opts = cmds.map((c) => `<option value="cmd:${c.action}">${esc(c.action)} (${esc(c.command)})</option>`).join("");
  return `<select class="sm ag-actions" data-agent-cmd="${r.session_id}" aria-label="${esc(r.nick || r.label)} 的操作">
    <option value="">操作…</option>
    <option value="extract">提取事实</option>
    <option value="message">发送消息…</option>
    <option value="handoff">交接任务…</option>
    ${opts ? `<optgroup label="${esc(r.label)} 命令">${opts}</optgroup>` : ""}</select>`;
}

const BUSY = { agent_blocked: "它正在等待回答问题：请先回答。", agent_working: "它正忙：请在它完成后再试（或使用 sd agent cmd --force）。" };

function busyToast(err, title) {
  const code = Object.keys(BUSY).find((k) => String(err?.message || err).includes(k));
  if (code) toast({ title, body: BUSY[code], kind: "warn" });
  else toastError(err);
}

/** The row's Actions menu: extract facts, message, or one of the agent's own slash commands. */
async function onCommand(e, el) {
  const sel = e.target.closest("[data-agent-cmd]");
  if (!sel || !sel.value) return;
  const sid = sel.dataset.agentCmd;
  const choice = sel.value;
  sel.value = "";
  try {
    if (choice === "extract") {
      await api(`/api/sessions/${sid}/extract`, { method: "POST" });
      return toast({ title: "已要求它保存事实", body: "它们会显示在「上下文」页面。" });
    }
    if (choice === "message") {
      const text = await promptDialog("给 Agent 发消息", "", { label: "内容", ok: "发送" });
      if (!text?.trim()) return;
      await api("/api/agent-prompt", { method: "POST", body: { session_id: sid, text } });
      return toast({ title: "已发送" });
    }
    if (choice === "handoff") {
      // tracked, unlike a message: it gets a task file, a status here, and the agent closes it with sd done
      const task = await promptDialog("交接任务", "", { label: "任务（Agent 会用 sd done 回报）", ok: "交接" });
      if (!task?.trim()) return;
      const h = await api("/api/handoffs", { method: "POST", body: { to: sid, task } });
      toast({ title: `交接 ${h.id} 已发送给 ${h.to_nick}` });
      return renderAgents(el);
    }
    const r = await api(`/api/sessions/${sid}/agent-command`, { method: "POST", body: { command: choice.slice(4) } });
    toast({ title: `已发送 ${r.typed}`, body: `发送给 ${r.agent}` });
  } catch (err) {
    busyToast(err, "未发送");
  }
}

async function onClick(e, el) {
  if (e.target.closest("select")) return; // the command menu, not "open terminal"
  if (e.target.closest("[data-ext-scan]")) {
    if (extScanning) return;
    extScanning = true;
    renderAgents(el);
    try {
      const r = await api("/api/agents/external/scan", { method: "POST" });
      extScan = r.agents || [];
    } catch (err) {
      toastError(err);
    } finally {
      extScanning = false;
      renderAgents(el);
    }
    return;
  }
  const extObserve = e.target.closest("[data-ext-observe]")?.dataset.extObserve;
  if (extObserve) {
    try {
      await api("/api/agents/external/observe", { method: "POST", body: { pid: +extObserve } });
      if (extScan) for (const a of extScan) if (a.pid === +extObserve) a.observed = true;
      toast({ title: "已加入观察", body: `pid ${extObserve}` });
      return renderAgents(el);
    } catch (err) {
      return toastError(err);
    }
  }
  const extUnobserve = e.target.closest("[data-ext-unobserve]")?.dataset.extUnobserve;
  if (extUnobserve) {
    try {
      await api(`/api/agents/external/observe/${extUnobserve}`, { method: "DELETE" });
      if (extScan) for (const a of extScan) if (a.pid === +extUnobserve) a.observed = false;
      return renderAgents(el);
    } catch (err) {
      return toastError(err);
    }
  }
  const extAttach = e.target.closest("[data-ext-attach]")?.dataset.extAttach;
  if (extAttach) {
    try {
      const r = await api("/api/agents/external/attach", { method: "POST", body: { pid: +extAttach } });
      await refreshProjects();
      const term = await showSession(r.session.id);
      term?.focus();
      toast({ title: "已接入 shelldeck 终端", body: r.forked ? "已用分叉会话继续原 Claude 会话" : "已在新终端启动 Claude" });
    } catch (err) {
      toastError(err);
    }
    return;
  }
  const picked = e.target.closest("[data-tab]")?.dataset.tab;
  if (picked) {
    store.set("agentsTab", (tab = picked));
    return renderAgents(el);
  }
  const again = e.target.closest("[data-resume-agent]")?.dataset.resumeAgent;
  if (again) {
    try {
      await api(`/api/sessions/${again}/resume`, { method: "POST" });
      showSession(again);
      toast({ title: "Agent 已恢复" });
      return renderAgents(el);
    } catch (err) {
      return toastError(err);
    }
  }
  const integ = e.target.closest("[data-integration]");
  if (integ) {
    const { integration: agent, op } = integ.dataset;
    try {
      const r = await api(`/api/integrations/${agent}`, { method: op === "remove" ? "DELETE" : "POST" });
      toast({ title: op === "remove" ? "集成已移除" : "集成已安装", body: r.file + (agent === "opencode" && op !== "remove" ? "\n重启 OpenCode 以加载它。" : "") });
      return renderAgents(el);
    } catch (err) {
      return toastError(err);
    }
  }
  if (e.target.closest("[data-ho-all]")) {
    hoAll = !hoAll;
    return renderAgents(el);
  }
  const ho = e.target.closest("[data-ho]")?.dataset.ho;
  if (ho) return handoffDialog(data.handoffs.find((h) => h.id === ho), el);
  const next = e.target.closest("[data-open-next]")?.dataset.openNext;
  if (next) return showSession(next);
  if (e.target.closest("[data-copy-prompt]")) {
    await navigator.clipboard.writeText(TEAM_PROMPT).catch(() => {});
    return toast({ title: "团队提示词已复制", body: "将其粘贴到每个 Agent 中。" });
  }
  const skill = e.target.closest("[data-skill]")?.dataset.skill;
  if (skill) {
    try {
      const { results } = await api("/api/skills", { method: "POST", body: { agents: [skill] } });
      toast({ title: "技能已安装", body: results.map((r) => r.path).join("\n") });
      return renderAgents(el);
    } catch (err) {
      return toastError(err);
    }
  }
  const more = e.target.closest("[data-more]")?.dataset.more;
  if (more) return moreRows(el, more);
  const resume = e.target.closest("[data-resume]")?.dataset.resume;
  if (resume) return resumeDevin(data.devin_sessions.find((d) => d.id === resume));
  const key = e.target.closest("[data-launch]")?.dataset.launch;
  if (!key) {
    const sid = e.target.closest("tr[data-sid]")?.dataset.sid;
    return sid ? showSession(sid) : undefined;
  }
  const model = e.target.closest(".ag-card").querySelector("[data-model]")?.value;
  // the server builds the line with the agent's own flags (model, per-run hooks such as Claude's --settings)
  try {
    const r = await api("/api/agent-start", { method: "POST", body: { agent: key, project_id: el.querySelector("[data-project]")?.value, model } });
    await refreshProjects();
    const term = await showSession(r.session.id);
    term?.focus();
  } catch (err) {
    toastError(err);
  }
}

/** Open a terminal in the session's folder (added as a project if new) and run `devin -r <id>`. */
async function resumeDevin(d) {
  if (!d || !SESSION_ID.test(d.id)) return;
  try {
    const s = await api("/api/sessions", { method: "POST", body: { cwd: d.cwd } });
    await refreshProjects();
    const term = await showSession(s.id);
    await term.ready();
    term.send({ type: "input", data: `devin -r ${d.id}\r` });
    term.focus();
  } catch (e) {
    toastError(e);
  }
}

/** Lifecycle state as text (never colour alone) plus where it came from: integration, screen/activity, unknown. */
function statusCell(st, attention) {
  if (!st) return '<span class="faint">未知</span>';
  // the screen can see a question the server can't (tab-side heuristic); "done" stays until you look
  const label = attention === "blocked" ? "需要你处理" : attention === "done" ? "已完成（未查看）" : st.meta?.state_label || st.state;
  const since = st.since ? ` · ${ago(st.since)}前` : "";
  const src = st.source === "heuristic" ? "屏幕" : st.source;
  const why = st.reason ? ` · ${st.reason}` : "";
  return `<b>${esc(label)}</b>${esc(why)}<br><span class="faint">来源：${esc(src)}${since}</span>`;
}

function ago(t) {
  const s = Math.max(0, Math.round(Date.now() / 1000 - t));
  return s < 60 ? `${s} 秒` : s < 3600 ? `${Math.floor(s / 60)} 分钟` : `${Math.floor(s / 3600)} 小时 ${Math.floor((s % 3600) / 60)} 分钟`;
}

/** Lifecycle integrations (hooks/plugins that report state), not to be confused with the skill (instructions). */
function integrationSection() {
  const all = data.integrations || [];
  if (!all.length) return "";
  const label = { installed: "已安装", outdated: "已过期：请重装", not_installed: "未安装", error: "配置无法读取" };
  const card = (i) => {
      const on = i.status === "installed" || i.status === "outdated";
      const btn = on
        ? `${i.status === "outdated" ? `<button class="btn sm" data-integration="${i.agent}" data-op="install">重新安装</button>` : ""}<button class="btn sm" data-integration="${i.agent}" data-op="remove">移除</button>`
        : `<button class="btn sm" data-integration="${i.agent}" data-op="install"${i.config_found ? "" : ' disabled title="请先安装该 Agent（未找到其配置文件夹）"'}>安装</button>`;
      return `<div class="card ag-card"><div class="ag-title"><b>${esc(i.agent)}</b><code class="faint">${esc(i.kind)}</code></div>
        <p class="faint">${esc(label[i.status] || i.status)}${i.lifecycle ? " · 精确状态" : " · 仅会话 ID"}${i.session_restore ? " · 可恢复" : ""}${i.available ? "" : " · 未找到 CLI"}</p><div class="row">${btn}</div></div>`;
  };
  const main = all.filter((i) => i.tier === "priority").map(card).join("");
  const later = all.filter((i) => i.tier !== "priority");
  return `<div class="ag-head"><h2>集成</h2><span class="faint">通过钩子精确上报「运行中 / 需要你处理 / 已完成」，而不是读取屏幕。技能只负责教命令。</span></div>
    <div class="ag-grid">${main}</div>
    ${later.length ? `<details class="ag-later"><summary class="faint">预览：另有 ${later.length} 个 Agent（尚未完全支持）</summary><div class="ag-grid">${later.map(card).join("")}</div></details>` : ""}`;
}

const RESUME_WHY = { executable_not_found: "未找到 Agent CLI", cwd_missing: "文件夹已不存在", invalid_resume_argv: "已保存的命令被拒绝", no_resume: "没有可恢复的内容", agent_running: "正在运行" };

/** Stored agent sessions (from integrations or the agent's own logs) whose terminal has no agent now. */
function resumeSection() {
  const sessions = S.projects.flatMap((p) => p.sessions.map((s) => ({ ...s, project: p })));
  const rows = (data.stored || []).filter((r) => !r.running && sessions.some((s) => s.id === r.session_id));
  if (!rows.length) return "";
  const of = (r) => sessions.find((x) => x.id === r.session_id);
  return pagedTable("resume", {
    title: "可恢复的会话",
    sub: "shelldeck 可以在其终端中重新启动的 Agent 对话（设置：恢复 询问 / 自动 / 从不）。",
    cols: ["名称", "Agent", "最后状态", "项目", ""],
    items: rows,
    text: (r) => [of(r).nick, r.agent, r.last_state, of(r).project.name].join(" "),
    row: (r) => {
      const s = of(r);
      const action = r.can_resume ? `<button class="btn sm" data-resume-agent="${r.session_id}">恢复</button>` : `<span class="faint">${esc(RESUME_WHY[r.error] || r.error || "")}</span>`;
      return `<tr><td><b>${esc(s.nick || "")}</b></td><td>${esc(r.agent)}</td><td>${esc(r.last_state)}</td><td>${esc(s.project.name)}</td><td>${action}</td></tr>`;
    },
  });
}

// History tables: fixed height, searchable, PAGE rows at a time (more on scroll or "Load more").
const PAGE = 25;
const tables = {}; // key -> { q, limit }, kept across the 5s re-render
const specs = {}; // key -> { cols, items, row, text } from the latest render

function pagedTable(key, { title, sub = "", ...spec }) {
  specs[key] = spec;
  const t = (tables[key] ||= { q: "", limit: PAGE });
  return `<div class="ag-head"><h2>${title}</h2>${sub ? `<span class="faint tbl-sub">${sub}</span>` : ""}
      <input type="search" class="tbl-search" data-tq="${key}" value="${esc(t.q)}" placeholder="搜索" aria-label="搜索${esc(title)}" /></div>
    <div class="card mon-table tbl-fixed" data-tbl="${key}">${tableBody(key)}</div>`;
}

function tableBody(key) {
  const { cols, items, row, text } = specs[key];
  const t = tables[key];
  const q = t.q.trim().toLowerCase();
  const hits = q ? items.filter((x) => text(x).toLowerCase().includes(q)) : items;
  const shown = hits.slice(0, t.limit);
  const rows = shown.map(row).join("") || `<tr><td colspan="${cols.length}" class="faint empty-row">没有匹配“${esc(t.q.trim())}”的内容。</td></tr>`;
  const foot = hits.length > shown.length
    ? `<div class="tbl-more"><span class="faint">已显示 ${shown.length} / ${hits.length}</span><button class="btn sm" data-more="${key}">加载更多</button></div>`
    : hits.length > PAGE ? `<div class="tbl-more faint">已显示全部 ${hits.length} 条</div>` : "";
  return `<table><thead><tr>${cols.map((c) => `<th>${c}</th>`).join("")}</tr></thead><tbody>${rows}</tbody></table>${foot}`;
}

function redrawTable(el, key, top) {
  const box = el.querySelector(`[data-tbl="${key}"]`);
  if (!box) return;
  box.innerHTML = tableBody(key);
  box.scrollTop = top;
}

function moreRows(el, key) {
  tables[key].limit += PAGE;
  redrawTable(el, key, el.querySelector(`[data-tbl="${key}"]`)?.scrollTop || 0);
}
