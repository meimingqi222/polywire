export interface QueueStats {
  activeTotal: number
  activeLanes: number
  waiting: number
  maxConcurrentPerCred: number
  maxQueueSize: number
  queueTimeoutMs: number
  totalAcquired: number
  totalQueued: number
  totalRejectedFull: number
  totalTimeouts: number
  totalCanceled: number
}

export interface SupervisedStatus {
  id: string
  lifecycle: "on-demand" | "resident" | "one-shot"
  state: "stopped" | "starting" | "running"
  pid?: number
  inFlight: number
  restarts: number
  lastUsedMs?: number
  lastError?: string
  quota?: {
    unlimited?: boolean
    allowance?: { state?: string; windows?: QuotaWindowInfo[] }
  }
}

export interface MetaResponse {
  name: string
  version: string
  mode: "server" | "desktop"
  uptimeSec: number
  goVersion: string
  goroutines: number
  heapAllocMB: number
  pluginCount: number
  connections: number
  concurrency?: QueueStats
  externalPlugins?: SupervisedStatus[]
}

export interface AuthFlowSpec {
  type: string
  label: string
  formSchema?: Record<string, unknown>
}

export interface PluginManifest {
  id: string
  version: string
  displayName: string
  category: string
  icon?: string
  track: "builtin" | "external_uds"
  protocols: string[]
  features?: string[]
  authFlows?: AuthFlowSpec[]
}

export interface AccountInfo {
  accountId?: string
  email?: string
  username?: string
  displayName?: string
  customName?: string
  plan?: string
  org?: string
  region?: string
  site?: string
  authKind?: string
  expiresAtMs?: number
  avatarUrl?: string
  fetchedAt?: number
}

export interface ApiCredential {
  id: string
  label?: string
  authMode: "bearer" | "header"
  headerName?: string
  value: string
  enabled: boolean
  priority?: number
  weight?: number
  status: "ready" | "cooldown" | "auth_error" | "quota_exhausted" | "disabled"
  cooldownUntil?: number
  lastError?: string
  quota?: QuotaSnapshot
  account?: AccountInfo
  exhaustedAt?: number
  lastRateLimitAt?: number
  lastErrorAt?: number
}

/** Mirrors kernel/store.QuotaWindow (standardized routing quota contract). */
export interface QuotaWindow {
  id?: string
  used?: number
  remaining?: number
  total?: number
  unit?: string
  spanMs?: number
  resetsAtMs?: number
  expiresAtMs?: number
  aside?: boolean
  priority?: boolean
  unlimited?: boolean
}

export interface QuotaAllowance {
  state: "known" | "unknown" | "unsupported" | "unlimited" | "not-included" | string
  windows: QuotaWindow[]
  partial?: boolean
}

export interface QuotaSnapshot {
  fetchedAt: number
  allowance?: QuotaAllowance
  unlimited: boolean
  provider?: string
  details?: Record<string, unknown>
}

export interface RefreshQuotaSnapshot {
  credentialId: string
  quota?: QuotaSnapshot | null
  account?: AccountInfo | null
  error?: string
}

export interface RefreshQuotaResponse {
  supported: boolean
  snapshots: RefreshQuotaSnapshot[]
}

export interface ModelMapping {
  publicId: string
  upstreamId: string
  aliases?: string[]
  name?: string
  vendor?: string
  endpoints: string[]
  enabled: boolean
  pickerEnabled?: boolean
  efforts?: string[]
  metadata?: Record<string, unknown>
}

export interface ProviderConnection {
  id: string
  name: string
  protocol: string
  pluginId?: string
  baseUrl: string
  proxyUrl?: string
  modelPrefix?: string
  enabled: boolean
  priority: number
  weight: number
  headers?: Record<string, string>
  models?: ModelMapping[]
  credentials: ApiCredential[]
  lastModelDiscoveryAt?: number
  lastModelDiscoveryError?: string
  metadata?: Record<string, unknown>
  createdAt?: number
  updatedAt?: number
}

export interface AuthFlowSession {
  id: string
  pluginId: string
  protocol: string
  flowType: string
  status: "pending" | "completed" | "failed"
  verificationUrl?: string
  userCode?: string
  authorizeUrl?: string
  callbackHint?: string
  expiresAtMs: number
  connectionId?: string
  error?: string
}

export interface RoutingGroup {
  id: string
  name: string
  alias: string
  models: string[]
  strategy?: string
  affinity?: string
  enabled: boolean
  description?: string
  updatedAt?: number
}


export interface RoutingConfig {
  strategy: "quota" | "round-robin" | "fill-first" | "least-used" | string
  sessionAffinity: boolean
  affinity: "session" | "turn" | "auto" | "off" | string
  sessionAffinityTtlMs: number
  quotaLowShare?: number
  quotaSpentShare?: number
  updatedAt?: number
}

