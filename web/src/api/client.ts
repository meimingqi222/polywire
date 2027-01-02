import type {
  AgentSnippet,
  AgentStatusInfo,
  ApplyAgentResponse,
  AuthFlowSession,
  LocalAccountCandidate,
  MetaResponse,
  MigrationReport,
  ModelStats,
  PluginManifest,
  ProviderConnection,
  QueueStats,
  RefreshQuotaResponse,
  RequestLogEntry,
  GatewayAuthStatus,
  LogConfig,
  UpdateCheckResponse,
  RoutingConfig,
  RoutingGroup,
  SpeedStats,
  StatsBucket,
  StatsOverview,
  SupervisedStatus,
  UserRecord,
} from "./types"

const ADMIN_KEY_STORAGE = "polywire_admin_key"

export function getStoredAdminKey(): string {
  try {
    return localStorage.getItem(ADMIN_KEY_STORAGE) ?? ""
  } catch {
    return ""
  }
}

export function setStoredAdminKey(key: string): void {
  try {
    if (key) {
      localStorage.setItem(ADMIN_KEY_STORAGE, key)
    } else {
      localStorage.removeItem(ADMIN_KEY_STORAGE)
    }
  } catch {
    // ignore storage quota / private mode
  }
}

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers)
  if (!headers.has("Content-Type") && init?.body) {
    headers.set("Content-Type", "application/json")
  }
  const key = getStoredAdminKey()
  if (key) {
    headers.set("Authorization", `Bearer ${key}`)
  }
  const res = await fetch(path, { ...init, headers })
  if (res.status === 204) {
    return undefined as T
  }
  const text = await res.text()
  let parsed: unknown = undefined
  if (text) {
    try {
      parsed = JSON.parse(text)
    } catch {
      parsed = text
    }
  }
  if (!res.ok) {
    const errObj = parsed as { error?: { message?: string } } | undefined
    throw new ApiError(res.status, errObj?.error?.message || text || `HTTP ${res.status}`)
  }
  return parsed as T
}

