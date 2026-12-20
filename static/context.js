// Context page: what agents keep about a project (context.py, local context.db). Read-first: a "where things stand"
// summary, facts, decisions and recent activity in plain words; editing opens only when asked. Not polled.
import { $, api, esc, icon, loadingHTML, toast, toastError } from "./ui.js";
import { S, findSession, machineProjects, orderedProjects, showSession } from "./app.js";

let selected = null; // a shelldeck project's id, or the name of a project only the context store knows
let choices = []; // [{value, label}] for the project picker
let handoffs = []; // the selected project's hand-offs, newest first
let last = null; // the loaded context package
let editing = false; // the task/state form is open
let search = null; // {q, agent, model, results, expanded} while showing search results
let helpers = null; // installed agents and their models, for "widen the search with" (/api/context/recall-agents)
let pickedAgent = null; // the user's choice in the search box ("off" = plain keywords)
let pickedModel = "";

const TASK_STATUSES = [["TODO", "待办"], ["IN_PROGRESS", "进行中"], ["BLOCKED", "受阻"], ["DONE", "已完成"], ["CANCELLED", "已取消"]];
const STATUS_LABEL = Object.fromEntries(TASK_STATUSES);

export async function renderContext(el) {
  if (!el.dataset.wired) {
    el.dataset.wired = "1";
    el.addEventListener("click", (e) => onClick(e, el));
    el.addEventListener("submit", (e) => onSubmit(e, el));
    el.addEventListener("change", (e) => {
      if (e.target.matches("[data-recall-agent]")) {
        pickedAgent = e.target.value;
        pickedModel = "";
        $("[data-recall-model]", el)?.replaceWith(modelSelect());
        return;
      }
      if (e.target.matches("[data-recall-model]")) {
        pickedModel = e.target.value;
        return;
      }
      if (!e.target.matches("[data-ctx-project]")) return;
      selected = e.target.value;
      editing = false;
      search = null;
      renderContext(el);
    });
  }
  const known = await api("/api/context/projects").then((r) => r.projects).catch(() => []);
  if (!helpers) {
    const r = await api("/api/context/recall-agents").catch(() => ({ agents: [], default: "off" }));
    helpers = r.agents;
    const def = r.default === "auto" ? helpers[0]?.agent : r.default;
    pickedAgent = helpers.some((h) => h.agent === def) ? def : "off";
  }
  // the sidebar's machine and workspace; ids, because two workspaces can each have an "api"
  const mine = machineProjects().filter((p) => !p.remote_id);
  const taken = new Set(orderedProjects().map((p) => p.name));
  choices = [...mine.map((p) => ({ value: p.id, label: p.name })), ...(S.workspace ? [] : known.filter((p) => !taken.has(p.name)).map((p) => ({ value: p.name, label: p.name })))];
  if (!choices.some((c) => c.value === selected)) {
    const focused = findSession(S.focused)?.project?.id; // the terminal you were just in
    selected = (choices.find((c) => c.value === focused) || choices[0])?.value || null;
  }
  last = null;
  handoffs = [];
  if (selected) {
    [last, handoffs] = await Promise.all([
      api(`/api/context?project=${encodeURIComponent(selected)}`).catch(() => null),
      mine.some((p) => p.id === selected) ? api(`/api/handoffs?project_id=${selected}`).then((r) => r.handoffs).catch(() => []) : [],
    ]);
  }

  el.innerHTML = `${header()}
    ${!selected ? empty("还没有项目", "从侧边栏添加项目。Agent 工作时会逐步填充此页面。")
      : search ? results()
      : !last ? empty("还没有记录", `Agent 会用 <code>sd remember</code> 和 <code>sd task update</code> 添加记录，或者你也可以在下方添加一条事实。`)
      : body(last)}`;
}

const RELATION_LABEL = { "related-to": "与…相关", "depends-on": "依赖于", "uses-pattern": "复用其模式", "shares-database-with": "与其共享数据库" };

