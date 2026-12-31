import { useEffect, useMemo, useRef, useState } from "react"
import {
  Activity,
  CheckCircle2,
  ChevronRight,
  Plug,
  Plus,
  RefreshCw,
  Timer,
  Zap,
} from "lucide-react"
import { api } from "../api/client"
import type {
  MetaResponse,
  ModelStats,
  PluginManifest,
  ProviderConnection,
  RequestLogEntry,
  SpeedBucket,
  SpeedStats,
  StatsBucket,
  StatsOverview,
} from "../api/types"
import { AgentConnectPanel } from "../components/AgentConnectPanel"
import { ModelIdsCard, type ModelIdGroup } from "../components/ModelIdsCard"
import { ToolbarPortal } from "../components/ToolbarContext"
import { fmtClock, fmtHourLabel, fmtInt, fmtLatency, fmtTokens } from "../lib/format"
import { connectionProviderMeta, providerShortName } from "../lib/providerMeta"
import { ProviderIcon } from "../components/ProviderIcon"

interface Props {
  meta: MetaResponse | null
  overview: StatsOverview | null
  buckets: StatsBucket[]
  models: ModelStats[]
  speedStats: SpeedStats | null
  connections: ProviderConnection[]
  plugins: PluginManifest[]
  hours: number
  onHoursChange: (h: number) => void
  onRefresh: () => void
  refreshing: boolean
  advanced: boolean
  onAddSource: () => void
  onGoConnections: () => void
  onGoTraffic: () => void
}

type ChartMetric = "requests" | "tokens" | "speed"

function AnimatedNumber({ value, decimals = 0, suffix = "", comma = false }: { value: number; decimals?: number; suffix?: string; comma?: boolean }) {
  const [shown, setShown] = useState(value)
  const previous = useRef(value)

  useEffect(() => {
    const from = previous.current
    const to = value
    previous.current = value
    if (!Number.isFinite(to) || window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) {
      setShown(to)
      return
    }
    if (from === to) {
      setShown(to)
      return
    }
    let frame = 0
    const started = performance.now()
    const duration = 620
    const tick = (now: number) => {
      const t = Math.min(1, (now - started) / duration)
      const eased = 1 - Math.pow(1 - t, 3)
      setShown(from + (to - from) * eased)
      if (t < 1) frame = requestAnimationFrame(tick)
    }
    frame = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(frame)
  }, [value])

  const text = decimals > 0
    ? shown.toFixed(decimals)
    : comma
      ? Math.round(shown).toLocaleString("en-US")
      : String(Math.round(shown))
  return <>{text}{suffix}</>
}

function fmtTps(v: number): string {
  return v > 0 ? v.toFixed(1) : "—"
}

function fmtTtftCompact(ms: number): string {
  if (ms <= 0) return "—"
  if (ms < 1000) return `${Math.round(ms)}ms`
  return `${(ms / 1000).toFixed(2)}s`
}

function middleTruncate(text: string, max = 20): string {
  if (text.length <= max) return text
  const tail = Math.min(8, Math.floor((max - 1) / 2))
  const head = max - tail - 1
  return `${text.slice(0, head)}…${text.slice(-tail)}`
}

function shortCredential(id?: string): string {
  if (!id) return "默认账号"
  return id.length <= 10 ? id : `${id.slice(0, 6)}…${id.slice(-4)}`
}

function SourceListPanel({
  connections,
  plugins,
  speedStats,
  onAddSource,
  onGoConnections,
}: {
  connections: ProviderConnection[]
  plugins: PluginManifest[]
  speedStats: SpeedStats | null
  onAddSource: () => void
  onGoConnections: () => void
}) {
  const shown = connections.slice(0, 4)
  const speedByConnection = useMemo(() => {
    const m = new Map<string, { ttft: number; tps: number }>()
    for (const g of speedStats?.groups || []) {
      if (g.connectionId) m.set(g.connectionId, { ttft: g.avgTtftMs, tps: g.outputTokensPerSec })
    }
    return m
  }, [speedStats])

  return (
    <div className="panel panel-pad overview-card">
      <div className="section-header" style={{ alignItems: "center", marginBottom: 8 }}>
        <h2 className="section-title">模型来源</h2>
        <div style={{ display: "flex", gap: 6 }}>
          <button type="button" className="btn btn-sm" onClick={onGoConnections}>管理</button>
          <button type="button" className="btn btn-primary btn-sm" onClick={onAddSource}>
            <Plus size={12} />
            添加来源
          </button>
        </div>
      </div>
      {shown.length === 0 ? (
        <div className="empty-state" style={{ padding: "24px 8px" }}>
          <p className="empty-title">还没有模型来源</p>
          <p className="empty-desc">添加一个订阅账号或 API Key，即可开始转发请求。</p>
        </div>
      ) : (
        <div className="source-mini-list">
          {shown.map((c) => {
            const meta = connectionProviderMeta(c, plugins)
            const speed = speedByConnection.get(c.id)
            return (
              <div className="source-mini-row" key={c.id}>
                <ProviderIcon pluginId={c.pluginId} protocol={c.protocol} monogram={meta.monogram} brandColor={meta.brandColor} size={26} iconSize={17} />
                <div className="source-main">
                  <div className="source-name-line">
                    <span className="source-name">{c.name || c.id}</span>
                    {c.enabled && <span className="source-dot" aria-hidden="true" />}
                  </div>
                  <div className="source-sub">
                    {meta.displayName} · {c.models?.length ? `${c.models.length} 个模型` : "模型未同步"}
                  </div>
                </div>
                <div className="source-speed">
                  {speed && speed.tps > 0 ? (
                    <>
                      <span>TTFT {Math.round(speed.ttft)}ms</span>
                      <span>{fmtTps(speed.tps)} t/s</span>
                    </>
                  ) : (
                    <span className="source-speed-muted">暂无速度样本</span>
                  )}
                </div>
              </div>
            )
          })}
          <div className="source-list-footer">
            <span>共 {connections.length} 个活跃来源</span>
            {connections.length > shown.length ? (
              <button type="button" className="link-btn" onClick={onGoConnections}>
                查看全部
              </button>
            ) : (
              <span className="source-health">全部健康</span>
            )}
          </div>
        </div>
      )}
    </div>
  )
}