export const api = {
  getMeta: () => request<MetaResponse>("/api/v1/meta"),
  listPlugins: () => request<{ plugins: PluginManifest[] }>("/api/v1/plugins"),
  pluginsStatus: () => request<{ external: SupervisedStatus[] }>("/api/v1/plugins/status"),
  reloadPlugins: () =>
    request<{ loaded: string[]; unloaded: string[]; errors?: string[] }>(
      "/api/v1/plugins/reload",
      { method: "POST" },
    ),

  listConnections: () => request<{ connections: ProviderConnection[] }>("/api/v1/connections"),
  getConnection: (id: string) =>
    request<ProviderConnection>(`/api/v1/connections/${encodeURIComponent(id)}`),
  upsertConnection: (conn: Partial<ProviderConnection>) =>
    request<ProviderConnection>("/api/v1/connections", {
      method: "POST",
      body: JSON.stringify(conn),
    }),
  patchConnection: (id: string, patch: Partial<ProviderConnection>) =>
    request<ProviderConnection>(`/api/v1/connections/${encodeURIComponent(id)}`, {
      method: "PATCH",
      body: JSON.stringify(patch),
    }),
  deleteConnection: (id: string) =>
    request<void>(`/api/v1/connections/${encodeURIComponent(id)}`, { method: "DELETE" }),
  discoverModels: (id: string) =>
    request<{ count: number }>(`/api/v1/connections/${encodeURIComponent(id)}/discover-models`, {
      method: "POST",
    }),
  testConnection: (id: string) =>
    request<{ ok: boolean; latencyMs: number; error?: string; modelCount?: number }>(
      `/api/v1/connections/${encodeURIComponent(id)}/test`,
      { method: "POST" },
    ),
  refreshQuota: (id: string) =>
    request<RefreshQuotaResponse>(`/api/v1/connections/${encodeURIComponent(id)}/refresh-quota`, {
      method: "POST",
    }),

  startAuthFlow: (body: {
    pluginId: string
    protocol: string
    flowType: string
    name: string
    baseUrl?: string
    proxyUrl?: string
    region?: string
    apiKey?: string
  }) =>
    request<AuthFlowSession>("/api/v1/auth-flows/start", {
      method: "POST",
      body: JSON.stringify(body),
    }),
  getAuthFlow: (flowId: string) =>
    request<AuthFlowSession>(`/api/v1/auth-flows/${encodeURIComponent(flowId)}`),
  submitAuthFlow: (
    flowId: string,
    body: {
      apiKey?: string
      accessToken?: string
      refreshToken?: string
      code?: string
      callbackUrl?: string
    },
  ) =>
    request<AuthFlowSession>(`/api/v1/auth-flows/${encodeURIComponent(flowId)}/submit`, {
      method: "POST",
      body: JSON.stringify(body),
    }),
  cancelAuthFlow: (flowId: string) =>
    request<void>(`/api/v1/auth-flows/${encodeURIComponent(flowId)}`, { method: "DELETE" }),

  listLocalAccounts: () =>
    request<{ accounts: LocalAccountCandidate[] }>("/api/v1/local-accounts"),
  importLocalAccount: (source: string) =>
    request<{ connectionId: string; connection: ProviderConnection }>(
      "/api/v1/local-accounts/import",
      { method: "POST", body: JSON.stringify({ source }) },
    ),
  openExternal: (url: string) =>
    request<{ ok: boolean }>("/api/v1/open-external", {
      method: "POST",
      body: JSON.stringify({ url }),
    }),
  agentSnippets: () =>
    request<{
      snippets: AgentSnippet[]
      apiKey?: string
      authRequired?: boolean
      isLoopbackOnly?: boolean
      models?: string[]
    }>("/api/v1/client-snippets"),
  ensureLocalAPIKey: (rotate = false) =>
    request<{ apiKey: string }>("/api/v1/client-setup/api-key", {
      method: "POST",
      body: JSON.stringify({ rotate }),
    }),
  agentStatus: () =>
    request<{ claude: AgentStatusInfo; codex: AgentStatusInfo }>("/api/v1/client-setup/status"),
  applyAgent: (agent: string, model?: string, models?: string[]) =>
    request<ApplyAgentResponse>("/api/v1/client-setup/apply", {
      method: "POST",
      body: JSON.stringify({
        agent,
        ...(model ? { model } : {}),
        ...(models && models.length > 0 ? { models } : {}),
      }),
    }),

  listRoutingGroups: () => request<{ groups: RoutingGroup[] }>("/api/v1/routing-groups"),
  upsertRoutingGroup: (g: Partial<RoutingGroup>) =>
    request<RoutingGroup>("/api/v1/routing-groups", {
      method: "POST",
      body: JSON.stringify(g),
    }),
  deleteRoutingGroup: (id: string) =>
    request<void>(`/api/v1/routing-groups/${encodeURIComponent(id)}`, { method: "DELETE" }),

  statsOverview: (hours = 24) => request<StatsOverview>(`/api/v1/stats/overview?hours=${hours}`),
  statsTimeseries: (hours = 24, bucketMs = 3600_000) =>
    request<{ buckets: StatsBucket[] }>(
      `/api/v1/stats/timeseries?hours=${hours}&bucketMs=${bucketMs}`,
    ),
  statsModels: (hours = 24) =>
    request<{ models: ModelStats[] }>(`/api/v1/stats/models?hours=${hours}`),
  statsSpeed: (hours = 24, bucketMs = 3600_000, groupBy = "provider") =>
    request<SpeedStats>(`/api/v1/stats/speed?hours=${hours}&bucketMs=${bucketMs}&groupBy=${encodeURIComponent(groupBy)}`),
  recentLogs: (limit = 100) =>
    request<{ logs: RequestLogEntry[] }>(`/api/v1/logs/requests?limit=${limit}`),

  getRoutingConfig: () => request<RoutingConfig>("/api/v1/config/routing"),
  patchRoutingConfig: (patch: Partial<RoutingConfig>) =>
    request<RoutingConfig>("/api/v1/config/routing", {
      method: "PATCH",
      body: JSON.stringify(patch),
    }),

  patchCredentialScheduling: (connId: string, credId: string, patch: { priority?: number; weight?: number }) =>
    request<import("./types").ApiCredential>(
      `/api/v1/connections/${encodeURIComponent(connId)}/credentials/${encodeURIComponent(credId)}`,
      { method: "PATCH", body: JSON.stringify(patch) },
    ),

  getConcurrency: () => request<QueueStats>("/api/v1/config/concurrency"),
  patchConcurrency: (cfg: {
    maxConcurrentPerCred: number
    maxQueueSize: number
    queueTimeoutMs: number
  }) =>
    request<QueueStats>("/api/v1/config/concurrency", {
      method: "PATCH",
      body: JSON.stringify(cfg),
    }),

  listUsers: () => request<{ users: UserRecord[] }>("/api/v1/users"),
  createUser: (name: string, role: "admin" | "user") =>
    request<UserRecord>("/api/v1/users", {
      method: "POST",
      body: JSON.stringify({ name, role }),
    }),
  deleteUser: (id: string) =>
    request<void>(`/api/v1/users/${encodeURIComponent(id)}`, { method: "DELETE" }),

  migrateCopilotAPI: (payload: unknown, apply: boolean, replace = false) =>
    request<MigrationReport>("/api/v1/migrate/copilot-api", {
      method: "POST",
      body: JSON.stringify({ payload, apply, replace }),
    }),

  gatewayAuth: () => request<GatewayAuthStatus>("/api/v1/gateway/auth"),
  setGatewayAPIKey: (apiKey?: string) =>
    request<GatewayAuthStatus>("/api/v1/gateway/api-key", {
      method: "POST",
      body: JSON.stringify({ apiKey: apiKey || "" }),
    }),
  clearGatewayAPIKey: () =>
    request<GatewayAuthStatus>("/api/v1/gateway/api-key", { method: "DELETE" }),
  setGatewayLAN: (lanEnabled: boolean) =>
    request<GatewayAuthStatus>("/api/v1/gateway/network", {
      method: "PATCH",
      body: JSON.stringify({ lanEnabled }),
    }),

  updateAccountName: (connId: string, credId: string, customName: string) =>
    request<{ credentialId: string; account: import("./types").AccountInfo | null }>(
      `/api/v1/connections/${encodeURIComponent(connId)}/credentials/${encodeURIComponent(credId)}/account`,
      { method: "PATCH", body: JSON.stringify({ customName }) },
    ),

  checkUpdate: () => request<UpdateCheckResponse>("/api/v1/update/check"),
  getLogConfig: () => request<LogConfig>("/api/v1/settings/logging"),
  updateLogConfig: (patch: Partial<LogConfig>) =>
    request<LogConfig>("/api/v1/settings/logging", {
      method: "PATCH",
      body: JSON.stringify(patch),
    }),
}

