// Remote systems page: saved SSH hosts (a terminal that runs ssh) and RDP desktops (mstsc / xfreerdp on the host).
import { S, orderedProjects, refreshProjects, setMachine, showSession } from "./app.js";
import { $, api, confirmDialog, dialog, esc, icon, toast, toastError } from "./ui.js";

let data = { remotes: [], clients: {} };

export async function renderRemotes(el) {
  if (!el.dataset.wired) {
    el.dataset.wired = "1";
    el.addEventListener("click", (e) => onClick(e, el));
  }
  try {
    data = await api("/api/remotes");
  } catch (e) {
    return toastError(e);
  }
  const c = data.clients || {};
  const warn = [
    !c.ssh ? "PATH 中未找到 ssh（Windows：设置 › 系统 › 可选功能 › OpenSSH 客户端）。" : "",
    !c.rdp ? "未找到 RDP 客户端（Windows 自带 mstsc；Linux 请安装 xfreerdp 或 Remmina）。" : "",
  ].filter(Boolean);
  const rows = data.remotes.length
    ? data.remotes
        .map((r) => {
          const target = `${r.user ? `${esc(r.user)}@` : ""}${esc(r.host)}${r.port && r.port !== (r.kind === "rdp" ? 3389 : 22) ? `:${r.port}` : ""}`;
          return `<tr data-id="${r.id}">
            <td><b>${esc(r.name)}</b></td>
            <td><span class="remote-kind ${r.kind}">${r.kind === "rdp" ? "桌面（RDP）" : "终端（SSH）"}</span></td>
            <td class="mono">${target}${r.identity ? `<br><span class="faint">密钥 ${esc(r.identity)}</span>` : ""}</td>
            <td>${r.kind === "ssh" ? `${S.projects.filter((x) => x.remote_id === r.id).length} 个项目` : '<span class="faint">—</span>'}</td>
            <td class="faint">${r.last_used_at ? new Date(r.last_used_at).toLocaleString() : "从未"}</td>
            <td class="row-btns">
              <button class="btn sm primary" data-connect="${r.id}">${icon(r.kind === "rdp" ? "external" : "terminal")}连接</button>
              <button class="icon-btn sm" data-edit="${r.id}" title="编辑" aria-label="编辑 ${esc(r.name)}">${icon("pencil")}</button>
              <button class="icon-btn sm danger" data-del="${r.id}" title="删除" aria-label="删除 ${esc(r.name)}">${icon("trash")}</button>
            </td></tr>`;
        })
        .join("")
    : `<tr><td colspan="6" class="faint empty-row">还没有远程系统。添加一台 Linux 服务器（SSH）或一台 Windows 机器（RDP）。</td></tr>`;
  el.innerHTML = `<div class="page-head"><div><h1>远程系统</h1>
      <p>SSH 主机会以 shelldeck 终端打开（退出 ssh 即可回到本地 shell）。RDP 会在本机打开桌面客户端。密码从不保存：ssh 会在终端中询问（密钥和 ssh-agent 可用），RDP 客户端会在其窗口中询问。</p></div>
      <button class="btn primary" data-add>${icon("plus")}添加远程系统</button></div>
    ${warn.map((w) => `<p class="faint">${esc(w)}</p>`).join("")}
    <div class="card mon-table"><table>
      <thead><tr><th>名称</th><th>类型</th><th>地址</th><th>项目</th><th>最后使用</th><th></th></tr></thead>
      <tbody>${rows}</tbody></table></div>`;
}

async function onClick(e, el) {
  if (e.target.closest("[data-add]")) return editDialog(null, { onSaved: () => renderRemotes(el) });
  const edit = e.target.closest("[data-edit]")?.dataset.edit;
  if (edit) return editDialog(data.remotes.find((r) => r.id === edit), { onSaved: () => renderRemotes(el) });
  const del = e.target.closest("[data-del]")?.dataset.del;
  if (del) {
    const r = data.remotes.find((x) => x.id === del);
    if (!(await confirmDialog(`删除 ${r?.name || "此远程系统"}？`, { ok: "删除", danger: true }))) return;
    try {
      await api(`/api/remotes/${del}`, { method: "DELETE" });
    } catch (err) {
      toastError(err);
    }
    return renderRemotes(el);
  }
  const id = e.target.closest("[data-connect]")?.dataset.connect;
  if (id) return connect(id, el);
}

/** SSH: a new terminal that runs ssh; RDP: the desktop client on the host. */
export async function connect(id, el) {
  const focused = S.focused && S.projects.find((p) => p.sessions.some((s) => s.id === S.focused));
  try {
    const r = await api(`/api/remotes/${id}/connect`, { method: "POST", body: { project_id: focused?.id || orderedProjects()[0]?.id || "" } });
    if (r.kind === "rdp") return toast({ title: "正在打开远程桌面", body: r.command });
    await refreshProjects();
    setMachine(id); // the sidebar follows to that machine
    const term = await showSession(r.session.id);
    term?.focus();
  } catch (err) {
    const code = String(err.message || err);
    if (code.includes("host_only")) return toast({ title: "远程桌面只能在主机上打开", body: "请在运行 shelldeck 的机器上的浏览器中连接。", kind: "warn" });
    if (code.includes("project_required")) return toast({ title: "请先添加项目", body: "SSH 终端需要在项目中打开。", kind: "warn" });
    toastError(err);
  } finally {
    if (el) renderRemotes(el);
  }
}

