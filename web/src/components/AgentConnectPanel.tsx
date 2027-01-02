import { useEffect, useMemo, useState } from "react"
import { Check, CheckCircle2, Copy, RefreshCw } from "lucide-react"
import { api } from "../api/client"
import type { AgentSnippet } from "../api/types"

const AGENT_META: Record<string, { name: string; letter: string; bg: string; color: string; sub: string }> = {
  claude: { name: "Claude Code", letter: "C", bg: "rgba(217, 119, 87, 0.16)", color: "#b8421e", sub: "~/.claude/settings.json" },
  codex: { name: "Codex", letter: "O", bg: "rgba(0, 122, 255, 0.12)", color: "#0066d6", sub: "~/.codex/config.toml" },
  codebuddy: { name: "CodeBuddy", letter: "B", bg: "rgba(7, 193, 96, 0.14)", color: "#059669", sub: "~/.codebuddy/models.json" },
  workbuddy: { name: "WorkBuddy", letter: "W", bg: "rgba(37, 99, 235, 0.14)", color: "#1d4ed8", sub: "~/.workbuddy/models.json" },
  opencode: { name: "OpenCode", letter: "O", bg: "rgba(14, 165, 233, 0.14)", color: "#0284c7", sub: "~/.config/opencode/opencode.json" },
  pi: { name: "Pi", letter: "P", bg: "rgba(168, 85, 247, 0.14)", color: "#9333ea", sub: "~/.pi/agent/models.json" },
  aider: { name: "Aider", letter: "A", bg: "rgba(245, 158, 11, 0.16)", color: "#b45309", sub: "~/.aider.conf.yml" },
  goose: { name: "Goose", letter: "G", bg: "rgba(34, 197, 94, 0.14)", color: "#15803d", sub: "~/.config/goose/custom_providers" },
  crush: { name: "Crush", letter: "R", bg: "rgba(236, 72, 153, 0.14)", color: "#be185d", sub: "~/.config/crush/crushrc" },
  kimi: { name: "Kimi Code", letter: "K", bg: "rgba(79, 70, 229, 0.13)", color: "#4f46e5", sub: "~/.kimi-code/config.toml" },
  qwen: { name: "Qwen Code", letter: "Q", bg: "rgba(6, 182, 212, 0.14)", color: "#0e7490", sub: "~/.qwen/settings.json" },
  continue: { name: "Continue", letter: "N", bg: "rgba(100, 116, 139, 0.14)", color: "#475569", sub: "~/.continue/config.yaml" },
  gemini: { name: "Gemini CLI", letter: "G", bg: "rgba(59, 130, 246, 0.14)", color: "#2563eb", sub: "~/.gemini/.env" },
  openai: { name: "其他兼容工具", letter: "S", bg: "rgba(120, 120, 128, 0.16)", color: "#515154", sub: "OPENAI_BASE_URL · OPENAI_API_KEY" },
}

const APPLIABLE_AGENTS = new Set(["claude", "codex", "codebuddy", "workbuddy", "opencode", "pi", "aider", "goose", "crush", "kimi", "qwen", "continue", "gemini"])
const MULTI_MODEL_AGENTS = new Set(["codebuddy", "workbuddy", "pi", "goose", "crush", "kimi", "qwen", "continue"])
const AGENT_ORDER = ["claude", "codex", "opencode", "pi", "aider", "goose", "crush", "kimi", "qwen", "continue", "gemini", "codebuddy", "workbuddy", "openai"]

function AgentPicker({ ordered, current, onChange }: { ordered: AgentSnippet[]; current: string; onChange: (agent: string) => void }) {
  return (
    <select
      className="input"
      value={current}
      onChange={(e) => onChange(e.target.value)}
      style={{ width: 138, height: 28, fontSize: 12, padding: "0 8px", flexShrink: 0 }}
      aria-label="选择编码工具"
    >
      {ordered.map((s) => (
        <option key={s.agent} value={s.agent}>{metaFor(s).name}</option>
      ))}
    </select>
  )
}

function metaFor(s: AgentSnippet) {
  return (
    AGENT_META[s.agent] ?? {
      name: s.label,
      letter: s.label.trim().slice(0, 1).toUpperCase(),
      bg: "rgba(120, 120, 128, 0.16)",
      color: "#515154",
      sub: s.configPath || Object.keys(s.env || {}).join(" · "),
    }
  )
}

