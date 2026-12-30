import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { createPortal } from "react-dom"
import {
  Check,
  CheckCircle2,
  ChevronRight,
  Copy,
  Loader2,
  Search,
} from "lucide-react"
import { api } from "../api/client"
import type {
  AgentSnippet,
  AuthFlowSession,
  LocalAccountCandidate,
  PluginManifest,
} from "../api/types"
import { BrandMark } from "./BrandMark"
import { ProviderIcon } from "./ProviderIcon"
import { AgentConnectPanel } from "./AgentConnectPanel"
import {
  providerShortName,
  providerVisual,
  isCompatiblePlugin,
} from "../lib/providerMeta"

interface Props {
  plugins: PluginManifest[]
  advanced?: boolean
  onClose: () => void
  onDone: () => void
}

type Step = "pick" | "connect" | "agent"

// Domestic providers first, then major international platforms.
const POPULAR_ORDER = [
  "codebuddy",
  "workbuddy",
  "kimi",
  "minimax",
  "qoder",
  "stepfun",
  "zcode",
  "claude",
  "codex",
  "copilot",
  "gemini",
  "xai",
  "openrouter",
]

export function AddProviderWizard({ plugins, onClose, onDone }: Props) {
  const [step, setStep] = useState<Step>("pick")
  const [showMore, setShowMore] = useState(false)
  const [query, setQuery] = useState("")
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [flowType, setFlowType] = useState<string>("api_key")

  const [localAccounts, setLocalAccounts] = useState<LocalAccountCandidate[]>([])
  const [importingSource, setImportingSource] = useState<string | null>(null)

  const [apiKey, setApiKey] = useState("")
  const [connName, setConnName] = useState("")
  const [baseUrl, setBaseUrl] = useState("")
  const [proxyUrl, setProxyUrl] = useState("")
  const [showManual, setShowManual] = useState(false)
  const [region, setRegion] = useState<string>("cn")

  const [session, setSession] = useState<AuthFlowSession | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [manualCode, setManualCode] = useState("")
  const [showManualCode, setShowManualCode] = useState(false)
  const [codeCopied, setCodeCopied] = useState(false)
  const [connectedId, setConnectedId] = useState<string | null>(null)
  const [connectedModels, setConnectedModels] = useState<string[]>([])
  const [snippets, setSnippets] = useState<AgentSnippet[]>([])

  const pollTimer = useRef<number | null>(null)
  const pollGen = useRef(0)
  const stopped = useRef(false)

  const cancelPendingFlow = () => {
    pollGen.current += 1
    if (pollTimer.current) {
      window.clearTimeout(pollTimer.current)
      pollTimer.current = null
    }
    const fid = pendingFlowIdRef.current
    if (fid) {
      pendingFlowIdRef.current = null
      api.cancelAuthFlow(fid).catch(() => {})
    }
  }
  const pendingFlowIdRef = useRef<string | null>(null)
  pendingFlowIdRef.current = session && session.status === "pending" ? session.id : null

  useEffect(() => {
    stopped.current = false
    api.listLocalAccounts().then((r) => { if (!stopped.current) setLocalAccounts(r.accounts || []) }).catch(() => {})
    api.agentSnippets().then((r) => { if (!stopped.current) setSnippets(r.snippets || []) }).catch(() => {})
    return () => {
      stopped.current = true
      pollGen.current += 1
      if (pollTimer.current) window.clearTimeout(pollTimer.current)
      const fid = pendingFlowIdRef.current
      if (fid) api.cancelAuthFlow(fid).catch(() => {})
    }
  }, [])

  useEffect(() => {
    if (!connectedId) return
    let cancelled = false
    let tries = 0
    const tick = async () => {
      if (cancelled || tries >= 8) return
      tries++
      try {
        const res = await api.listConnections()
        const conn = (res.connections || []).find((c) => c.id === connectedId)
        if (conn?.models && conn.models.length > 0) {
          setConnectedModels(conn.models.map((m) => m.publicId))
          return
        }
      } catch {
        // ignore
      }
      window.setTimeout(tick, 2200)
    }
    tick()
    return () => {
      cancelled = true
    }
  }, [connectedId])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose()
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [onClose])

  const { featuredList, otherList } = useMemo(() => {
    const q = query.trim().toLowerCase()
    const match = (p: PluginManifest) => {
      if (!q) return true
      const v = providerVisual(p)
      return `${p.displayName} ${p.id} ${p.protocols.join(" ")} ${v.description}`.toLowerCase().includes(q)
    }
    // Explicit popular order first (including codebuddy fallback if openrouter isn't registered)
    const byId = new Map(plugins.map((p) => [p.id, p]))
    const popular: PluginManifest[] = []
    for (const id of POPULAR_ORDER) {
      const p = byId.get(id)
      if (p && match(p)) popular.push(p)
    }
    if (popular.length < 9) {
      const fallback = byId.get("codebuddy")
      if (fallback && !popular.includes(fallback) && match(fallback)) popular.push(fallback)
    }
    const featuredIds = new Set(popular.map((p) => p.id))
    const rest = plugins
      .filter((p) => !featuredIds.has(p.id))
      .filter((p) => (q || showMore ? match(p) : isCompatiblePlugin(p) && match(p)))
      .sort((a, b) => {
        const ad = a.category === "domestic" ? 0 : 1
        const bd = b.category === "domestic" ? 0 : 1
        if (ad !== bd) return ad - bd
        const ac = isCompatiblePlugin(a) ? 1 : 0
        const bc = isCompatiblePlugin(b) ? 1 : 0
        if (ac !== bc) return ac - bc
        return a.displayName.localeCompare(b.displayName)
      })
    return { featuredList: popular, otherList: rest }
  }, [plugins, query, showMore])

  const selectedPlugin = plugins.find((p) => p.id === selectedId) ?? null
  const selectedVisual = selectedPlugin ? providerVisual(selectedPlugin) : null
  const pluginLocalAccount = selectedPlugin
    ? localAccounts.find((a) => a.pluginId === selectedPlugin.id && a.available)
    : null

  const startPoll = useCallback((flowId: string) => {
    if (pollTimer.current) window.clearTimeout(pollTimer.current)
    const myGen = ++pollGen.current
    const tick = async () => {
      if (stopped.current || myGen !== pollGen.current) return
      try {
        const st = await api.getAuthFlow(flowId)
        // Ignore responses from an older/cancelled flow (prevents Claude UI being overwritten by an old Codex flow)
        if (stopped.current || myGen !== pollGen.current || st.id !== flowId) return
        setSession(st)
        if (st.status === "completed") {
          if (st.connectionId) setConnectedId(st.connectionId)
          setBusy(false)
          setError(null)
          onDone()
          setStep("agent")
          return
        }
        if (st.status === "failed") {
          setBusy(false)
          setError(st.error || "授权失败，请重试")
          return
        }
      } catch {
        // keep polling
      }
      if (myGen === pollGen.current) {
        pollTimer.current = window.setTimeout(tick, 1800)
      }
    }
    pollTimer.current = window.setTimeout(tick, 1600)
  }, [onDone])

  const handleImportLocal = async (source: string) => {
    setImportingSource(source)
    setError(null)
    try {
      const res = await api.importLocalAccount(source)
      setConnectedId(res.connectionId)
      onDone()
      setStep("agent")
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setImportingSource(null)
    }
  }

  const choosePlugin = (p: PluginManifest) => {
    cancelPendingFlow()
    const v = providerVisual(p)
    setSelectedId(p.id)
    setFlowType(v.preferredFlow)
    setApiKey("")
    setConnName(p.displayName)
    setBaseUrl("")
    setProxyUrl("")
    setSession(null)
    setError(null)
    setManualCode("")
    setShowManualCode(false)
    setShowManual(false)
    setRegion(p.id === "workbuddy" ? "intl" : "cn")
    setStep("connect")
  }

  const startOAuth = async () => {
    if (!selectedPlugin) return
    cancelPendingFlow()
    setSession(null)
    setBusy(true)
    setError(null)
    try {
      const res = await api.startAuthFlow({
        pluginId: selectedPlugin.id,
        protocol: selectedPlugin.protocols[0] || selectedPlugin.id,
        flowType: "oauth_pkce",
        name: connName.trim() || providerShortName(selectedPlugin),
        baseUrl: baseUrl.trim() || undefined,
        proxyUrl: proxyUrl.trim() || undefined,
        region,
      })
      setSession(res)
      if (res.authorizeUrl) {
        try {
          await api.openExternal(res.authorizeUrl)
        } catch {
          window.open(res.authorizeUrl, "_blank", "noopener,noreferrer")
        }
      }
      startPoll(res.id)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  // Immediate re-check when the desktop window regains focus after user finishes browser login
  useEffect(() => {
    if (!session || session.status !== "pending") return
    const recheck = () => {
      if (document.visibilityState === "hidden") return
      api.getAuthFlow(session.id).then((st) => {
        setSession(st)
        if (st.status === "completed") {
          if (st.connectionId) setConnectedId(st.connectionId)
          onDone()
          setStep("agent")
        }
      }).catch(() => {})
    }
    window.addEventListener("focus", recheck)
    document.addEventListener("visibilitychange", recheck)
    return () => {
      window.removeEventListener("focus", recheck)
      document.removeEventListener("visibilitychange", recheck)
    }
  }, [session, onDone])

  const startDeviceFlow = async () => {
    if (!selectedPlugin) return
    cancelPendingFlow()
    setSession(null)
    setBusy(true)
    setError(null)
    try {
      const res = await api.startAuthFlow({
        pluginId: selectedPlugin.id,
        protocol: selectedPlugin.protocols[0] || selectedPlugin.id,
        flowType: "device_flow",
        region,
        name: connName.trim() || providerShortName(selectedPlugin),
      })
      setSession(res)
      // CodeBuddy-style flows return a direct login URL with no user code: open it immediately.
      if (!res.userCode && res.verificationUrl) {
        api.openExternal(res.verificationUrl).catch(() => window.open(res.verificationUrl, "_blank"))
      }
      startPoll(res.id)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const submitApiKey = async (freeTrial = false) => {
    if (!selectedPlugin) return
    if (!freeTrial && isCompatiblePlugin(selectedPlugin) && !baseUrl.trim()) {
      setShowManual(true)
      setError("兼容接口需要填写 Base URL")
      return
    }
    if (!freeTrial && !apiKey.trim()) return
    setBusy(true)
    setError(null)
    try {
      const res = await api.startAuthFlow({
        pluginId: selectedPlugin.id,
        protocol: selectedPlugin.protocols[0] || selectedPlugin.id,
        flowType: "api_key",
        region,
        name: connName.trim() || providerShortName(selectedPlugin),
        baseUrl: baseUrl.trim() || undefined,
        proxyUrl: proxyUrl.trim() || undefined,
        apiKey: freeTrial ? "public" : apiKey.trim(),
      })
      if (res.status === "completed") {
        if (res.connectionId) setConnectedId(res.connectionId)
        onDone()
        setStep("agent")
      } else {
        setSession(res)
        setError("凭证未被接受，请检查后重试")
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const submitManualCode = async () => {
    if (!session || !manualCode.trim()) return
    setBusy(true)
    setError(null)
    try {
      const res = await api.submitAuthFlow(session.id, { code: manualCode.trim() })
      if (res.status === "completed") {
        if (res.connectionId) setConnectedId(res.connectionId)
        onDone()
        setStep("agent")
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const openDevicePage = async () => {
    if (!session?.userCode) return
    try {
      await navigator.clipboard.writeText(session.userCode)
      setCodeCopied(true)
      setTimeout(() => setCodeCopied(false), 2500)
    } catch {
      // ignore
    }
    if (session.verificationUrl) {
      api.openExternal(session.verificationUrl).catch(() => window.open(session.verificationUrl, "_blank"))
    }
  }

  const stepIndex = step === "pick" ? 0 : step === "connect" ? 1 : 2
  const stepLabels = ["选择平台", "授权", "接入 Agent"]
  const defaultAgent =
    selectedPlugin && (selectedPlugin.id === "codex" || selectedPlugin.protocols.some((x) => x.includes("codex")))
      ? "codex"
      : "claude"
  const hasAutoFlow = selectedPlugin?.authFlows?.some((f) => f.type === "oauth_pkce" || f.type === "device_flow")

  return createPortal(
    <div
      className="modal-backdrop"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div className="modal wizard-modal" role="dialog" aria-modal="true">
        <div className="wizard-header">
          <div className="wizard-title-row">
            <BrandMark size={26} />
            <h2 className="wizard-title">添加来源</h2>
            <button type="button" className="icon-btn" onClick={() => { cancelPendingFlow(); onClose() }} title="关闭">✕</button>
          </div>
          <div className="wizard-stepbar">
            {stepLabels.map((label, i) => (
              <div key={label} style={{ display: "contents" }}>
                {i > 0 && <span className="wizard-step-connector" />}
                <span className={`wizard-step ${i < stepIndex ? "done" : i === stepIndex ? "current" : ""}`}>
                  <span className="wizard-step-dot">{i < stepIndex ? <Check size={11} strokeWidth={3} /> : i + 1}</span>
                  {label}
                </span>
              </div>
            ))}
          </div>
        </div>

        {step === "pick" && (
          <>
            <div className="modal-body wizard-pick-body">
              <div className="search-field" style={{ marginBottom: 12 }}>
                <Search size={14} />
                <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="搜索平台…" />
              </div>
              <p className="connect-section-label">常用平台</p>
              <div className="provider-grid">
                {featuredList.map((p) => {
                  const v = providerVisual(p)
                  const hasLocal = localAccounts.some((a) => a.pluginId === p.id && a.available)
                  return (
                    <button
                      key={p.id}
                      type="button"
                      className={`provider-card ${selectedId === p.id ? "selected" : ""}`}
                      onClick={() => choosePlugin(p)}
                    >
                      <ProviderIcon plugin={p} monogram={v.monogram} brandColor={v.brandColor} size={34} iconSize={22} />
                      <span className="provider-card-copy">
                        <span className="provider-card-name">
                          <span className="provider-card-name-text">{providerShortName(p)}</span>
                          {hasLocal && <span className="provider-local-dot" title="本机已登录此账号" />}
                        </span>
                        <span className="provider-card-desc">{v.authLabel}</span>
                      </span>
                    </button>
                  )
                })}
              </div>

              {(showMore || query.trim()) && otherList.length > 0 && (
                <div className="provider-grid" style={{ marginTop: 10 }}>
                  {otherList.map((p) => {
                    const v = providerVisual(p)
                    return (
                      <button
                        key={p.id}
                        type="button"
                        className={`provider-card ${selectedId === p.id ? "selected" : ""}`}
                        onClick={() => choosePlugin(p)}
                      >
                        <ProviderIcon plugin={p} monogram={v.monogram} brandColor={v.brandColor} size={34} iconSize={22} />
                        <span className="provider-card-copy">
                          <span className="provider-card-name"><span className="provider-card-name-text">{providerShortName(p)}</span></span>
                          <span className="provider-card-desc">{v.authLabel}</span>
                        </span>
                      </button>
                    )
                  })}
                </div>
              )}

              {!query.trim() && (
                <button type="button" className="more-plugins-toggle" onClick={() => setShowMore((v) => !v)}>
                  <ChevronRight size={14} />
                  <span>更多兼容协议插件</span>
                  <span className="more-plugins-count">{plugins.length - featuredList.length} 个插件</span>
                </button>
              )}
            </div>
            <div className="modal-footer wizard-footer">
              <span className="section-note">添加后可随时在模型来源中管理</span>
              <div className="wizard-footer-actions">
                <button type="button" className="btn" onClick={onClose}>取消</button>
              </div>
            </div>
          </>
        )}

        {step === "connect" && selectedPlugin && selectedVisual && (
          <>
            <div className="modal-body wizard-pick-body">
              <div className="connect-summary-card" style={{ marginBottom: 14 }}>
                <ProviderIcon plugin={selectedPlugin} monogram={selectedVisual.monogram} brandColor={selectedVisual.brandColor} size={38} iconSize={24} />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div className="connect-summary-name">{providerShortName(selectedPlugin)}</div>
                  <div className="connect-summary-sub">{selectedVisual.authLabel} · {selectedVisual.description}</div>
                </div>
                <button type="button" className="btn btn-sm" onClick={() => { cancelPendingFlow(); setSession(null); setStep("pick") }}>更换平台</button>
              </div>

              {error && (
                <div className="notice notice-err" style={{ marginBottom: 12 }}>
                  <strong>提示</strong>{error}
                </div>
              )}

              {/* P0: Local account import primary highlighted card (#f0f7ff + #b9dcff) */}
              {pluginLocalAccount && (
                <div className="local-account-card stitch-local-primary" style={{ marginBottom: 10 }}>
                  <div className="local-account-info">
                    <CheckCircle2 size={20} style={{ color: "var(--status-ok)", flexShrink: 0 }} />
                    <div style={{ minWidth: 0 }}>
                      <div className="local-account-title">检测到本机已登录的 {providerShortName(selectedPlugin)} 账号</div>
                      <div className="local-account-sub">{pluginLocalAccount.detail} · 直接复用，无需重新登录</div>
                    </div>
                  </div>
                  <button
                    type="button"
                    className="btn btn-primary"
                    disabled={importingSource !== null}
                    onClick={() => handleImportLocal(pluginLocalAccount.source)}
                  >
                    {importingSource === pluginLocalAccount.source ? "导入中…" : "一键导入此账号"}
                  </button>
                </div>
              )}

              {/* Browser OAuth secondary card */}
              {selectedPlugin.authFlows?.some((f) => f.type === "oauth_pkce") && (
                <div className="oauth-card" style={{ marginBottom: 10 }}>
                  {!session || session.flowType !== "oauth_pkce" || session.status !== "pending" ? (
                    <div className="oauth-card-row">
                      <div style={{ minWidth: 0 }}>
                        <div className="oauth-card-title">在浏览器中登录 {providerShortName(selectedPlugin)}</div>
                        <div className="oauth-card-sub">
                          将自动打开浏览器并完成回调 — 客户端模式无需填写回调地址或 BaseURL
                        </div>
                      </div>
                      <button type="button" className="btn" disabled={busy} onClick={startOAuth}>
                        {busy ? "打开中…" : "打开浏览器"}
                      </button>
                    </div>
                  ) : (
                    <div className="oauth-card-waiting">
                      <div style={{ display: "flex", alignItems: "center", gap: 8, fontWeight: 600, marginBottom: 6 }}>
                        <Loader2 size={15} className="spin-icon" style={{ color: "var(--accent)" }} />
                        等待浏览器授权完成…
                      </div>
                      <div className="oauth-waiting-hint" style={{ marginBottom: 10 }}>
                        {session.callbackHint === "auto_loopback" || session.callbackHint === "loopback_post"
                          ? "已在本地监听回调端口，浏览器登录成功后会自动进入下一步，无需复制链接。"
                          : "浏览器登录后页面会显示授权码，复制粘贴到下方即可完成。"}
                      </div>
                      <div style={{ display: "flex", gap: 8, marginBottom: showManualCode || (session.callbackHint !== "auto_loopback" && session.callbackHint !== "loopback_post") ? 10 : 0 }}>
                        <button type="button" className="btn btn-sm" onClick={() => session.authorizeUrl && api.openExternal(session.authorizeUrl).catch(() => {})}>重新打开授权页</button>
                        <button type="button" className="btn btn-sm btn-ghost" onClick={() => setShowManualCode((v) => !v)}>
                          {session.callbackHint === "auto_loopback" || session.callbackHint === "loopback_post" ? "手动粘贴回调（兜底）" : "粘贴授权码"}
                        </button>
                      </div>
                      {(showManualCode || (session.callbackHint !== "auto_loopback" && session.callbackHint !== "loopback_post")) && (
                        <div style={{ display: "flex", gap: 8 }}>
                          <input className="input mono" placeholder="粘贴 code" value={manualCode} onChange={(e) => setManualCode(e.target.value)} />
                          <button type="button" className="btn btn-primary" disabled={busy || !manualCode.trim()} onClick={submitManualCode}>完成</button>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              )}

              {/* Device flow secondary card */}
              {selectedPlugin.authFlows?.some((f) => f.type === "device_flow") && (
                <div className="oauth-card" style={{ marginBottom: 10 }}>
                  {!session || session.flowType !== "device_flow" || session.status !== "pending" ? (
                    <div>
                      <div className="oauth-card-row">
                        <div>
                          <div className="oauth-card-title">
                            {selectedPlugin.id === "workbuddy"
                              ? "在浏览器中登录 WorkBuddy"
                              : selectedPlugin.id === "codebuddy"
                              ? "在浏览器中登录 CodeBuddy"
                              : selectedPlugin.id === "kimi"
                                ? "使用 Kimi 账号授权登录"
                                : selectedPlugin.id === "minimax"
                                  ? "使用 MiniMax Code 账号授权登录"
                                  : selectedPlugin.id === "qoder"
                                    ? "使用 Qoder 账号授权登录"
                                    : selectedPlugin.id === "stepfun"
                                      ? "使用 StepFun 账号授权登录"
                                      : selectedPlugin.id === "zcode"
                                        ? "使用 Zcode / Z.ai 账号授权登录"
                                        : selectedPlugin.id === "factory"
                                          ? "使用 Factory 账号授权登录"
                                          : "使用 GitHub 设备码登录"}
                          </div>
                          <div className="oauth-card-sub">
                            {selectedPlugin.id === "codebuddy" || selectedPlugin.id === "workbuddy" || selectedPlugin.id === "qoder" || selectedPlugin.id === "stepfun" || selectedPlugin.id === "zcode"
                              ? "自动打开授权页，网页登录后自动获取凭证，无需填写回调地址"
                              : selectedPlugin.id === "factory"
                                ? "自动打开授权页并显示设备码，确认后自动完成"
                                : "一键复制验证码并在网页确认，无需填写回调地址"}
                          </div>
                        </div>
                        <button type="button" className="btn" disabled={busy} onClick={startDeviceFlow}>
                          {busy ? "获取中…" : "开始授权"}
                        </button>
                      </div>
                      {["minimax", "codebuddy", "workbuddy", "qoder", "stepfun", "zcode", "kimi"].includes(selectedPlugin.id) && (
                        <div style={{ display: "flex", alignItems: "center", gap: 8, marginTop: 10, paddingTop: 10, borderTop: "1px solid var(--border-subtle, #eee)" }}>
                          <span className="section-note">站点：</span>
                          <select
                            className="input"
                            style={{ width: "auto", padding: "4px 10px", fontSize: 12.5 }}
                            value={region}
                            onChange={(e) => setRegion(e.target.value)}
                          >
                            {selectedPlugin.id === "minimax" ? (
                              <>
                                <option value="cn">国内版（minimax.cn）</option>
                                <option value="en">国际版（minimax.io）</option>
                              </>
                            ) : selectedPlugin.id === "qoder" ? (
                              <>
                                <option value="cn">国内版（qoder.cn）</option>
                                <option value="global">国际版（qoder.com）</option>
                              </>
                            ) : selectedPlugin.id === "stepfun" ? (
                              <>
                                <option value="cn">国内版（stepfun.com）</option>
                                <option value="global">国际版（stepfun.ai）</option>
                              </>
                            ) : selectedPlugin.id === "zcode" ? (
                              <>
                                <option value="bigmodel">智谱 BigModel</option>
                                <option value="zai">Z.ai 国际版</option>
                              </>
                            ) : selectedPlugin.id === "workbuddy" ? (
                              <>
                                <option value="cn">国内版（workbuddy.cn）</option>
                                <option value="intl">国际版（workbuddy.ai）</option>
                              </>
                            ) : selectedPlugin.id === "kimi" ? (
                              <>
                                <option value="cn">国内版（api.kimi.com）</option>
                                <option value="global">国际版（api.kimi.ai）</option>
                              </>
                            ) : (
                              <>
                                <option value="cn">国内版（codebuddy.cn）</option>
                                <option value="intl">国际版（workbuddy.ai）</option>
                              </>
                            )}
                          </select>
                        </div>
                      )}
                    </div>
                  ) : (
                    <div>
                      {session.userCode ? (
                        <>
                          <div className="oauth-card-sub" style={{ marginBottom: 8 }}>验证码（点击下方按钮自动复制并打开验证页）：</div>
                          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", marginBottom: 10 }}>
                            <span className="device-code mono" style={{ fontSize: 22 }}>{session.userCode}</span>
                            <button type="button" className="btn btn-primary" onClick={openDevicePage}>
                              <Copy size={13} />
                              {codeCopied ? "已复制" : "复制并打开"}
                            </button>
                          </div>
                        </>
                      ) : (
                        <div style={{ marginBottom: 10 }}>
                          <div className="oauth-card-sub" style={{ marginBottom: 8 }}>已打开授权页，如未自动弹出请点击下方按钮：</div>
                          <button
                            type="button"
                            className="btn btn-sm"
                            onClick={() => session.verificationUrl && api.openExternal(session.verificationUrl).catch(() => window.open(session.verificationUrl, "_blank"))}
                          >
                            打开授权页
                          </button>
                        </div>
                      )}
                      <div className="oauth-waiting-hint"><Loader2 size={12} className="spin-icon" /> 后台持续监听登录状态（窗口切到后台也不会中断）…</div>
                      <div style={{ display: "flex", gap: 8, marginTop: 10 }}>
                        {session.verificationUrl && (
                          <button
                            type="button"
                            className="btn btn-sm btn-ghost"
                            onClick={() => api.openExternal(session.verificationUrl!).catch(() => window.open(session.verificationUrl, "_blank"))}
                          >
                            重新打开登录页
                          </button>
                        )}
                        <button
                          type="button"
                          className="btn btn-sm"
                          onClick={() => {
                            api.getAuthFlow(session.id).then((st) => {
                              setSession(st)
                              if (st.status === "completed") {
                                if (st.connectionId) setConnectedId(st.connectionId)
                                onDone()
                                setStep("agent")
                              } else if (st.status === "failed") {
                                setError(st.error || "授权失败，请重新发起")
                              }
                            }).catch(() => {})
                          }}
                        >
                          已在网页完成登录？立即检查
                        </button>
                      </div>
                    </div>
                  )}
                </div>
              )}

              {/* Collapsible manual API Key / BaseURL fallback */}
              <button type="button" className="manual-toggle" onClick={() => setShowManual((v) => !v)}>
                <ChevronRight size={14} />
                <span>手动填写 API Key / BaseURL</span>
                <span className="manual-toggle-tag">高级</span>
              </button>

              {(showManual || (!pluginLocalAccount && !hasAutoFlow)) && (
                <div className="api-key-panel">
                  {selectedPlugin.id === "opencode-zen-free" ? (
                    <div className="free-trial-box" style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                      <span style={{ fontSize: 12.5, color: "var(--ink-secondary)" }}>免费公共通道，无需 API Key 即可添加。</span>
                      <button type="button" className="btn btn-primary" disabled={busy} onClick={() => submitApiKey(true)}>免费添加</button>
                    </div>
                  ) : (
                    <>
                      <div className="field">
                        <label>API Key</label>
                        <input type="password" className="input mono" placeholder="sk-..." value={apiKey} onChange={(e) => setApiKey(e.target.value)} />
                      </div>
                      <div className="field">
                        <label>{isCompatiblePlugin(selectedPlugin) ? "Base URL（必填）" : "Base URL（可选，留空使用官方默认端点）"}</label>
                        <input className="input mono" placeholder="https://api.example.com/v1" value={baseUrl} onChange={(e) => setBaseUrl(e.target.value)} />
                      </div>
                      {flowType !== "api_key" && (
                        <div className="field" style={{ marginBottom: 10 }}>
                          <span className="section-note">提示：也可在上方切换回授权登录；当前输入将作为 API Key 凭证保存。</span>
                        </div>
                      )}
                      <div style={{ display: "flex", justifyContent: "flex-end", marginTop: 8 }}>
                        <button type="button" className="btn btn-primary" disabled={busy || !apiKey.trim()} onClick={() => submitApiKey(false)}>
                          {busy ? "保存中…" : "使用 API Key 添加"}
                        </button>
                      </div>
                    </>
                  )}
                </div>
              )}
            </div>
            <div className="modal-footer wizard-footer">
              <span className="section-note">导入后自动发现可用模型</span>
              <div className="wizard-footer-actions">
                <button type="button" className="btn" onClick={() => { cancelPendingFlow(); setSession(null); setStep("pick") }}>上一步</button>
              </div>
            </div>
          </>
        )}

        {step === "agent" && (
          <>
            <div className="modal-body wizard-pick-body">
              <div className="wizard-success-head">
                <span className="success-check"><Check size={16} strokeWidth={3} /></span>
                <div>
                  <div className="wizard-success-title">{selectedPlugin ? providerShortName(selectedPlugin) : "模型来源"} 已添加</div>
                  {connectedModels.length > 0 ? (
                    <div className="wizard-success-sub">
                      已发现 {connectedModels.length} 个可用模型：
                      <span className="mono">{connectedModels.join(" · ")}</span>
                    </div>
                  ) : (
                    <div className="wizard-success-sub">正在后台同步可用模型列表，默认模型已可直接调用。</div>
                  )}
                </div>
              </div>
              <AgentConnectPanel snippets={snippets} defaultAgent={defaultAgent} />
            </div>
            <div className="modal-footer wizard-footer">
              <span className="section-note">无需手动抄写环境变量</span>
              <div className="wizard-footer-actions">
                <button type="button" className="btn" onClick={onClose}>稍后再说</button>
                <button type="button" className="btn btn-primary" onClick={onClose}>完成</button>
              </div>
            </div>
          </>
        )}
      </div>
    </div>,
    document.body,
  )
}
