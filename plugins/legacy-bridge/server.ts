/**
 * Polywire Track 2 UDS `legacy-bridge` server (Bun).
 *
 * Lifecycle: `on-demand` (0 MB RAM when idle; spawned lazily by Polywire's ProcessSupervisor
 * on first request matching any Wave 2-4 legacy protocol and auto-reaped after `idleTtlSeconds`).
 *
 * Forwarding modes:
 *  1. Direct legacy copilot-api upstream (`POLYWIRE_LEGACY_COPILOT_API_URL`, e.g. http://127.0.0.1:4142):
 *     Forwards normalized wire payloads directly to an existing copilot-api instance.
 *  2. Direct HTTP passthrough when connection.baseUrl is configured for standard HTTP protocols.
 */

import { existsSync, unlinkSync } from "node:fs"
import manifestSpec from "./plugin.json"

const socketPath = process.env.POLYWIRE_PLUGIN_SOCKET
const token = process.env.POLYWIRE_PLUGIN_TOKEN ?? ""
const legacyUpstream = (process.env.POLYWIRE_LEGACY_COPILOT_API_URL ?? "").replace(/\/+$/, "")

if (!socketPath) {
  console.error("POLYWIRE_PLUGIN_SOCKET is required")
  process.exit(2)
}

if (existsSync(socketPath)) {
  try {
    unlinkSync(socketPath)
  } catch {
    // ignore stale socket removal error
  }
}

function checkToken(req: Request): Response | null {
  if (token && req.headers.get("x-polywire-plugin-token") !== token) {
    return new Response("unauthorized", { status: 401 })
  }
  return null
}

function resolveTargetUrl(endpoint: string, baseUrl: string, modelId: string, stream: boolean): string {
  const base = baseUrl.replace(/\/+$/, "")
  switch (endpoint) {
    case "messages":
      return base.endsWith("/v1") ? `${base}/messages` : `${base}/v1/messages`
    case "responses":
      return base.endsWith("/v1") ? `${base}/responses` : `${base}/v1/responses`
    case "gemini": {
      const action = stream ? "streamGenerateContent?alt=sse" : "generateContent"
      const root = base.endsWith("/v1beta") ? base : `${base}/v1beta`
      return `${root}/models/${encodeURIComponent(modelId)}:${action}`
    }
    default:
      return base.endsWith("/v1") ? `${base}/chat/completions` : `${base}/v1/chat/completions`
  }
}

const server = Bun.serve({
  unix: socketPath,
  async fetch(req) {
    const authErr = checkToken(req)
    if (authErr) return authErr

    const url = new URL(req.url)
    if (req.method === "GET" && url.pathname === "/v1/health") {
      return new Response("OK", { status: 200 })
    }
    if (req.method === "GET" && url.pathname === "/v1/manifest") {
      return Response.json({
        manifest: manifestSpec.manifest,
        endpoints: manifestSpec.endpoints,
        traits: {},
      })
    }
    if (req.method === "POST" && url.pathname === "/v1/invoke") {
      const payload = (await req.json()) as {
        endpoint: string
        upstreamModelId: string
        stream: boolean
        body: unknown
        forwardedHeaders?: Record<string, string>
        connection?: { baseUrl?: string; headers?: Record<string, string> }
        credential?: { value?: string; authMode?: string; headerName?: string }
      }

      const targetBase = legacyUpstream || payload.connection?.baseUrl || ""
      if (!targetBase) {
        return Response.json(
          {
            error: {
              type: "bridge_not_configured",
              message:
                "Set POLYWIRE_LEGACY_COPILOT_API_URL or connection.baseUrl to route legacy Wave 2-4 protocols via legacy-bridge",
            },
          },
          { status: 503 },
        )
      }

      const targetUrl = resolveTargetUrl(
        payload.endpoint,
        targetBase,
        payload.upstreamModelId,
        payload.stream,
      )

      const headers = new Headers({ "Content-Type": "application/json" })
      if (payload.connection?.headers) {
        for (const [k, v] of Object.entries(payload.connection.headers)) {
          headers.set(k, v)
        }
      }
      if (!legacyUpstream && payload.credential?.value) {
        if (payload.credential.authMode === "header") {
          headers.set(payload.credential.headerName || "x-api-key", payload.credential.value)
        } else {
          headers.set("Authorization", `Bearer ${payload.credential.value}`)
        }
      }
      if (payload.endpoint === "messages" && !headers.has("anthropic-version")) {
        headers.set("anthropic-version", "2023-06-01")
      }

      const upstreamResp = await fetch(targetUrl, {
        method: "POST",
        headers,
        body: JSON.stringify(payload.body),
      })

      const respHeaders = new Headers()
      const ct = upstreamResp.headers.get("content-type")
      if (ct) respHeaders.set("content-type", ct)
      return new Response(upstreamResp.body, {
        status: upstreamResp.status,
        headers: respHeaders,
      })
    }
    if (req.method === "POST" && url.pathname === "/v1/auth/refresh") {
      return new Response(null, { status: 204 })
    }
    if (req.method === "POST" && url.pathname === "/v1/catalog/discover") {
      return Response.json({ models: [] })
    }
    if (req.method === "POST" && url.pathname === "/v1/quota/fetch") {
      return new Response(null, { status: 204 })
    }
    return new Response("not found", { status: 404 })
  },
})

function shutdown() {
  server.stop(true)
  try {
    unlinkSync(socketPath!)
  } catch {
    // ignore
  }
  process.exit(0)
}

process.on("SIGINT", shutdown)
process.on("SIGTERM", shutdown)
