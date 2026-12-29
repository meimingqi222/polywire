import { useEffect, useState } from "react"
import {
  Check,
  KeyRound,
  MoreHorizontal,
  Pencil,
  Plus,
  RefreshCw,
  RotateCw,
  Search,
  Sparkles,
  X,
  Zap,
} from "lucide-react"
import { api } from "../api/client"
import type {
  AgentSnippet,
  LocalAccountCandidate,
  ModelMapping,
  PluginManifest,
  ProviderConnection,
} from "../api/types"
import { AddProviderWizard } from "../components/AddProviderWizard"
import { AgentConnectPanel } from "../components/AgentConnectPanel"
import { Modal } from "../components/Modal"
import { ToolbarPortal } from "../components/ToolbarContext"
import { connectionProviderMeta } from "../lib/providerMeta"
import { ProviderIcon } from "../components/ProviderIcon"
import { accountDisplayName, accountMetaParts, primaryAccount, primaryCredential, quotaSummary, quotaWindowViews } from "../lib/quota"

interface Props {
  connections: ProviderConnection[]
  plugins: PluginManifest[]
  onChanged: () => void
  advanced: boolean
  openWizardSignal?: number
}

function hostOf(url: string): string {
  if (!url) return ""
  try {
    return new URL(url).host
  } catch {
    return url
  }
}

function disabledReason(c: ProviderConnection): string {
  if (c.credentials.length === 0) return "未配置凭证"
  if (c.credentials.some((x) => x.status === "auth_error")) return "认证失效"
  if (c.credentials.some((x) => x.status === "quota_exhausted")) return "额度耗尽"
  if (c.credentials.some((x) => x.status === "cooldown")) return "冷却中"
  return "已手动停用"
}

function credentialReady(c: ProviderConnection): boolean {
  if (!c.enabled) return false
  if (c.credentials.length === 0) return false
  return c.credentials.some((x) => x.enabled && (x.status === "ready" || !x.status))
}

function windowLabel(id?: string): string {
  if (!id) return "额度窗口"
  const map: Record<string, string> = {
    five_hour: "5 小时窗口",
    seven_day: "本周窗口",
    seven_day_opus: "本周 Opus",
    seven_day_sonnet: "本周 Sonnet",
    seven_day_oauth_apps: "本周 OAuth 应用",
    seven_day_cowork: "本周 Cowork",
    credits: "剩余积分",
    "plan-credits": "套餐积分",
    "extra-credits": "额外积分",
    "prepaid-credits": "预付积分",
    "credit-period": "当前周期",
    "monthly-spend": "月度额度",
    "shared-primary": "5 小时窗口",
    "shared-secondary": "本周窗口",
    "shared-denied": "已受限",
    "code-review-primary": "代码审查",
    "premium-interactions": "Premium 请求",
    chat: "Chat 请求",
    completions: "补全请求",
    summary: "用量汇总",
  }
  if (map[id]) return map[id]
  if (id.startsWith("limit-")) return `窗口 ${id.slice(6)}`
  return id.replace(/[-_]/g, " ")
}

function formatReset(ms?: number): string {
  if (!ms) return ""
  const diff = ms - Date.now()
  if (diff <= 0) return "即将重置"
  if (diff < 3_600_000) return `${Math.max(1, Math.ceil(diff / 60_000))} 分钟后重置`
  if (diff < 86_400_000) return `${Math.round(diff / 3_600_000)} 小时后重置`
  return `${Math.round(diff / 86_400_000)} 天后重置`
}

function formatExpiry(ms?: number): string {
  if (!ms) return ""
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return ""
  return d.toLocaleString("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" })
}


function QuotaCell({ conn }: { conn: ProviderConnection }) {
  const q = quotaSummary(conn)
  if (q.kind === "known") {
    return (
      <div className="quota-cell" title={`额度快照更新于 ${new Date(q.fetchedAt).toLocaleString()}`}>
        <span className="quota-label">{q.label}</span>
        <span className="quota-track">
          <span className="quota-fill" style={{ width: `${q.percent}%` }} />
        </span>
      </div>
    )
  }
  if (q.kind === "unlimited") {
    return (
      <div className="quota-cell">
        <span className="quota-label">不限额</span>
      </div>
    )
  }
  if (q.kind === "exhausted") {
    return (
      <div className="quota-cell">
        <span className="quota-label warn">
          <span className="quota-warn-dot" />
          额度受限
        </span>
      </div>
    )
  }
  return (
    <div className="quota-cell" title="该来源尚未上报额度快照，可在详情中刷新额度">
      <span className="quota-label muted">{q.label}</span>
    </div>
  )
}