function header() {
  const related = last?.related_projects || [];
  return `<div class="cx-head">
      <div class="cx-title"><h1>上下文</h1>
        ${choices.length ? `<select class="cx-project" data-ctx-project aria-label="项目">${choices.map((c) => `<option value="${esc(c.value)}" ${c.value === selected ? "selected" : ""}>${esc(c.label)}</option>`).join("")}</select>` : ""}
        <button class="icon-btn" data-cx="refresh" title="刷新" aria-label="刷新">${icon("refresh")}</button></div>
      ${selected ? `<form class="cx-search" data-form="recall" role="search">
        ${icon("search")}<input name="q" value="${esc(search?.q || "")}" placeholder="搜索所有项目的已知内容…" aria-label="搜索上下文" />
        ${helpers?.length ? `<span class="cx-widen" title="所选 Agent 和模型会在搜索前联想相关词（每次新搜索消耗少量 token；有缓存）">
          <select data-recall-agent aria-label="借助以下 Agent 扩展搜索"><option value="off">精确匹配</option>${helpers.map((h) => `<option value="${h.agent}" ${h.agent === pickedAgent ? "selected" : ""}>+ ${esc(h.label)}</option>`).join("")}</select>
          ${modelSelect().outerHTML}</span>` : ""}
      </form>` : ""}
      ${related.length ? `<p class="cx-related faint">相关项目：${related.map((r) => `<b>${esc(r.name)}</b> <span>(${esc(RELATION_LABEL[r.relation] || r.relation.replace(/-/g, " "))})</span>`).join("、")}</p>` : ""}
    </div>`;
}

function empty(title, text) {
  return `<div class="card cx-empty"><h2>${title}</h2><p class="faint">${text}</p>
    <p class="faint small">Agent 对项目的记忆，方便下一个 Agent 接着上一个的进度继续。仅保存在本机。</p>
    <form data-form="remember" class="cx-add"><input name="text" placeholder="添加一条关于此项目的事实，按回车保存" aria-label="新事实" /></form></div>`;
}

function body(c) {
  return `<div class="cx-grid">
    <div class="cx-main">${standing(c)}${facts(c)}</div>
    <div class="card cx-side">${delegated()}${decisions(c)}${activity(c)}${relate(c)}</div>
  </div>`;
}

// ---------------------------------------------------------------- where things stand

function standing(c) {
  const t = c.task || {};
  const s = c.state || {};
  const g = c.git_state || {};
  if (editing) return editForm(t, s);
  const tests = s.tests ? `<span class="cx-pill ${/^failed/i.test(s.tests) ? "bad" : "good"}">${/^failed/i.test(s.tests) ? "测试失败" : "测试通过"}</span>` : "";
  const rows = [
    ["下一步", s.next_action],
    ["当前", s.step],
    ["测试", s.tests && s.tests.replace(/^(passed|failed):\s*/i, "")],
    ["最近错误", s.last_error],
  ].filter(([, v]) => v);
  return `<section class="card cx-standing" aria-label="当前进展">
    <div class="cx-standing-top">
      <div><span class="cx-label">正在处理</span>
        <h2>${t.title ? esc(t.title) : `<span class="faint">未设置任务</span>`}</h2></div>
      <div class="cx-chips">${t.status ? `<span class="cx-pill">${esc(STATUS_LABEL[t.status] || t.status)}</span>` : ""}${tests}
        <button class="btn sm" data-cx="edit">${icon("pencil")}编辑</button></div>
    </div>
    ${t.objective ? `<p class="cx-objective">${esc(t.objective)}</p>` : ""}
    ${rows.length ? `<dl class="cx-rows">${rows.map(([k, v]) => `<dt>${k}</dt><dd>${esc(v)}</dd>`).join("")}</dl>` : `<p class="faint">尚未记录进展。</p>`}
    <p class="cx-meta faint">${g.branch ? `${esc(g.branch)} · ${g.dirty ? `${g.changed.length} 个文件有改动` : "工作区干净"}` : "不是 Git 仓库"}${s.updated_at ? ` · 更新于 ${ago(s.updated_at)}${s.agent ? `，由 ${esc(s.agent)}` : ""}` : ""}</p>
  </section>`;
}

