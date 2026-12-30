// Task panel: Claude Code tasks, grouped by terminal, with a per-task timeline.
import { S, projectColor, showSession } from "./app.js";
import { $, api, confirmDialog, dialog, esc, fmtTime, hydrateIcons, icon, toast, toastError } from "./ui.js";

const STATUSES = [
  ["working", "进行中"],
  ["waiting", "等你操作"],
  ["done", "已完成"],
];

const KIND_LABELS = {
  goal: "任务目标",
  prompt: "用户跟进",
  plan: "计划",
  tool: "工具",
  waiting: "等待",
  subagent: "子代理",
  done: "完成",
  compact: "上下文压缩",
  manual: "手动",
  branch: "分支",
  dispatch: "分派",
};

const ORIGIN_LABELS = {
  note: "来自便签",
  subtask: "子任务",
  fork: "分叉",
  rollback: "回滚",
  manual: "手动",
  plan: "计划",
};

let rootEl = null;
let tasks = [];
let summary = { working: 0, waiting: 0, done: 0, total: 0, sessions: 0 };
let selectedId = null;
let selectedTask = null;
let timeline = [];
let children = [];
let parentId = null;
let busy = false;
let again = false;

function statusWord(s) {
  return STATUSES.find(([k]) => k === s)?.[1] || s || "";
}

export async function renderTaskboard(el) {
  rootEl = el;
  if (!el.dataset.wired) {
    el.dataset.wired = "1";
    el.addEventListener("click", (e) => onClick(e, el));
  }
  if (busy) {
    again = true;
    return;
  }
  busy = true;
  try {
    const res = await api("/api/taskboard");
    tasks = res.tasks || [];
    summary = res.summary || {};
    if (selectedId) {
      const exists = tasks.some((t) => t.id === selectedId) || !tasks.length;
      if (exists) {
        try {
          const d = await api(`/api/taskboard/${encodeURIComponent(selectedId)}`);
          selectedTask = d.task;
          timeline = d.timeline || [];
          children = d.children || [];
          if (selectedTask?.parent_task_id) parentId = selectedTask.parent_task_id;
          if (!selectedTask) {
            selectedId = null;
            timeline = [];
            children = [];
            parentId = null;
          }
        } catch {
          // task may have been deleted
          selectedId = null;
          selectedTask = null;
          timeline = [];
          children = [];
          parentId = null;
        }
      } else {
        selectedId = null;
        selectedTask = null;
        timeline = [];
        children = [];
        parentId = null;
      }
    }
  } catch (e) {
    busy = false;
    return toastError(e);
  }
  busy = false;
  draw(el);
  if (again) {
    again = false;
    refreshTaskboard();
  }
}

export async function refreshTaskboard() {
  const el = rootEl || document.querySelector("#view-taskboard");
  if (!el || el.hidden || S.view !== "taskboard") return;
  await renderTaskboard(el);
}

function draw(el) {
  const groups = groupTasks(tasks);
  const stats = [
    ["working", "进行中", summary.working ?? tasks.filter((t) => t.status === "working").length],
    ["waiting", "等你操作", summary.waiting ?? tasks.filter((t) => t.status === "waiting").length],
    ["done", "已完成", summary.done ?? tasks.filter((t) => t.status === "done").length],
    ["sessions", "会话数", summary.sessions ?? groups.length],
  ];
  const groupHTML = groups
    .map(([sid, list]) => {
      const g = groupInfo(sid, list);
      const cols = STATUSES.map(([key, label]) => {
        const items = list.filter((t) => t.status === key);
        return `<div class="tb-col" data-status="${key}">
          <div class="tb-col-head"><span>${label}</span><span class="count">${items.length}</span></div>
          <div class="tb-col-body">${items.map(cardHTML).join("") || `<div class="tb-col-empty faint">无</div>`}</div>
        </div>`;
      }).join("");
      return `<section class="card tb-group" data-session="${esc(sid)}">
        <div class="tb-group-head">
          <div class="tb-group-title">
            <span class="proj-dot" style="background:${g.color}"></span>
            <b>${esc(g.terminal)}</b>
            ${g.project ? `<span class="faint">· ${esc(g.project)}</span>` : ""}
            ${g.alive ? "" : `<span class="faint">· 终端已关闭</span>`}
          </div>
          <div class="row">
            ${g.alive ? `<button class="btn sm" data-tb-open="${esc(sid)}">${icon("terminal")}打开终端</button>` : ""}
          </div>
        </div>
        <div class="tb-cols">${cols}</div>
      </section>`;
    })
    .join("");

  el.innerHTML = `<div class="page-head tb-head">
      <div><h1>任务面板</h1><p>自动从 Claude Code 钩子生成任务目标与时间线；按 Claude 终端分组。</p></div>
      <div class="row"><button class="btn" data-tb-refresh>${icon("refresh")}刷新</button></div>
    </div>
    <div class="tb-summary">
      ${stats.map(([k, label, n]) => `<div class="tb-sum" data-status="${k}"><span class="tb-sum-n">${n ?? 0}</span><span class="faint">${label}</span></div>`).join("")}
    </div>
    ${tasks.length ? `<div class="tb-wrap">${groupHTML ? `<div class="tb-main">${groupHTML}</div>` : ""}<aside class="tb-side">${timelineHTML()}</aside></div>` : `<div class="card tb-empty">暂无 Claude 任务。在 Claude Code 终端里提交任务后会自动出现。</div>`}`;
  hydrateIcons(el);
}

