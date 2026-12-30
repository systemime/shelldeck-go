import { S, TERMINAL_THEMES, applySettings, findSession, newTerminal, orderedProjects, palette, refreshProjects, sessionTitle, setWorkspace, shellLabel } from "./app.js";
import { renderMonitor } from "./monitor.js";
import { renderHistory } from "./history.js";
import { renderDevices } from "./devices.js";
import { renderPlugins } from "./plugins.js";
import { renderRemotes } from "./remotes.js";
import { renderAgents } from "./agents.js";
import { refreshTaskboard, renderTaskboard } from "./taskboard.js";
import { renderScratch } from "./scratch.js";
import { renderContext } from "./context.js";
import { $, $$, api, authError, confirmDialog, dialog, esc, fmtTime, fromLocalInput, hydrateIcons, icon, menu, toLocalInput, toast, toastError, withEyes } from "./ui.js";

let bookmarks = [];
let current = null; // visible page view
let pollTimer = null;

export function init() {}
export { refreshTaskboard };

export function show(view, el) {
  current = view;
  clearInterval(pollTimer);
  const render = { bookmarks: renderBookmarks, scheduler: renderScheduler, tasks: renderTasks, monitor: renderMonitor, history: renderHistory, devices: renderDevices, remotes: renderRemotes, agents: renderAgents, taskboard: renderTaskboard, scratch: renderScratch, context: renderContext, plugins: renderPlugins }[view];
  render(el);
  if (!["bookmarks", "monitor", "history", "scratch", "context", "plugins"].includes(view)) { // monitor refreshes from its own 2s poller
    pollTimer = setInterval(() => {
      if (current === view && !el.hidden && !document.querySelector(".dialog-bg")) render(el);
      else if (el.hidden) clearInterval(pollTimer);
    }, 5000);
  }
}

function projectOptions(selected, { none = "" } = {}) {
  const opts = orderedProjects()
    .map((p) => `<option value="${p.id}" ${p.id === selected ? "selected" : ""}>${esc(p.name)}</option>`)
    .join("");
  return (none ? `<option value="">${esc(none)}</option>` : "") + opts;
}

function projectName(id) {
  return S.projects.find((p) => p.id === id)?.name;
}

// -------------------------------------------------------------- bookmarks

export function bookmarkCache() {
  return bookmarks;
}

export async function loadBookmarks() {
  try {
    bookmarks = (await api("/api/bookmarks")).bookmarks;
  } catch {
    /* offline; keep cache */
  }
  return bookmarks;
}

async function renderBookmarks(el) {
  await loadBookmarks();
  const q = el.querySelector("input[type=search]")?.value || "";
  const list = bookmarks.filter((b) => `${b.name} ${b.command}`.toLowerCase().includes(q.toLowerCase()));
  el.innerHTML = `<div class="page-head">
      <div><h1>书签</h1><p>已保存的命令。运行时将其插入终端；按住 Shift 点击则直接执行。</p></div>
      <div class="row"><input type="search" placeholder="筛选…" value="${esc(q)}" style="width:200px" aria-label="筛选书签" />
      <button class="btn primary" data-b="new">${icon("plus")}新建书签</button></div>
    </div>
    ${
      list.length
        ? `<div class="list">${list
            .map(
              (b) => `<div class="list-item" data-id="${b.id}">
              <div><b>${esc(b.name)}</b></div>
              <div class="cmd" title="${esc(b.command)}">${esc(b.command)}</div>
              <span class="badge scope">${esc(projectName(b.project_id) || "任意项目")}</span>
              <div class="actions">
                <button class="icon-btn sm" data-b="run" title="插入到终端（Shift+点击运行）" aria-label="运行">${icon("play")}</button>
                <button class="icon-btn sm" data-b="edit" title="编辑" aria-label="编辑">${icon("pencil")}</button>
                <button class="icon-btn sm danger" data-b="del" title="删除" aria-label="删除">${icon("trash")}</button>
              </div></div>`,
            )
            .join("")}</div>`
        : `<div class="list"><div class="placeholder">${bookmarks.length ? "没有匹配的书签。" : "还没有书签。保存您常用的命令吧。"}</div></div>`
    }`;
  const search = el.querySelector("input[type=search]");
  search.oninput = () => {
    const pos = search.selectionStart;
    renderBookmarks(el).then(() => {
      const s = el.querySelector("input[type=search]");
      s.focus();
      s.setSelectionRange(pos, pos);
    });
  };
  el.onclick = async (e) => {
    const b = e.target.closest("[data-b]");
    if (!b) return;
    const id = e.target.closest("[data-id]")?.dataset.id;
    const bm = bookmarks.find((x) => x.id === id);
    if (b.dataset.b === "new") bookmarkDialog(null, () => renderBookmarks(el));
    if (b.dataset.b === "edit") bookmarkDialog(bm, () => renderBookmarks(el));
    if (b.dataset.b === "run") runBookmarks([bm], { execute: e.shiftKey });
    if (b.dataset.b === "del" && (await confirmDialog(`删除书签“${bm.name}”？`, { ok: "删除", danger: true }))) {
      await api(`/api/bookmarks/${id}`, { method: "DELETE" }).catch(toastError);
      renderBookmarks(el);
    }
  };
}