function SchedulingCard({ conn, onChanged }: { conn: ProviderConnection; onChanged: () => void }) {
  const [priority, setPriority] = useState(String(conn.priority ?? 10))
  const [weight, setWeight] = useState(String(conn.weight || 1))
  const [strategy, setStrategy] = useState(String(conn.metadata?.routingStrategy || ""))
  const [affinity, setAffinity] = useState(String(conn.metadata?.affinity || ""))
  const [credDrafts, setCredDrafts] = useState<Record<string, { priority: string; weight: string }>>({})
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState<string | null>(null)

  useEffect(() => {
    setPriority(String(conn.priority ?? 10))
    setWeight(String(conn.weight || 1))
    setStrategy(String(conn.metadata?.routingStrategy || ""))
    setAffinity(String(conn.metadata?.affinity || ""))
    const next: Record<string, { priority: string; weight: string }> = {}
    for (const cred of conn.credentials) {
      next[cred.id] = { priority: String(cred.priority ?? 0), weight: String(cred.weight || 1) }
    }
    setCredDrafts(next)
  }, [conn.id])

  const saveConnection = async () => {
    setBusy(true)
    setMsg(null)
    try {
      await api.patchConnection(conn.id, {
        priority: Number(priority),
        weight: Math.max(1, Number(weight) || 1),
        metadata: { ...(conn.metadata || {}), routingStrategy: strategy, affinity },
      })
      setMsg("连接优先级已保存")
      onChanged()
    } catch (err) {
      setMsg(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const saveCredential = async (credId: string) => {
    const draft = credDrafts[credId]
    if (!draft) return
    setBusy(true)
    setMsg(null)
    try {
      await api.patchCredentialScheduling(conn.id, credId, {
        priority: Number(draft.priority),
        weight: Math.max(1, Number(draft.weight) || 1),
      })
      setMsg("凭据调度参数已保存")
      onChanged()
    } catch (err) {
      setMsg(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="detail-card">
      <div className="detail-card-head">
        <h3 className="detail-card-title">高级：多账号调度</h3>
        <span className="detail-card-note">默认无需修改；只有配置主备顺序或固定流量比例时才需要调整</span>
      </div>
      <div className="form-row">
        <div>
          <span className="form-row-label">使用顺序 / 流量比例</span>
          <span className="form-row-hint">顺序 1 比 3 更先使用；同顺序账号按比例分流，例如 7:3</span>
        </div>
        <div className="form-row-control" style={{ display: "flex", gap: 6, alignItems: "center" }}>
          <span style={{ fontSize: 12, color: "var(--ink-secondary)" }}>顺序</span>
          <input type="number" className="input mono" style={{ width: 66 }} value={priority} onChange={(e) => setPriority(e.target.value)} />
          <span style={{ fontSize: 12, color: "var(--ink-secondary)" }}>比例</span>
          <input type="number" min={1} className="input mono" style={{ width: 66 }} value={weight} onChange={(e) => setWeight(e.target.value)} />
          <button type="button" className="btn btn-sm btn-primary" disabled={busy} onClick={() => void saveConnection()}>保存</button>
        </div>
      </div>
      <div className="form-row" style={{ flexDirection: "column", alignItems: "stretch", gap: 10 }}>
        <div>
          <span className="form-row-label">覆盖全局策略</span>
          <span className="form-row-hint">推荐保持「跟随全局」；只有这个连接需要特殊行为时才修改</span>
        </div>
        <div className="form-row-control" style={{ display: "grid", gridTemplateColumns: "64px minmax(180px, 240px)", gap: "8px 10px", alignItems: "center", justifyContent: "end" }}>
          <span style={{ fontSize: 12, color: "var(--ink-secondary)" }}>账号策略</span>
          <select className="input" style={{ width: "100%" }} value={strategy} onChange={(e) => setStrategy(e.target.value)}>
            <option value="">跟随全局（推荐）</option>
            <option value="quota">智能省额度</option>
            <option value="round-robin">按比例轮询</option>
            <option value="fill-first">先用满一个</option>
            <option value="least-used">最少使用优先</option>
          </select>
          <span style={{ fontSize: 12, color: "var(--ink-secondary)" }}>会话固定</span>
          <select className="input" style={{ width: "100%" }} value={affinity} onChange={(e) => setAffinity(e.target.value)}>
            <option value="">跟随全局（推荐）</option>
            <option value="session">整段会话固定账号</option>
            <option value="turn">每轮对话可换账号</option>
            <option value="auto">有缓存收益才固定</option>
            <option value="off">关闭会话固定</option>
          </select>
          <span />
          <button type="button" className="btn btn-sm btn-primary" style={{ justifySelf: "end" }} disabled={busy} onClick={() => void saveConnection()}>保存</button>
        </div>
      </div>
      {conn.credentials.length > 0 && (
        <div style={{ marginTop: 10 }}>
          {conn.credentials.map((cred, idx) => {
            const draft = credDrafts[cred.id] || { priority: String(cred.priority ?? 0), weight: String(cred.weight || 1) }
            const label = cred.account?.customName || cred.account?.email || cred.account?.displayName || cred.label || `凭据 ${idx + 1}`
            return (
              <div className="form-row" key={cred.id} style={{ minHeight: 42 }}>
                <div>
                  <span className="form-row-label">{label}</span>
                  <span className="form-row-hint mono">{cred.status || "ready"}</span>
                </div>
                <div className="form-row-control" style={{ display: "flex", gap: 6, alignItems: "center" }}>
                  <span style={{ fontSize: 12, color: "var(--ink-secondary)" }}>顺序</span>
                  <input
                    type="number"
                    className="input mono"
                    style={{ width: 60 }}
                    title="凭据使用顺序，数字越小越先使用"
                    value={draft.priority}
                    onChange={(e) => setCredDrafts((cur) => ({ ...cur, [cred.id]: { ...draft, priority: e.target.value } }))}
                  />
                  <span style={{ fontSize: 12, color: "var(--ink-secondary)" }}>比例</span>
                  <input
                    type="number"
                    min={1}
                    className="input mono"
                    style={{ width: 60 }}
                    title="同顺序凭据的流量分配比例"
                    value={draft.weight}
                    onChange={(e) => setCredDrafts((cur) => ({ ...cur, [cred.id]: { ...draft, weight: e.target.value } }))}
                  />
                  <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void saveCredential(cred.id)}>保存</button>
                </div>
              </div>
            )
          })}
        </div>
      )}
      {msg && <div className="detail-card-foot">{msg}</div>}
    </div>
  )
}

export function ConnectionsView({
  connections,
  plugins,
  onChanged,
  advanced,
  openWizardSignal = 0,
}: Props) {
  const [wizardOpen, setWizardOpen] = useState(false)
  const [agentModalConn, setAgentModalConn] = useState<ProviderConnection | null>(null)
  const [snippets, setSnippets] = useState<AgentSnippet[]>([])
  const [localAccounts, setLocalAccounts] = useState<LocalAccountCandidate[]>([])
  const [importingSource, setImportingSource] = useState<string | null>(null)
  const [feedback, setFeedback] = useState<{ kind: "ok" | "err"; msg: string } | null>(null)
  const [rowBusyId, setRowBusyId] = useState<string | null>(null)
  const [menuForId, setMenuForId] = useState<string | null>(null)
  const [filterText, setFilterText] = useState("")
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [modelSearch, setModelSearch] = useState("")
  const [modelFilter, setModelFilter] = useState<"all" | "chat" | "messages" | "free">("all")
  const [showAllModels, setShowAllModels] = useState(false)
  const [deleteTarget, setDeleteTarget] = useState<ProviderConnection | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [editingAccount, setEditingAccount] = useState<{ credId: string; value: string } | null>(null)
  const [savingAccount, setSavingAccount] = useState(false)

  useEffect(() => {
    if (openWizardSignal > 0) setWizardOpen(true)
  }, [openWizardSignal])

  useEffect(() => {
    api
      .listLocalAccounts()
      .then((r) => setLocalAccounts(r.accounts || []))
      .catch(() => {})
    api
      .agentSnippets()
      .then((r) => setSnippets(r.snippets || []))
      .catch(() => {})
  }, [connections.length])

  useEffect(() => {
    if (!menuForId) return
    const close = () => setMenuForId(null)
    document.addEventListener("mousedown", close)
    return () => document.removeEventListener("mousedown", close)
  }, [menuForId])

  useEffect(() => {
    if (connections.length === 0) {
      setSelectedId(null)
      return
    }
    if (!selectedId || !connections.some((c) => c.id === selectedId)) {
      setSelectedId(connections[0].id)
    }
  }, [connections, selectedId])

  useEffect(() => {
    setShowAllModels(false)
    setModelSearch("")
    setModelFilter("all")
  }, [selectedId])

  const unimportedLocals = localAccounts.filter(
    (la) =>
      la.available &&
      !connections.some((c) => c.pluginId === la.pluginId && c.name.includes("本机")),
  )

  const handleImportLocal = async (source: string) => {
    setImportingSource(source)
    setFeedback(null)
    try {
      const res = await api.importLocalAccount(source)
      setFeedback({ kind: "ok", msg: `已导入本机账号「${res.connection.name}」` })
      onChanged()
      const snippetsRes = await api.agentSnippets()
      setSnippets(snippetsRes.snippets || [])
    } catch (err) {
      setFeedback({ kind: "err", msg: err instanceof Error ? err.message : String(err) })
    } finally {
      setImportingSource(null)
    }
  }

  const toggleEnabled = async (conn: ProviderConnection) => {
    setRowBusyId(conn.id)
    try {
      await api.patchConnection(conn.id, { enabled: !conn.enabled })
      onChanged()
    } catch (err) {
      setFeedback({ kind: "err", msg: err instanceof Error ? err.message : String(err) })
    } finally {
      setRowBusyId(null)
    }
  }

  const discoverModels = async (conn: ProviderConnection) => {
    setRowBusyId(conn.id)
    setFeedback(null)
    setMenuForId(null)
    try {
      const res = await api.discoverModels(conn.id)
      setFeedback({ kind: "ok", msg: `${conn.name} 已同步 ${res.count} 个模型` })
      onChanged()
    } catch (err) {
      setFeedback({
        kind: "err",
        msg: `${conn.name} 拉取模型失败：${err instanceof Error ? err.message : String(err)}`,
      })
    } finally {
      setRowBusyId(null)
    }
  }

  const refreshQuota = async (conn: ProviderConnection) => {
    setRowBusyId(conn.id)
    setFeedback(null)
    setMenuForId(null)
    try {
      const res = await api.refreshQuota(conn.id)
      if (!res.supported) {
        setFeedback({ kind: "err", msg: `${conn.name} 的插件不支持额度查询` })
      } else {
        const okCount = res.snapshots.filter((s) => !!s.quota).length
        const errs = res.snapshots.filter((s) => !!s.error)
        if (okCount === 0 && errs.length > 0) {
          setFeedback({ kind: "err", msg: `${conn.name} 额度查询失败：${errs[0].error}` })
        } else {
          setFeedback({ kind: "ok", msg: `${conn.name} 已刷新账号与额度快照（${okCount} 个凭证）` })
          onChanged()
        }
      }
    } catch (err) {
      setFeedback({ kind: "err", msg: err instanceof Error ? err.message : String(err) })
    } finally {
      setRowBusyId(null)
    }
  }

  const testConn = async (conn: ProviderConnection) => {
    setRowBusyId(conn.id)
    setFeedback(null)
    setMenuForId(null)
    try {
      const res = await api.testConnection(conn.id)
      if (res.ok) {
        setFeedback({
          kind: "ok",
          msg: `${conn.name} 连通正常（${res.latencyMs} ms，${res.modelCount ?? conn.models?.length ?? 0} 个模型）`,
        })
      } else {
        setFeedback({ kind: "err", msg: `${conn.name} 探测失败：${res.error}` })
      }
    } catch (err) {
      setFeedback({ kind: "err", msg: err instanceof Error ? err.message : String(err) })
    } finally {
      setRowBusyId(null)
    }
  }

  const requestDelete = (conn: ProviderConnection) => {
    setMenuForId(null)
    setDeleteTarget(conn)
  }

  const confirmDelete = async () => {
    if (!deleteTarget) return
    const conn = deleteTarget
    setDeleting(true)
    setRowBusyId(conn.id)
    setFeedback(null)
    try {
      await api.deleteConnection(conn.id)
      setDeleteTarget(null)
      if (selectedId === conn.id) setSelectedId(null)
      setFeedback({ kind: "ok", msg: `已删除连接「${conn.name}」` })
      onChanged()
    } catch (err) {
      setDeleteTarget(null)
      setFeedback({ kind: "err", msg: `删除失败：${err instanceof Error ? err.message : String(err)}` })
    } finally {
      setDeleting(false)
      setRowBusyId(null)
    }
  }

  const toggleModel = async (conn: ProviderConnection, model: ModelMapping) => {
    setRowBusyId(conn.id)
    try {
      const next = (conn.models || []).map((m) =>
        m.publicId === model.publicId ? { ...m, enabled: !m.enabled } : m,
      )
      await api.patchConnection(conn.id, { models: next })
      onChanged()
    } catch (err) {
      setFeedback({ kind: "err", msg: err instanceof Error ? err.message : String(err) })
    } finally {
      setRowBusyId(null)
    }
  }

  const saveAccountName = async (conn: ProviderConnection) => {
    if (!editingAccount) return
    setSavingAccount(true)
    setFeedback(null)
    try {
      await api.updateAccountName(conn.id, editingAccount.credId, editingAccount.value.trim())
      setEditingAccount(null)
      onChanged()
    } catch (err) {
      setFeedback({ kind: "err", msg: `保存账号名称失败：${err instanceof Error ? err.message : String(err)}` })
    } finally {
      setSavingAccount(false)
    }
  }

  const filtered = connections.filter((c) => {
    if (!filterText.trim()) return true
    const q = filterText.toLowerCase()
    const acct = primaryAccount(c)
    const hay = `${c.name} ${c.protocol} ${c.baseUrl} ${acct?.email || ""} ${acct?.displayName || ""} ${acct?.plan || ""}`
    return hay.toLowerCase().includes(q)
  })
  const activeConns = filtered.filter((c) => c.enabled)
  const disabledConns = filtered.filter((c) => !c.enabled)
  const readyCount = connections.filter(credentialReady).length
  const selected = filtered.find((c) => c.id === selectedId) || activeConns[0] || filtered[0] || null

  const renderMenu = (c: ProviderConnection) => {
    const menuOpen = menuForId === c.id
    return (
      <div className="source-menu-wrap" onMouseDown={(e) => e.stopPropagation()}>
        <button
          type="button"
          className="icon-btn source-more"
          onClick={() => setMenuForId(menuOpen ? null : c.id)}
          disabled={rowBusyId === c.id}
          title="更多操作"
        >
          <MoreHorizontal size={16} />
        </button>
        {menuOpen && (
          <div className="context-menu">
            <button type="button" onClick={() => { setMenuForId(null); setAgentModalConn(c) }}>
              接入编码工具
            </button>
            <button type="button" onClick={() => testConn(c)}>
              测试连接
            </button>
            <button type="button" onClick={() => discoverModels(c)}>
              同步模型列表
            </button>
            <button type="button" onClick={() => refreshQuota(c)}>
              刷新额度
            </button>
            <button type="button" className="danger" onClick={() => requestDelete(c)}>
              删除连接
            </button>
          </div>
        )}
      </div>
    )
  }

  const renderSourceCard = (c: ProviderConnection) => {
    const meta = connectionProviderMeta(c, plugins)
    const isBusy = rowBusyId === c.id
    const disabled = !c.enabled
    const modelCount = c.models?.length ?? 0
    const host = hostOf(c.baseUrl)
    const cred = primaryCredential(c)
    const acct = cred?.account || primaryAccount(c)
    const fallbackAccount = acct?.authKind === "oauth"
      ? "OAuth 账号"
      : cred?.label && cred.label !== "default"
        ? cred.label
        : "API Key 账号"
    const accountLine = acct
      ? [accountDisplayName(acct, fallbackAccount), acct.plan].filter(Boolean).join(" · ")
      : fallbackAccount
    const subParts = disabled
      ? [`已停用 · ${disabledReason(c)}`]
      : [host || meta.displayName, meta.authLabel]
    if (advanced) subParts.push(`P${c.priority} / W${c.weight || 1}`)
    return (
      <div
        key={c.id}
        className={`source-card ${selected?.id === c.id ? "selected" : ""} ${disabled ? "disabled" : ""}`}
        onClick={() => setSelectedId(c.id)}
        role="button"
        tabIndex={0}
        onKeyDown={(e) => { if (e.key === "Enter" || e.key === " ") setSelectedId(c.id) }}
      >
        <ProviderIcon pluginId={c.pluginId} protocol={c.protocol} monogram={meta.monogram} brandColor={meta.brandColor} size={36} iconSize={22} />
        <div className="source-card-main">
          <div className="source-name-line">
            <span className="source-name">{c.name || c.id}</span>
            {!disabled && <span className="source-dot" aria-hidden="true" />}
          </div>
          <div className="source-account">{accountLine}</div>
          <div className="source-sub">{subParts.join(" · ")}</div>
          <div className="source-card-footer">
            <span className="model-chip">{modelCount > 0 ? `${modelCount} 个模型` : "模型未同步"}</span>
            {!disabled && <QuotaCell conn={c} />}
          </div>
        </div>
        <div className="source-card-actions" onClick={(e) => e.stopPropagation()}>
          <button
            type="button"
            role="switch"
            aria-checked={c.enabled}
            className={`switch ${c.enabled ? "on" : ""}`}
            onClick={() => toggleEnabled(c)}
            disabled={isBusy}
            title={c.enabled ? "停用来源" : "启用来源"}
          />
          {renderMenu(c)}
        </div>
      </div>
    )
  }

  const renderDetail = (c: ProviderConnection) => {
    const meta = connectionProviderMeta(c, plugins)
    const primaryCred = primaryCredential(c)
    const acct = primaryCred?.account || primaryAccount(c)
    const fallbackAccount = acct?.authKind === "oauth"
      ? "OAuth 账号"
      : primaryCred?.label && primaryCred.label !== "default"
        ? primaryCred.label
        : "API Key 账号"
    const accountName = accountDisplayName(acct, fallbackAccount)
    const qviews = quotaWindowViews(c)
    const q = quotaSummary(c)
    const models = c.models ?? []
    const isBusy = rowBusyId === c.id
    const disabled = !c.enabled
    const fetchedAt = c.credentials.find((x) => x.quota?.fetchedAt)?.quota?.fetchedAt
    const allowanceState = c.credentials.find((x) => x.quota?.allowance?.state)?.quota?.allowance?.state
    const detailsNote = c.credentials
      .map((x) => x.quota?.details?.note)
      .find((v): v is string => typeof v === "string" && v !== "")
    const sortedWindows = [...qviews].sort((a, b) => {
      const aa = a.window.aside ? 1 : 0
      const ab = b.window.aside ? 1 : 0
      return aa - ab
    })
    const search = modelSearch.trim().toLowerCase()
    const filteredModels = models.filter((m) => {
      if (search && !`${m.publicId} ${m.name || ""} ${m.vendor || ""}`.toLowerCase().includes(search)) return false
      if (modelFilter === "chat" && !m.endpoints.includes("chat")) return false
      if (modelFilter === "messages" && !m.endpoints.includes("messages")) return false
      if (modelFilter === "free" && m.metadata?.free !== true) return false
      return true
    })
    const visibleModels = showAllModels ? filteredModels : filteredModels.slice(0, 8)
    const avatarInitial = accountName.trim().charAt(0).toUpperCase() || "?"
    const accountTitle = accountName
    const accountMeta = accountMetaParts(acct, fallbackAccount)

    return (
      <div className="detail-wrap">
        <div className="detail-header">
          <ProviderIcon pluginId={c.pluginId} protocol={c.protocol} monogram={meta.monogram} brandColor={meta.brandColor} size={42} iconSize={24} />
          <div className="detail-header-main">
            <div className="detail-title">{c.name || c.id}</div>
            <div className="detail-status">
              {disabled ? (
                <span className="status-pill muted">{disabledReason(c)}</span>
              ) : (
                <span className="status-pill ok">
                  <span className="status-dot" />
                  已连接 · {meta.authLabel}
                </span>
              )}
            </div>
          </div>
          <div className="detail-actions">
            <button type="button" className="btn btn-sm" disabled={isBusy} onClick={() => refreshQuota(c)}>
              <RefreshCw size={13} />
              刷新额度
            </button>
            <button type="button" className="btn btn-sm" disabled={isBusy} onClick={() => discoverModels(c)}>
              <RotateCw size={13} />
              同步模型
            </button>
            <button type="button" className="btn btn-sm" onClick={() => setWizardOpen(true)}>
              <KeyRound size={13} />
              重新授权
            </button>
            {renderMenu(c)}
          </div>
        </div>

        <div className="detail-card">
          <div className="detail-card-head">
            <h3 className="detail-card-title">账号</h3>
            <div style={{ display: "flex", gap: 6 }}>
              {primaryCred && (
                <button
                  type="button"
                  className="btn btn-sm btn-ghost"
                  onClick={() => setEditingAccount({ credId: primaryCred.id, value: acct?.customName || "" })}
                >
                  <Pencil size={12} />
                  重命名
                </button>
              )}
              <button type="button" className="btn btn-sm btn-ghost" onClick={() => setWizardOpen(true)}>
                重新授权
              </button>
            </div>
          </div>
          <div className="account-row">
            <div className="account-avatar">{avatarInitial}</div>
            <div className="account-info">
              {editingAccount && primaryCred && editingAccount.credId === primaryCred.id ? (
                <div className="account-edit-row">
                  <input
                    className="input"
                    autoFocus
                    placeholder="自定义账号名称（用于区分多个账号）"
                    value={editingAccount.value}
                    maxLength={64}
                    onChange={(e) => setEditingAccount({ ...editingAccount, value: e.target.value })}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") saveAccountName(c)
                      if (e.key === "Escape") setEditingAccount(null)
                    }}
                  />
                  <button type="button" className="btn btn-sm btn-primary" disabled={savingAccount} onClick={() => saveAccountName(c)}>
                    <Check size={12} />
                    保存
                  </button>
                  <button type="button" className="btn btn-sm" disabled={savingAccount} onClick={() => setEditingAccount(null)}>
                    <X size={12} />
                  </button>
                </div>
              ) : (
                <>
                  <div className="account-name-line">
                    <span className="account-name">{accountTitle}</span>
                    {acct?.customName && <span className="custom-name-tag">自定义</span>}
                    {acct?.plan && <span className="plan-pill">{acct.plan}</span>}
                  </div>
                  {accountMeta.length > 0 && <div className="account-meta">{accountMeta.join(" · ")}</div>}
                  <div className="account-meta">
                    {acct?.expiresAtMs
                      ? `登录有效期至 ${formatExpiry(acct.expiresAtMs)}`
                      : acct?.authKind === "oauth"
                        ? "OAuth 授权凭证"
                        : acct
                          ? "API Key 凭证"
                          : "尚未获取账号信息，可点击「重命名」自定义名称"}
                  </div>
                </>
              )}
            </div>
          </div>
        </div>

        {advanced && <SchedulingCard conn={c} onChanged={onChanged} />}

        <div className="detail-card">
          <div className="detail-card-head">
            <h3 className="detail-card-title">剩余额度</h3>
            <span className="detail-card-note">
              {fetchedAt ? `更新于 ${new Date(fetchedAt).toLocaleString()}` : "尚未采集"}
            </span>
          </div>
          {sortedWindows.length > 0 ? (
            <div className="quota-window-list">
              {sortedWindows.map(({ window, remainingPercent, usedPercent, credential }, idx) => (
                <div className={`quota-window-row ${window.aside ? "aside" : ""}`} key={`${credential.id}-${window.id || idx}`}>
                  <div className="quota-window-head">
                    <span className="quota-window-label">
                      {windowLabel(window.id)}
                      {c.credentials.length > 1 && credential.label ? ` · ${credential.label}` : ""}
                    </span>
                    <span className="quota-window-value">
                      {window.unlimited ? "不限额" : `${remainingPercent}% 剩余`}
                    </span>
                  </div>
                  <div className="quota-bar">
                    <span
                      className={`quota-bar-fill ${remainingPercent <= 15 ? "low" : remainingPercent <= 40 ? "mid" : ""}`}
                      style={{ width: `${remainingPercent}%` }}
                    />
                  </div>
                  <div className="quota-window-meta">
                    <span>已用 {usedPercent}%</span>
                    {window.resetsAtMs ? <span>{formatReset(window.resetsAtMs)}</span> : null}
                    {window.remaining !== undefined && window.total !== undefined ? (
                      <span>{Math.round(window.remaining)} / {Math.round(window.total)} {window.unit || ""}</span>
                    ) : null}
                  </div>
                </div>
              ))}
            </div>
          ) : q.kind === "unlimited" ? (
            <div className="detail-empty-line">该账号不限额。</div>
          ) : (
            <div className="detail-empty-line">
              {allowanceState === "unsupported" || allowanceState === "not-included"
                ? "该平台不支持额度查询。"
                : q.kind === "unavailable" && q.hasSnapshot
                  ? "该平台暂未提供用量窗口。"
                  : "额度未采集，点击右上角「刷新额度」尝试获取。"}
              {detailsNote ? <span className="detail-note"> · {detailsNote}</span> : null}
            </div>
          )}
          <div className="detail-card-foot">额度由 Provider 插件上报 · 部分平台不支持查询</div>
        </div>

        <div className="detail-card">
          <div className="detail-card-head">
            <h3 className="detail-card-title">可用模型 ({models.length})</h3>
            <div className="models-search">
              <Search size={13} />
              <input
                className="models-search-input"
                placeholder="筛选模型…"
                value={modelSearch}
                onChange={(e) => setModelSearch(e.target.value)}
              />
            </div>
          </div>
          <div className="model-filters">
            {([
              ["all", "全部"],
              ["chat", "Chat"],
              ["messages", "Messages"],
              ["free", "免费"],
            ] as const).map(([key, label]) => (
              <button
                key={key}
                type="button"
                className={`filter-chip ${modelFilter === key ? "active" : ""}`}
                onClick={() => setModelFilter(key)}
              >
                {label}
              </button>
            ))}
          </div>
          {filteredModels.length > 0 ? (
            <>
              <div className="models-grid">
                {visibleModels.map((m) => (
                  <div className={`model-row ${m.enabled ? "" : "off"}`} key={m.publicId}>
                    <div className="model-row-main">
                      <div className="model-name">{m.name || m.publicId}</div>
                      <div className="model-sub">
                        {[m.vendor || "model", m.endpoints.join(" / ")].filter(Boolean).join(" · ")}
                      </div>
                    </div>
                    <button
                      type="button"
                      className={`model-check ${m.enabled ? "on" : ""}`}
                      onClick={() => toggleModel(c, m)}
                      disabled={isBusy}
                      title={m.enabled ? "停用模型" : "启用模型"}
                    >
                      {m.enabled && <Check size={12} />}
                    </button>
                  </div>
                ))}
              </div>
              {filteredModels.length > 8 && (
                <button type="button" className="models-more" onClick={() => setShowAllModels((v) => !v)}>
                  {showAllModels ? "收起" : `查看全部 ${filteredModels.length} 个模型`}
                </button>
              )}
            </>
          ) : (
            <div className="detail-empty-line">
              {models.length === 0 ? "尚未发现模型，点击「同步模型」获取。" : "没有匹配的模型。"}
            </div>
          )}
        </div>
      </div>
    )
  }

  return (
    <div>
      <ToolbarPortal>
        <input
          className="input"
          style={{ width: 180, height: 27 }}
          placeholder="搜索来源…"
          value={filterText}
          onChange={(e) => setFilterText(e.target.value)}
        />
        <button type="button" className="toolbar-btn" onClick={onChanged} title="刷新">
          <RefreshCw size={15} />
        </button>
        <button
          type="button"
          className="btn btn-primary"
          style={{ height: 28, marginLeft: 4 }}
          onClick={() => setWizardOpen(true)}
        >
          <Plus size={14} />
          添加来源
        </button>
      </ToolbarPortal>

      {feedback && (
        <div className={`notice ${feedback.kind === "err" ? "notice-err" : ""}`}>
          <strong>{feedback.kind === "err" ? "错误" : "提示"}</strong>
          <span style={{ flex: 1 }}>{feedback.msg}</span>
          <button className="icon-btn" style={{ width: 20, height: 20 }} onClick={() => setFeedback(null)}>
            ✕
          </button>
        </div>
      )}

      {connections.length === 0 ? (
        <div className="panel">
          <div className="empty-state" style={{ padding: "56px 24px" }}>
            <div className="brand-icon" style={{ width: 46, height: 46, margin: "0 auto 12px", borderRadius: 11 }}>
              <Sparkles size={22} style={{ color: "var(--accent)" }} />
            </div>
            <p className="empty-title" style={{ fontSize: 15 }}>先添加一个模型来源</p>
            <p className="empty-desc">
              支持订阅账号授权（Codex / Claude / Copilot / CodeBuddy / WorkBuddy 等）和 API Key，两三步即可接入你的编码工具。
            </p>
            <button className="btn btn-primary" style={{ height: 30 }} onClick={() => setWizardOpen(true)}>
              <Plus size={14} />
              添加第一个来源
            </button>
          </div>
        </div>
      ) : filtered.length === 0 ? (
        <div className="panel">
          <div className="empty-state" style={{ padding: "40px 24px" }}>
            <p className="empty-title">没有匹配的来源</p>
            <p className="empty-desc">尝试清空搜索关键词。</p>
          </div>
        </div>
      ) : (
        <div className="connections-split">
          <div className="connections-left">
            <div className="connections-summary">
              <span className="status-inline status-ok">
                <span className="status-dot" />
                已连接 {connections.length} 个来源 · {readyCount} 个可用
                {unimportedLocals.length > 0 ? ` · ${unimportedLocals.length} 个本机账号可导入` : ""}
              </span>
            </div>

            {unimportedLocals.length > 0 && (
              <div className="local-inline-section">
                <div className="local-inline-title">检测到本机已登录的账号</div>
                {unimportedLocals.map((la) => (
                  <div key={la.source} className="local-quick-item compact">
                    <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0 }}>
                      <Zap size={14} style={{ color: "var(--accent)", flexShrink: 0 }} />
                      <div style={{ minWidth: 0 }}>
                        <div className="row-title ellipsis">{la.detail}</div>
                        <div className="local-inline-sub">本机凭证直接可用</div>
                      </div>
                    </div>
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={importingSource !== null}
                      onClick={() => handleImportLocal(la.source)}
                    >
                      {importingSource === la.source ? "导入中…" : "一键导入"}
                    </button>
                  </div>
                ))}
              </div>
            )}

            <div className="source-card-list">{activeConns.map(renderSourceCard)}</div>
            {disabledConns.length > 0 && (
              <div className="source-disabled-group">
                <div className="source-group-label">已停用</div>
                <div className="source-card-list">{disabledConns.map(renderSourceCard)}</div>
              </div>
            )}
            <p className="source-footnote">
              {advanced
                ? "添加来源后会自动发现可用模型；可在路由与并发中为模型别名配置故障转移。"
                : "添加来源后会自动发现可用模型，可在编码工具中直接使用。"}
            </p>
          </div>

          <div className="connections-detail">{selected ? renderDetail(selected) : null}</div>
        </div>
      )}

      {wizardOpen && (
        <AddProviderWizard
          plugins={plugins}
          advanced={advanced}
          onClose={() => setWizardOpen(false)}
          onDone={onChanged}
        />
      )}

      {agentModalConn && (
        <Modal title={`接入工具 · ${agentModalConn.name}`} onClose={() => setAgentModalConn(null)} wide>
          <AgentConnectPanel snippets={snippets} />
        </Modal>
      )}

      {deleteTarget && (
        <Modal
          title="删除连接"
          onClose={() => { if (!deleting) setDeleteTarget(null) }}
          footer={
            <>
              <button type="button" className="btn" disabled={deleting} onClick={() => setDeleteTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={deleting} onClick={confirmDelete}>
                {deleting ? "删除中…" : "删除"}
              </button>
            </>
          }
        >
          <p style={{ margin: 0, fontSize: 13, lineHeight: 1.6 }}>
            确认删除连接「<strong>{deleteTarget.name || deleteTarget.id}</strong>」？
          </p>
          <p style={{ margin: "8px 0 0", fontSize: 12, color: "var(--ink-muted)" }}>
            删除后该来源的凭证与模型配置会一并移除，正在使用它的编码工具将无法继续调用。
          </p>
        </Modal>
      )}
    </div>
  )
}
