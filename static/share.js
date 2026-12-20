// Share: the server's cloudflared tunnel for other devices (the iPhone app), its one-use link + QR,
// and allowing the devices that open it. Starting and stopping is host-only; any browser not on
// the tunnel can allow or deny.
import { deviceName } from "./devices.js";
import { chime, settingsDialog } from "./views.js";
import { $, api, bus, confirmDialog, dialog, esc, icon, toast, toastError } from "./ui.js";

let state = null; // ShareState from GET /api/share or the alarm socket
let host = false; // GET /api/share answered: this browser may start and stop sharing
let busy = false; // POST /api/share in flight; the tunnel can take 30s
let hint = ""; // the server's cloudflared install hint
let dlg = null;
let tick = 0;
const asks = new Map(); // pending device id -> its sticky toast

/** Devices waiting for approval, or null before any share state arrived. */
export const sharePending = () => state?.pending ?? null;
export const canShare = () => host;

export async function initShare() {
  try {
    const s = await api("/api/share");
    host = true;
    setShareState(s);
  } catch {
    /* 403 host_only: a LAN or tunnel browser, no share controls */
  }
}

export function setShareState(s) {
  state = s;
  const on = s.sharing || s.starting;
  $("#share-btn").hidden = !host || on;
  $("#share-pill").hidden = !host || !on;
  $("#share-pill span:last-child").textContent = s.sharing ? "分享中" : "正在启动…";
  syncAsks();
  if (dlg) render();
  bus.dispatchEvent(new Event("share"));
}

/** One sticky toast per newly pending device; it closes once the device is no longer pending. */
function syncAsks() {
  const list = state.pending || [];
  const ids = new Set(list.map((p) => p.id));
  for (const [id, t] of asks) {
    if (ids.has(id)) continue;
    t.close();
    asks.delete(id);
  }
  const fresh = list.filter((p) => !asks.has(p.id));
  for (const p of fresh) {
    asks.set(
      p.id,
      toast({
        title: p.code ? `有设备请求连接 · 验证码 ${p.code}` : "有设备请求连接",
        body: `${deviceName(p.agent)} · ${p.ip}${p.code ? " · 仅当你的设备显示此验证码时才允许" : ""}`,
        kind: "alarm",
        timeout: 0,
        actions: [
          { label: "允许", onClick: () => decide(p.id, true) },
          { label: "拒绝", onClick: () => decide(p.id, false) },
        ],
      }),
    );
  }
  if (fresh.length) chime();
}

async function decide(id, allow) {
  try {
    await api("/api/share/decide", { method: "POST", body: { id, allow } });
  } catch (e) {
    if (e.message !== "not_found") toastError(e); // not_found: answered elsewhere or expired
  }
}

/** Rows with Allow/Deny, for the dialog and the Devices view. */
export function pendingHtml(list) {
  return list
    .map(
      (p) => `<div class="share-dev">
        <div class="share-dev-name"><b>${esc(deviceName(p.agent))}</b>${p.code ? ` <span class="share-code">${esc(p.code)}</span>` : ""}<div class="faint small">${esc(p.ip)} · ${esc(new Date(p.at * 1000).toLocaleTimeString())}${p.code ? " · 设备显示此验证码时才允许" : ""}</div></div>
        <button class="btn sm primary" data-decide="allow" data-id="${esc(p.id)}">允许</button>
        <button class="btn sm" data-decide="deny" data-id="${esc(p.id)}">拒绝</button>
      </div>`,
    )
    .join("");
}

document.addEventListener("click", (e) => {
  const b = e.target.closest("[data-decide]");
  if (!b) return;
  b.disabled = true;
  decide(b.dataset.id, b.dataset.decide === "allow");
});

export function shareDialog() {
  if (dlg) return;
  dlg = dialog({
    title: "分享",
    cls: "share-dialog",
    onClose: () => {
      dlg = null;
      clearInterval(tick);
    },
  });
  dlg.el.addEventListener("click", onClick);
  dlg.el.addEventListener("change", (e) => {
    if (e.target.dataset.share === "terms") $("[data-share=start]", dlg.el).disabled = !e.target.checked || state?.strong_password === false || state?.cloudflared === false;
  });
  tick = setInterval(countdown, 1000);
  render();
  api("/api/share").then(setShareState, () => {}); // fresh password/cloudflared checks
}

