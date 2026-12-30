import type { PluginManifest } from "../api/types"

export type PreferredFlow = "device_flow" | "oauth_pkce" | "api_key"

export interface ProviderVisual {
  /** Two-letter (or single glyph) monogram shown inside the colored tile. */
  monogram: string
  brandColor: string
  /** Auth method label rendered on picker cards and source rows. */
  authLabel: string
  description: string
  preferredFlow: PreferredFlow
}

/** Platforms surfaced in the wizard's "常用平台" grid, in display order. */
export const POPULAR_IDS = [
  "copilot",
  "codex",
  "claude",
  "gemini",
  "kimi",
  "xai",
  "minimax",
  "codebuddy",
  "workbuddy",
  "qoder",
  "opencode-zen-free",
] as const

const POPULAR_RANK = new Map<string, number>(POPULAR_IDS.map((id, i) => [id, i]))

interface Preset {
  monogram?: string
  brandColor?: string
  description?: string
}

const PRESETS: Record<string, Preset> = {
  copilot: { monogram: "CP", brandColor: "#24292f", description: "GitHub 账号授权，自动兑换订阅额度" },
  codex: { monogram: "CX", brandColor: "#10a37f", description: "ChatGPT Plus / Pro 订阅授权" },
  claude: { monogram: "CL", brandColor: "#d97757", description: "Claude Pro / Max 订阅或 API Key" },
  gemini: { monogram: "GM", brandColor: "#4285f4", description: "Google Gemini Code Assist" },
  kimi: { monogram: "K", brandColor: "#111111", description: "Kimi Code 编程套餐（国内 / 国际版）" },
  minimax: { monogram: "MM", brandColor: "#f0544f", description: "MiniMax Coding Plan（国内 / 国际版）" },
  xai: { monogram: "X", brandColor: "#111111", description: "xAI Grok OAuth 授权或 API Key" },
  codebuddy: { monogram: "B", brandColor: "#07c160", description: "腾讯云代码助手" },
  workbuddy: { monogram: "W", brandColor: "#2563eb", description: "腾讯 WorkBuddy（支持国内 / 国际版）" },
  qoder: { monogram: "Q", brandColor: "#2b3a55", description: "Qoder 账号授权登录（国内 / 国际版）" },
  stepfun: { monogram: "SF", brandColor: "#4c6ef5", description: "阶跃星辰 StepFun（国内 / 国际版）" },
  zcode: { monogram: "ZC", brandColor: "#2563eb", description: "智谱 GLM Coding / Z.ai 账号授权" },
  factory: { monogram: "FA", brandColor: "#111111", description: "Factory / Droid 设备码授权登录" },
  "commandcode-plan": { monogram: "CC", brandColor: "#111111", description: "Command Code 浏览器授权登录" },
  dimagent: { monogram: "DA", brandColor: "#0ea5e9", description: "DimAgent 账号 OAuth 登录" },
  meoo: { monogram: "ME", brandColor: "#7c3aed", description: "Meoo 账号浏览器授权登录" },
  zed: { monogram: "ZD", brandColor: "#084cff", description: "Zed 账号授权登录" },
  raccoon: { monogram: "RC", brandColor: "#f97316", description: "商汤小浣熊账号授权登录" },
  "opencode-zen-free": { monogram: "Z", brandColor: "#5b5bd6", description: "无需账号即可免费试用" },
  "openai-compatible": { monogram: "O", brandColor: "#10a37f", description: "任意 OpenAI 兼容中转 / 自建服务" },
  "openai-responses-compatible": { monogram: "R", brandColor: "#10a37f", description: "OpenAI Responses 兼容接口" },
  "anthropic-compatible": { monogram: "A", brandColor: "#d97757", description: "Anthropic Messages 兼容接口" },
  "gemini-compatible": { monogram: "G", brandColor: "#4285f4", description: "Gemini 兼容接口" },
}

