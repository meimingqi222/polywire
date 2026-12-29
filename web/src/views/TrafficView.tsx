import { useEffect, useMemo, useState } from "react"
import { Check, Copy, Pause, Play, Search, X } from "lucide-react"
import { api, subscribeRequestLogs } from "../api/client"
import type { RequestLogEntry } from "../api/types"
import { ToolbarPortal } from "../components/ToolbarContext"
import { fmtClock, fmtInt, fmtLatency } from "../lib/format"

type InspTab = "overview" | "request" | "response" | "headers"
type StatusFilter = "all" | "ok" | "err"

const INSP_TABS: { id: InspTab; label: string }[] = [
  { id: "overview", label: "概览" },
  { id: "request", label: "请求" },
  { id: "response", label: "响应" },
  { id: "headers", label: "头" },
]

// Every request recorded in the request log is an inference call (server only logs POST inference routes).
const RECORDED_METHOD = "POST"

function entryKey(r: RequestLogEntry): string {
  return `${r.timestampMs}-${r.model}-${r.connectionId ?? ""}-${r.statusCode}-${r.durationMs}`
}

function statusTone(code: number): "ok" | "warn" | "err" {
  if (code >= 200 && code < 400) return "ok"
  if (code === 429) return "warn"
  return "err"
}

function statusLabel(code: number): string {
  if (!code) return "ERR"
  return `${code}`
}

function pruneUndefined(obj: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(obj)) {
    if (v !== undefined && v !== null && v !== "" && !(typeof v === "number" && Number.isNaN(v))) out[k] = v
  }
  return out
}

function prettyBody(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ""
  if (trimmed.startsWith("{") || trimmed.startsWith("[")) {
    try {
      return JSON.stringify(JSON.parse(trimmed), null, 2)
    } catch {
      return trimmed
    }
  }
  return trimmed
}