function groupTasks(list) {
  const map = new Map();
  for (const t of list) {
    const key = t.session_id || "";
    if (!map.has(key)) map.set(key, []);
    map.get(key).push(t);
  }
  const groups = [...map.entries()];
  groups.sort((a, b) => latest(b[1]).localeCompare(latest(a[1])));
  for (const [, items] of groups) items.sort((a, b) => (b.updated_at || "").localeCompare(a.updated_at || ""));
  return groups;
}

function latest(list) {
  let max = "";
  for (const t of list) {
    const v = t.last_node_at || t.updated_at || t.created_at || "";
    if (v > max) max = v;
  }
  return max;
}

function groupInfo(sid, list) {
  const first = list[0] || {};
  const s = S.projects.flatMap((p) => p.sessions.map((x) => ({ ...x, project: p }))).find((x) => x.id === sid);
  const project = first.project_name || s?.project?.name || "";
  const terminal = first.session_nick || first.session_name || s?.nick || s?.name || sid || "未知终端";
  const alive = first.alive ?? !!s;
  return { terminal, project, alive, color: s ? projectColor(s.project) : "var(--faint)" };
}

function cardHTML(t) {
  const origin = t.origin && t.origin !== "hook" ? `<span class="tb-origin" data-origin="${esc(t.origin)}">${esc(ORIGIN_LABELS[t.origin] || t.origin)}</span>` : "";
  const kids = t.child_count > 0 ? `<span class="tb-kid-count">${esc(t.child_count)} 子任务</span>` : "";
  return `<button type="button" class="tb-card ${t.id === selectedId ? "on" : ""}" data-tb-task="${esc(t.id)}">
    <div class="tb-card-title">${t.parent_task_id ? `<span class="tb-sub-mark" title="子任务">↳</span>` : ""}${esc(t.title || "未命名任务")}</div>
    ${origin || kids ? `<div class="tb-card-tags">${origin}${kids}</div>` : ""}
    ${t.current_activity ? `<div class="tb-activity"><span class="tb-act-label">当前</span>${esc(t.current_activity)}</div>` : ""}
    ${t.note ? `<div class="tb-note">${esc(t.note)}</div>` : ""}
    <div class="tb-meta">
      <span>${icon("layers")}${esc(t.node_count ?? 0)} 节点</span>
      <span>${esc(fmtTime(t.updated_at))}</span>
    </div>
  </button>`;
}

