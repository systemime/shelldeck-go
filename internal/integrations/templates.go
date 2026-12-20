package integrations

import "strings"

// PI_EXTENSION 是写入 Pi/OMP 的 TypeScript 扩展模板（逐字取自原版 integrations.py，
// 仅把 Python 格式占位符换成 Go 替换标记，并展开双大括号）。
const piExtensionTemplate = `// shelldeck-{agent}-extension v1
// Reports {agent}'s lifecycle to the shelldeck terminal it runs in (` + "`sd integration install {agent}`" + `).
// Event names follow herdr's {agent} extension. Outside a shelldeck terminal it does nothing.
export default function (pi) {
  const env = (globalThis.process && process.env) || {}
  const token = env.SHELLDECK_AGENT_REPORT_TOKEN
  if (!token) return
  const url = "http://127.0.0.1:" + (env.SHELLDECK_PORT || "5455") + "/api/agent-reports"
  let root = false
  let sessionId
  const sessionOf = (ctx) => {
    try { const id = ctx?.sessionManager?.getSessionId?.(); if (typeof id === "string" && id && !id.startsWith("-")) sessionId = id } catch {}
  }
  const send = (state, reason) => {
    try {
      const body = { source: "integration:{agent}", agent: "{agent}", state, blocked_reason: reason || null,
        ttl_ms: state === "working" ? 60000 : 120000 }
      if (sessionId) { body.agent_session_id = sessionId; body.resume_argv = {resume} }
      fetch(url, { method: "POST", headers: { "content-type": "application/json", "x-shelldeck-report-token": token },
        body: JSON.stringify(body), signal: AbortSignal.timeout(1500) }).catch(() => {})
    } catch {}
  }
  const start = (ctx) => { if ({gate}) { root = true; sessionOf(ctx) } return root }
  pi.on("session_start", (_e, ctx) => { if (start(ctx)) send(ctx?.isIdle?.() === false ? "working" : "idle") })
  pi.on("agent_start", (_e, ctx) => { if (root || start(ctx)) { sessionOf(ctx); send("working") } })
{extra}}
`

var piExtra = map[string]string{
	"pi": `  pi.on("agent_settled", (_e, ctx) => { if (root && ctx?.isIdle?.() === true) send("done") })
`,
	"omp": `  pi.on("session_switch", (_e, ctx) => { if (start(ctx)) send("idle") })
  pi.on("tool_approval_requested", (_e, ctx) => { if (root || start(ctx)) send("blocked", "approval") })
  pi.on("tool_approval_resolved", () => { if (root) send("working") })
  pi.on("tool_execution_start", (e) => { if (root && e?.toolName === "ask") send("blocked", "question") })
  pi.on("tool_execution_end", (e) => { if (root && e?.toolName === "ask") send("working") })
  pi.on("agent_end", (e) => { if (root && e?.willContinue !== true) send("done") })
`,
}

func piExtension(agent string) string {
	resume := `["omp", "--resume=" + sessionId]`
	gate := "ctx?.hasUI === true"
	if agent == "pi" {
		resume = `["pi", "--session", sessionId]`
		gate = `ctx?.mode === "tui"`
	}
	r := strings.NewReplacer(
		"{agent}", agent,
		"{resume}", resume,
		"{gate}", gate,
		"{extra}", piExtra[agent],
	)
	return r.Replace(piExtensionTemplate)
}

// opencodePluginTemplate 对应原版 OPENCODE_PLUGIN。
const opencodePluginTemplate = `// {marker} v{version}
// Reports {agent}'s lifecycle (working / needs approval / done) to the shelldeck terminal it runs in.
// Installed by ` + "`sd integration install {agent}`" + `; ` + "`sd integration uninstall {agent}`" + ` removes it.
// Outside a shelldeck terminal it does nothing, and nothing here changes what {agent} does.
export const ShelldeckPlugin = async () => {
  const env = (globalThis.process && process.env) || {}
  const token = env.SHELLDECK_AGENT_REPORT_TOKEN
  const url = "http://127.0.0.1:" + (env.SHELLDECK_PORT || "5455") + "/api/agent-reports"
  const send = (state, sessionID, reason) => {
    if (!token) return
    try {
      const body = { source: "integration:{agent}", agent: "{agent}", state, blocked_reason: reason || null,
        ttl_ms: state === "working" ? 60000 : 120000 }
      if (typeof sessionID === "string" && sessionID) {
        body.agent_session_id = sessionID
        body.resume_argv = ["{agent}", "--session", sessionID]
      }
      fetch(url, { method: "POST", headers: { "content-type": "application/json", "x-shelldeck-report-token": token },
        body: JSON.stringify(body), signal: AbortSignal.timeout(1500) }).catch(() => {})
    } catch {}
  }
  return {
    "chat.message": async (input) => { try { send("working", input.sessionID) } catch {} },
    "tool.execute.before": async (input) => { try { send("working", input.sessionID) } catch {} },
    event: async ({ event }) => {
      try {
        const id = (event.properties || {}).sessionID
        if (event.type === "session.created") send("idle", id)
        else if (event.type === "session.idle") send("done", id)
        else if (event.type === "session.error") send("idle", id)
        else if (event.type === "permission.asked") send("blocked", id, "approval")
        else if (event.type === "permission.replied") send("working", id)
      } catch {}
    },
  }
}
`

func opencodePlugin(agent string) string {
	marker := "shelldeck-" + agent + "-plugin"
	if agent == "opencode" {
		marker = "shelldeck-opencode-plugin"
	}
	return strings.NewReplacer(
		"{marker}", marker,
		"{version}", "1",
		"{agent}", agent,
	).Replace(opencodePluginTemplate)
}