function render() {
  const s = state || {};
  const body = $(".dialog-body", dlg.el);
  if (busy || s.starting) {
    body.innerHTML = `<div class="share-wait"><span class="spinner"></span><p>正在启动隧道…</p><p class="faint small">Cloudflare 最多可能需要 30 秒。</p></div>`;
  } else if (!s.sharing) {
    const win = /Windows/.test(navigator.userAgent);
    body.innerHTML = `<p class="muted share-intro">开启一个临时的 Cloudflare 隧道，让另一台设备（例如你的手机）访问本机。每台设备扫描一次性链接后需经你在此允许；它仍然需要密码。</p>
      ${s.strong_password === false ? `<div class="share-hint">分享需要至少 12 个字符的密码。<button class="btn sm" data-share="settings">${icon("settings")}打开设置</button></div>` : ""}
      ${s.cloudflared === false ? `<div class="share-hint">未安装 cloudflared。请先安装，然后重试：<code>${esc(hint || (win ? "winget install Cloudflare.cloudflared" : "请参阅 developers.cloudflare.com 的 cloudflared 下载页面"))}</code></div>` : ""}
      ${
        s.terms_accepted === false
          ? `<div class="share-terms"><h3 class="share-h">分享条款</h3><ul>${(s.terms || []).map((t) => `<li>${esc(t)}</li>`).join("")}</ul>
        <label class="check"><input type="checkbox" data-share="terms" /> 我已阅读并接受这些条款，并自行承担分享风险</label></div>`
          : ""
      }
      <div class="row end"><button class="btn primary" data-share="start" ${s.strong_password === false || s.cloudflared === false || s.terms_accepted === false ? "disabled" : ""}>${icon("share")}开始分享</button></div>`;
  } else {
    const l = s.link;
    body.innerHTML = `<p class="faint small share-url">隧道 <a href="${esc(s.url)}" target="_blank" rel="noopener">${esc((s.url || "").replace(/^https:\/\//, ""))}</a></p>
      ${
        l
          ? `<div class="share-qr" role="img" aria-label="分享链接的二维码">${l.qr_svg}</div>
        <div class="share-link"><input type="text" readonly value="${esc(l.url)}" aria-label="分享链接" /><button class="btn sm" data-share="copy">${icon("clipboard")}复制</button></div>
        <p class="faint small share-note">在另一台设备上扫描或打开它。仅限一次，将在 <b data-left></b> 后过期。</p>`
          : `<div class="share-hint">链接已被使用或已过期。请为另一台设备生成新链接。</div>`
      }
      ${s.pending?.length ? `<h3 class="share-h">等待批准</h3><div class="share-pending">${pendingHtml(s.pending)}</div>` : ""}
      <div class="row end share-actions"><button class="btn danger" data-share="stop">${icon("power")}停止分享</button><button class="btn primary" data-share="link">${icon("refresh")}新链接</button></div>`;
    countdown();
  }
}

function countdown() {
  const el = dlg && $("[data-left]", dlg.el);
  if (!el) return;
  const left = Math.max(0, Math.round(state.link.expires_at - Date.now() / 1000));
  el.textContent = `${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}`;
}

async function onClick(e) {
  const act = e.target.closest("[data-share]")?.dataset.share;
  if (act === "settings") {
    dlg.close();
    settingsDialog();
  } else if (act === "copy") {
    const input = $(".share-link input", dlg.el);
    input.select();
    try {
      await navigator.clipboard.writeText(input.value);
      toast({ title: "链接已复制" });
    } catch {
      /* selected; Ctrl+C works */
    }
  } else if (act === "start") {
    const terms = $("[data-share=terms]", dlg.el);
    busy = true;
    render();
    try {
      if (terms?.checked) setShareState(await api("/api/share/terms", { method: "POST", body: { accept: true } }));
      setShareState(await api("/api/share", { method: "POST", body: {} }));
    } catch (err) {
      if (err.message === "weak_password") state = { ...state, strong_password: false };
      else if (err.message === "no_cloudflared") {
        hint = err.data?.hint || "";
        state = { ...state, cloudflared: false };
      } else if (err.message === "tunnel_timeout") toast({ title: "隧道未能建立", body: "Cloudflare 响应超过 30 秒。请重试。", kind: "error" });
      else toastError(err);
    }
    busy = false;
    if (dlg) render();
  } else if (act === "link") {
    try {
      setShareState(await api("/api/share/link", { method: "POST", body: {} }));
    } catch (err) {
      toastError(err);
    }
  } else if (act === "stop") {
    if (!(await confirmDialog("停止分享？通过隧道连接的设备将被退出登录。", { ok: "停止分享", danger: true }))) return;
    try {
      await api("/api/share", { method: "DELETE" });
      setShareState(await api("/api/share"));
    } catch (err) {
      toastError(err);
    }
  }
}
