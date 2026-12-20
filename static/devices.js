// Devices page: every signed-in browser, which one is in use, and revoke.
import { pendingHtml, sharePending } from "./share.js";
import { api, bus, confirmDialog, esc, icon, toast, toastError } from "./ui.js";

function ago(ts) {
  const s = Math.max(0, Date.now() / 1000 - ts);
  if (s < 60) return "刚刚";
  if (s < 3600) return `${Math.floor(s / 60)} 分钟前`;
  if (s < 86400) return `${Math.floor(s / 3600)} 小时前`;
  return new Date(ts * 1000).toLocaleDateString();
}

/** "Edge on Windows" from a user agent; good enough to tell your own devices apart. */
export function deviceName(ua) {
  if (/CFNetwork|Darwin/.test(ua) && !/Mozilla/.test(ua)) return "iOS 应用"; // native fetch, before login
  const browser = /Edg\//.test(ua) ? "Edge" : /OPR\//.test(ua) ? "Opera" : /Firefox\//.test(ua) ? "Firefox"
    : /Chrome\//.test(ua) ? "Chrome" : /Safari\//.test(ua) ? "Safari" : "浏览器";
  const os = /iPhone|iPad/.test(ua) ? "iOS" : /Android/.test(ua) ? "Android" : /Windows/.test(ua) ? "Windows"
    : /Mac OS X/.test(ua) ? "macOS" : /Linux/.test(ua) ? "Linux" : "";
  return os ? `${browser}（${os}）` : browser;
}

function viaLabel(via) {
  if (via.startsWith("share:")) return `分享 <span class="faint">${esc(via.slice(6))}</span>`;
  return via === "network" ? "网络" : "本机";
}

export async function renderDevices(el) {
  if (!el.dataset.wired) {
    el.dataset.wired = "1";
    el.innerHTML = `<div class="page-head">
        <div><h1>设备</h1><p>已登录 shelldeck 的浏览器。同一时间只有一台设备在用；在另一台登录会使其成为当前设备，其余设备进入空闲，直到重新登录。停止分享会使其设备退出登录。</p></div>
        <button class="btn" data-dev="others">${icon("power")}退出其他设备</button>
      </div>
      <p class="dev-summary muted"></p>
      <div class="dev-pending" hidden><h3 class="share-h">等待批准</h3><div class="card share-pending"></div></div>
      <div class="card mon-table dev-table"><table><thead><tr><th>设备</th><th>来源</th><th>登录时间</th><th>最后活动</th><th></th></tr></thead><tbody class="dev-logins"></tbody></table></div>
      <h3 class="share-h">受信任设备</h3>
      <p class="muted small">通过分享渠道访问 shelldeck、无需链接或你审批的 iPhone 应用。它们仍需要密码。如有不认识的设备，请撤销。</p>
      <div class="card mon-table dev-table"><table><thead><tr><th>设备</th><th>受信任起始</th><th>最后出现</th><th></th></tr></thead><tbody class="dev-trusted"></tbody></table></div>`;
    el.addEventListener("click", (e) => onClick(e, el));
    bus.addEventListener("share", () => !el.hidden && renderPending(el));
    bus.addEventListener("trusted", () => !el.hidden && renderDevices(el));
  }
  let data;
  try {
    data = await api("/api/devices");
  } catch (e) {
    return toastError(e);
  }
  pendingFallback = data.pending || [];
  renderPending(el);
  const n = data.devices.length;
  el.querySelector(".dev-summary").textContent =
    `${n} 台已登录 · ${data.devices.filter((d) => d.active).length} 台在使用` + (data.share ? ` · 正在通过 ${data.share} 分享` : "");
  el.querySelector("[data-dev=others]").disabled = n < 2;
  const trusted = (await api("/api/trusted").catch(() => ({ devices: [] }))).devices;
  el.querySelector(".dev-trusted").innerHTML = trusted.length
    ? trusted.map((d) => `<tr>
        <td><div class="dev-name">${esc(d.name)}</div><div class="hist-meta faint">${esc(d.id)}</div></td>
        <td class="nowrap faint">${esc(ago(d.created_at))}</td>
        <td class="nowrap faint">${d.last_seen ? esc(ago(d.last_seen)) : "尚未"}</td>
        <td class="nowrap"><button class="btn sm" data-dev="untrust" data-id="${esc(d.id)}">撤销</button></td>
      </tr>`).join("")
    : `<tr><td colspan="4" class="faint">无</td></tr>`;
  el.querySelector(".dev-logins").innerHTML = data.devices
    .map(
      (d) => `<tr>
        <td><div class="dev-name">${d.kind === "remote" ? "iPhone 应用（远程）" : esc(deviceName(d.agent))}${d.current ? ' <span class="exit ok">此设备</span>' : ""}</div>
          <div class="hist-meta">${d.active ? '<span class="dev-dot on"></span>使用中' : '<span class="dev-dot"></span>空闲'}${d.sockets ? ` · ${d.sockets} 个连接` : ""}</div></td>
        <td>${viaLabel(d.via)}<div class="hist-meta">${esc(d.ip)}</div></td>
        <td class="nowrap faint">${esc(ago(d.created_at))}</td>
        <td class="nowrap faint">${esc(ago(d.last_seen))}</td>
        <td class="nowrap"><button class="btn sm" data-dev="revoke" data-id="${esc(d.id)}" data-me="${d.current ? 1 : ""}">${d.current ? "退出登录" : "撤销"}</button></td>
      </tr>`,
    )
    .join("");
}

let pendingFallback = []; // /api/devices `pending`, for browsers that get no share state

/** Share devices waiting for the host to allow them; Allow/Deny are handled in share.js. */
function renderPending(el) {
  const list = sharePending() ?? pendingFallback;
  el.querySelector(".dev-pending").hidden = !list.length;
  el.querySelector(".share-pending").innerHTML = pendingHtml(list);
}

async function onClick(e, el) {
  const b = e.target.closest("[data-dev]");
  if (!b) return;
  if (b.dataset.dev === "untrust") {
    if (!(await confirmDialog("撤销此受信任设备？它需要重新扫码并经过你的批准才能回来。", { ok: "撤销", danger: true }))) return;
    try {
      await api(`/api/trusted/${encodeURIComponent(b.dataset.id)}`, { method: "DELETE" });
      toast("已撤销受信任设备");
    } catch (err) {
      return toastError(err);
    }
    return renderDevices(el);
  }
  const me = b.dataset.me === "1";
  const others = b.dataset.dev === "others";
  const what = others ? "退出所有其他设备？" : me ? "退出此设备？" : "撤销此设备？";
  if (!(await confirmDialog(`${what} 它需要重新输入密码才能回来。`, { ok: "退出登录", danger: true }))) return;
  try {
    const r = await api(`/api/devices/${others ? "others" : encodeURIComponent(b.dataset.id)}`, { method: "DELETE" });
    if (me) return location.reload();
    toast(`已退出 ${r.revoked} 台设备`);
  } catch (err) {
    return toastError(err);
  }
  renderDevices(el);
}
