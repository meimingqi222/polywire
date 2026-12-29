export function fmtInt(n: number | undefined | null): string {
  return (n ?? 0).toLocaleString("en-US")
}

export function fmtTokens(n: number | undefined | null): string {
  const v = n ?? 0
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(2)}M`
  if (v >= 1_000) return `${(v / 1_000).toFixed(1)}K`
  return String(v)
}

/** Latency as shown in the traffic table and inspector: sub-second in ms, otherwise seconds. */
export function fmtLatency(ms: number | undefined | null): string {
  if (ms === undefined || ms === null || Number.isNaN(ms)) return "—"
  if (ms < 1000) return `${Math.round(ms)} ms`
  return `${(ms / 1000).toFixed(2)} s`
}

export function fmtUptime(sec: number | undefined | null): string {
  const s = Math.max(0, Math.floor(sec ?? 0))
  if (s < 60) return `${s} 秒`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} 分钟`
  const h = Math.floor(m / 60)
  const mm = m % 60
  if (h < 24) return mm > 0 ? `${h} 小时 ${mm} 分` : `${h} 小时`
  const d = Math.floor(h / 24)
  return `${d} 天 ${h % 24} 小时`
}

export function fmtClock(ms: number): string {
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

export function fmtHourLabel(ms: number, hours: number): string {
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, "0")
  if (hours <= 1) return `${pad(d.getHours())}:${pad(d.getMinutes())}`
  if (hours <= 24) return `${pad(d.getHours())}:00`
  return `${d.getMonth() + 1}/${d.getDate()}`
}