function editForm(t, s) {
  const f = (name, label, value, hint = "") => `<label class="field"><span>${label}</span><input name="${name}" value="${esc(value || "")}" placeholder="${esc(hint)}" /></label>`;
  return `<form class="card cx-standing" data-form="state" aria-label="编辑当前进展">
    <h2>当前进展</h2>
    ${f("task", "正在处理", t.title, "例如：添加登录功能")}
    <div class="field-row">
      <label class="field"><span>状态</span><select name="status">${TASK_STATUSES.map(([v, l]) => `<option value="${v}" ${v === (t.status || "IN_PROGRESS") ? "selected" : ""}>${l}</option>`).join("")}</select></label>
      ${f("next_action", "下一步", s.next_action, "下一个 Agent 应优先做的事")}
    </div>
    ${f("step", "正在做", s.step)}
    <label class="field"><span>目标</span><textarea name="objective" rows="2">${esc(t.objective || "")}</textarea></label>
    <details class="cx-more-fields"><summary class="faint">计划、测试与错误</summary>
      <label class="field"><span>计划</span><textarea name="plan" rows="3">${esc(t.plan || "")}</textarea></label>
      ${f("tests", "测试", s.tests, "例如：passed: pytest -q")}
      ${f("last_error", "最近错误", s.last_error)}
    </details>
    <div class="row"><button class="btn primary">保存</button><button type="button" class="btn" data-cx="cancel">取消</button></div>
  </form>`;
}

// ---------------------------------------------------------------- facts & decisions

function facts(c) {
  const badge = { STALE: ["warn", "可能已过时"], VERIFIED: ["good", "已核实"], REVIEWED: ["good", "已复核"] };
  const items = c.memory.map((k) => {
    const b = badge[k.status];
    const src = k.sources.length ? `<span class="faint"> · ${k.sources.map((x) => esc(x.file_path)).join(", ")}</span>` : "";
    const verify = ["VERIFIED", "REVIEWED"].includes(k.status) ? "" : `<button class="icon-btn sm" data-verify="${k.id}" title="${k.status === "STALE" ? "仍然有效" : "标记为已核实"}" aria-label="标记为已核实">${icon("eye")}</button>`;
    return `<li class="cx-item">
      <div class="cx-text">${b ? `<span class="cx-tag ${b[0]}">${b[1]}</span> ` : ""}${esc(k.content)}${src}</div>
      <div class="cx-actions">${verify}<button class="icon-btn sm" data-invalidate="${k.id}" title="已不再成立" aria-label="移除">${icon("trash")}</button></div>
    </li>`;
  }).join("");
  return `<section class="card cx-section" aria-label="事实">
    ${adder("事实", c.memory.length, "remember", "text", "添加一条关于此项目的事实，按回车")}
    ${items ? `<ul class="cx-list">${items}</ul>` : `<p class="faint">还没有事实。Agent 会记录所学到的内容；你也可以添加。</p>`}
  </section>`;
}

function decisions(c) {
  const items = c.decisions.map((d) => `<li class="cx-item"><div class="cx-text"><b>${esc(d.title)}</b>${d.reason ? `<br><span class="faint">${esc(d.reason)}</span>` : ""}</div>
    <span class="faint small">${esc(d.created_at.slice(0, 10))}</span></li>`).join("");
  return `<section class="cx-section" aria-label="决策">
    ${adder("决策", c.decisions.length, "decide", "title", "已确定的决定，按回车")}
    ${items ? `<ul class="cx-list">${items}</ul>` : `<p class="faint">已敲定的决定记在这里，以免重复讨论。</p>`}
  </section>`;
}

/** A section heading with its count and an Add that opens the one field (the page re-renders shut after saving). */
function adder(title, count, form, field, hint) {
  return `<details class="cx-adder"><summary><h2>${title} <span class="faint">${count || ""}</span></h2><span class="cx-plus">${icon("plus")}添加</span></summary>
    <form data-form="${form}" class="cx-add"><input name="${field}" placeholder="${esc(hint)}" aria-label="${esc(hint)}" /></form></details>`;
}

// ---------------------------------------------------------------- hand-offs

/** Work handed between agents in this project: everything still open, then the latest results. */
function delegated() {
  const open = handoffs.filter((h) => h.status === "open");
  if (!open.length) return "";
  const items = open.map((h) => `<li class="cx-item ${findSession(h.to_sid) ? "cx-link" : ""}" ${findSession(h.to_sid) ? `data-open-sid="${esc(h.to_sid)}" title="打开 ${esc(h.to_nick || "")} 的终端"` : ""}>
      <div class="cx-text">${esc(h.from_nick || "你")} → <b>${esc(h.to_nick || "")}</b><br><span class="faint">${esc(clip(h.task, 110))}</span></div>
      <span class="faint small">${ago(h.updated_at)}</span></li>`).join("");
  return `<section class="cx-section" aria-label="进行中的交接">
    <h2>进行中 <span class="faint">${open.length}</span></h2>
    <ul class="cx-list">${items}</ul>
  </section>`;
}