function envText(s: AgentSnippet): string {
  return Object.entries(s.env || {})
    .map(([k, v]) => `${k}=${v}`)
    .join("\n")
}


function withSelectedModel(text: string, model: string): string {
  return model ? text.replaceAll("<模型>", model) : text
}

interface WriteState {
  applied: boolean
  backedUp: boolean
  path?: string
  modelId?: string
  modelIds?: string[]
  error?: string
}


function uniqueStrings(items: string[]): string[] {
  const seen = new Set<string>()
  return items.filter((item) => {
    const v = item.trim()
    if (!v || seen.has(v)) return false
    seen.add(v)
    return true
  })
}

function WriteModelsPicker({
  models,
  defaultModel,
  extraModels,
  onChange,
}: {
  models: string[]
  defaultModel: string
  extraModels: string[]
  onChange: (models: string[]) => void
}) {
  const [open, setOpen] = useState(false)
  const selected = new Set(uniqueStrings([defaultModel, ...extraModels]))
  const count = selected.size
  if (models.length <= 1) return null

  const toggle = (id: string) => {
    if (id === defaultModel) return
    onChange(selected.has(id) ? extraModels.filter((m) => m !== id) : uniqueStrings([...extraModels, id]))
  }

  return (
    <div style={{ marginTop: 8 }}>
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
        <span className="section-note" style={{ margin: 0, lineHeight: 1.4, minWidth: 0 }}>
          {defaultModel ? (
            <>默认写入 <span className="mono" style={{ wordBreak: "break-all" }}>{defaultModel}</span>{extraModels.length > 0 ? `，另选 ${extraModels.length} 个` : ""}</>
          ) : (
            "未选默认模型时，第一个勾选模型会作为默认模型"
          )}
        </span>
        <button type="button" className="link-btn" style={{ flexShrink: 0 }} onClick={() => setOpen((v) => !v)}>
          {open ? "收起模型" : `选择模型（${count}）`}
        </button>
      </div>
      {open && (
        <div style={{ marginTop: 7, padding: 8, border: "1px solid var(--border-subtle, #e5e5e5)", borderRadius: 8 }}>
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8, marginBottom: 6 }}>
            <button type="button" className="link-btn" onClick={() => onChange(models.filter((id) => id !== defaultModel))}>全选</button>
            <button type="button" className="link-btn" onClick={() => onChange([])}>清空额外</button>
          </div>
          <div className="model-chip-list" style={{ maxHeight: 112, overflowY: "auto" }}>
            {models.map((id) => {
              const active = selected.has(id)
              const isDefault = id === defaultModel
              return (
                <button
                  key={id}
                  type="button"
                  className={`btn btn-sm ${active ? "btn-primary" : ""}`}
                  title={isDefault ? "默认模型，始终写入" : active ? "点击取消写入" : "点击一起写入"}
                  onClick={() => toggle(id)}
                >
                  {active && <Check size={11} />}
                  <span className="mono">{id}</span>
                  {isDefault ? "默认" : ""}
                </button>
              )
            })}
          </div>
        </div>
      )}
    </div>
  )
}

interface Props {
  snippets?: AgentSnippet[]
  defaultAgent?: string
  /** Model ID selected in the homepage model-ID card; written into agent provider configs. */
  selectedModel?: string
  /** Number of configured model sources, used by the compact three-step guide. */
  sourceCount?: number
  /** wizard: full step-3 panel. settings: grouped System Settings rows. compact: overview card. */
  variant?: "wizard" | "settings" | "compact"
}

