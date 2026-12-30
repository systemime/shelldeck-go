// Scratchpad: quick markdown notes that belong to no project. Saves as you type.
import { $, api, confirmDialog, esc, fmtTime, icon, store, toast, toastError } from "./ui.js";
import { markdown } from "./md.js";

let notes = [];
let current = null; // note id
let preview = store.get("scratchPreview", false);
let timer = null;
let pending = null; // note with an unsaved edit

const title = (n) => n.body.split("\n").map((l) => l.replace(/^[#>\-*\s]+/, "").trim()).find(Boolean) || "空白笔记";

export async function renderScratch(el) {
  if (!el.dataset.wired) {
    el.dataset.wired = "1";
    el.innerHTML = `<div class="page-head"><div><h1>便签</h1><p>用 Markdown 随手记笔记。不隶属于任何项目；输入时自动保存。支持 Markdown TODO（- [ ] 内容），保存后会自动创建任务并分派给 Claude Code 终端。</p></div>
        <button class="btn primary" data-sp="new">${icon("plus")}新建笔记</button></div>
      <div class="sp-wrap">
        <div class="card sp-list" role="listbox" aria-label="笔记"></div>
        <div class="card sp-editor">
          <div class="sp-bar"><div class="seg" role="group" aria-label="视图"><button data-sp="write">编辑</button><button data-sp="preview">预览</button></div>
            <span class="sp-saved faint"></span>
            <button class="icon-btn sm danger" data-sp="delete" title="删除笔记" aria-label="删除笔记">${icon("trash")}</button></div>
          <textarea class="sp-text" spellcheck="true" placeholder="# 标题&#10;&#10;随便写点什么…" aria-label="笔记"></textarea>
          <div class="sp-preview md" tabindex="0"></div>
        </div>
      </div>`;
    el.addEventListener("click", (e) => onClick(e, el));
    $(".sp-text", el).addEventListener("input", () => {
      const n = notes.find((x) => x.id === current);
      if (!n) return;
      n.body = $(".sp-text", el).value;
      n.updated_at = new Date().toISOString();
      $(".sp-saved", el).textContent = "正在保存…";
      clearTimeout(timer);
      pending = n;
      timer = setTimeout(() => flush(el), 500);
      const row = el.querySelector(`.sp-item[data-id="${n.id}"] b`);
      if (row) row.textContent = title(n);
    });
  }
  try {
    notes = (await api("/api/scratch")).notes;
  } catch (e) {
    return toastError(e);
  }
  if (!notes.length) notes = [await api("/api/scratch", { method: "POST", body: { body: "" } })];
  if (!notes.some((n) => n.id === current)) current = notes[0].id;
  paint(el);
}

function flush(el) {
  clearTimeout(timer);
  if (pending) save(el, pending);
  pending = null;
}

async function save(el, n) {
  try {
    const res = await api(`/api/scratch/${n.id}`, { method: "PUT", body: { body: n.body } });
    $(".sp-saved", el).textContent = "已保存";
    if (res?.tasks_created > 0) {
      toast({ title: `已创建 ${res.tasks_created} 个任务`, body: "已自动分配到 Claude 终端", timeout: 2500 });
    }
  } catch (e) {
    $(".sp-saved", el).textContent = "未保存";
    toastError(e);
  }
}

function paint(el) {
  const n = notes.find((x) => x.id === current);
  $(".sp-list", el).innerHTML = notes
    .map((x) => `<button class="sp-item ${x.id === current ? "on" : ""}" data-id="${x.id}" role="option" aria-selected="${x.id === current}"><b>${esc(title(x))}</b><span class="faint">${esc(fmtTime(x.updated_at))}</span></button>`)
    .join("");
  const ta = $(".sp-text", el);
  if (ta.value !== n.body) ta.value = n.body;
  $(".sp-saved", el).textContent = "";
  el.querySelector(".sp-editor").dataset.view = preview ? "preview" : "write";
  for (const b of el.querySelectorAll('[data-sp="write"], [data-sp="preview"]')) b.classList.toggle("on", (b.dataset.sp === "preview") === preview);
  if (preview) $(".sp-preview", el).innerHTML = markdown(n.body) || '<p class="faint">这里还是空的。</p>';
}

async function onClick(e, el) {
  const item = e.target.closest(".sp-item")?.dataset.id;
  if (item) {
    flush(el);
    current = item;
    paint(el);
    if (!preview) $(".sp-text", el).focus();
    return;
  }
  const act = e.target.closest("[data-sp]")?.dataset.sp;
  if (act === "new") {
    flush(el);
    try {
      const n = await api("/api/scratch", { method: "POST", body: { body: "" } });
      notes.unshift(n);
      current = n.id;
      preview = false;
      paint(el);
      $(".sp-text", el).focus();
    } catch (err) {
      toastError(err);
    }
  } else if (act === "write" || act === "preview") {
    preview = act === "preview";
    store.set("scratchPreview", preview);
    paint(el);
    if (!preview) $(".sp-text", el).focus();
  } else if (act === "delete") {
    const n = notes.find((x) => x.id === current);
    if (n.body.trim() && !(await confirmDialog(`删除“${title(n)}”？`, { ok: "删除", danger: true }))) return;
    clearTimeout(timer);
    pending = null;
    await api(`/api/scratch/${n.id}`, { method: "DELETE" }).catch(toastError);
    current = null;
    renderScratch(el);
  }
}

/** A note changed outside this page (sd notes): reload unless you are mid-edit. */
export function scratchChanged() {
  const el = document.getElementById("view-scratch");
  if (el && !el.hidden && el.dataset.wired && !pending) renderScratch(el);
}
