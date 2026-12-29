import { useEffect, useState } from "react"
import { BRAND_ICONS } from "../lib/brandIcons"
import type { PluginManifest } from "../api/types"

const PLUGIN_ICON_ALIAS: Record<string, string> = {
  codex: "openai",
  openai: "openai",
  "openai-compatible": "openai",
  "openai-responses-compatible": "openai",
  claude: "claude",
  anthropic: "claude",
  "anthropic-compatible": "claude",
  copilot: "copilot",
  gemini: "gemini",
  "gemini-compatible": "gemini",
  "gemini-native": "gemini",
  kimi: "kimi",
  moonshot: "kimi",
  xai: "xai",
  grok: "grok",
  minimax: "minimax",
  qoder: "qoder",
  codebuddy: "codebuddy",
  openrouter: "openrouter",
  deepseek: "deepseek",
  stepfun: "stepfun",
  qwen: "qwen",
}

export function resolveBrandKey(opts: {
  pluginId?: string
  protocol?: string
  icon?: string
  plugin?: PluginManifest | null
}): string | null {
  const candidates = [
    opts.plugin?.icon,
    opts.plugin?.id,
    opts.pluginId,
    opts.icon,
    opts.protocol,
  ]
  for (const raw of candidates) {
    if (!raw) continue
    const clean = raw.toLowerCase().replace(/-native$/, "")
    if (BRAND_ICONS[clean]) return clean
    if (PLUGIN_ICON_ALIAS[clean] && BRAND_ICONS[PLUGIN_ICON_ALIAS[clean]]) return PLUGIN_ICON_ALIAS[clean]
    if (PLUGIN_ICON_ALIAS[raw.toLowerCase()] && BRAND_ICONS[PLUGIN_ICON_ALIAS[raw.toLowerCase()]]) {
      return PLUGIN_ICON_ALIAS[raw.toLowerCase()]
    }
  }
  // partial match fallback for e.g. codebuddy-cn-native
  const joined = candidates.filter(Boolean).join(" ").toLowerCase()
  for (const key of Object.keys(PLUGIN_ICON_ALIAS)) {
    if (joined.includes(key) && BRAND_ICONS[PLUGIN_ICON_ALIAS[key]]) return PLUGIN_ICON_ALIAS[key]
  }
  return null
}

export function ProviderIcon({
  pluginId,
  protocol,
  icon,
  plugin,
  monogram,
  brandColor,
  size = 32,
  iconSize = 20,
  className = "",
}: {
  pluginId?: string
  protocol?: string
  icon?: string
  plugin?: PluginManifest | null
  monogram?: string
  brandColor?: string
  size?: number
  iconSize?: number
  className?: string
}) {
  const [isDark, setIsDark] = useState(
    () => typeof document !== "undefined" && document.documentElement.dataset.theme === "dark",
  )

  useEffect(() => {
    const el = document.documentElement
    const obs = new MutationObserver(() => setIsDark(el.dataset.theme === "dark"))
    obs.observe(el, { attributes: true, attributeFilter: ["data-theme"] })
    return () => obs.disconnect()
  }, [])

  const brandKey = resolveBrandKey({ pluginId, protocol, icon, plugin })
  const spec = brandKey ? BRAND_ICONS[brandKey] : null
  const fill = spec ? (isDark ? spec.darkColor || spec.color : spec.color) : undefined

  return (
    <span
      className={`provider-logo-tile ${className}`}
      style={{
        width: size,
        height: size,
        borderRadius: Math.round(size * 0.27),
        background: "var(--bg-surface)",
        border: "1px solid var(--border-group)",
        display: "inline-grid",
        placeItems: "center",
        flexShrink: 0,
        overflow: "hidden",
      }}
    >
      {spec ? (
        <svg
          width={iconSize}
          height={iconSize}
          viewBox={spec.viewBox}
          fill={fill || (brandColor ? brandColor : "currentColor")}
          style={{ display: "block" }}
          aria-hidden="true"
          dangerouslySetInnerHTML={{ __html: spec.body.split("currentColor").join(fill || "#1d1d1f") }}
        />
      ) : (
        <span
          style={{
            fontSize: Math.max(10, Math.round(size * 0.34)),
            fontWeight: 700,
            color: brandColor || "var(--ink-secondary)",
          }}
        >
          {(monogram || "?").slice(0, 2)}
        </span>
      )}
    </span>
  )
}