export function bookmarkDialog(bm, onSaved, preset = {}) {
  const v = bm || { name: "", command: "", project_id: preset.project_id || "", ...preset };
  const d = dialog({
    title: bm ? "编辑书签" : "新建书签",
    body: `<form>
      <label class="field"><span>名称</span><input type="text" name="name" value="${esc(v.name)}" required autofocus /></label>
      <label class="field"><span>命令</span><textarea name="command" class="mono" required>${esc(v.command)}</textarea></label>
      <label class="field"><span>项目</span><select name="project_id">${projectOptions(v.project_id, { none: "任意项目" })}</select></label>
      <div class="error"></div></form>`,
    foot: `<button class="btn" data-close>取消</button><button class="btn primary" data-ok>${bm ? "保存" : "创建"}</button>`,
  });
  const form = $("form", d.el);
  const submit = async (e) => {
    e?.preventDefault();
    const body = { name: form.name.value, command: form.command.value, project_id: form.project_id.value || null };
    try {
      await api(bm ? `/api/bookmarks/${bm.id}` : "/api/bookmarks", { method: bm ? "PUT" : "POST", body });
      await loadBookmarks();
      d.close();
      onSaved?.();
    } catch (err) {
      $(".error", d.el).textContent = err.message.replaceAll("_", " ");
    }
  };
  form.onsubmit = submit;
  $("[data-ok]", d.el).onclick = submit;
  form.command.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) submit(e);
  });
}

/** Insert (or with execute, run) bookmarks. Reuses the focused terminal when the project matches. */
export async function runBookmarks(list, { execute = false } = {}) {
  const focused = S.focused && findSession(S.focused);
  for (const [i, b] of list.entries()) {
    const sameProject = focused && (!b.project_id || b.project_id === focused.project.id);
    let term;
    if (i === 0 && sameProject) {
      term = S.terms.get(focused.id);
    } else {
      term = await newTerminal(b.project_id || focused?.project.id);
    }
    if (!term) continue;
    await term.ready();
    term.send({ type: "input", data: b.command + (execute ? "\r" : "") });
    term.focus();
  }
}

export async function bookmarkPicker() {
  await loadBookmarks();
  if (!bookmarks.length) {
    toast({ title: "还没有书签", actions: [{ label: "创建一个", onClick: () => bookmarkDialog(null) }] });
    return;
  }
  const items = bookmarks.map((b) => ({ label: b.name, hint: b.command, icon: "bookmark", group: projectName(b.project_id) || "任意项目", b }));
  palette({
    placeholder: "运行书签…",
    items,
    multi: (picked, e) => runBookmarks(picked.map((x) => x.b), { execute: e?.shiftKey }),
    footer: "Enter 插入 · Shift+Enter 运行 · 空格或 Ctrl+点击多选",
  });
}

// -------------------------------------------------------------- scheduler

const JOB_COLUMNS = [
  ["never_run", "从未运行"],
  ["running", "运行中"],
  ["success", "成功"],
  ["failed", "失败"],
  ["disabled", "已禁用"],
];

const STATUS_LABELS = { never_run: "从未运行", running: "运行中", success: "成功", failed: "失败" };

async function renderScheduler(el) {
  let jobs = [];
  try {
    jobs = (await api("/api/schedule/jobs")).jobs;
  } catch (e) {
    return toastError(e);
  }
  const col = (id) => jobs.filter((j) => (id === "disabled" ? !j.enabled : j.enabled && (j.last_status || "never_run") === id));
  el.innerHTML = `<div class="page-head">
      <div><h1>调度</h1><p>按 Cron 计划在项目文件夹中使用默认 shell 定时运行命令。</p></div>
      <button class="btn primary" data-j="new">${icon("plus")}新建定时任务</button>
    </div>
    <div class="board">${JOB_COLUMNS.map(
      ([id, label]) => `<div class="col"><div class="col-head"><span>${label}</span><span class="count">${col(id).length}</span></div>
        ${col(id)
          .map(
            (j) => `<div class="card" data-id="${j.id}" tabindex="0">
              <div class="title"><span>${esc(j.name)}</span><span class="status-dot ${j.enabled ? j.last_status : ""}"></span></div>
              <div class="meta mono">${esc(j.cron)} · ${esc(j.timezone)}</div>
              <div class="meta">${esc(projectName(j.project_id) || "?")} · 下次 ${j.next_run_on ? esc(fmtTime(j.next_run_on)) : "–"} · 成功 ${j.successful_runs}/${j.total_runs}</div>
            </div>`,
          )
          .join("")}</div>`,
    ).join("")}</div>`;
  el.onclick = (e) => {
    if (e.target.closest("[data-j=new]")) return jobDialog(null, () => renderScheduler(el));
    const card = e.target.closest(".card");
    if (card) jobDialog(jobs.find((j) => j.id === card.dataset.id), () => renderScheduler(el));
  };
  el.onkeydown = (e) => {
    if (e.key === "Enter" && e.target.classList.contains("card")) e.target.click();
  };
}