function timelineHTML() {
  if (!selectedId || !selectedTask) {
    return `<div class="card tb-tl tb-tl-empty"><p class="faint">点击左侧卡片查看时间线。</p></div>`;
  }
  const t = selectedTask;
  const nodes = [...timeline].sort((a, b) => {
    const ka = a.created_at || "";
    const kb = b.created_at || "";
    return ka === kb ? String(a.id || "").localeCompare(String(b.id || "")) : ka.localeCompare(kb);
  });
  const counts = { subagent: 0, goal: 0, manual: 0 };
  for (const n of nodes) if (n.kind in counts) counts[n.kind]++;
  const nodeHTML = nodes.length
    ? nodes
        .map((n, i) => {
          const isLatest = i === nodes.length - 1;
          return `<div class="tb-node ${isLatest ? "latest" : ""}">
            <div class="tb-node-top">
              <span class="tb-kind" data-kind="${esc(n.kind)}">${esc(KIND_LABELS[n.kind] || n.kind || "事件")}</span>
              <span class="faint">${esc(fmtTime(n.created_at))}</span>
              <span class="tb-node-status" data-s="${esc(n.status || "info")}">${esc(nodeStatusWord(n.status))}</span>
            </div>
            ${n.title ? `<div class="tb-node-title">${esc(n.title)}</div>` : ""}
            ${n.detail ? `<div class="tb-node-detail">${esc(n.detail)}</div>` : ""}
            ${n.subagent_id ? `<div class="faint mono tb-node-sub">${esc(n.subagent_id)}</div>` : ""}
            <div class="tb-node-actions">
              <button type="button" class="btn sm" data-tb-fork="${esc(n.id)}">分叉</button>
              <button type="button" class="btn sm" data-tb-rollback="${esc(n.id)}">回滚到此</button>
            </div>
          </div>`;
        })
        .join("")
    : `<div class="faint">还没有节点。</div>`;

  return `<div class="card tb-tl">
    <div class="tb-tl-head">
      <div class="tb-tl-title">
        <span class="proj-dot" style="background:var(--accent)"></span>
        <b>${esc(t.title || "未命名任务")}</b>
      </div>
      <div class="row tb-tl-actions">
        ${t.parent_task_id || parentId ? `<button class="btn sm" data-tb-back="${esc(t.parent_task_id || parentId)}">${icon("up")}返回父任务</button>` : ""}
        <button class="btn sm" data-tb-edit="${esc(t.id)}">${icon("pencil")}编辑</button>
        <button class="btn sm danger" data-tb-del="${esc(t.id)}">${icon("trash")}删除</button>
      </div>
    </div>
    ${t.goal ? `<div class="tb-goal"><span class="faint">目标</span> ${esc(t.goal)}</div>` : ""}
    ${t.origin && t.origin !== "hook" || t.forked_from_task_id ? `<div class="tb-source-row">
      ${t.origin && t.origin !== "hook" ? `<span class="tb-origin" data-origin="${esc(t.origin)}">${esc(ORIGIN_LABELS[t.origin] || t.origin)}</span>` : ""}
      ${t.forked_from_task_id ? `<span class="faint tb-fork-hint">分叉自分支任务 ${esc(t.forked_from_task_id)}</span>` : ""}
    </div>` : ""}
    <div class="tb-status-switch" role="group" aria-label="任务状态">
      ${STATUSES.map(([k, label]) => `<button class="btn sm ${t.status === k ? "primary" : ""}" data-tb-status="${k}" data-id="${esc(t.id)}" aria-pressed="${t.status === k}">${label}</button>`).join("")}
    </div>
    <div class="tb-tl-meta faint">
      <span>${nodes.length} 节点</span>
      <span>S 子代理 ${counts.subagent}</span>
      <span>G 目标 ${counts.goal}</span>
      <span>M 手动 ${counts.manual}</span>
      ${t.agent ? `<span>${esc(t.agent)}</span>` : ""}
    </div>
    ${children.length ? `<div class="tb-children">
      <div class="tb-children-head"><span class="faint">子任务</span><span class="faint">${children.length}</span></div>
      ${children
        .map(
          (c) => `<button type="button" class="tb-child ${c.id === selectedId ? "on" : ""}" data-tb-task="${esc(c.id)}">
            <span class="tb-child-title">${esc(c.title || "未命名任务")}</span>
            <span class="tb-child-meta faint">
              <span class="tb-child-status" data-s="${esc(c.status)}">${esc(statusWord(c.status))}</span>
              <span>${esc(c.node_count ?? 0)} 节点</span>
              ${c.current_activity ? `<span class="tb-child-act">${esc(c.current_activity)}</span>` : ""}
            </span>
          </button>`,
        )
        .join("")}
    </div>` : ""}
    <div class="tb-nodes">${nodeHTML}</div>
  </div>`;
}

function nodeStatusWord(s) {
  return { running: "进行中", ok: "成功", failed: "失败", info: "信息" }[s] || s || "";
}

