import { useEffect, useMemo, useState } from "react"
import { Plug, Plus, RefreshCw } from "lucide-react"
import { api } from "../api/client"
import type {
  MetaResponse,
  ModelStats,
  PluginManifest,
  ProviderConnection,
  RequestLogEntry,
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

type ChartMetric = "requests" | "tokens" | "latency"

function SourceListPanel({
  connections,
  plugins,
  onAddSource,
  onGoConnections,
}: {
  connections: ProviderConnection[]
  plugins: PluginManifest[]
  onAddSource: () => void
  onGoConnections: () => void
}) {
  const shown = connections.slice(0, 4)
  return (
    <div className="panel panel-pad">
      <div className="section-header" style={{ alignItems: "center", marginBottom: 8 }}>
        <h2 className="section-title">模型来源</h2>
        <button type="button" className="btn btn-primary btn-sm" onClick={onAddSource}>
          <Plus size={12} />
          添加来源
        </button>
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
                <button type="button" className="link-btn" onClick={onGoConnections}>
                  管理
                </button>
              </div>
            )
          })}
          {connections.length > shown.length && (
            <button type="button" className="link-btn" style={{ alignSelf: "flex-start", padding: "4px 2px 0" }} onClick={onGoConnections}>
              查看全部 {connections.length} 个来源
            </button>
          )}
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
    <div className="panel">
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
        <table className="data-table recent-table">
          <thead>
            <tr>
              <th>时间</th>
              <th>模型</th>
              <th>协议</th>
              <th>来源</th>
              <th>状态</th>
              <th className="right">耗时</th>
              <th className="right">Token</th>
            </tr>
          </thead>
          <tbody>
            {logs.map((row, idx) => {
              const ok = row.statusCode >= 200 && row.statusCode < 400
              const tone = ok ? "ok" : row.statusCode === 429 ? "warn" : "err"
              return (
                <tr key={`${row.id ?? row.timestampMs}-${idx}`} onClick={onGoTraffic} style={{ cursor: "default" }}>
                  <td className="mono num">{fmtClock(row.timestampMs)}</td>
                  <td className="mono">{row.model || "—"}</td>
                  <td>
                    <span className="code-tag">{row.protocol || "—"}</span>
                  </td>
                  <td>{row.connectionName || row.connectionId || "—"}</td>
                  <td>
                    <span className={`status-badge ${tone}`}>{row.statusCode || "ERR"}</span>
                  </td>
                  <td className="right mono num">{fmtLatency(row.durationMs)}</td>
                  <td className="right mono num">{fmtInt(row.inputTokens + row.outputTokens)}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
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

function formatMetricValue(v: number, metric: ChartMetric): string {
  if (metric === "requests") return fmtInt(v)
  if (metric === "tokens") return fmtTokens(v)
  if (v >= 1000) return `${(v / 1000).toFixed(1)}s`
  return `${Math.round(v)}ms`
}

function TrendChart({ buckets, hours, metric }: { buckets: StatsBucket[]; hours: number; metric: ChartMetric }) {
  const W = 640
  const H = 184
  const padL = 46
  const padR = 12
  const padT = 14
  const padB = 26
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)

  // The gateway only returns non-empty buckets; fill the full selected window so the chart always has a timeline.
  const bucketMs = hours <= 1 ? 300_000 : hours <= 24 ? 3_600_000 : 21_600_000
  const count = Math.max(2, Math.round((hours * 3_600_000) / bucketMs))
  const endBucket = Math.floor(Date.now() / bucketMs) * bucketMs
  const byTs = new Map<number, StatsBucket>()
  for (const b of buckets) {
    byTs.set(Math.floor(b.bucketMs / bucketMs) * bucketMs, b)
  }
  const series: StatsBucket[] = Array.from({ length: count }, (_, i) => {
    const ts = endBucket - (count - 1 - i) * bucketMs
    return byTs.get(ts) ?? { bucketMs: ts, requests: 0, errors: 0, inputTokens: 0, outputTokens: 0, avgDurationMs: 0 }
  })

  const values = series.map((b) =>
    metric === "requests" ? b.requests : metric === "tokens" ? b.inputTokens + b.outputTokens : b.avgDurationMs || 0,
  )
  const max = Math.max(1, ...values)
  const n = values.length
  const baseY = H - padB
  const xAt = (i: number) => (n <= 1 ? W / 2 : padL + (i * (W - padL - padR)) / (n - 1))
  const yAt = (v: number) => padT + (1 - v / max) * (H - padT - padB)
  const pts = values.map((v, i) => ({ x: xAt(i), y: yAt(v) }))
  const linePath = smoothLinePath(pts, padT, baseY)
  const areaPath = n > 0 ? `${linePath} L ${xAt(n - 1).toFixed(1)} ${baseY} L ${xAt(0).toFixed(1)} ${baseY} Z` : ""
  const gridFracs = [0, 0.25, 0.5, 0.75, 1]
  const labelIdx = Array.from(new Set([0, Math.round((n - 1) / 4), Math.round((n - 1) / 2), Math.round(((n - 1) * 3) / 4), n - 1]))
  const hasData = values.some((v) => v > 0)
  const gradId = `trend-fill-${metric}`
  const color = metric === "requests" ? "var(--accent)" : metric === "tokens" ? "#34c759" : "#ff9500"

  const handleMove = (e: React.MouseEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    const x = ((e.clientX - rect.left) / rect.width) * W
    const ratio = (x - padL) / Math.max(1, W - padL - padR)
    const idx = Math.max(0, Math.min(n - 1, Math.round(ratio * (n - 1))))
    setHoverIdx(idx)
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
              <line
                x1={padL}
                x2={W - padR}
                y1={y}
                y2={y}
                stroke="var(--border)"
                strokeWidth="1"
                strokeDasharray={f === 1 ? undefined : "2 4"}
                opacity={f === 1 ? 1 : 0.7}
              />
              {(f === 0 || f === 0.5 || f === 1) && (
                <text x={padL - 8} y={y + 3} fontSize="10" fill="var(--ink-muted)" textAnchor="end">
                  {formatMetricValue(tickVal, metric)}
                </text>
              )}
            </g>
          )
        })}
        {hovered !== null && (
          <line
            x1={xAt(hovered)}
            x2={xAt(hovered)}
            y1={padT}
            y2={baseY}
            stroke={color}
            strokeWidth="1"
            strokeDasharray="3 3"
            opacity="0.55"
          />
        )}
        {n > 0 && (
          <>
            <path className="trend-area" d={areaPath} fill={`url(#${gradId})`} />
            <path
              className="trend-line"
              d={linePath}
              fill="none"
              stroke={color}
              strokeWidth="1.8"
              strokeLinejoin="round"
              strokeLinecap="round"
              pathLength={1}
            />
            {pts.map((pt, i) => {
              const v = values[i]
              const isLast = i === n - 1
              const isHover = hovered === i
              if (v <= 0 && !isLast && !isHover) return null
              return (
                <circle
                  key={i}
                  cx={pt.x}
                  cy={pt.y}
                  r={isHover ? 4.4 : isLast ? 3.4 : 2.6}
                  fill="var(--bg-surface)"
                  stroke={color}
                  strokeWidth="1.8"
                  className="trend-dot"
                />
              )
            })}
          </>
        )}
        {!hasData && (
          <text x={W / 2} y={H / 2 + 4} textAnchor="middle" fontSize="11.5" fill="var(--ink-muted)">
            该时间范围内暂无请求
          </text>
        )}
        {labelIdx.map((i, k) => (
          <text
            key={i}
            x={xAt(i)}
            y={H - 6}
            fontSize="10"
            fill="var(--ink-muted)"
            textAnchor={k === 0 ? "start" : k === labelIdx.length - 1 ? "end" : "middle"}
          >
            {k === labelIdx.length - 1 ? "现在" : fmtHourLabel(series[i].bucketMs, hours)}
          </text>
        ))}
      </svg>
      {hovered !== null && (
        <div
          className="trend-tooltip"
          style={{ left: `${Math.min(86, Math.max(14, hoverPct))}%` }}
        >
          <div className="trend-tooltip-time">
            {new Date(series[hovered].bucketMs).toLocaleString("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" })}
          </div>
          <div className="trend-tooltip-value" style={{ color }}>
            {metric === "requests"
              ? `${fmtInt(series[hovered].requests)} 次请求`
              : metric === "tokens"
                ? `${fmtInt(series[hovered].inputTokens + series[hovered].outputTokens)} Token`
                : `${Math.round(series[hovered].avgDurationMs || 0)} ms`}
          </div>
          <div className="trend-tooltip-meta">
            {metric === "requests"
              ? `成功 ${fmtInt(series[hovered].requests - series[hovered].errors)} · 失败 ${fmtInt(series[hovered].errors)}`
              : metric === "tokens"
                ? `入 ${fmtInt(series[hovered].inputTokens)} · 出 ${fmtInt(series[hovered].outputTokens)}`
                : `请求数 ${fmtInt(series[hovered].requests)}`}
          </div>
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
  const [metric, setMetric] = useState<ChartMetric>("requests")
  const [selectedModel, setSelectedModel] = useState("")
  const modelGroups = useMemo<ModelIdGroup[]>(() => {
    type Acc = ModelIdGroup & { seen: Set<string> }
    const groups = new Map<string, Acc>()
    for (const conn of connections) {
      if (!conn.enabled) continue
      const plugin = plugins.find((p) => p.id === conn.pluginId) ?? plugins.find((p) => p.protocols.includes(conn.protocol))
      const compatible = plugin?.category === "compatible"
      // Built-in providers merge all accounts into one group; compatible
      // endpoints are grouped by base URL so different upstreams stay separate.
      const key = compatible
        ? `${conn.pluginId || conn.protocol}::${conn.baseUrl || conn.name}`
        : conn.pluginId || conn.protocol
      let group = groups.get(key)
      if (!group) {
        const meta = connectionProviderMeta(conn, plugins)
        const providerName = compatible
          ? conn.name || meta.displayName
          : plugin
            ? providerShortName(plugin)
            : meta.displayName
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
  const okRate = totalReqs > 0 ? `${((successReqs / totalReqs) * 100).toFixed(1)}%` : "—"
  const totalTokens = (overview?.inputTokens ?? 0) + (overview?.outputTokens ?? 0)
  const avgMs = overview?.avgDurationMs ?? 0
  const avgTtft = overview?.avgTtftMs ?? 0
  const metricDesc =
    metric === "requests"
      ? hours <= 1
        ? "每 5 分钟请求数"
        : hours <= 24
          ? "每小时请求数"
          : "每 6 小时请求数"
      : metric === "tokens"
        ? "Token 消耗（输入 + 输出）"
        : "平均延迟（每次请求）"

  return (
    <div>
      <ToolbarPortal>
        <div className="segmented">
          {[
            { value: 1, label: "1 小时" },
            { value: 24, label: "24 小时" },
            { value: 168, label: "7 天" },
          ].map((opt) => (
            <button
              key={opt.value}
              type="button"
              className={`segmented-btn ${hours === opt.value ? "active" : ""}`}
              onClick={() => onHoursChange(opt.value)}
            >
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
        <div className="metric-strip">
          <div className="metric-cell">
            <div className="metric-label">请求总数</div>
            <div className="metric-value num">{fmtInt(totalReqs)}</div>
            <div className="metric-detail">
              成功 {fmtInt(successReqs)} · 失败 {fmtInt(errorReqs)}
            </div>
          </div>
          <div className="metric-cell">
            <div className="metric-label">成功率</div>
            <div className="metric-value num">{okRate}</div>
            <div className="metric-detail">{totalReqs > 0 ? `近 ${hours} 小时统计` : "暂无请求"}</div>
          </div>
          <div className="metric-cell">
            <div className="metric-label">平均延迟</div>
            <div className="metric-value num">
              {avgMs > 0 ? (avgMs / 1000).toFixed(2) : "—"}
              {avgMs > 0 && <span className="metric-unit">s</span>}
            </div>
            <div className="metric-detail">首字 {avgTtft > 0 ? `${Math.round(avgTtft)} ms` : "未记录"}</div>
          </div>
          <div className="metric-cell">
            <div className="metric-label">Token 消耗</div>
            <div className="metric-value num">{fmtTokens(totalTokens)}</div>
            <div className="metric-detail">
              入 {fmtTokens(overview?.inputTokens)} · 出 {fmtTokens(overview?.outputTokens)}
            </div>
          </div>
        </div>
      </section>

      <section className="section">
        <div className="panel panel-pad chart-panel">
          <div className="section-header" style={{ alignItems: "center", marginBottom: 6 }}>
            <div style={{ display: "flex", alignItems: "baseline", gap: 10, minWidth: 0 }}>
              <h2 className="section-title">请求量</h2>
              <span className="chart-subtitle">
                <span className="chart-legend-dot" />
                {metricDesc}
              </span>
            </div>
            <div className="segmented segmented-sm">
              <button
                type="button"
                className={`segmented-btn ${metric === "requests" ? "active" : ""}`}
                onClick={() => setMetric("requests")}
              >
                请求
              </button>
              <button
                type="button"
                className={`segmented-btn ${metric === "tokens" ? "active" : ""}`}
                onClick={() => setMetric("tokens")}
              >
                Token
              </button>
              <button
                type="button"
                className={`segmented-btn ${metric === "latency" ? "active" : ""}`}
                onClick={() => setMetric("latency")}
              >
                延迟
              </button>
            </div>
          </div>
          {buckets.length === 0 || (metric === "requests" && totalReqs === 0) ? (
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
        <AgentConnectPanel variant="compact" selectedModel={selectedModel} />
        <SourceListPanel
          connections={connections}
          plugins={plugins}
          onAddSource={onAddSource}
          onGoConnections={onGoConnections}
        />
      </section>

      <section className="section">
        <ModelIdsCard groups={modelGroups} selectedModel={selectedModel} onSelect={setSelectedModel} />
      </section>

      <section className="section">
        <RecentRequestsPanel overview={overview} hours={hours} onGoTraffic={onGoTraffic} />
      </section>

      {advanced && (
        <>
          <section className="section">
            <div className="section-header">
              <h2 className="section-title">模型用量分布</h2>
              <span className="section-note">高级诊断</span>
            </div>
            <div className="table-wrap">
              {models.length === 0 ? (
                <div className="empty-state">
                  <p className="empty-title">暂无模型调用数据</p>
                </div>
              ) : (
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>模型 ID</th>
                      <th>协议</th>
                      <th className="right">请求</th>
                      <th className="right">错误</th>
                      <th className="right">输入</th>
                      <th className="right">输出</th>
                      <th className="right">延迟</th>
                    </tr>
                  </thead>
                  <tbody>
                    {models.map((m) => (
                      <tr key={`${m.model}-${m.protocol}`}>
                        <td className="mono" style={{ fontSize: 12 }}>
                          {m.model}
                        </td>
                        <td>
                          <span className="code-tag">{m.protocol}</span>
                        </td>
                        <td className="right num">{fmtInt(m.requests)}</td>
                        <td className="right num">{fmtInt(m.errors)}</td>
                        <td className="right num">{fmtInt(m.inputTokens)}</td>
                        <td className="right num">{fmtInt(m.outputTokens)}</td>
                        <td className="right num">{Math.round(m.avgDurationMs)} ms</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>
          </section>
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
                <span className="settings-row-label">版本与模式</span>
                <span className="settings-row-control mono">{meta ? `${meta.version} (${meta.mode})` : "—"}</span>
              </div>
            </div>
          </section>
        </>
      )}
    </div>
  )
}