function jobDialog(job, onDone) {
  if (!S.projects.length) return toast({ title: "请先添加一个项目" });
  const v = job || { name: "", command: "", cron: "0 * * * *", timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC", timeout_seconds: 60, enabled: true, project_id: S.focused ? findSession(S.focused)?.project.id : "" };
  const d = dialog({
    title: job ? "编辑定时任务" : "新建定时任务",
    wide: !!job,
    body: `<form>
      <div class="field-row">
        <label class="field"><span>名称</span><input type="text" name="name" value="${esc(v.name)}" required autofocus /></label>
        <label class="field"><span>项目</span><select name="project_id">${projectOptions(v.project_id)}</select></label>
      </div>
      <label class="field"><span>命令</span><textarea name="command" class="mono" required>${esc(v.command)}</textarea></label>
      <div class="field-row">
        <label class="field"><span>Cron 表达式（分 时 日 月 周）</span><input type="text" name="cron" class="mono" value="${esc(v.cron)}" required /></label>
        <label class="field"><span>时区</span><input type="text" name="timezone" value="${esc(v.timezone)}" /></label>
        <label class="field"><span>超时（秒）</span><input type="number" name="timeout_seconds" min="1" value="${v.timeout_seconds}" /></label>
      </div>
      <label class="check"><input type="checkbox" name="enabled" ${v.enabled ? "checked" : ""} /> 启用</label>
      <div class="error"></div>
      ${job ? `<div class="logs"><div class="faint">正在加载运行记录…</div></div>` : ""}
    </form>`,
    foot: `${job ? `<button class="btn danger" data-a="del">${icon("trash")}删除</button><button class="btn" data-a="run">${icon("play")}立即运行</button>` : ""}<span class="spacer"></span><button class="btn" data-close>取消</button><button class="btn primary" data-a="save">保存</button>`,
  });
  const form = $("form", d.el);
  const save = async (e) => {
    e?.preventDefault();
    const body = {
      name: form.name.value,
      project_id: form.project_id.value,
      command: form.command.value,
      cron: form.cron.value,
      timezone: form.timezone.value || "UTC",
      timeout_seconds: +form.timeout_seconds.value || 60,
      enabled: form.enabled.checked,
    };
    try {
      await api(job ? `/api/schedule/jobs/${job.id}` : "/api/schedule/jobs", { method: job ? "PUT" : "POST", body });
      d.close();
      onDone();
    } catch (err) {
      $(".error", d.el).textContent = err.message.replaceAll("_", " ");
    }
  };
  form.onsubmit = save;
  d.el.addEventListener("click", async (e) => {
    const a = e.target.closest("[data-a]")?.dataset.a;
    if (a === "save") save(e);
    if (a === "run") {
      await api(`/api/schedule/jobs/${job.id}/run`, { method: "POST" }).catch(toastError);
      toast({ title: `已加入运行队列：“${job.name}”` });
      setTimeout(loadRuns, 1500);
    }
    if (a === "del" && (await confirmDialog(`删除定时任务“${job.name}”及其运行历史？`, { ok: "删除", danger: true }))) {
      await api(`/api/schedule/jobs/${job.id}`, { method: "DELETE" }).catch(toastError);
      d.close();
      onDone();
    }
  });
  const loadRuns = async () => {
    if (!job) return;
    const box = $(".logs", d.el);
    try {
      const { runs } = await api(`/api/schedule/jobs/${job.id}/runs?limit=20`);
      box.innerHTML = `<div class="faint" style="margin-bottom:6px">最近运行</div>${
        runs.length
          ? runs
              .map(
                (r) => `<div class="log"><div class="log-head"><span class="status-dot ${esc(r.status)}"></span>${esc(fmtTime(r.run_at))} · ${esc(STATUS_LABELS[r.status] || r.status)} · ${r.duration_ms ?? 0} ms${r.exit_code != null ? ` · 退出码 ${r.exit_code}` : ""}</div>
                <pre>${esc((r.output || "") + (r.error ? `\n${r.error}` : "")) || "（无输出）"}</pre></div>`,
              )
              .join("")
          : `<div class="faint">还没有运行记录。</div>`
      }`;
    } catch {
      box.innerHTML = "";
    }
  };
  loadRuns();
}

// ------------------------------------------------------------------ tasks

const TASK_COLUMNS = [
  ["backlog", "待规划"],
  ["todo", "待办"],
  ["inprogress", "进行中"],
  ["done", "已完成"],
];

const PRIORITY_LABELS = { low: "低", medium: "中", high: "高", urgent: "紧急" };

async function renderTasks(el) {
  let tasks = [];
  try {
    tasks = (await api("/api/tasks")).tasks;
  } catch (e) {
    return toastError(e);
  }
  const overdue = (t) => t.due_at && t.column !== "done" && new Date(t.due_at) <= new Date();
  el.innerHTML = `<div class="page-head">
      <div><h1>任务</h1><p>带截止时间和提醒的个人看板。可在各列之间拖动卡片。</p></div>
      <button class="btn primary" data-t="new">${icon("plus")}新建任务</button>
    </div>
    <div class="board">${TASK_COLUMNS.map(([id, label]) => {
      const items = tasks.filter((t) => t.column === id);
      return `<div class="col" data-col="${id}"><div class="col-head"><span>${label}</span><span class="count">${items.length}</span></div>
        ${id !== "done" ? `<button class="add-card" data-t="add" data-col="${id}">+ 添加任务</button>` : ""}
        ${items
          .map(
            (t) => `<div class="card ${overdue(t) ? "overdue" : ""}" draggable="true" data-id="${t.id}" tabindex="0">
              <div class="title"><span>${esc(t.title)}</span><span class="prio ${esc(t.priority)}">${esc(PRIORITY_LABELS[t.priority] || t.priority)}</span></div>
              ${t.due_at || t.reminder_at ? `<div class="meta">${t.due_at ? `截止 ${esc(fmtTime(t.due_at))}` : `提醒 ${esc(fmtTime(t.reminder_at))}`}</div>` : ""}
              ${(t.tags || "")
                .split(",")
                .map((x) => x.trim())
                .filter(Boolean)
                .map((x) => `<span class="tag">${esc(x)}</span>`)
                .join("")}
            </div>`,
          )
          .join("")}</div>`;
    }).join("")}</div>`;
  el.onclick = (e) => {
    const t = e.target.closest("[data-t]");
    if (t) return taskDialog(null, t.dataset.col || "backlog", () => renderTasks(el));
    const card = e.target.closest(".card");
    if (card) taskDialog(tasks.find((x) => x.id === card.dataset.id), null, () => renderTasks(el));
  };
  el.onkeydown = (e) => {
    if (e.key === "Enter" && e.target.classList.contains("card")) e.target.click();
  };
  let dragId = null;
  el.ondragstart = (e) => {
    const card = e.target.closest(".card");
    if (!card) return;
    dragId = card.dataset.id;
    card.classList.add("dragging");
    e.dataTransfer.effectAllowed = "move";
  };
  el.ondragend = () => {
    dragId = null;
    $$(".dragging, .drag-over", el).forEach((x) => x.classList.remove("dragging", "drag-over"));
  };
  el.ondragover = (e) => {
    const col = e.target.closest(".col");
    if (!dragId || !col) return;
    e.preventDefault();
    $$(".col", el).forEach((c) => c.classList.toggle("drag-over", c === col));
  };
  el.ondrop = async (e) => {
    const col = e.target.closest(".col");
    if (!dragId || !col) return;
    e.preventDefault();
    await api(`/api/tasks/${dragId}/move`, { method: "POST", body: { column: col.dataset.col } }).catch(toastError);
    renderTasks(el);
  };
}

function taskDialog(task, column, onDone) {
  const v = task || { title: "", description: "", column, priority: "medium", due_at: null, reminder_at: null, tags: "" };
  const d = dialog({
    title: task ? "编辑任务" : "新建任务",
    body: `<form>
      <label class="field"><span>标题</span><input type="text" name="title" value="${esc(v.title)}" required autofocus /></label>
      <label class="field"><span>描述</span><textarea name="description">${esc(v.description)}</textarea></label>
      <div class="field-row">
        <label class="field"><span>列</span><select name="column">${TASK_COLUMNS.map(([id, l]) => `<option value="${id}" ${id === v.column ? "selected" : ""}>${l}</option>`).join("")}</select></label>
        <label class="field"><span>优先级</span><select name="priority">${["low", "medium", "high", "urgent"].map((p) => `<option value="${p}" ${p === v.priority ? "selected" : ""}>${PRIORITY_LABELS[p] || p}</option>`).join("")}</select></label>
      </div>
      <div class="field-row">
        <label class="field"><span>截止时间</span><input type="datetime-local" name="due_at" value="${toLocalInput(v.due_at)}" /></label>
        <label class="field"><span>提醒时间</span><input type="datetime-local" name="reminder_at" value="${toLocalInput(v.reminder_at)}" /></label>
      </div>
      <label class="field"><span>标签（逗号分隔）</span><input type="text" name="tags" value="${esc(v.tags)}" /></label>
      <div class="error"></div></form>`,
    foot: `${task ? `<button class="btn danger" data-a="del">${icon("trash")}删除</button>` : ""}${task && Object.keys(S.agents).length ? `<button class="btn" data-a="agent" title="将此任务输入到运行中的 AI 智能体">${icon("sparkle")}发送给智能体</button>` : ""}<span class="spacer"></span><button class="btn" data-close>取消</button><button class="btn primary" data-a="save">保存</button>`,
  });
  const form = $("form", d.el);
  const save = async (e) => {
    e?.preventDefault();
    const reminder = fromLocalInput(form.reminder_at.value);
    const body = {
      title: form.title.value,
      description: form.description.value,
      column: form.column.value,
      priority: form.priority.value,
      due_at: fromLocalInput(form.due_at.value),
      reminder_at: reminder,
      tags: form.tags.value,
    };
    if (task && reminder !== task.reminder_at) body.reminder_acknowledged = false;
    try {
      await api(task ? `/api/tasks/${task.id}` : "/api/tasks", { method: task ? "PUT" : "POST", body });
      if (reminder) requestNotify();
      d.close();
      onDone();
    } catch (err) {
      $(".error", d.el).textContent = err.message.replaceAll("_", " ");
    }
  };
  form.onsubmit = save;
  d.el.addEventListener("click", async (e) => {
    const a = e.target.closest("[data-a]")?.dataset.a;
    if (a === "save") save(e);
    if (a === "agent") {
      const items = Object.entries(S.agents).map(([sid, ag]) => {
        const s = findSession(sid);
        return { label: `${ag.label} · ${s ? sessionTitle(s) : sid}`, hint: s?.project.name || "", icon: "sparkle", onClick: () => sendTask(task, sid, ag).then((ok) => ok && (d.close(), onDone())) };
      });
      menu(e.target.closest("[data-a]"), [{ header: "发送到" }, ...items]);
    }
    if (a === "del" && (await confirmDialog(`删除任务“${task.title}”？`, { ok: "删除", danger: true }))) {
      await api(`/api/tasks/${task.id}`, { method: "DELETE" }).catch(toastError);
      d.close();
      onDone();
    }
  });
}

/** Type a task into an agent's terminal (one line, so a TUI doesn't submit early) and mark it in progress. */
async function sendTask(task, sid, agent) {
  const text = `任务：${task.title}${task.description ? ` - ${task.description}` : ""}`.replace(/\s+/g, " ").trim();
  try {
    await api(`/api/sessions/${sid}/input`, { method: "POST", body: { text } });
    if (task.column !== "inprogress" && task.column !== "done") await api(`/api/tasks/${task.id}/move`, { method: "POST", body: { column: "inprogress" } });
    toast({ title: `已发送给 ${agent.label}`, body: task.title });
    return true;
  } catch (err) {
    toastError(err);
    return false;
  }
}

// ----------------------------------------------------------------- alarms

const alarmToasts = new Map();

function requestNotify() {
  if ("Notification" in window && Notification.permission === "default") Notification.requestPermission();
}

/** Three rising tones: task alarms and agents that need you. */
export function chime() {
  try {
    const ctx = new AudioContext();
    setTimeout(() => ctx.close(), 1200); // browsers cap open audio contexts
    [660, 880, 990].forEach((f, i) => {
      const o = ctx.createOscillator();
      const g = ctx.createGain();
      o.frequency.value = f;
      g.gain.setValueAtTime(0.0001, ctx.currentTime + i * 0.18);
      g.gain.exponentialRampToValueAtTime(0.15, ctx.currentTime + i * 0.18 + 0.02);
      g.gain.exponentialRampToValueAtTime(0.0001, ctx.currentTime + i * 0.18 + 0.4);
      o.connect(g).connect(ctx.destination);
      o.start(ctx.currentTime + i * 0.18);
      o.stop(ctx.currentTime + i * 0.18 + 0.45);
    });
  } catch {
    /* audio blocked until user interaction */
  }
}

export function showAlarm(task, fresh) {
  if (alarmToasts.has(task.id)) return;
  if (fresh) {
    chime();
    if ("Notification" in window && Notification.permission === "granted" && document.hidden) {
      new Notification(task.title, { body: task.due_at ? `截止 ${fmtTime(task.due_at)}` : "提醒", tag: task.id });
    }
  }
  const t = toast({
    title: task.title,
    body: task.due_at ? `截止 ${fmtTime(task.due_at)}` : "提醒",
    kind: "alarm",
    timeout: 0,
    actions: [
      { label: "已知晓", onClick: () => api(`/api/tasks/${task.id}/ack`, { method: "POST" }).catch(toastError) },
      { label: "稍后提醒 15 分钟", onClick: () => api(`/api/tasks/${task.id}/snooze`, { method: "POST", body: { minutes: 15 } }).catch(toastError) },
    ],
  });
  alarmToasts.set(task.id, t);
  new MutationObserver((_, obs) => {
    if (!t.el.isConnected) {
      alarmToasts.delete(task.id);
      obs.disconnect();
    }
  }).observe($("#toasts"), { childList: true });
}

// ---------------------------------------------------------- add project

export function addProjectDialog() {
  const d = dialog({
    title: "添加项目",
    wide: true,
    body: `<form>
      <label class="field"><span>文件夹或 .code-workspace 文件</span><input type="text" name="path" class="mono" placeholder="C:\\src\\my-app" autofocus /></label>
      <div class="row"><button type="button" class="btn sm" data-fs="up">${icon("up")}上级</button><span class="faint" data-fs="where"></span></div>
      <div class="fs-list" role="listbox" aria-label="文件夹"></div>
      <label class="field" style="margin-top:12px"><span>工作区 <small class="faint">（可选；.code-workspace 文件会使用其自身名称）</small></span><input type="text" name="workspace" list="ws-list" maxlength="64" value="${esc(S.workspace)}" autocomplete="off" /><datalist id="ws-list">${[...new Set(S.projects.map((p) => p.workspace).filter(Boolean))].map((w) => `<option value="${esc(w)}"></option>`).join("")}</datalist></label>
      <label class="check"><input type="checkbox" name="open" checked /> 在其中打开终端</label>
      <div class="error"></div></form>`,
    foot: `<button class="btn" data-close>取消</button><button class="btn primary" data-a="add">添加项目</button>`,
  });
  const form = $("form", d.el);
  const list = $(".fs-list", d.el);
  let parent = null;
  const browse = async (path) => {
    try {
      const r = await api(`/api/fs/dirs?path=${encodeURIComponent(path)}`);
      parent = r.parent;
      if (r.path) form.path.value = r.path;
      $("[data-fs=where]", d.el).textContent = r.path || "主目录和磁盘";
      const join = (name) => (r.path ? `${r.path.replace(/[\\/]$/, "")}${r.sep}${name}` : name);
      const files = r.files || [];
      list.innerHTML = r.dirs.length || files.length
        ? [...r.dirs.map((n) => `<div class="fs-item" data-path="${esc(join(n))}">${icon("folder")}${esc(n)}</div>`),
           ...files.map((n) => `<div class="fs-item" data-file="${esc(join(n))}">${icon("layers")}${esc(n)}</div>`)].join("")
        : `<div class="placeholder">没有子文件夹</div>`;
      $(".error", d.el).textContent = "";
    } catch (e) {
      $(".error", d.el).textContent = e.message.replaceAll("_", " ");
    }
  };
  list.addEventListener("click", (e) => {
    const it = e.target.closest(".fs-item");
    if (it?.dataset.file) {  // a .code-workspace file: pick it; Add or a double-click imports it
      form.path.value = it.dataset.file;
      form.workspace.value = "";
      $$(".fs-item.on", list).forEach((x) => x.classList.remove("on"));
      it.classList.add("on");
    } else if (it) browse(it.dataset.path);
  });
  list.addEventListener("dblclick", (e) => e.target.closest(".fs-item")?.dataset.file && add());
  // Explorer's "Copy as path" wraps the path in quotes
  const typed = () => form.path.value.trim().replace(/^"+|"+$/g, "").trim();
  $("[data-fs=up]", d.el).onclick = () => parent !== null && browse(parent);
  form.path.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      if (/\.code-workspace$/i.test(typed())) add();
      else browse(typed());
    }
  });
  const add = async (e) => {
    e?.preventDefault();
    try {
      const path = typed();
      const workspace = form.workspace.value.trim();
      const r = /\.code-workspace$/i.test(path)
        ? await api("/api/workspaces/import", { method: "POST", body: { path, workspace } })
        : { projects: [await api("/api/projects", { method: "POST", body: { path, workspace } })] };
      const open = form.open.checked;
      d.close();
      await refreshProjects();
      setWorkspace(r.workspace ?? r.projects[0].workspace ?? "");  // show where it landed
      if (r.workspace) toast({ title: `${r.workspace}：已添加 ${r.projects.length} 个项目`, body: r.skipped?.length ? `未找到，已跳过：${r.skipped.join("、")}` : "" });
      if (open) newTerminal(r.projects[0].id);
    } catch (err) {
      $(".error", d.el).textContent = err.message.replaceAll("_", " ");
    }
  };
  form.onsubmit = add;
  $("[data-a=add]", d.el).onclick = add;
  browse("");
}

