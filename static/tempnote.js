// 侧边栏临时 Markdown 笔记：仅保存在当前页面内存中，不写入 localStorage 或服务器，刷新即清空。
// 展开状态同样不持久化；输入时实时渲染 Markdown 预览（复用 md.js 的安全渲染器）。
import { $, hydrateIcons } from "./ui.js";
import { markdown } from "./md.js";

let open = false;
let text = "";

export function initTempNote() {
  const sec = $("#temp-note");
  if (!sec) return;
  const toggle = sec.querySelector("[data-temp-toggle]");
  const clear = sec.querySelector("[data-temp-clear]");
  const input = sec.querySelector("#temp-note-input");
  const preview = sec.querySelector(".temp-preview");
  hydrateIcons(sec);

  const render = () => {
    preview.innerHTML = text.trim() ? markdown(text) : '<p class="faint">在此输入 Markdown，预览会实时显示…</p>';
  };
  const sync = () => {
    sec.classList.toggle("open", open);
    toggle.setAttribute("aria-expanded", String(open));
  };

  toggle.addEventListener("click", () => {
    open = !open;
    sync();
    if (open) {
      input.focus();
      render();
    }
  });
  clear.addEventListener("click", (e) => {
    e.stopPropagation();
    text = "";
    input.value = "";
    render();
    input.focus();
  });
  input.addEventListener("input", () => {
    text = input.value;
    render();
  });
  // 禁止浏览器自动恢复文本框内容（避免刷新后残留）
  input.setAttribute("autocomplete", "off");
  sync();
  render();
}
