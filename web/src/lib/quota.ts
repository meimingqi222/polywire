import type { ApiCredential, AccountInfo, ProviderConnection, QuotaWindow } from "../api/types"

export type QuotaSummary =
  | { kind: "known"; percent: number; label: string; window: QuotaWindow; fetchedAt: number }
  | { kind: "unlimited"; label: string }
  | { kind: "exhausted"; label: string }
  | { kind: "unavailable"; label: string; hasSnapshot?: boolean }

function usedFraction(w: QuotaWindow): number | null {
  const total = w.total
  if (total === undefined || total === null || total <= 0) return null
  let used = w.used
  if (used === undefined || used === null) {
    if (w.remaining === undefined || w.remaining === null) return null
    used = total - w.remaining
  }
  // Some providers (percent windows) store used as 0..1; others as absolute units.
  if (w.unit === "percent" && total === 1) return Math.min(1, Math.max(0, used))
  return Math.min(1, Math.max(0, used / total))
}

/** Returns the remaining fraction (0..1) of a quota window, or null when unknown. */
export function remainingFraction(w: QuotaWindow): number | null {
  if (w.unlimited) return 1
  if (w.unit === "percent") {
    if (w.used !== undefined && w.used !== null) {
      const used = w.used > 1 ? w.used / 100 : w.used
      return Math.min(1, Math.max(0, 1 - used))
    }
    if (w.remaining !== undefined && w.remaining !== null) {
      return w.remaining > 1 ? Math.min(1, w.remaining / 100) : Math.min(1, Math.max(0, w.remaining))
    }
    return null
  }
  const total = w.total
  if (total !== undefined && total !== null && total > 0) {
    if (w.remaining !== undefined && w.remaining !== null) {
      return Math.min(1, Math.max(0, w.remaining / total))
    }
    const used = usedFraction(w)
    return used === null ? null : 1 - used
  }
  if (w.remaining !== undefined && w.remaining !== null) {
    // Without a total we cannot compute a percent; treat a positive balance as full-ish.
    return w.remaining > 0 ? 1 : 0
  }
  return null
}

function pickWindow(windows: QuotaWindow[]): { window: QuotaWindow; remaining: number } | null {
  const candidates = windows
    .filter((w) => !w.aside && remainingFraction(w) !== null)
    .sort((a, b) => {
      const pa = a.priority ? 0 : 1
      const pb = b.priority ? 0 : 1
      return pa - pb
    })
  for (const w of candidates) {
    const rem = remainingFraction(w)
    if (rem !== null) return { window: w, remaining: rem }
  }
  // Fall back to aside windows if no primary window has data.
  for (const w of windows) {
    const rem = remainingFraction(w)
    if (rem !== null) return { window: w, remaining: rem }
  }
  return null
}

/**
 * Derives a quota summary from the credential quota snapshots returned by the gateway.
 * Never invents a value: connections without a snapshot report "额度未采集".
 */
export function quotaSummary(conn: ProviderConnection): QuotaSummary {
  const creds = conn.credentials.length > 0 ? conn.credentials : []
  const enabled = creds.filter((c) => c.enabled)
  const pool = enabled.length > 0 ? enabled : creds

  if (pool.some((c) => c.status === "quota_exhausted")) {
    return { kind: "exhausted", label: "额度受限" }
  }

  let sawUnlimited = false
  let sawSnapshot = false
  for (const cred of pool) {
    const snap = cred.quota
    if (!snap) continue
    sawSnapshot = true
    if (snap.unlimited || snap.allowance?.state === "unlimited") {
      sawUnlimited = true
      continue
    }
    const picked = pickWindow(snap.allowance?.windows ?? [])
    if (picked) {
      const pct = Math.round(picked.remaining * 100)
      return {
        kind: "known",
        percent: pct,
        label: `额度 ${pct}%`,
        window: picked.window,
        fetchedAt: snap.fetchedAt,
      }
    }
  }
  if (sawUnlimited) return { kind: "unlimited", label: "不限额" }
  if (sawSnapshot) {
    const state = pool.find((c) => c.quota?.allowance?.state)?.quota?.allowance?.state
    if (state === "unsupported" || state === "not-included") {
      return { kind: "unavailable", label: "不支持查询", hasSnapshot: true }
    }
    return { kind: "unavailable", label: "无用量窗口", hasSnapshot: true }
  }
  return { kind: "unavailable", label: "额度未采集" }
}

/** Returns the primary account info for a connection (first credential carrying account metadata). */
export function primaryAccount(conn: ProviderConnection): AccountInfo | null {
  for (const cred of conn.credentials) {
    if (cred.account) return cred.account
  }
  return null
}

export function accountLabel(conn: ProviderConnection): string {
  const acct = primaryAccount(conn)
  if (!acct) return ""
  return acct.email || acct.displayName || acct.accountId || ""
}

export interface QuotaWindowView {
  credential: ApiCredential
  window: QuotaWindow
  remainingPercent: number
  usedPercent: number
}

/** Flattened list of quota windows across credentials for the detail inspector. */
export function quotaWindowViews(conn: ProviderConnection): QuotaWindowView[] {
  const out: QuotaWindowView[] = []
  for (const cred of conn.credentials) {
    const windows = cred.quota?.allowance?.windows ?? []
    for (const window of windows) {
      const rem = remainingFraction(window)
      if (rem === null) continue
      const pct = Math.round(rem * 100)
      out.push({ credential: cred, window, remainingPercent: pct, usedPercent: 100 - pct })
    }
  }
  return out
}

/** Returns the credential that best represents the connection's primary account. */
export function primaryCredential(conn: ProviderConnection): ApiCredential | null {
  return conn.credentials.find((c) => c.account) || conn.credentials[0] || null
}

/** Human-friendly account name: custom > provider display name > email > username > short id. */
export function accountDisplayName(acct: AccountInfo | null | undefined, fallback = ""): string {
  if (!acct) return fallback
  const custom = (acct.customName || "").trim()
  if (custom) return custom
  const display = (acct.displayName || "").trim()
  if (display) return display
  const email = (acct.email || "").trim()
  if (email) return email
  const username = (acct.username || "").trim()
  if (username) return username
  const id = (acct.accountId || "").trim()
  if (id) return id.length > 14 ? `${id.slice(0, 6)}…${id.slice(-4)}` : id
  const plan = (acct.plan || "").trim()
  if (plan) return plan
  return fallback
}

/** Secondary account identifiers (excluding the primary display name). */
export function accountMetaParts(acct: AccountInfo | null | undefined, fallbackName = ""): string[] {
  if (!acct) return []
  const primary = accountDisplayName(acct, fallbackName)
  const parts: string[] = []
  if (acct.email && acct.email !== primary) parts.push(acct.email)
  if (acct.username && acct.username !== primary) parts.push(acct.username)
  if (acct.accountId) {
    const id = acct.accountId.length > 14 ? `${acct.accountId.slice(0, 6)}…${acct.accountId.slice(-4)}` : acct.accountId
    if (id !== primary) parts.push(`uid: ${id}`)
  }
  if (acct.org && acct.org !== primary) parts.push(acct.org)
  if (acct.site) parts.push(acct.site)
  if (acct.region) parts.push(acct.region)
  return parts
}