const clip = (s, n = 160) => (s.length > n ? `${s.slice(0, n)}…` : s);

// ---------------------------------------------------------------- activity in plain words

function describe(e) {
  let p = {};
  try {
    p = JSON.parse(e.payload || "{}");
  } catch {}
  const who = e.agent ? cap(e.agent) : "有人";
  switch (e.type) {
    case "SESSION_START": return [`${who} 开始运行`, ""];
    case "SESSION_STOP": return [`${who} 已结束`, ""];
    case "TEST_RESULT": return [p.ok ? "测试通过" : "测试失败", p.command, p.ok ? "good" : "bad"];
    case "ERROR": return ["命令执行失败", p.command, "bad"];
    case "COMMAND": return ["运行了命令", p.command];
    case "FILE_EDIT": return ["编辑了文件", p.file];
    case "FILE_CREATE": return ["创建了文件", p.file];
    case "NOTE": case "DISCOVERY": return ["添加了事实", ""];
    case "DECISION": return ["记录了决策", ""];
    case "TASK_START": return ["开始任务", ""];
    case "TASK_COMPLETE": return ["完成任务", "", "good"];
    case "TASK_UPDATE": return ["更新了进度", ""];
    case "HANDOFF": return [`${p.from || "某人"} 将任务交接给 ${p.to || "某个 Agent"}`, p.text];
    case "HANDOFF_DONE": return [`${p.to || "某个 Agent"} 的交接：${{ done: "已完成", failed: "失败", cancelled: "已取消", exited: "终端已关闭" }[p.status] || p.status || "已关闭"}`, p.text, p.status === "done" ? "good" : "bad"];
    default: return [cap(e.type.toLowerCase().replace(/_/g, " ")), ""];
  }
}

function activity(c) {
  if (!c.recent_events.length) return "";
  const items = c.recent_events.slice(0, 6).map((e) => {
    const [what, detail, tone] = describe(e);
    return `<li class="cx-event ${tone || ""}"><span class="cx-dot" aria-hidden="true"></span><div><span>${esc(what)}</span>${detail ? `<code>${esc(detail)}</code>` : ""}</div><time class="faint">${ago(e.timestamp)}</time></li>`;
  }).join("");
  return `<section class="cx-section" aria-label="最近活动"><h2>最近活动</h2><ul class="cx-events">${items}</ul></section>`;
}

function relate(c) {
  const others = orderedProjects().map((p) => p.name).filter((n) => n !== c.project.name);
  if (!others.length) return "";
  return `<details class="cx-section cx-relate"><summary><h2>关联其他项目</h2></summary>
    <p class="faint">关联项目在搜索中排名更靠前，这里的 Agent 会优先找到它们的知识。</p>
    <form data-form="relate" class="cx-add">
      <select name="target" aria-label="项目">${others.map((n) => `<option>${esc(n)}</option>`).join("")}</select>
      <select name="relation" aria-label="关联方式">${[["related-to", "与…相关"], ["depends-on", "依赖于"], ["uses-pattern", "复用其模式"], ["shares-database-with", "与其共享数据库"]].map(([v, l]) => `<option value="${v}">${l}</option>`).join("")}</select>
      <button class="btn sm">关联</button></form></details>`;
}

// ---------------------------------------------------------------- search

function results() {
  const s = search;
  const also = s.expanded?.length ? `<p class="faint small">同时搜索了 ${s.expanded.map(esc).join("、")}（由 ${esc(s.agent)} ${esc(s.model || "")} 联想）</p>`
    : s.agent ? `<p class="faint small">${esc(s.agent)} 没有联想出额外词语（或未能运行）；已按输入的原词匹配。</p>` : "";
  const items = s.results.map((r) => `<li class="cx-item"><div class="cx-text">
      <span class="cx-tag">${esc(r.project || "")}</span> <b>${esc(r.title)}</b>${r.status === "STALE" ? ` <span class="cx-tag warn">可能已过时</span>` : ""}
      ${r.snippet !== r.title ? `<br><span>${esc(r.snippet)}</span>` : ""}
      ${r.sources.length ? `<br><span class="faint small">来源：${r.sources.map(esc).join(", ")}</span>` : ""}</div></li>`).join("");
  return `<section class="card cx-section">
    <div class="cx-results-head"><h2>“${esc(s.q)}” 的 ${s.results.length} 条结果</h2><button class="btn sm" data-cx="back">返回</button></div>
    ${also}
    ${items ? `<ul class="cx-list">${items}</ul><p class="faint small">来自其他项目的条目仅供参考：请核实来源后调整使用，不要直接照搬。</p>` : `<p class="faint">未找到结果。换个关键词，或让 Agent 扩展搜索。</p>`}
  </section>`;
}