// --------------------------------------------------------------- settings

export async function saveSettings(patch) {
  try {
    S.settings = await api("/api/settings", { method: "PUT", body: patch });
    applySettings();
    return true;
  } catch (e) {
    toastError(e);
    return false;
  }
}

export async function settingsDialog() {
  let auth = { enabled: false };
  try {
    [S.shells, auth] = await Promise.all([api("/api/shells"), api("/api/auth/status")]);
  } catch {
    /* use cached */
  }
  const s = S.settings;
  const shellOpts = S.shells.kinds
    .map((k) => {
      const ok = S.shells.available.includes(k);
      return `<option value="${k}" ${k === s.default_shell ? "selected" : ""} ${ok ? "" : "disabled"}>${esc(shellLabel(k))}${ok ? "" : "（未安装）"}</option>`;
    })
    .join("");
  const distros = S.shells.wsl_distros;
  const opts = (name, pairs, cur) => `<select name="${name}">${pairs.map(([v, l]) => `<option value="${v}" ${v === cur ? "selected" : ""}>${esc(l)}</option>`).join("")}</select>`;
  const field = (label, control, hint = "") => `<label class="field"><span>${label}</span>${control}${hint ? `<small class="faint">${hint}</small>` : ""}</label>`;
  const SECTIONS = [["appearance", "外观", "sun"], ["terminal", "终端", "terminal"], ["agents", "AI 智能体", "sparkle"], ["updates", "更新", "refresh"], ["security", "密码", "lock"]];
  const d = dialog({
    title: "设置",
    wide: true,
    cls: "settings",
    body: `<form class="set">
      <nav class="set-nav">${SECTIONS.map(([k, l, i], n) => `<button type="button" data-sec="${k}" class="${n ? "" : "on"}">${icon(i)}<span>${l}</span></button>`).join("")}</nav>
      <div class="set-panes">
      <section data-pane="appearance">
        <div class="field-row">
          ${field("主题", opts("theme", [["dark", "深色"], ["light", "浅色"], ["system", "跟随系统"]], s.theme))}
          ${field("终端配色", opts("terminal_theme", TERMINAL_THEMES.map((t) => [t, t === "default" ? "默认（跟随主题）" : t.replace(/-/g, " ").replace(/\b\w/g, (c) => c.toUpperCase())]), s.terminal_theme || "default"), "深色预设应用于深色主题，浅色预设应用于浅色主题。")}
        </div>
        <div class="field-row">
          ${field("终端字体", `<input name="font_family" list="font-list" placeholder="默认：JetBrains Mono" value="${esc(s.font_family || "")}" /><datalist id="font-list">${["JetBrains Mono", "JetBrainsMono Nerd Font", "JetBrainsMono Nerd Font Mono", "MesloLGS NF", "Fira Code", "Source Code Pro", "Cascadia Code", "Cascadia Mono", "CaskaydiaCove Nerd Font", "Symbols Nerd Font", "Consolas", "Menlo", "Hack", "Ubuntu Mono", "DejaVu Sans Mono"].map((f) => `<option value="${f}"></option>`).join("")}</datalist>`, "内置 JetBrains Mono / Fira Code / Source Code Pro（无需安装），留空即用默认；也可填写本机其他等宽字体。")}
          ${field("字号", `<input type="number" name="font_size" min="8" max="32" value="${esc(s.font_size)}" />`)}
        </div>
        <div class="field-row">
          ${field("窗格布局", opts("layout_mode", [["tiled", "平铺：窗格铺满窗口"], ["free", "自由：可拖动和调整窗口大小"]], s.layout_mode), "自由布局在窗口放不下时可滚动；「平铺所有窗口」会自动排列它们。")}
          ${field("项目配色", opts("project_tint", [["on", "为终端背景着色"], ["off", "关闭"]], s.project_tint === "off" ? "off" : "on"))}
        </div>
      </section>
      <section data-pane="terminal" hidden>
        <div class="field-row">
          ${field("默认 Shell", `<select name="default_shell">${shellOpts}</select>`, "新终端将使用它启动。")}
          ${field("WSL 发行版", `<select name="wsl_distro" ${distros.length ? "" : "disabled"}><option value="">${distros.length ? "系统默认" : "WSL 不可用"}</option>${distros.map((x) => `<option ${x === s.wsl_distro ? "selected" : ""}>${esc(x)}</option>`).join("")}</select>`)}
        </div>
        <div class="field-row">
          ${field("打开文件路径的方式", opts("editor", [["vscode", "VS Code（定位到行）"], ["shelldeck", "shelldeck 内置编辑器"], ["system", "系统默认应用"]], s.editor))}
          ${field("硬件加速（WebGL 终端渲染）", opts("hw_accel", [["on", "开启"], ["off", "关闭"]], s.hw_accel === "off" ? "off" : "on"), "关闭后回退到 DOM 渲染器；触屏设备始终使用 DOM 渲染器。")}
        </div>
      </section>
      <section data-pane="agents" hidden>
        <div class="field-row">
          ${field("提问智能体", opts("ask_agent", [["auto", "第一个已安装的智能体"], ["claude", "Claude Code"], ["codex", "Codex"], ["gemini", "Gemini CLI"], ["devin", "Devin CLI"]], s.ask_agent || "auto"), "为 <kbd>?</kbd> 和 <code>sd ask</code> 生成命令。")}
          ${field("提问模型", `<input name="ask_model" list="ask-models" placeholder="默认（其最小模型）" value="${esc(s.ask_model || "")}" /><datalist id="ask-models"></datalist>`)}
        </div>
        <div class="field-row">
          ${field("智能搜索", opts("recall_agent", [["off", "关闭（仅关键词）"], ["auto", "第一个已安装的智能体"], ["claude", "Claude Code (haiku)"], ["codex", "Codex（小模型）"], ["gemini", "Gemini CLI (flash-lite)"], ["devin", "Devin CLI（小模型）"]], s.recall_agent || "off"), "用相关关键词扩展 <code>sd recall --smart</code> 的搜索范围。")}
          ${field("重启后恢复会话", opts("agent_resume", [["ask", "询问（在 AI 智能体上显示恢复按钮）"], ["auto", "自动恢复"], ["never", "从不"]], s.agent_resume || "ask"))}
        </div>
      </section>
      <section data-pane="updates" hidden>
        <div class="set-update"><div><b class="set-ver">shelldeck</b><div class="faint set-status">正在检查更新…</div></div>
          <div class="row"><button type="button" class="btn sm" data-a="check">立即检查</button><button type="button" class="btn sm primary" data-a="update" hidden>更新</button></div></div>
        <p class="faint set-how" hidden></p>
      </section>
      <section data-pane="security" hidden>
        <p class="faint" style="margin:0 0 12px">每个浏览器空闲 ${Math.round((auth.idle_timeout || 1800) / 60)} 分钟后会自动锁定。修改密码会使其他所有浏览器退出登录。</p>
        <div class="field-row">${field("当前密码", `<input type="password" name="current" autocomplete="current-password" />`)}<span></span></div>
        <div class="field-row">
          ${field("新密码（至少 8 个字符）", `<input type="password" name="password" autocomplete="new-password" />`)}
          ${field("确认新密码", `<input type="password" name="confirm" autocomplete="new-password" />`)}
        </div>
        <div class="row"><button type="button" class="btn sm" data-a="pw">修改密码</button></div>
      </section>
      <div class="error"></div>
      </div>
    </form>`,
    foot: `<button class="btn" data-close>关闭</button><button class="btn primary" data-a="save">保存</button>`,
  });
  const form = $("form", d.el);
  const showSection = (k) => {
    $$("[data-sec]", d.el).forEach((b) => b.classList.toggle("on", b.dataset.sec === k));
    $$("[data-pane]", d.el).forEach((p) => (p.hidden = p.dataset.pane !== k));
    $("[data-a=save]", d.el).hidden = k === "updates" || k === "security"; // those act through their own buttons
  };
  const checkUpdate = async (force) => {
    const st = $(".set-status", d.el);
    st.textContent = "正在检查更新…";
    try {
      const u = await api(`/api/update${force ? "?force=1" : ""}`);
      $(".set-ver", d.el).textContent = `shelldeck ${u.current}`;
      st.textContent = u.available ? `发现新版本 ${u.latest}。` : `已是最新版本（最新为 ${u.latest}）。`;
      $("[data-a=update]", d.el).hidden = !(u.available && u.how === "ota");
      const how = $(".set-how", d.el);
      how.hidden = !u.available || u.how === "ota";
      how.innerHTML =
        u.how === "manual"
          ? `此副本无法自行更新：请从 <a href="https://github.com/codejunction/shelldeck/releases/latest" target="_blank" rel="noopener">GitHub</a> 下载新版本。`
          : `通过 uv 安装：请运行 <code>uv tool upgrade shelldeck</code>，然后运行 <code>sd restart</code>。`;
      if (u.available && u.how === "ota" && !u.in_place) {
        how.hidden = false;
        how.textContent = "更新会重启 shelldeck；正在运行的终端将关闭。";
      }
    } catch {
      st.textContent = "无法检查更新（可能处于离线状态）。";
    }
  };
  const save = async (e) => {
    e?.preventDefault();
    const ok = await saveSettings({
      default_shell: form.default_shell.value,
      wsl_distro: form.wsl_distro.value,
      theme: form.theme.value,
      font_size: form.font_size.value,
      layout_mode: form.layout_mode.value,
      project_tint: form.project_tint.value,
      terminal_theme: form.terminal_theme.value,
      editor: form.editor.value,
      hw_accel: form.hw_accel.value,
      agent_resume: form.agent_resume.value,
      recall_agent: form.recall_agent.value,
      ask_agent: form.ask_agent.value,
      ask_model: form.ask_model.value.trim(),
      font_family: form.font_family.value,
    });
    if (ok) {
      d.close();
      toast({ title: "设置已保存" });
    }
  };
  form.onsubmit = save;
  // the model list follows the picked agent (installed agents only, from smart recall's pickers)
  const askModels = (choices) => {
    const a = choices.find((c) => c.agent === form.ask_agent.value) || (form.ask_agent.value === "auto" ? choices[0] : null);
    $("#ask-models", d.el).innerHTML = (a?.models || []).map((m) => `<option value="${esc(m)}"></option>`).join("");
  };
  api("/api/context/recall-agents")
    .then(({ agents }) => {
      askModels(agents);
      form.ask_agent.addEventListener("change", () => {
        form.ask_model.value = "";
        askModels(agents);
      });
    })
    .catch(() => {});
  checkUpdate(false);
  d.el.addEventListener("click", async (e) => {
    const sec = e.target.closest("[data-sec]")?.dataset.sec;
    if (sec) showSection(sec);
    const a = e.target.closest("[data-a]")?.dataset.a;
    if (a === "save") save(e);
    if (a === "check") checkUpdate(true);
    if (a === "update") {
      const btn = e.target.closest("[data-a]");
      btn.disabled = true;
      $(".set-status", d.el).textContent = "正在下载并安装…";
      try {
        const r = await api("/api/update", { method: "POST" });
        $(".set-status", d.el).textContent = `已安装 ${r.version}，正在重启…`;
      } catch (err) {
        btn.disabled = false;
        $(".set-status", d.el).textContent = err.message === "host_only" ? "只有运行 shelldeck 的电脑才能执行更新。" : `更新失败：${err.message}`;
      }
    }
    if (a === "pw") {
      try {
        const btn = e.target.closest("[data-a]");
        btn.disabled = true;
        btn.textContent = "正在修改…"; // password hashing takes about a second on purpose
        try {
          await api("/api/auth/password", { method: "PUT", body: { current: form.current.value, password: form.password.value, confirm: form.confirm.value } });
        } finally {
          btn.disabled = false;
          btn.textContent = "修改密码";
        }
        toast({ title: "密码已修改", body: "其他浏览器已退出登录。" });
        d.close();
      } catch (err) {
        $(".error", d.el).textContent = authError(err);
      }
    }
  });
  hydrateIcons(d.el);
  withEyes(d.el);
}