export function subscribeRequestLogs(
  onSnapshot: (entries: RequestLogEntry[]) => void,
  onEntry: (entry: RequestLogEntry) => void,
  onError?: () => void,
): () => void {
  let closed = false
  let controller: AbortController | null = null
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null

  const dispatchBlock = (block: string) => {
    let eventName = "message"
    const dataLines: string[] = []
    for (const rawLine of block.split(/\r?\n/)) {
      if (!rawLine || rawLine.startsWith(":")) continue
      const colon = rawLine.indexOf(":")
      const field = colon >= 0 ? rawLine.slice(0, colon) : rawLine
      let val = colon >= 0 ? rawLine.slice(colon + 1) : ""
      if (val.startsWith(" ")) val = val.slice(1)
      if (field === "event") eventName = val
      else if (field === "data") dataLines.push(val)
    }
    if (dataLines.length === 0) return
    const payload = dataLines.join("\n")
    try {
      if (eventName === "snapshot") {
        onSnapshot(JSON.parse(payload) as RequestLogEntry[])
      } else if (eventName === "request") {
        onEntry(JSON.parse(payload) as RequestLogEntry)
      }
    } catch {
      // ignore malformed frame
    }
  }

  const connect = async () => {
    if (closed) return
    controller = new AbortController()
    const headers: Record<string, string> = { Accept: "text/event-stream" }
    const key = getStoredAdminKey()
    if (key) headers.Authorization = `Bearer ${key}`

    try {
      const res = await fetch(`/api/v1/logs/requests?stream=true`, {
        headers,
        signal: controller.signal,
      })
      if (!res.ok || !res.body) {
        if (!closed) onError?.()
        scheduleReconnect()
        return
      }
      const reader = res.body.getReader()
      const decoder = new TextDecoder()
      let buf = ""
      while (!closed) {
        const { done, value } = await reader.read()
        if (done) break
        buf += decoder.decode(value, { stream: true })
        let sep = buf.indexOf("\n\n")
        while (sep >= 0) {
          dispatchBlock(buf.slice(0, sep))
          buf = buf.slice(sep + 2)
          sep = buf.indexOf("\n\n")
        }
      }
      if (!closed) scheduleReconnect()
    } catch {
      if (!closed) {
        onError?.()
        scheduleReconnect()
      }
    }
  }

  const scheduleReconnect = () => {
    if (closed || reconnectTimer) return
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null
      void connect()
    }, 2000)
  }

  void connect()
  return () => {
    closed = true
    if (reconnectTimer) clearTimeout(reconnectTimer)
    controller?.abort()
  }
}