/** Sidebar machine picker's *Add machine…*: an SSH machine, tested before it is saved. */
export function addMachineDialog(onSaved) {
  editDialog(null, { sshOnly: true, onSaved });
}

function editDialog(r, { sshOnly = false, onSaved = () => {} } = {}) {
  const kind = r?.kind || "ssh";
  const d = dialog({
    title: r ? `编辑 ${r.name}` : sshOnly ? "添加机器" : "添加远程系统",
    body: `<form class="remote-form">
      ${sshOnly ? `<p class="muted" style="margin:0">一台通过 SSH 访问的 Linux 机器。它的项目和终端会在侧边栏中单独列出。Windows 机器：请在「管理机器」中以 RDP 桌面添加。</p>` : ""}
      <div class="seg" role="radiogroup" aria-label="类型" ${sshOnly ? "hidden" : ""}>
        <button type="button" role="radio" data-kind="ssh">Linux / SSH 终端</button>
        <button type="button" role="radio" data-kind="rdp">Windows / RDP 桌面</button>
      </div>
      <label class="field"><span>主机或 IP</span><input name="host" required value="${esc(r?.host || "")}" placeholder="server.example.com" autocomplete="off" spellcheck="false" /></label>
      <label class="field"><span>用户 <small class="faint">（如 jdoe，或像 CORP\\jdoe、jdoe@corp.com 这样的 LDAP/NTID 账号）</small></span><input name="user" value="${esc(r?.user || "")}" autocomplete="off" spellcheck="false" /></label>
      <label class="field"><span>端口</span><input name="port" type="number" min="1" max="65535" value="${r?.port || ""}" placeholder="22" /></label>
      <label class="field ssh-only"><span>密码 <small class="faint">（仅用于测试连接；不会保存）</small></span><input name="password" type="password" autocomplete="off" /></label>
      <label class="field ssh-only"><span>密钥文件 <small class="faint">（可选：留空则使用密码登录）</small></span><input name="identity" value="${esc(r?.identity || "")}" autocomplete="off" spellcheck="false" /></label>
      <input type="hidden" name="project_id" value="${esc(r?.project_id || "")}" />
      <label class="field"><span>名称 <small class="faint">（可选，显示在机器列表中）</small></span><input name="name" value="${esc(r?.name || "")}" autocomplete="off" /></label>
      <p class="faint small ssh-only" style="margin:0">密码不会保存：未指定密钥文件时，每次连接 ssh 都会在终端中询问密码。</p>
      <div class="remote-test ssh-only" data-test-out role="status" hidden></div>
      <div class="error" data-err></div>
    </form>`,
    foot: `<button class="btn ssh-only" data-test>测试连接</button><span style="flex:1"></span><button class="btn" data-close>取消</button><button class="btn primary" data-save>${r ? "保存" : sshOnly ? "添加机器" : "添加"}</button>`,
  });
  const form = $("form", d.el);
  let k = kind;
  const setKind = (v) => {
    k = v;
    for (const b of d.el.querySelectorAll("[data-kind]")) b.classList.toggle("on", b.dataset.kind === v), b.setAttribute("aria-checked", String(b.dataset.kind === v));
    for (const f of d.el.querySelectorAll(".ssh-only")) f.hidden = v !== "ssh" || (f.matches("[data-test-out]") && !f.textContent);
    form.port.placeholder = v === "rdp" ? "3389" : "22";
  };
  setKind(kind);
  d.el.addEventListener("click", (e) => {
    const v = e.target.closest("[data-kind]")?.dataset.kind;
    if (v) setKind(v);
  });
  const fields = () => ({ kind: k, host: form.host.value, user: form.user.value, port: form.port.value || null, identity: form.identity.value, project_id: form.project_id.value, name: form.name.value });
  $("[data-test]", d.el).onclick = async (e) => {
    const out = $("[data-test-out]", d.el);
    const btn = e.currentTarget;
    $("[data-err]", d.el).textContent = "";
    out.hidden = false;
    out.className = "remote-test ssh-only";
    out.textContent = "正在测试…";
    btn.disabled = true;
    try {
      const t = await api("/api/remotes/test", { method: "POST", body: { ...fields(), password: form.password.value } });
      out.classList.add(t.ok ? (t.step === "done" ? "ok" : "warn") : "bad");
      out.textContent = t.message;
    } catch (err) {
      out.classList.add("bad");
      out.textContent = String(err.message || err).replaceAll("_", " ");
    } finally {
      btn.disabled = false;
    }
  };
  for (const f of d.el.querySelectorAll(".ssh-only")) f.hidden = k !== "ssh" || (f.matches("[data-test-out]") && !f.textContent);
  const save = async (e) => {
    e?.preventDefault();
    try {
      const saved = await api(r ? `/api/remotes/${r.id}` : "/api/remotes", { method: r ? "PUT" : "POST", body: fields() });
      d.close();
      onSaved(saved);
    } catch (err) {
      $("[data-err]", d.el).textContent = String(err.message || err).replaceAll("_", " ");
    }
  };
  form.addEventListener("submit", save);
  $("[data-save]", d.el).onclick = save;
}