// ---------------------------------------------------------------- events

async function onClick(e, el) {
  const act = e.target.closest("[data-cx]")?.dataset.cx;
  if (act === "edit" || act === "cancel") {
    editing = act === "edit";
    return renderContext(el);
  }
  if (act === "back") {
    search = null;
    return renderContext(el);
  }
  if (act === "refresh") return renderContext(el);
  const sid = e.target.closest("[data-open-sid]")?.dataset.openSid;
  if (sid) return showSession(sid);
  const id = e.target.closest("[data-verify]")?.dataset.verify || e.target.closest("[data-invalidate]")?.dataset.invalidate;
  if (!id) return;
  const invalid = !!e.target.closest("[data-invalidate]");
  const status = invalid ? "INVALIDATED" : last?.memory.find((k) => k.id === id)?.status === "STALE" ? "REVIEWED" : "VERIFIED";
  try {
    await api(`/api/context/knowledge/${id}/status`, { method: "POST", body: { status } });
    if (invalid) toast({ title: "已从事实中移除" });
    renderContext(el);
  } catch (err) {
    toastError(err);
  }
}

async function onSubmit(e, el) {
  const form = e.target.closest("form[data-form]");
  if (!form) return;
  e.preventDefault();
  const f = Object.fromEntries(new FormData(form).entries());
  const where = { project: selected };
  try {
    if (form.dataset.form === "recall") {
      if (!f.q.trim()) {
        search = null;
        return renderContext(el);
      }
      const params = new URLSearchParams({ q: f.q, project: selected || "", agent: pickedAgent || "off" });
      if (pickedAgent !== "off" && pickedModel) params.set("model", pickedModel);
      form.nextElementSibling?.classList.contains("loading-row") || form.insertAdjacentHTML("afterend", loadingHTML(pickedAgent !== "off" ? "正在搜索（由 Agent 扩展查询）…" : "正在搜索…"));
      const r = await api(`/api/context/recall?${params}`);
      search = { q: f.q, ...r };
      return renderContext(el);
    }
    if (form.dataset.form === "state") {
      await api("/api/context/state", { method: "POST", body: { ...where, ...f } });
      editing = false;
    }
    if (form.dataset.form === "remember") {
      if (!f.text.trim()) return;
      await api("/api/context/memory", { method: "POST", body: { ...where, text: f.text } });
    }
    if (form.dataset.form === "decide") {
      if (!f.title.trim()) return;
      await api("/api/context/decisions", { method: "POST", body: { ...where, title: f.title } });
    }
    if (form.dataset.form === "relate") await api("/api/context/relationships", { method: "POST", body: { ...where, target: f.target, relation: f.relation } });
    toast({ title: "已保存" });
    await renderContext(el);
    const again = $(`form[data-form="${form.dataset.form}"] input`, el);
    again?.closest("details")?.setAttribute("open", "");
    again?.focus();
  } catch (err) {
    toastError(err);
  }
}

// ---------------------------------------------------------------- helpers

/** Models of the agent picked in the search box; its cheapest first (the default). Hidden for exact-word search. */
function modelSelect() {
  const sel = document.createElement("select");
  sel.dataset.recallModel = "";
  sel.setAttribute("aria-label", "模型");
  const h = helpers?.find((x) => x.agent === pickedAgent);
  sel.hidden = !h;
  sel.innerHTML = (h?.models || []).map((m) => `<option value="${esc(m)}" ${m === (pickedModel || h.default) ? "selected" : ""}>${esc(m)}${m === h.default ? "（最便宜）" : ""}</option>`).join("");
  return sel;
}

const cap = (s) => s.charAt(0).toUpperCase() + s.slice(1);

function ago(iso) {
  const s = Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  if (!Number.isFinite(s)) return "";
  if (s < 60) return "刚刚";
  if (s < 3600) return `${Math.floor(s / 60)} 分钟前`;
  if (s < 86400) return `${Math.floor(s / 3600)} 小时前`;
  return `${Math.floor(s / 86400)} 天前`;
}