function HeaderTable({ title, headers }: { title: string; headers?: Record<string, string> }) {
  const entries = Object.entries(headers || {}).sort(([a], [b]) => a.localeCompare(b))
  return (
    <div className="header-block">
      <div className="inspector-section-title">{title}</div>
      {entries.length === 0 ? (
        <div className="inspector-note">未采集到{title}。</div>
      ) : (
        <div className="header-kv-list">
          {entries.map(([k, v]) => (
            <div className="header-kv" key={k}>
              <span className="header-k mono">{k}</span>
              <span className="header-v mono">{v}</span>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function payloadFor(entry: RequestLogEntry, tab: InspTab): Record<string, unknown> {
  if (tab === "request") {
    return pruneUndefined({
      model: entry.model,
      upstreamModel: entry.upstreamModel,
      sourceEndpoint: entry.sourceEndpoint,
      targetEndpoint: entry.targetEndpoint,
      stream: entry.stream,
      translated: entry.translated,
      protocol: entry.protocol,
    })
  }
  if (tab === "response") {
    return pruneUndefined({
      statusCode: entry.statusCode,
      errorMessage: entry.errorMessage,
      durationMs: entry.durationMs,
      ttftMs: entry.ttftMs,
      translationMs: entry.translationMs,
      inputTokens: entry.inputTokens,
      outputTokens: entry.outputTokens,
      cacheReadTokens: entry.cacheReadTokens,
      cacheWriteTokens: entry.cacheWriteTokens,
    })
  }
  if (tab === "headers") {
    return pruneUndefined({
      requestHeaders: entry.requestHeaders,
      responseHeaders: entry.responseHeaders,
      protocol: entry.protocol,
      connectionId: entry.connectionId,
      connectionName: entry.connectionName,
      credentialId: entry.credentialId,
      userId: entry.userId,
    })
  }
  return pruneUndefined({
    id: entry.id,
    timestampMs: entry.timestampMs,
    model: entry.model,
    upstreamModel: entry.upstreamModel,
    sourceEndpoint: entry.sourceEndpoint,
    targetEndpoint: entry.targetEndpoint,
    protocol: entry.protocol,
    connectionName: entry.connectionName,
    statusCode: entry.statusCode,
    errorMessage: entry.errorMessage,
    stream: entry.stream,
    translated: entry.translated,
    inputTokens: entry.inputTokens,
    outputTokens: entry.outputTokens,
    cacheReadTokens: entry.cacheReadTokens,
    cacheWriteTokens: entry.cacheWriteTokens,
    durationMs: entry.durationMs,
    ttftMs: entry.ttftMs,
    translationMs: entry.translationMs,
  })
}

function Inspector({ entry, advanced, onClose }: { entry: RequestLogEntry | null; advanced: boolean; onClose: () => void }) {
  const [tab, setTab] = useState<InspTab>("overview")
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    setTab("overview")
  }, [entry ? entryKey(entry) : ""])

  if (!entry) {
    return (
      <aside className="traffic-inspector">
        <div className="inspector-empty">
          <p className="empty-title">请求详情</p>
          <p className="empty-desc">在左侧选择一条请求，查看元信息、耗时时间线与已记录的 JSON 元数据。</p>
        </div>
      </aside>
    )
  }

  const tone = statusTone(entry.statusCode)
  const payload = payloadFor(entry, tab)
  const json = JSON.stringify(payload, null, 2)

  const copyJson = async () => {
    try {
      await navigator.clipboard.writeText(json)
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    } catch {
      // ignore
    }
  }

  const duration = Math.max(1, entry.durationMs)
  const hasTtft = typeof entry.ttftMs === "number" && entry.ttftMs > 0
  const genMs = hasTtft ? Math.max(0, entry.durationMs - (entry.ttftMs ?? 0)) : 0
  const pct = (ms: number) => `${Math.min(100, Math.max(2, Math.round((ms / duration) * 100)))}%`

  return (
    <aside className="traffic-inspector">
      <div className="inspector-head">
        <div className="inspector-head-title">
          <span className="mono">{RECORDED_METHOD}</span>
          <span className="mono inspector-path" title={entry.sourceEndpoint}>
            {entry.sourceEndpoint || "—"}
          </span>
          <span className={`status-badge ${tone}`}>{statusLabel(entry.statusCode)}</span>
        </div>
        <div className="inspector-head-actions">
          <button type="button" className="icon-btn" style={{ width: 24, height: 24 }} title="复制元数据" onClick={copyJson}>
            {copied ? <Check size={13} /> : <Copy size={13} />}
          </button>
          <button type="button" className="icon-btn" style={{ width: 24, height: 24 }} title="关闭详情" onClick={onClose}>
            <X size={14} />
          </button>
        </div>
      </div>

      <div className="inspector-tabs">
        <div className="segmented inspector-segmented">
          {INSP_TABS.map((t) => (
            <button
              key={t.id}
              type="button"
              className={`segmented-btn ${tab === t.id ? "active" : ""}`}
              onClick={() => setTab(t.id)}
            >
              {t.label}
            </button>
          ))}
        </div>
      </div>

      <div className="inspector-body">
        {tab === "overview" && (
          <>
            <div className="meta-grid">
              <div className="meta-cell">
                <span className="meta-label">模型</span>
                <span className="meta-value mono">{entry.model || "—"}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">来源</span>
                <span className="meta-value">{entry.connectionName || entry.connectionId || "—"}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">上游模型</span>
                <span className="meta-value mono">{entry.upstreamModel || "—"}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">耗时</span>
                <span className="meta-value mono">{fmtLatency(entry.durationMs)}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">首 Token</span>
                <span className="meta-value mono">{hasTtft ? fmtLatency(entry.ttftMs) : "未记录"}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">协议</span>
                <span className="meta-value mono">{entry.protocol || "—"}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">输入 Token</span>
                <span className="meta-value mono num">{fmtInt(entry.inputTokens)}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">输出 Token</span>
                <span className="meta-value mono num">{fmtInt(entry.outputTokens)}</span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">缓存读取 / 写入</span>
                <span className="meta-value mono num">
                  {fmtInt(entry.cacheReadTokens)} / {fmtInt(entry.cacheWriteTokens)}
                </span>
              </div>
              <div className="meta-cell">
                <span className="meta-label">流式 / 转换</span>
                <span className="meta-value">
                  {entry.stream ? "SSE" : "JSON"} · {entry.translated ? "跨协议转换" : "直通"}
                </span>
              </div>
              {advanced && (
                <>
                  <div className="meta-cell">
                    <span className="meta-label">凭证 ID</span>
                    <span className="meta-value mono">{entry.credentialId || "—"}</span>
                  </div>
                  <div className="meta-cell">
                    <span className="meta-label">用户</span>
                    <span className="meta-value mono">{entry.userId || "—"}</span>
                  </div>
                </>
              )}
            </div>

            <div className="inspector-section-title">时间线</div>
            <div className="timeline">
              {hasTtft ? (
                <>
                  <div className="timeline-row">
                    <span className="timeline-label">首 Token</span>
                    <span className="timeline-track">
                      <span className="timeline-fill" style={{ width: pct(entry.ttftMs ?? 0) }} />
                    </span>
                    <span className="timeline-value mono num">{fmtLatency(entry.ttftMs)}</span>
                  </div>
                  <div className="timeline-row">
                    <span className="timeline-label">生成</span>
                    <span className="timeline-track">
                      <span className="timeline-fill ok" style={{ width: pct(genMs) }} />
                    </span>
                    <span className="timeline-value mono num">{fmtLatency(genMs)}</span>
                  </div>
                </>
              ) : (
                <div className="timeline-row">
                  <span className="timeline-label">总耗时</span>
                  <span className="timeline-track">
                    <span className="timeline-fill" style={{ width: "100%" }} />
                  </span>
                  <span className="timeline-value mono num">{fmtLatency(entry.durationMs)}</span>
                </div>
              )}
              {typeof entry.translationMs === "number" && entry.translationMs > 0 && (
                <div className="timeline-row">
                  <span className="timeline-label">协议转换</span>
                  <span className="timeline-track">
                    <span className="timeline-fill alt" style={{ width: pct(entry.translationMs) }} />
                  </span>
                  <span className="timeline-value mono num">{fmtLatency(entry.translationMs)}</span>
                </div>
              )}
              {!hasTtft && (
                <p className="timeline-note">首 Token 时间未记录（非流式请求或未采集）。</p>
              )}
            </div>
          </>
        )}

        {tab === "request" && (
          entry.requestBody ? (
            <div className="body-block">
              <div className="inspector-section-title">请求正文{entry.bodiesTruncated ? "（已截断）" : ""}</div>
              <pre className="code-block body-preview">{prettyBody(entry.requestBody)}</pre>
            </div>
          ) : (
            <div className="inspector-note">
              请求正文未采集；当前采集力度可能为「仅元数据 / 仅头信息」，可在 设置 → 请求日志与数据采集 中调整为「完整」。
            </div>
          )
        )}
        {tab === "response" && (
          <>
            {entry.errorMessage && (
              <div className="inspector-error mono">{entry.errorMessage}</div>
            )}
            {entry.responseBody ? (
              <div className="body-block">
                <div className="inspector-section-title">响应正文{entry.bodiesTruncated ? "（已截断）" : ""}</div>
                <pre className="code-block body-preview">{prettyBody(entry.responseBody)}</pre>
              </div>
            ) : (
              <div className="inspector-note">
                响应正文未采集；当前采集力度可能为「仅元数据 / 仅头信息」，或该请求在采集前被中断。
              </div>
            )}
          </>
        )}
        {tab === "headers" && (
          <>
            <HeaderTable title="请求头" headers={entry.requestHeaders} />
            <HeaderTable title="响应头" headers={entry.responseHeaders} />
            {!entry.requestHeaders && !entry.responseHeaders && (
              <div className="inspector-note">
                请求头 / 响应头未采集；可在 设置 → 请求日志与数据采集 中调整为「完整」或「仅头信息」。
              </div>
            )}
          </>
        )}

        <div className="inspector-section-head">
          <span className="inspector-section-title" style={{ margin: 0 }}>
            {tab === "overview" ? "记录元数据" : tab === "request" ? "请求元数据" : tab === "response" ? "响应元数据" : "头信息与关联标识"}
          </span>
          <button type="button" className="btn btn-sm" onClick={copyJson}>
            {copied ? <Check size={11} /> : <Copy size={11} />}
            {copied ? "已复制" : "复制"}
          </button>
        </div>
        <pre className="code-block json-preview">{json}</pre>
      </div>
    </aside>
  )
}

export function TrafficView({ advanced }: { advanced: boolean }) {
  const [logs, setLogs] = useState<RequestLogEntry[]>([])
  const [live, setLive] = useState(true)
  const [connected, setConnected] = useState(false)
  const [selectedKey, setSelectedKey] = useState<string | null>(null)
  const [filter, setFilter] = useState("")
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all")

  useEffect(() => {
    let active = true
    api
      .recentLogs(100)
      .then((res) => {
        if (active && res.logs) setLogs(res.logs)
      })
      .catch(() => {})

    if (!live) {
      setConnected(false)
      return () => {
        active = false
      }
    }

    setConnected(true)
    const unsub = subscribeRequestLogs(
      (snap) => {
        if (active && snap.length > 0) setLogs(snap)
      },
      (entry) => {
        if (active) {
          setLogs((prev) => [entry, ...prev].slice(0, 200))
        }
      },
      () => {
        if (active) setConnected(false)
      },
    )
    return () => {
      active = false
      unsub()
    }
  }, [live])

  const filtered = useMemo(() => {
    const q = filter.trim().toLowerCase()
    return logs.filter((l) => {
      if (statusFilter !== "all") {
        const ok = l.statusCode >= 200 && l.statusCode < 400
        if (statusFilter === "ok" && !ok) return false
        if (statusFilter === "err" && ok) return false
      }
      if (!q) return true
      return `${l.model} ${l.upstreamModel ?? ""} ${l.protocol} ${l.statusCode} ${l.sourceEndpoint} ${l.connectionName ?? ""}`
        .toLowerCase()
        .includes(q)
    })
  }, [logs, filter, statusFilter])

  const selected = useMemo(
    () => filtered.find((r) => entryKey(r) === selectedKey) ?? null,
    [filtered, selectedKey],
  )

  useEffect(() => {
    if (selectedKey === null && filtered.length > 0) setSelectedKey(entryKey(filtered[0]))
  }, [filtered, selectedKey])

  return (
    <div>
      <ToolbarPortal>
        <div style={{ position: "relative", display: "flex", alignItems: "center" }}>
          <Search size={13} style={{ position: "absolute", left: 8, color: "var(--ink-muted)", pointerEvents: "none" }} />
          <input
            className="input"
            style={{ width: 190, height: 27, paddingLeft: 26 }}
            placeholder="按模型 / 状态筛选…"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
        </div>
        <div className="segmented segmented-sm">
          {(
            [
              ["all", "全部"],
              ["ok", "成功"],
              ["err", "失败"],
            ] as const
          ).map(([key, label]) => (
            <button
              key={key}
              type="button"
              className={`segmented-btn ${statusFilter === key ? "active" : ""}`}
              onClick={() => setStatusFilter(key)}
            >
              {label}
            </button>
          ))}
        </div>
        <button
          type="button"
          className="btn btn-sm"
          style={{ height: 27 }}
          onClick={() => setLive((v) => !v)}
          title={live ? "暂停实时流" : "恢复实时流"}
        >
          {live ? <Pause size={12} /> : <Play size={12} />}
          {live ? "暂停" : "继续"}
        </button>
      </ToolbarPortal>

      <div className="traffic-split">
        <div className="traffic-list-pane">
          {filtered.length === 0 ? (
            <div className="empty-state traffic-empty-state">
              <p className="empty-title">{filter || statusFilter !== "all" ? "没有匹配的请求" : "等待流量进入"}</p>
              <p className="empty-desc">
                {filter || statusFilter !== "all"
                  ? "尝试清空筛选条件。"
                  : "在 Claude Code 或 Codex 中发起对话后，请求会实时显示在这里。"}
              </p>
            </div>
          ) : (
            <div className="table-wrap traffic-table-wrap">
              <table className="data-table traffic-table">
                <thead>
                  <tr>
                    <th className="c-time">时间</th>
                    <th className="c-method">方法</th>
                    <th className="c-path">路径</th>
                    <th className="c-model">模型</th>
                    <th className="c-proto">协议</th>
                    <th className="c-source">来源</th>
                    <th className="c-status">状态</th>
                    <th className="c-dur right">耗时</th>
                    <th className="c-token right">Token</th>
                  </tr>
                </thead>
                <tbody>
                  {filtered.map((row, idx) => {
                    const key = entryKey(row)
                    const isSel = selected !== null && entryKey(selected) === key
                    const tone = statusTone(row.statusCode)
                    return (
                      <tr
                        key={`${key}-${idx}`}
                        className={isSel ? "selected" : ""}
                        onClick={() => setSelectedKey(key)}
                      >
                        <td className="c-time mono num">{fmtClock(row.timestampMs)}</td>
                        <td className="c-method">
                          <span className="method-badge mono">{RECORDED_METHOD}</span>
                        </td>
                        <td className="c-path mono" title={row.sourceEndpoint}>
                          {row.sourceEndpoint || "—"}
                        </td>
                        <td className="c-model mono" title={row.model}>
                          {row.model || "—"}
                        </td>
                        <td className="c-proto" title={row.protocol}>
                          <span className="code-tag">{row.protocol || "—"}</span>
                        </td>
                        <td className="c-source" title={row.connectionName || row.connectionId || ""}>
                          {row.connectionName || row.connectionId || "—"}
                        </td>
                        <td className="c-status">
                          <span className={`status-badge ${tone}`}>{statusLabel(row.statusCode)}</span>
                        </td>
                        <td className="c-dur right mono num">{fmtLatency(row.durationMs)}</td>
                        <td className="c-token right mono num">{fmtInt(row.inputTokens + row.outputTokens)}</td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}
          <div className="traffic-list-footer">
            <span>{connected ? "● 实时监听中" : live ? "正在连接实时流…" : "实时流已暂停"} · 点击任意行查看详情</span>
            <span className="num">{filtered.length} 条</span>
          </div>
        </div>

        <Inspector entry={selected} advanced={advanced} onClose={() => setSelectedKey("")} />
      </div>
    </div>
  )
}