export function AgentConnectPanel({ snippets: snippetsProp, defaultAgent, selectedModel = "", sourceCount = 0, variant = "wizard" }: Props) {
  const [fetchedSnippets, setFetchedSnippets] = useState<AgentSnippet[]>([])
  const [activeAgent, setActiveAgent] = useState(defaultAgent || "claude")
  const [copiedEnv, setCopiedEnv] = useState(false)
  const [copiedSnippet, setCopiedSnippet] = useState(false)
  const [applying, setApplying] = useState(false)
  const [writeStates, setWriteStates] = useState<Record<string, WriteState>>({})
  const [availableModels, setAvailableModels] = useState<string[]>([])
  const [extraModels, setExtraModels] = useState<string[]>([])

  const [authMeta, setAuthMeta] = useState<{ apiKey?: string; authRequired?: boolean; isLoopbackOnly?: boolean } | null>(null)
  const [keyCopied, setKeyCopied] = useState(false)

  const snippets = snippetsProp ?? fetchedSnippets

  useEffect(() => {
    setActiveAgent(defaultAgent || "claude")
  }, [defaultAgent])

  useEffect(() => {
    setExtraModels((prev) => prev.filter((id) => id !== selectedModel))
  }, [selectedModel])

  useEffect(() => {
    api
      .agentSnippets()
      .then((res) => {
        if (!snippetsProp) setFetchedSnippets(res.snippets || [])
        setAuthMeta({ apiKey: res.apiKey, authRequired: res.authRequired, isLoopbackOnly: res.isLoopbackOnly })
        setAvailableModels(res.models || [])
      })
      .catch(() => {})
  }, [snippetsProp])

  const ordered = useMemo(() => {
    const rank = (a: string) => {
      const idx = AGENT_ORDER.indexOf(a)
      return idx >= 0 ? idx : AGENT_ORDER.length
    }
    return [...snippets].sort((a, b) => rank(a.agent) - rank(b.agent))
  }, [snippets])

  const current = ordered.find((s) => s.agent === activeAgent) ?? ordered[0] ?? null
  const selectableModels = useMemo(() => {
    const base = uniqueStrings(availableModels)
    if (selectedModel && !base.includes(selectedModel)) return [selectedModel, ...base]
    return base
  }, [availableModels, selectedModel])
  const effectiveModel = selectedModel || selectableModels[0] || ""
  const writeModels = useMemo(() => uniqueStrings([effectiveModel, ...extraModels]), [effectiveModel, extraModels])

  if (ordered.length === 0) {
    return <p className="section-note">正在读取 Agent 接入配置…</p>
  }

  const copyText = async (text: string, onDone: (v: boolean) => void) => {
    try {
      await navigator.clipboard.writeText(text)
      onDone(true)
      setTimeout(() => onDone(false), 1600)
    } catch {
      // clipboard unavailable in some webview contexts
    }
  }

  const apply = async (agent: string) => {
    setApplying(true)
    try {
      const res = await api.applyAgent(agent, effectiveModel || undefined, writeModels)
      setWriteStates((prev) => ({
        ...prev,
        [agent]: { applied: res.applied, backedUp: !!res.backedUp, path: res.path, modelId: res.modelId, modelIds: res.modelIds },
      }))
    } catch (err) {
      setWriteStates((prev) => ({
        ...prev,
        [agent]: {
          applied: false,
          backedUp: false,
          error: err instanceof Error ? err.message : String(err),
        },
      }))
    } finally {
      setApplying(false)
    }
  }

  const stateFor = (s: AgentSnippet): WriteState => {
    const local = writeStates[s.agent]
    if (local) return local
    return { applied: !!s.applied, backedUp: false }
  }

  const keyInfoBlock = (
    <div className="agent-apikey-note">
      <div style={{ flex: 1, minWidth: 0 }}>
        <div style={{ fontSize: 11.5, fontWeight: 600, color: "var(--ink-primary)" }}>
          {authMeta?.apiKey
            ? "已启用网关 API Key"
            : authMeta?.isLoopbackOnly === false
              ? "局域网访问已开启"
              : "本机免密模式（无需真实 API Key）"}
        </div>
        <div style={{ fontSize: 11, color: "var(--ink-muted)", marginTop: 2, lineHeight: 1.45 }}>
          {authMeta?.apiKey
            ? `Key：${authMeta.apiKey.slice(0, 10)}…${authMeta.apiKey.slice(-4)}（已自动写入上方配置）`
            : authMeta?.isLoopbackOnly === false
              ? "请在「设置 → 本机网关」配置 API Key 后供局域网客户端使用"
              : "网关仅监听 127.0.0.1，未强制校验 Key；可在「设置 → 本机网关」生成 API Key（局域网访问时会自动生成）"}
        </div>
      </div>
      <div style={{ display: "flex", gap: 6, flexShrink: 0 }}>
        {authMeta?.apiKey && (
          <button
            type="button"
            className="btn btn-sm"
            onClick={async () => {
              await navigator.clipboard.writeText(authMeta.apiKey || "")
              setKeyCopied(true)
              setTimeout(() => setKeyCopied(false), 1500)
            }}
          >
            {keyCopied ? "已复制" : "复制 Key"}
          </button>
        )}
      </div>
    </div>
  )

  if (variant === "compact") {
    const cur = current
    const st = stateFor(cur)
    const canWrite = APPLIABLE_AGENTS.has(cur.agent)
    const statusText = st.applied
      ? st.modelId
        ? st.modelIds && st.modelIds.length > 1
          ? `已写入 ${st.modelIds.length} 个模型 · 默认 ${st.modelId}`
          : `已写入 · ${st.modelId}`
        : `已写入 ${st.path || cur.configPath || ""}${st.backedUp ? "（原文件已备份）" : ""}`
      : cur.applied
        ? `已接入 ${cur.configPath || ""}`
        : "复制后在终端运行，或直接一键写入配置"
    return (
      <div className="panel panel-pad overview-card">
        <div className="section-header" style={{ alignItems: "center", marginBottom: 10, gap: 8, flexWrap: "wrap" }}>
          <h2 className="section-title" style={{ whiteSpace: "nowrap", flexShrink: 0 }}>
            接入编码工具
          </h2>
          <AgentPicker
            ordered={ordered}
            current={cur.agent}
            onChange={(agent) => {
              setActiveAgent(agent)
              setCopiedSnippet(false)
            }}
          />
        </div>
        <div className="connect-steps" aria-label="接入步骤">
          <div className={`connect-step ${sourceCount > 0 ? "done" : "active"}`}>
            <span className="connect-step-num">{sourceCount > 0 ? <Check size={10} /> : "1"}</span>
            <span>添加来源</span>
          </div>
          <div className={`connect-step ${effectiveModel ? "done" : sourceCount > 0 ? "active" : ""}`}>
            <span className="connect-step-num">{effectiveModel ? <Check size={10} /> : "2"}</span>
            <span>选择模型</span>
          </div>
          <div className={`connect-step ${st.applied ? "done" : effectiveModel || sourceCount > 0 ? "active" : ""}`}>
            <span className="connect-step-num">{st.applied ? <Check size={10} /> : "3"}</span>
            <span>一键接入</span>
          </div>
        </div>
        {MULTI_MODEL_AGENTS.has(cur.agent) && (
          <WriteModelsPicker models={selectableModels} defaultModel={effectiveModel} extraModels={extraModels} onChange={setExtraModels} />
        )}
        <pre className="code-block connect-code-block">
          {withSelectedModel(cur.snippet, effectiveModel)}
        </pre>
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", marginTop: 10, gap: 8 }}>
          <span
            style={{
              fontSize: 11.5,
              color: st.applied ? "var(--status-ok)" : "var(--ink-muted)",
              whiteSpace: "nowrap",
              overflow: "hidden",
              textOverflow: "ellipsis",
            }}
            title={statusText}
          >
            {statusText}
          </span>
          <div style={{ display: "flex", gap: 6, flexShrink: 0 }}>
            {canWrite && (
              <button type="button" className="btn btn-sm" onClick={() => apply(cur.agent)} disabled={applying}>
                {applying ? "写入中…" : st.applied ? "重新写入" : MULTI_MODEL_AGENTS.has(cur.agent) && writeModels.length > 1 ? "一键写入所选模型" : "一键写入配置"}
              </button>
            )}
            <button type="button" className="btn btn-sm" onClick={() => copyText(withSelectedModel(cur.snippet, effectiveModel), setCopiedSnippet)}>
              {copiedSnippet ? <Check size={12} /> : <Copy size={12} />}
              {copiedSnippet ? "已复制" : "复制命令"}
            </button>
          </div>
        </div>
        {st.error && <div className="notice notice-err" style={{ marginTop: 8 }}>{st.error}</div>}
      </div>
    )
  }

  if (variant === "settings") {
    return (
      <div>
        {keyInfoBlock}
      <div className="settings-group">
        {ordered.map((s) => {
          const meta = metaFor(s)
          const st = stateFor(s)
          const canWrite = APPLIABLE_AGENTS.has(s.agent)
          return (
            <div className="settings-row" key={s.agent}>
              <div className="agent-row-left">
                <span className="agent-tile" style={{ background: meta.bg, color: meta.color }}>
                  {meta.letter}
                </span>
                <div style={{ minWidth: 0 }}>
                  <div className="settings-row-label">{meta.name}</div>
                  <div className="agent-row-sub mono">{s.configPath || meta.sub}</div>
                </div>
              </div>
              <div className="settings-row-control">
                {st.applied && (
                  <span className="agent-status ok">
                    <CheckCircle2 size={13} />
                    {st.modelId ? (st.modelIds && st.modelIds.length > 1 ? `已接入 ${st.modelIds.length} 个模型` : `已接入 · ${st.modelId}`) : st.backedUp ? "已写入 · 原文件已备份" : "已接入"}
                  </span>
                )}
                {st.error && <span className="agent-status err">{st.error}</span>}
                {canWrite ? (
                  <button type="button" className="btn btn-sm" disabled={applying} onClick={() => apply(s.agent)}>
                    {applying ? "写入中…" : st.applied ? "重新写入" : MULTI_MODEL_AGENTS.has(s.agent) && MULTI_MODEL_AGENTS.has(current.agent) && writeModels.length > 1 ? "写入所选模型" : "写入配置"}
                  </button>
                ) : (
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => copyText(withSelectedModel(envText(s), effectiveModel), setCopiedEnv)}
                  >
                    {copiedEnv ? <Check size={12} /> : <Copy size={12} />}
                    {copiedEnv ? "已复制" : "复制环境变量"}
                  </button>
                )}
              </div>
            </div>
          )
        })}
      </div>
      </div>
    )
  }

  // Wizard step-3 variant
  const meta = metaFor(current)
  const st = stateFor(current)
  const env = withSelectedModel(envText(current), effectiveModel)
  const canWrite = APPLIABLE_AGENTS.has(current.agent)

  return (
    <div>
      {keyInfoBlock}
      <div className="agent-panel-head">
        <span className="connect-section-label" style={{ margin: 0 }}>一键接入编码工具</span>
        <AgentPicker ordered={ordered} current={current.agent} onChange={setActiveAgent} />
      </div>

      <div className="agent-card">
        <div className="agent-card-head">
          <div className="agent-row-left">
            <span className="agent-tile" style={{ background: meta.bg, color: meta.color }}>
              {meta.letter}
            </span>
            <div style={{ minWidth: 0 }}>
              <div className="agent-card-title">{meta.name}</div>
              <div className="agent-row-sub mono">{current.configPath || meta.sub}</div>
            </div>
          </div>
          {st.applied ? (
            <span className="agent-status ok">
              <CheckCircle2 size={13} />
              {st.modelId ? (st.modelIds && st.modelIds.length > 1 ? `已写入 ${st.modelIds.length} 个模型` : `已写入 · ${st.modelId}`) : st.backedUp ? "已写入 · 原文件已备份" : "已写入"}
            </span>
          ) : (
            <span className="agent-status muted">未写入</span>
          )}
        </div>
        {st.error && <div className="notice notice-err" style={{ marginBottom: 8 }}>{st.error}</div>}
        <div className="env-preview">
          <pre className="env-preview-text mono">{env}</pre>
          <button
            type="button"
            className="icon-btn"
            style={{ width: 24, height: 24 }}
            title="复制环境变量"
            onClick={() => copyText(env, setCopiedEnv)}
          >
            {copiedEnv ? <Check size={13} /> : <Copy size={13} />}
          </button>
        </div>
      </div>

      {MULTI_MODEL_AGENTS.has(current.agent) && (
        <WriteModelsPicker models={selectableModels} defaultModel={effectiveModel} extraModels={extraModels} onChange={setExtraModels} />
      )}

      <div className="agent-card-actions">
        <button type="button" className="btn btn-sm" onClick={() => copyText(withSelectedModel(current.snippet, effectiveModel), setCopiedSnippet)}>
          {copiedSnippet ? <Check size={12} /> : <Copy size={12} />}
          {copiedSnippet ? "已复制命令" : "复制命令"}
        </button>
        {canWrite && (
          <button type="button" className="btn btn-sm" disabled={applying} onClick={() => apply(current.agent)}>
            <RefreshCw size={12} />
            {applying ? "写入中…" : st.applied ? "重新写入" : MULTI_MODEL_AGENTS.has(current.agent) && writeModels.length > 1 ? "写入所选模型" : "写入配置"}
          </button>
        )}
      </div>
      <p className="section-note" style={{ margin: "10px 0 0", lineHeight: 1.5 }}>
        之后可在 设置 › Agent 接入 中重新写入或切换工具。
      </p>
    </div>
  )
}

export { AGENT_META }