function RecentRequestsPanel({
  overview,
  hours,
  onGoTraffic,
}: {
  overview: StatsOverview | null
  hours: number
  onGoTraffic: () => void
}) {
  const [logs, setLogs] = useState<RequestLogEntry[]>([])

  useEffect(() => {
    api
      .recentLogs(6)
      .then((r) => setLogs(r.logs || []))
      .catch(() => {})
  }, [overview, hours])

  const total = overview?.totalRequests ?? 0

  return (
    <div className="panel overview-card">
      <div className="section-header panel-head-pad" style={{ alignItems: "center", marginBottom: 0, paddingTop: 12, paddingBottom: 10 }}>
        <h2 className="section-title">最近请求</h2>
        <button type="button" className="link-btn" onClick={onGoTraffic}>
          查看全部 {fmtInt(total)} 条
        </button>
      </div>
      {logs.length === 0 ? (
        <div className="empty-state" style={{ padding: "26px 16px" }}>
          <p className="empty-desc" style={{ marginBottom: 0 }}>
            还没有请求记录。接入编码工具并发送一次对话后，最近请求会显示在这里。
          </p>
        </div>
      ) : (
        <div className="recent-table-scroll">
        <table className="data-table recent-table">
          <colgroup>
            <col style={{ width: 86 }} />
            <col />
            <col style={{ width: 76 }} />
            <col style={{ width: 104 }} />
            <col style={{ width: 88 }} />
            <col style={{ width: 104 }} />
          </colgroup>
          <thead>
            <tr>
              <th>时间</th>
              <th>模型 / 来源</th>
              <th>状态</th>
              <th className="right">TTFT</th>
              <th className="right" title="tokens/s">速度</th>
              <th className="right">耗时</th>
            </tr>
          </thead>
          <tbody>
            {logs.map((row, idx) => {
              const ok = row.statusCode >= 200 && row.statusCode < 400
              const tone = ok ? "ok" : row.statusCode === 429 ? "warn" : "err"
              const firstMs = row.firstTokenMs || row.ttftMs || 0
              const genMs = firstMs > 0 ? Math.max(0, row.durationMs - firstMs) : 0
              const tps = row.stream && ok && row.outputTokens > 0 && genMs > 0
                ? row.outputTokens * 1000 / genMs
                : 0
              const slow = ok && (firstMs >= 1000 || (tps > 0 && tps < 25))
              return (
                <tr key={`${row.id ?? row.timestampMs}-${idx}`} onClick={onGoTraffic} className={slow ? "row-slow" : undefined}>
                  <td className="mono num">{fmtClock(row.timestampMs)}</td>
                  <td>
                    <div className="mono recent-model-cell">{row.model || "—"}</div>
                    <div className="recent-source-sub" title={row.connectionName || row.connectionId || undefined}>
                      {middleTruncate(row.connectionName || row.connectionId || "—", 28)}
                    </div>
                  </td>
                  <td>
                    <span className={`status-badge ${tone}`}>{row.statusCode || "ERR"}</span>
                  </td>
                  <td className="right mono num">{fmtTtftCompact(firstMs)}</td>
                  <td className="right mono num">{tps > 0 ? fmtTps(tps) : "—"}</td>
                  <td className="right mono num">{fmtLatency(row.durationMs)}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
        </div>
      )}
    </div>
  )
}

function smoothLinePath(pts: { x: number; y: number }[], minY: number, maxY: number): string {
  if (pts.length === 0) return ""
  if (pts.length === 1) return `M${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`
  const clampY = (y: number) => Math.min(maxY, Math.max(minY, y))
  let d = `M${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`
  for (let i = 0; i < pts.length - 1; i++) {
    const p0 = pts[Math.max(0, i - 1)]
    const p1 = pts[i]
    const p2 = pts[i + 1]
    const p3 = pts[Math.min(pts.length - 1, i + 2)]
    const cp1x = p1.x + (p2.x - p0.x) / 6
    const cp1y = clampY(p1.y + (p2.y - p0.y) / 6)
    const cp2x = p2.x - (p3.x - p1.x) / 6
    const cp2y = clampY(p2.y - (p3.y - p1.y) / 6)
    d += ` C${cp1x.toFixed(1)} ${cp1y.toFixed(1)}, ${cp2x.toFixed(1)} ${cp2y.toFixed(1)}, ${p2.x.toFixed(1)} ${p2.y.toFixed(1)}`
  }
  return d
}

function formatMetricValue(v: number, metric: Exclude<ChartMetric, "speed">): string {
  if (metric === "requests") return fmtInt(v)
  if (v >= 1000) return fmtTokens(v)
  return fmtTokens(v)
}

function fillStatsSeries(buckets: StatsBucket[], hours: number): StatsBucket[] {
  const bucketMs = hours <= 1 ? 300_000 : hours <= 24 ? 3_600_000 : 21_600_000
  const count = Math.max(2, Math.round((hours * 3_600_000) / bucketMs))
  const endBucket = Math.floor(Date.now() / bucketMs) * bucketMs
  const byTs = new Map<number, StatsBucket>()
  for (const b of buckets) byTs.set(Math.floor(b.bucketMs / bucketMs) * bucketMs, b)
  return Array.from({ length: count }, (_, i) => {
    const ts = endBucket - (count - 1 - i) * bucketMs
    return byTs.get(ts) ?? { bucketMs: ts, requests: 0, errors: 0, inputTokens: 0, outputTokens: 0, avgDurationMs: 0 }
  })
}

function fillSpeedSeries(buckets: SpeedBucket[], hours: number): SpeedBucket[] {
  const bucketMs = hours <= 1 ? 300_000 : hours <= 24 ? 3_600_000 : 21_600_000
  const count = Math.max(2, Math.round((hours * 3_600_000) / bucketMs))
  const endBucket = Math.floor(Date.now() / bucketMs) * bucketMs
  const byTs = new Map<number, SpeedBucket>()
  for (const b of buckets) byTs.set(Math.floor(b.bucketMs / bucketMs) * bucketMs, b)
  return Array.from({ length: count }, (_, i) => {
    const ts = endBucket - (count - 1 - i) * bucketMs
    return byTs.get(ts) ?? {
      bucketMs: ts,
      requests: 0,
      errors: 0,
      ttftSamples: 0,
      speedSamples: 0,
      outputTokens: 0,
      generationMs: 0,
      avgTtftMs: 0,
      outputTokensPerSec: 0,
    }
  })
}

function chartGeometry(count: number) {
  const W = 640
  const H = 184
  const padL = 46
  const padR = 12
  const padT = 14
  const padB = 26
  const baseY = H - padB
  const xAt = (i: number) => (count <= 1 ? W / 2 : padL + (i * (W - padL - padR)) / (count - 1))
  return { W, H, padL, padR, padT, padB, baseY, xAt }
}

function TimeAxis({ series, hours, xAt, height }: { series: { bucketMs: number }[]; hours: number; xAt: (i: number) => number; height: number }) {
  const labelIdx = Array.from(new Set([0, Math.round((series.length - 1) / 4), Math.round((series.length - 1) / 2), Math.round(((series.length - 1) * 3) / 4), series.length - 1]))
  return (
    <>
      {labelIdx.map((i, k) => (
        <text
          key={i}
          x={xAt(i)}
          y={height - 6}
          fontSize="10"
          fill="var(--ink-muted)"
          textAnchor={k === 0 ? "start" : k === labelIdx.length - 1 ? "end" : "middle"}
        >
          {k === labelIdx.length - 1 ? "现在" : fmtHourLabel(series[i].bucketMs, hours)}
        </text>
      ))}
    </>
  )
}

function TrendChart({ buckets, hours, metric }: { buckets: StatsBucket[]; hours: number; metric: Exclude<ChartMetric, "speed"> }) {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const series = fillStatsSeries(buckets, hours)
  const values = series.map((b) => metric === "requests" ? b.requests : b.inputTokens + b.outputTokens)
  const max = Math.max(1, ...values)
  const n = values.length
  const { W, H, padL, padR, padT, padB, baseY, xAt } = chartGeometry(n)
  const yAt = (v: number) => padT + (1 - v / max) * (H - padT - padB)
  const pts = values.map((v, i) => ({ x: xAt(i), y: yAt(v) }))
  const linePath = smoothLinePath(pts, padT, baseY)
  const areaPath = n > 0 ? `${linePath} L ${xAt(n - 1).toFixed(1)} ${baseY} L ${xAt(0).toFixed(1)} ${baseY} Z` : ""
  const gridFracs = [0, 0.25, 0.5, 0.75, 1]
  const hasData = values.some((v) => v > 0)
  const gradId = `trend-fill-${metric}`
  const color = metric === "requests" ? "var(--accent)" : "#34c759"

  const handleMove = (e: React.MouseEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    const x = ((e.clientX - rect.left) / rect.width) * W
    const ratio = (x - padL) / Math.max(1, W - padL - padR)
    setHoverIdx(Math.max(0, Math.min(n - 1, Math.round(ratio * (n - 1)))))
  }
  const hovered = hoverIdx !== null && hoverIdx >= 0 && hoverIdx < n ? hoverIdx : null
  const hoverPct = hovered !== null ? (xAt(hovered) / W) * 100 : 0

  return (
    <div className="trend-chart-wrap" onMouseLeave={() => setHoverIdx(null)}>
      <svg
        key={`${metric}-${hours}-${n}`}
        viewBox={`0 0 ${W} ${H}`}
        style={{ width: "100%", height: "auto", display: "block" }}
        role="img"
        aria-label="请求趋势图"
        onMouseMove={handleMove}
      >
        <defs>
          <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={color} stopOpacity="0.22" />
            <stop offset="100%" stopColor={color} stopOpacity="0.02" />
          </linearGradient>
        </defs>
        {gridFracs.map((f) => {
          const y = padT + f * (baseY - padT)
          const tickVal = max * (1 - f)
          return (
            <g key={f}>
              <line x1={padL} x2={W - padR} y1={y} y2={y} stroke="var(--border)" strokeWidth="1" strokeDasharray={f === 1 ? undefined : "2 4"} opacity={f === 1 ? 1 : 0.7} />
              {(f === 0 || f === 0.5 || f === 1) && (
                <text x={padL - 8} y={y + 3} fontSize="10" fill="var(--ink-muted)" textAnchor="end">
                  {formatMetricValue(tickVal, metric)}
                </text>
              )}
            </g>
          )
        })}
        {hovered !== null && <line x1={xAt(hovered)} x2={xAt(hovered)} y1={padT} y2={baseY} stroke={color} strokeWidth="1" strokeDasharray="3 3" opacity="0.55" />}
        {n > 0 && (
          <>
            <path className="trend-area" d={areaPath} fill={`url(#${gradId})`} />
            <path className="trend-line" d={linePath} fill="none" stroke={color} strokeWidth="1.8" strokeLinejoin="round" strokeLinecap="round" pathLength={1} />
            {pts.map((pt, i) => {
              const v = values[i]
              const isLast = i === n - 1
              const isHover = hovered === i
              if (v <= 0 && !isLast && !isHover) return null
              return <circle key={i} cx={pt.x} cy={pt.y} r={isHover ? 4.4 : isLast ? 3.4 : 2.6} fill="var(--bg-surface)" stroke={color} strokeWidth="1.8" className="trend-dot" />
            })}
          </>
        )}
        {!hasData && (
          <text x={W / 2} y={H / 2 + 4} textAnchor="middle" fontSize="11.5" fill="var(--ink-muted)">
            该时间范围内暂无请求
          </text>
        )}
        <TimeAxis series={series} hours={hours} xAt={xAt} height={H} />
      </svg>
      {hovered !== null && (
        <div className="trend-tooltip" style={{ left: `${Math.min(86, Math.max(14, hoverPct))}%` }}>
          <div className="trend-tooltip-time">
            {new Date(series[hovered].bucketMs).toLocaleString("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" })}
          </div>
          <div className="trend-tooltip-value" style={{ color }}>
            {metric === "requests" ? `${fmtInt(series[hovered].requests)} 次请求` : `${fmtInt(series[hovered].inputTokens + series[hovered].outputTokens)} Token`}
          </div>
          <div className="trend-tooltip-meta">
            {metric === "requests"
              ? `成功 ${fmtInt(series[hovered].requests - series[hovered].errors)} · 失败 ${fmtInt(series[hovered].errors)}`
              : `入 ${fmtInt(series[hovered].inputTokens)} · 出 ${fmtInt(series[hovered].outputTokens)}`}
          </div>
        </div>
      )}
    </div>
  )
}

function SpeedTrendChart({ buckets, hours }: { buckets: SpeedBucket[]; hours: number }) {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const series = fillSpeedSeries(buckets, hours)
  const tpsValues = series.map((b) => b.outputTokensPerSec || 0)
  const ttftValues = series.map((b) => b.avgTtftMs || 0)
  const maxTps = Math.max(1, ...tpsValues)
  const maxTtft = Math.max(1, ...ttftValues)
  const n = series.length
  const { W, H, padL, padR, padT, padB, baseY, xAt } = chartGeometry(n)
  const yTps = (v: number) => padT + (1 - v / maxTps) * (H - padT - padB)
  const yTtft = (v: number) => padT + (1 - v / maxTtft) * (H - padT - padB)
  const tpsPts = tpsValues.map((v, i) => ({ x: xAt(i), y: yTps(v) }))
  const ttftPts = ttftValues.map((v, i) => ({ x: xAt(i), y: yTtft(v) }))
  const tpsPath = smoothLinePath(tpsPts, padT, baseY)
  const ttftPath = smoothLinePath(ttftPts, padT, baseY)
  const areaPath = `${tpsPath} L ${xAt(n - 1).toFixed(1)} ${baseY} L ${xAt(0).toFixed(1)} ${baseY} Z`
  const hasData = tpsValues.some((v) => v > 0) || ttftValues.some((v) => v > 0)

  const handleMove = (e: React.MouseEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    const x = ((e.clientX - rect.left) / rect.width) * W
    const ratio = (x - padL) / Math.max(1, W - padL - padR)
    setHoverIdx(Math.max(0, Math.min(n - 1, Math.round(ratio * (n - 1)))))
  }
  const hovered = hoverIdx !== null && hoverIdx >= 0 && hoverIdx < n ? hoverIdx : null
  const hoverPct = hovered !== null ? (xAt(hovered) / W) * 100 : 0

  return (
    <div className="trend-chart-wrap" onMouseLeave={() => setHoverIdx(null)}>
      <svg
        key={`speed-${hours}-${n}`}
        viewBox={`0 0 ${W} ${H}`}
        style={{ width: "100%", height: "auto", display: "block" }}
        role="img"
        aria-label="TTFT 与输出速度趋势图"
        onMouseMove={handleMove}
      >
        <defs>
          <linearGradient id="speed-trend-fill" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="var(--accent)" stopOpacity="0.18" />
            <stop offset="100%" stopColor="var(--accent)" stopOpacity="0.02" />
          </linearGradient>
        </defs>
        {[0, 0.25, 0.5, 0.75, 1].map((f) => {
          const y = padT + f * (baseY - padT)
          return <line key={f} x1={padL} x2={W - padR} y1={y} y2={y} stroke="var(--border)" strokeWidth="1" strokeDasharray={f === 1 ? undefined : "2 4"} opacity={f === 1 ? 1 : 0.7} />
        })}
        {hovered !== null && <line x1={xAt(hovered)} x2={xAt(hovered)} y1={padT} y2={baseY} stroke="var(--ink-muted)" strokeWidth="1" strokeDasharray="3 3" opacity="0.55" />}
        <path className="trend-area" d={areaPath} fill="url(#speed-trend-fill)" />
        <path className="trend-line" d={tpsPath} fill="none" stroke="var(--accent)" strokeWidth="1.9" strokeLinejoin="round" strokeLinecap="round" pathLength={1} />
        <path className="trend-line" d={ttftPath} fill="none" stroke="#ff9500" strokeWidth="1.7" strokeDasharray="4 3" strokeLinejoin="round" strokeLinecap="round" pathLength={1} />
        {hovered !== null && (
          <>
            <circle cx={xAt(hovered)} cy={yTps(tpsValues[hovered])} r="4.2" fill="var(--bg-surface)" stroke="var(--accent)" strokeWidth="1.8" className="trend-dot" />
            <circle cx={xAt(hovered)} cy={yTtft(ttftValues[hovered])} r="3.8" fill="var(--bg-surface)" stroke="#ff9500" strokeWidth="1.8" className="trend-dot" />
          </>
        )}
        {!hasData && (
          <text x={W / 2} y={H / 2 + 4} textAnchor="middle" fontSize="11.5" fill="var(--ink-muted)">
            该时间范围内暂无可统计的流式请求
          </text>
        )}
        <TimeAxis series={series} hours={hours} xAt={xAt} height={H} />
      </svg>
      {hovered !== null && (
        <div className="trend-tooltip" style={{ left: `${Math.min(86, Math.max(14, hoverPct))}%` }}>
          <div className="trend-tooltip-time">
            {new Date(series[hovered].bucketMs).toLocaleString("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" })}
          </div>
          <div className="trend-tooltip-value" style={{ color: "var(--accent)" }}>
            输出速度 {fmtTps(series[hovered].outputTokensPerSec)} tokens/s
          </div>
          <div className="trend-tooltip-meta">
            TTFT {series[hovered].avgTtftMs > 0 ? `${Math.round(series[hovered].avgTtftMs)} ms` : "—"} · 样本 {fmtInt(series[hovered].speedSamples)}
          </div>
        </div>
      )}
    </div>
  )
}

function AdvancedAnalysis({ plugins, hours }: { plugins: PluginManifest[]; hours: number }) {
  const [open, setOpen] = useState(false)
  const [groupBy, setGroupBy] = useState("provider")
  const [dimensionStats, setDimensionStats] = useState<SpeedStats | null>(null)
  const providerName = (pluginId?: string, fallback?: string) => {
    const p = plugins.find((x) => x.id === pluginId)
    return p ? providerShortName(p) : fallback || pluginId || "未知来源"
  }
  useEffect(() => {
    if (!open) return
    let cancelled = false
    const bucketMs = hours <= 1 ? 300_000 : hours <= 24 ? 3600_000 : 21600_000
    api.statsSpeed(hours, bucketMs, groupBy)
      .then((stats) => {
        if (!cancelled) setDimensionStats(stats)
      })
      .catch(() => {
        if (!cancelled) setDimensionStats(null)
      })
    return () => {
      cancelled = true
    }
  }, [open, groupBy, hours])

  const activeStats = dimensionStats
  const groups = activeStats?.groups || []
  const slow = activeStats?.slowRequests?.slice(0, 5) || []
  const firstColumn = groupBy === "connection" ? "连接" : groupBy === "credential" || groupBy === "account" ? "账号" : groupBy === "model" ? "模型" : groupBy === "protocol" ? "协议" : "Provider"
  const groupLabel = (g: SpeedStats["groups"][number]) => {
    if (groupBy === "provider") return providerName(g.pluginId, g.label)
    if ((groupBy === "credential" || groupBy === "account") && g.connectionName) return `${g.connectionName} · ${shortCredential(g.credentialId)}`
    return g.label || "未知"
  }
  return (
    <div className={`panel advanced-analysis ${open ? "open" : ""}`}>
      <button type="button" className="advanced-analysis-head" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
        <div style={{ minWidth: 0 }}>
          <h2 className="section-title">高级分析</h2>
          <span className="section-note">按 Provider / 连接 / 账号 / 模型 / 协议查看速度对比</span>
        </div>
        <ChevronRight size={15} className="advanced-chevron" />
      </button>
      {open && (
        <div className="advanced-analysis-body">
          <div className="segmented segmented-sm" style={{ marginBottom: 10 }}>
            {([
              ["provider", "Provider"],
              ["connection", "连接"],
              ["account", "账号"],
              ["model", "模型"],
              ["protocol", "协议"],
            ] as [string, string][]).map(([id, label]) => (
              <button key={id} type="button" className={`segmented-btn ${groupBy === id ? "active" : ""}`} onClick={() => setGroupBy(id)}>
                {label}
              </button>
            ))}
          </div>
          {groups.length === 0 ? (
            <div className="empty-state" style={{ padding: "22px 12px" }}>
              <p className="empty-desc" style={{ marginBottom: 0 }}>暂无可统计的流式请求样本。</p>
            </div>
          ) : (
            <>
              <table className="data-table">
                <thead>
                  <tr>
                    <th>{firstColumn}</th>
                    <th className="right">请求</th>
                    <th className="right">平均 TTFT</th>
                    <th className="right">P95 TTFT</th>
                    <th className="right" title="tokens/s">速度</th>
                    <th className="right">成功率</th>
                  </tr>
                </thead>
                <tbody>
                  {groups.map((g) => (
                    <tr key={g.key}>
                      <td>{groupLabel(g)}</td>
                      <td className="right num">{fmtInt(g.requests)}</td>
                      <td className="right num">{g.avgTtftMs > 0 ? `${Math.round(g.avgTtftMs)} ms` : "—"}</td>
                      <td className="right num">{g.p95TtftMs > 0 ? `${Math.round(g.p95TtftMs)} ms` : "—"}</td>
                      <td className="right num">{g.outputTokensPerSec > 0 ? fmtTps(g.outputTokensPerSec) : "—"}</td>
                      <td className="right num">{g.requests > 0 ? `${g.successRate.toFixed(1)}%` : "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {slow.length > 0 && (
                <div style={{ marginTop: 14 }}>
                  <div className="section-header" style={{ marginBottom: 6 }}>
                    <h3 className="section-title">慢请求样本</h3>
                    <span className="section-note">按 TTFT 与低输出速度综合排序</span>
                  </div>
                  <table className="data-table">
                    <thead>
                      <tr>
                        <th>时间</th>
                        <th>模型</th>
                        <th>来源</th>
                        <th>账号</th>
                        <th className="right">TTFT</th>
                        <th className="right">生成耗时</th>
                        <th className="right" title="tokens/s">速度</th>
                      </tr>
                    </thead>
                    <tbody>
                      {slow.map((r, idx) => (
                        <tr key={`${r.timestampMs}-${idx}`}>
                          <td className="mono num">{fmtClock(r.timestampMs)}</td>
                          <td className="mono">{r.model}</td>
                          <td>{r.connectionName || providerName(r.pluginId, r.protocol)}</td>
                          <td className="mono">{shortCredential(r.credentialId)}</td>
                          <td className="right mono num">{fmtInt(r.ttftMs)} ms</td>
                          <td className="right mono num">{fmtLatency(r.generationMs)}</td>
                          <td className="right mono num">{fmtTps(r.outputTokensPerSec)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </>
          )}
        </div>
      )}
    </div>
  )
}

export function OverviewView({
  meta,
  overview,
  buckets,
  models,
  speedStats,
  connections,
  plugins,
  hours,
  onHoursChange,
  onRefresh,
  refreshing,
  advanced,
  onAddSource,
  onGoConnections,
  onGoTraffic,
}: Props) {
  const [metric, setMetric] = useState<ChartMetric>("speed")
  const [selectedModel, setSelectedModel] = useState("")
  const modelGroups = useMemo<ModelIdGroup[]>(() => {
    type Acc = ModelIdGroup & { seen: Set<string> }
    const groups = new Map<string, Acc>()
    for (const conn of connections) {
      if (!conn.enabled) continue
      const plugin = plugins.find((p) => p.id === conn.pluginId) ?? plugins.find((p) => p.protocols.includes(conn.protocol))
      const compatible = plugin?.category === "compatible"
      const key = compatible ? `${conn.pluginId || conn.protocol}::${conn.baseUrl || conn.name}` : conn.pluginId || conn.protocol
      let group = groups.get(key)
      if (!group) {
        const meta = connectionProviderMeta(conn, plugins)
        const providerName = compatible ? conn.name || meta.displayName : plugin ? providerShortName(plugin) : meta.displayName
        group = {
          key,
          providerName,
          pluginId: conn.pluginId,
          protocol: conn.protocol,
          monogram: meta.monogram,
          brandColor: meta.brandColor,
          accountCount: 0,
          modelIds: [],
          seen: new Set<string>(),
        }
        groups.set(key, group)
      }
      group.accountCount++
      const prefix = conn.modelPrefix ? conn.modelPrefix.replace(/\/+$/, "") + "/" : ""
      for (const m of conn.models || []) {
        if (!m.enabled) continue
        const id = `${prefix}${m.publicId}`
        if (!id || group.seen.has(id)) continue
        group.seen.add(id)
        group.modelIds.push(id)
      }
    }
    return Array.from(groups.values()).map((g) => ({
      key: g.key,
      providerName: g.providerName,
      pluginId: g.pluginId,
      protocol: g.protocol,
      monogram: g.monogram,
      brandColor: g.brandColor,
      accountCount: g.accountCount,
      modelIds: g.modelIds,
    }))
  }, [connections, plugins])

  const totalReqs = overview?.totalRequests ?? 0
  const successReqs = overview?.successRequests ?? 0
  const errorReqs = overview?.errorRequests ?? 0
  const successRate = totalReqs > 0 ? successReqs / totalReqs * 100 : 0
  const speed = speedStats?.summary
  const avgTtft = speed?.avgTtftMs || 0
  const avgTps = speed?.avgOutputTokensPerSec || 0
  const metricDesc =
    metric === "requests"
      ? hours <= 1 ? "每 5 分钟请求数" : hours <= 24 ? "每小时请求数" : "每 6 小时请求数"
      : metric === "tokens"
        ? "Token 消耗（输入 + 输出）"
        : "TTFT 与输出速度（成功流式请求）"

  return (
    <div className={`overview-page ${refreshing ? "refreshing" : ""}`}>
      <ToolbarPortal>
        <div className="segmented">
          {[
            { value: 1, label: "1 小时" },
            { value: 24, label: "24 小时" },
            { value: 168, label: "7 天" },
          ].map((opt) => (
            <button key={opt.value} type="button" className={`segmented-btn ${hours === opt.value ? "active" : ""}`} onClick={() => onHoursChange(opt.value)}>
              {opt.label}
            </button>
          ))}
        </div>
        <button type="button" className="toolbar-btn" onClick={onRefresh} disabled={refreshing} title="刷新">
          <RefreshCw size={15} className={refreshing ? "spin-icon" : undefined} />
        </button>
      </ToolbarPortal>

      {connections.length === 0 && (
        <div className="onboard-banner">
          <div className="onboard-icon">
            <Plug size={22} />
          </div>
          <div style={{ flex: 1 }}>
            <div style={{ fontWeight: 600, fontSize: 14 }}>3 步接通你的第一个模型账号</div>
            <div style={{ fontSize: 12.5, color: "var(--ink-secondary)", marginTop: 3 }}>
              ① 选择平台（或一键导入本机已登录账号） → ② 浏览器授权 → ③ 一键接入 Claude Code / Codex
            </div>
          </div>
          <button type="button" className="btn btn-primary" style={{ height: 32 }} onClick={onAddSource}>
            <Plus size={14} />
            添加模型来源
          </button>
        </div>
      )}

      <section className="section">
        <div className="overview-section-heading">运行状态</div>
        <div className="metric-strip">
          <div className="metric-cell">
            <div className="metric-top"><span className="metric-label">请求总数</span><span className="metric-icon tone-blue"><Activity size={13} /></span></div>
            <div className="metric-value num"><AnimatedNumber value={totalReqs} comma /></div>
            <div className="metric-detail">成功 {fmtInt(successReqs)} · 失败 {fmtInt(errorReqs)}</div>
          </div>
          <div className="metric-cell">
            <div className="metric-top"><span className="metric-label">成功率</span><span className="metric-icon tone-green"><CheckCircle2 size={13} /></span></div>
            <div className="metric-value num">{totalReqs > 0 ? <AnimatedNumber value={successRate} decimals={1} suffix="%" /> : "—"}</div>
            <div className="metric-detail">HTTP 200 正常响应占比</div>
          </div>
          <div className="metric-cell">
            <div className="metric-top"><span className="metric-label">平均 TTFT</span><span className="metric-icon tone-purple"><Timer size={13} /></span></div>
            <div className="metric-value num">{avgTtft > 0 ? <AnimatedNumber value={avgTtft} suffix=" ms" /> : "—"}</div>
            <div className="metric-detail">首 Token 响应平均延迟</div>
          </div>
          <div className="metric-cell">
            <div className="metric-top"><span className="metric-label">平均输出速度</span><span className="metric-icon tone-orange"><Zap size={13} /></span></div>
            <div className="metric-value num">{avgTps > 0 ? <AnimatedNumber value={avgTps} decimals={1} suffix=" tokens/s" /> : "—"}</div>
            <div className="metric-detail">流式生成平均吞吐速度</div>
          </div>
        </div>
      </section>

      <section className="section">
        <div className="panel panel-pad chart-panel overview-card">
          <div className="section-header" style={{ alignItems: "center", marginBottom: 6 }}>
            <div style={{ display: "flex", alignItems: "baseline", gap: 10, minWidth: 0 }}>
              <h2 className="section-title">请求趋势</h2>
              <span className="chart-subtitle">
                <span className="chart-legend-dot" />
                {metricDesc}
              </span>
            </div>
            <div className="segmented segmented-sm">
              {([
                ["requests", "请求"],
                ["tokens", "Token"],
                ["speed", "速度"],
              ] as [ChartMetric, string][]).map(([id, label]) => (
                <button key={id} type="button" className={`segmented-btn ${metric === id ? "active" : ""}`} onClick={() => setMetric(id)}>
                  {label}
                </button>
              ))}
            </div>
          </div>
          {metric === "speed" ? (
            <SpeedTrendChart buckets={speedStats?.buckets || []} hours={hours} />
          ) : buckets.length === 0 || (metric === "requests" && totalReqs === 0) ? (
            <div className="empty-state" style={{ padding: "36px 12px" }}>
              <p className="empty-title">还没有请求记录</p>
              <p className="empty-desc">接入编码工具后，每次调用的耗时与 Token 都会显示在这里。</p>
            </div>
          ) : (
            <div style={{ paddingTop: 4 }}>
              <TrendChart buckets={buckets} hours={hours} metric={metric} />
            </div>
          )}
        </div>
      </section>

      <section className="section split-grid">
        <AgentConnectPanel variant="compact" selectedModel={selectedModel} sourceCount={connections.length} />
        <SourceListPanel connections={connections} plugins={plugins} speedStats={speedStats} onAddSource={onAddSource} onGoConnections={onGoConnections} />
      </section>

      <section className="section">
        <ModelIdsCard groups={modelGroups} selectedModel={selectedModel} onSelect={setSelectedModel} />
      </section>

      <section className="section">
        <RecentRequestsPanel overview={overview} hours={hours} onGoTraffic={onGoTraffic} />
      </section>

      <section className="section">
        <AdvancedAnalysis plugins={plugins} hours={hours} />
      </section>

      {advanced && (
        <section className="section">
          <div className="section-header">
            <h2 className="section-title">运行时诊断</h2>
          </div>
          <div className="settings-group">
            <div className="settings-row">
              <span className="settings-row-label">跨协议转换次数</span>
              <span className="settings-row-control num mono">{fmtInt(overview?.translatedCount)}</span>
            </div>
            <div className="settings-row">
              <span className="settings-row-label">Go Heap / Goroutines</span>
              <span className="settings-row-control num mono">
                {meta ? `${meta.heapAllocMB.toFixed(1)} MB` : "—"} / {meta?.goroutines ?? 0}
              </span>
            </div>
            <div className="settings-row">
              <span className="settings-row-label">模型统计行数</span>
              <span className="settings-row-control num mono">{fmtInt(models.length)}</span>
            </div>
            <div className="settings-row">
              <span className="settings-row-label">版本与模式</span>
              <span className="settings-row-control mono">{meta ? `${meta.version} (${meta.mode})` : "—"}</span>
            </div>
          </div>
        </section>
      )}
    </div>
  )
}