const FALLBACK_PALETTE = ["#007aff", "#5856d6", "#af52de", "#ff2d55", "#ff9500", "#34c759", "#0a84ff"]

const SHORT_NAMES: Record<string, string> = {
  copilot: "GitHub Copilot",
  codex: "OpenAI Codex",
  claude: "Claude",
  gemini: "Google Gemini",
  kimi: "Kimi",
  xai: "xAI",
  minimax: "MiniMax",
  codebuddy: "CodeBuddy",
  workbuddy: "WorkBuddy",
  qoder: "Qoder",
  stepfun: "StepFun",
  zcode: "Zcode",
  factory: "Factory",
  "commandcode-plan": "Command Code",
  dimagent: "DimAgent",
  meoo: "Meoo",
  zed: "Zed",
  raccoon: "小浣熊",
  "opencode-zen-free": "OpenCode Zen",
}

/** Compact platform name for picker cards and wizard summaries (drops parentheticals / "A / B" variants). */
export function providerShortName(p: PluginManifest): string {
  const preset = SHORT_NAMES[p.id]
  if (preset) return preset
  return p.displayName
    .replace(/\s*\(.*?\)\s*/g, " ")
    .split(" / ")[0]
    .trim()
}

export function preferredFlowForPlugin(p: PluginManifest): PreferredFlow {
  const flows = p.authFlows?.map((f) => f.type) ?? []
  if (p.id === "copilot" && flows.includes("device_flow")) return "device_flow"
  if (flows.includes("oauth_pkce")) return "oauth_pkce"
  if (flows.includes("device_flow")) return "device_flow"
  return "api_key"
}

export function authLabelForFlow(flow: PreferredFlow): string {
  if (flow === "oauth_pkce") return "OAuth 授权"
  if (flow === "device_flow") return "设备码授权"
  return "API Key"
}

export function providerVisual(p: PluginManifest): ProviderVisual {
  const pre = PRESETS[p.id] ?? {}
  const hash = Array.from(p.id).reduce((a, c) => a + c.charCodeAt(0), 0)
  const preferredFlow = preferredFlowForPlugin(p)
  const flows = p.authFlows?.map((f) => f.type) ?? []
  const authLabel =
    preferredFlow !== "api_key" ? authLabelForFlow(preferredFlow) : flows.length > 0 ? "API Key" : "令牌配置"
  return {
    monogram: pre.monogram ?? p.displayName.trim().slice(0, 1).toUpperCase(),
    brandColor: pre.brandColor ?? FALLBACK_PALETTE[hash % FALLBACK_PALETTE.length],
    authLabel,
    description: pre.description ?? p.protocols.slice(0, 2).join(" · "),
    preferredFlow,
  }
}

/** Resolves the visual/auth label for a connection from its plugin manifest (if the plugin is loaded). */
export function connectionProviderMeta(conn: { pluginId?: string; protocol: string }, plugins: PluginManifest[]) {
  const plugin = plugins.find((p) => p.id === conn.pluginId) ?? plugins.find((p) => p.protocols.includes(conn.protocol))
  if (plugin) {
    const v = providerVisual(plugin)
    return { monogram: v.monogram, brandColor: v.brandColor, authLabel: v.authLabel, displayName: plugin.displayName }
  }
  const name = conn.pluginId || conn.protocol || "provider"
  const hash = Array.from(name).reduce((a, c) => a + c.charCodeAt(0), 0)
  return {
    monogram: name.trim().slice(0, 2).toUpperCase(),
    brandColor: FALLBACK_PALETTE[hash % FALLBACK_PALETTE.length],
    authLabel: "API Key",
    displayName: name,
  }
}

export function popularRank(id: string): number {
  return POPULAR_RANK.get(id) ?? Number.MAX_SAFE_INTEGER
}

export function isCompatiblePlugin(p: PluginManifest): boolean {
  return p.category === "compatible"
}