export interface StatsOverview {
  totalRequests: number
  successRequests: number
  errorRequests: number
  translatedCount: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  avgDurationMs: number
  avgTtftMs: number
  avgTranslationMs: number
  droppedWrites: number
}

export interface StatsBucket {
  bucketMs: number
  requests: number
  errors: number
  inputTokens: number
  outputTokens: number
  avgDurationMs: number
}

export interface ModelStats {
  model: string
  protocol: string
  requests: number
  errors: number
  inputTokens: number
  outputTokens: number
  avgDurationMs: number
}

export interface SpeedSummary {
  totalRequests: number
  successRequests: number
  errorRequests: number
  streamRequests: number
  ttftSamples: number
  speedSamples: number
  outputTokens: number
  generationMs: number
  avgTtftMs: number
  p50TtftMs: number
  p95TtftMs: number
  avgOutputTokensPerSec: number
  p05OutputTokensPerSec: number
  speedCoverage: number
}

export interface SpeedBucket {
  bucketMs: number
  requests: number
  errors: number
  ttftSamples: number
  speedSamples: number
  outputTokens: number
  generationMs: number
  avgTtftMs: number
  outputTokensPerSec: number
}

export interface SpeedGroupStats {
  key: string
  label: string
  pluginId?: string
  connectionId?: string
  connectionName?: string
  credentialId?: string
  model?: string
  protocol?: string
  requests: number
  errors: number
  successRate: number
  ttftSamples: number
  speedSamples: number
  outputTokens: number
  generationMs: number
  avgTtftMs: number
  p95TtftMs: number
  outputTokensPerSec: number
  p05OutputTokensPerSec: number
}

export interface SpeedRequestStats {
  timestampMs: number
  pluginId?: string
  connectionId?: string
  connectionName?: string
  credentialId?: string
  model: string
  upstreamModel?: string
  protocol?: string
  ttftMs: number
  generationMs: number
  durationMs: number
  outputTokens: number
  outputTokensPerSec: number
}

export interface SpeedStats {
  summary: SpeedSummary
  buckets: SpeedBucket[]
  groups: SpeedGroupStats[]
  slowRequests: SpeedRequestStats[]
}

export interface RequestLogEntry {
  id?: number
  timestampMs: number
  userId?: string
  model: string
  upstreamModel?: string
  sourceEndpoint: string
  targetEndpoint: string
  connectionId?: string
  connectionName?: string
  protocol: string
  pluginId?: string
  credentialId?: string
  stream: boolean
  translated: boolean
  statusCode: number
  errorMessage?: string
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  durationMs: number
  ttftMs?: number
  firstTokenMs?: number
  translationMs?: number
  requestBody?: string
  responseBody?: string
  requestHeaders?: Record<string, string>
  responseHeaders?: Record<string, string>
  bodiesTruncated?: boolean
}

export interface UserRecord {
  id: string
  name: string
  role: "admin" | "user"
  apiKey?: string
  enabled: boolean
  createdAt: number
}

export interface MigrationReport {
  applied: boolean
  totalConnections: number
  supportedConnections: number
  unsupportedProtocols?: string[]
}

export interface LocalAccountCandidate {
  source: string
  pluginId: string
  label: string
  detail: string
  available: boolean
  supported: boolean
}

export interface AgentSnippet {
  agent: string
  label: string
  snippet: string
  env: Record<string, string>
  configPath?: string
  applyHint: string
  /** True when the gateway verified this agent is already pointed at the current gateway address. */
  applied?: boolean
}

export interface ApplyAgentResponse {
  applied: boolean
  path: string
  /** True only when an existing config file was backed up before writing. */
  backedUp?: boolean
  backupPath?: string
  changed?: boolean
  /** For CodeBuddy/WorkBuddy: the models.json file that received the custom model entry. */
  modelsPath?: string
  modelId?: string
  modelIds?: string[]
}

export interface QuotaWindowInfo {
  id?: string
  used?: number
  remaining?: number
  total?: number
  unit?: string
  unlimited?: boolean
}

export interface AgentStatusInfo {
  path: string
  settingsPath?: string
  connected: boolean
}

export interface GatewayAuthStatus {
  host: string
  port: number
  lanEnabled: boolean
  hasApiKey: boolean
  apiKey?: string
  lanUrls?: string[]
}

export interface LogConfig {
  captureLevel: "none" | "metadata" | "headers" | "full" | string
  retentionDays: number
  maxRows: number
  maxBodyBytes: number
}

export interface UpdateCheckResponse {
  currentVersion: string
  latestVersion?: string
  updateAvailable: boolean
  assetName?: string
  downloadUrl?: string
  sha256?: string
  size?: number
}