async function onClick(e, el) {
  if (e.target.closest("[data-tb-refresh]")) {
    try {
      await renderTaskboard(el);
    } catch (err) {
      toastError(err);
    }
    return;
  }
  const open = e.target.closest("[data-tb-open]")?.dataset.tbOpen;
  if (open) return showSession(open);
  const forkNode = e.target.closest("[data-tb-fork]")?.dataset.tbFork;
  if (forkNode) {
    if (!selectedId) return;
    try {
      const res = await api(`/api/taskboard/${encodeURIComponent(selectedId)}/fork`, { method: "POST", body: { node_id: forkNode } });
      if (res?.task?.id) selectedId = res.task.id;
      selectedTask = res?.task || null;
      timeline = res?.timeline || [];
      toast({ title: "已创建分支任务" });
      return renderTaskboard(el);
    } catch (err) {
      return toastError(err);
    }
  }
  const rollbackNode = e.target.closest("[data-tb-rollback]")?.dataset.tbRollback;
  if (rollbackNode) {
    if (!selectedId) return;
    if (!(await confirmDialog("回滚到该节点？会创建新分支任务并把当前任务标记为已完成。", { ok: "回滚", danger: true }))) return;
    try {
      const res = await api(`/api/taskboard/${encodeURIComponent(selectedId)}/rollback`, { method: "POST", body: { node_id: rollbackNode } });
      if (res?.task?.id) selectedId = res.task.id;
      selectedTask = res?.task || null;
      timeline = res?.timeline || [];
      toast({ title: "已回滚" });
      return renderTaskboard(el);
    } catch (err) {
      return toastError(err);
    }
  }
  const back = e.target.closest("[data-tb-back]")?.dataset.tbBack;
  if (back) {
    selectedId = back;
    selectedTask = null;
    timeline = [];
    children = [];
    parentId = null;
    return renderTaskboard(el);
  }
  const cardEl = e.target.closest("[data-tb-task]");
  const card = cardEl?.dataset.tbTask;
  if (card) {
    parentId = cardEl.classList.contains("tb-child") ? selectedId : tasks.find((t) => t.id === card)?.parent_task_id || null;
    selectedId = card;
    selectedTask = null;
    timeline = [];
    children = [];
    return renderTaskboard(el);
  }
  const status = e.target.closest("[data-tb-status]");
  if (status) {
    const id = status.dataset.id || selectedId;
    if (!id) return;
    try {
      await api(`/api/taskboard/${encodeURIComponent(id)}`, { method: "PATCH", body: { status: status.dataset.tbStatus } });
      toast({ title: "状态已更新" });
      return renderTaskboard(el);
    } catch (err) {
      return toastError(err);
    }
  }
  const del = e.target.closest("[data-tb-del]")?.dataset.tbDel;
  if (del) {
    const t = tasks.find((x) => x.id === del) || selectedTask;
    if (await confirmDialog(`删除任务“${t?.title || del}”？时间线也会一并删除。`, { ok: "删除", danger: true })) {
      try {
        await api(`/api/taskboard/${encodeURIComponent(del)}`, { method: "DELETE" });
        selectedId = null;
        selectedTask = null;
        timeline = [];
        children = [];
        parentId = null;
        toast({ title: "已删除" });
        return renderTaskboard(el);
      } catch (err) {
        return toastError(err);
      }
    }
    return;
  }
  const edit = e.target.closest("[data-tb-edit]")?.dataset.tbEdit;
  if (edit) return editDialog(el, tasks.find((x) => x.id === edit) || selectedTask);
}

function editDialog(el, task) {
  if (!task) return;
  const d = dialog({
    title: "编辑任务",
    body: `<form>
      <label class="field"><span>标题</span><input type="text" name="title" value="${esc(task.title || "")}" autofocus /></label>
      <label class="field"><span>备注</span><textarea name="note">${esc(task.note || "")}</textarea></label>
      <div class="error"></div>
    </form>`,
    foot: `<button class="btn" data-close>取消</button><button class="btn primary" data-tb-save>保存</button>`,
  });
  const form = $("form", d.el);
  const save = async (e) => {
    e?.preventDefault();
    try {
      await api(`/api/taskboard/${encodeURIComponent(task.id)}`, { method: "PATCH", body: { title: form.title.value.trim(), note: form.note.value } });
      d.close();
      toast({ title: "已保存" });
      renderTaskboard(el);
    } catch (err) {
      $(".error", d.el).textContent = err.message;
    }
  };
  form.onsubmit = save;
  $("[data-tb-save]", d.el).onclick = save;
}
