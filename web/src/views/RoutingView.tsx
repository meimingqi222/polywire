import { useEffect, useState } from "react"
import { Plus, Trash2 } from "lucide-react"
import { api } from "../api/client"
import type { QueueStats, RoutingConfig, RoutingGroup } from "../api/types"
import { ToolbarPortal } from "../components/ToolbarContext"

interface Props {
  groups: RoutingGroup[]
  concurrency: QueueStats | null
  onChanged: () => void
}

export function RoutingView({ groups, concurrency, onChanged }: Props) {
  const [name, setName] = useState("")
  const [alias, setAlias] = useState("")
  const [modelsInput, setModelsInput] = useState("")

  const [maxConc, setMaxConc] = useState(0)
  const [maxQueue, setMaxQueue] = useState(100)
  const [timeoutMs, setTimeoutMs] = useState(30000)
  const [routingCfg, setRoutingCfg] = useState<RoutingConfig | null>(null)

  const [msg, setMsg] = useState<{ kind: "ok" | "err"; text: string } | null>(null)
  const [saving, setSaving] = useState(false)
  const [showAdd, setShowAdd] = useState(false)

  useEffect(() => {
    if (concurrency) {
      setMaxConc(concurrency.maxConcurrentPerCred)
      setMaxQueue(concurrency.maxQueueSize)
      setTimeoutMs(concurrency.queueTimeoutMs)
    }
  }, [concurrency])

  useEffect(() => {
    api.getRoutingConfig().then(setRoutingCfg).catch(() => setRoutingCfg(null))
  }, [])

  const addGroup = async (e: React.FormEvent) => {
    e.preventDefault()
    const list = modelsInput.split(",").map((s) => s.trim()).filter(Boolean)
    if (!alias.trim() || list.length === 0) {
      setMsg({ kind: "err", text: "请填写虚拟别名及至少一个候选模型 ID" })
      return
    }
    setSaving(true)
    setMsg(null)
    try {
      await api.upsertRoutingGroup({
        name: name.trim() || alias.trim(),
        alias: alias.trim(),
        models: list,
        enabled: true,
      })
      setName("")
      setAlias("")
      setModelsInput("")
      setShowAdd(false)
      setMsg({ kind: "ok", text: `已保存路由组「${alias.trim()}」` })
      onChanged()
    } catch (err) {
      setMsg({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setSaving(false)
    }
  }

  const removeGroup = async (id: string) => {
    try {
      await api.deleteRoutingGroup(id)
      onChanged()
    } catch (err) {
      setMsg({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    }
  }

  const saveRouting = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!routingCfg) return
    setSaving(true)
    setMsg(null)
    try {
      const updated = await api.patchRoutingConfig(routingCfg)
      setRoutingCfg(updated)
      setMsg({ kind: "ok", text: "多账号路由与缓存亲和配置已热生效" })
    } catch (err) {
      setMsg({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setSaving(false)
    }
  }

  const updateGroup = async (g: RoutingGroup, patch: Partial<RoutingGroup>, label: string) => {
    try {
      await api.upsertRoutingGroup({ ...g, ...patch })
      setMsg({ kind: "ok", text: `已更新「${g.alias}」${label}` })
      onChanged()
    } catch (err) {
      setMsg({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    }
  }

  const saveConcurrency = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    setMsg(null)
    try {
      await api.patchConcurrency({
        maxConcurrentPerCred: Number(maxConc),
        maxQueueSize: Number(maxQueue),
        queueTimeoutMs: Number(timeoutMs),
      })
      setMsg({ kind: "ok", text: "并发队列参数已热生效" })
      onChanged()
    } catch (err) {
      setMsg({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setSaving(false)
    }
  }

  return (
    <div>
      <ToolbarPortal>
        <button type="button" className="btn btn-primary" style={{ height: 28 }} onClick={() => setShowAdd((v) => !v)}>
          <Plus size={14} />
          新建别名组
        </button>
      </ToolbarPortal>

      {msg && (
        <div className={`notice ${msg.kind === "err" ? "notice-err" : ""}`}>
          <strong>{msg.kind === "err" ? "错误" : "已更新"}</strong>
          {msg.text}
        </div>
      )}

      <section className="section">
        <div className="section-header">
          <h2 className="section-title">多账号缓存亲和与负载策略</h2>
          <span className="section-note">同优先级账号之间生效；数字越小优先级越高</span>
        </div>
        {routingCfg ? (
          <form className="form-group" onSubmit={saveRouting}>
            <div className="form-row">
              <div>
                <span className="form-row-label">账号选择策略</span>
                <span className="form-row-hint">quota 优先用剩余额度更多的账号；round-robin 按权重真实轮转</span>
              </div>
              <div className="form-row-control">
                <select className="input" style={{ width: 170 }} value={routingCfg.strategy} onChange={(e) => setRoutingCfg({ ...routingCfg, strategy: e.target.value })}>
                  <option value="quota">quota（默认）</option>
                  <option value="round-robin">weighted round-robin</option>
                  <option value="fill-first">fill-first</option>
                  <option value="least-used">least-used</option>
                </select>
              </div>
            </div>
            <div className="form-row">
              <div>
                <span className="form-row-label">会话亲和模式</span>
                <span className="form-row-hint">session 粘住整段会话；turn 每轮可重选；auto 只在有缓存收益时粘住</span>
              </div>
              <div className="form-row-control">
                <select className="input" style={{ width: 130 }} value={routingCfg.affinity} onChange={(e) => setRoutingCfg({ ...routingCfg, affinity: e.target.value })}>
                  <option value="session">session</option>
                  <option value="turn">turn</option>
                  <option value="auto">auto</option>
                  <option value="off">off</option>
                </select>
              </div>
            </div>
            <div className="form-row">
              <span className="form-row-label">启用会话亲和</span>
              <div className="form-row-control">
                <input type="checkbox" checked={routingCfg.sessionAffinity} onChange={(e) => setRoutingCfg({ ...routingCfg, sessionAffinity: e.target.checked })} />
              </div>
            </div>
            <div className="form-row">
              <span className="form-row-label">亲和 TTL（分钟）</span>
              <div className="form-row-control">
                <input type="number" min={1} className="input mono" style={{ width: 90 }} value={Math.round(routingCfg.sessionAffinityTtlMs / 60000)} onChange={(e) => setRoutingCfg({ ...routingCfg, sessionAffinityTtlMs: Math.max(1, Number(e.target.value)) * 60000 })} />
              </div>
            </div>
            <div className="form-row" style={{ background: "var(--bg-subtle)", justifyContent: "flex-end", minHeight: 40 }}>
              <button type="submit" className="btn btn-primary" disabled={saving}>应用路由配置</button>
            </div>
          </form>
        ) : (
          <div className="panel panel-pad">正在读取路由配置…</div>
        )}
      </section>

      <section className="section">
        <div className="section-header">
          <h2 className="section-title">虚拟模型别名</h2>
          <span className="section-note">调用别名时按顺序自动切换候选模型</span>
        </div>

        {showAdd && (
          <form className="panel panel-pad" onSubmit={addGroup} style={{ marginBottom: 14 }}>
            <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
              <div className="field">
                <label>名称</label>
                <input className="input" placeholder="例如：主力编程" value={name} onChange={(e) => setName(e.target.value)} />
              </div>
              <div className="field">
                <label>虚拟模型别名</label>
                <input className="input mono" placeholder="coding-primary" value={alias} onChange={(e) => setAlias(e.target.value)} />
              </div>
            </div>
            <div className="field" style={{ marginTop: 10 }}>
              <label>候选模型链（英文逗号分隔，按优先级排序）</label>
              <input className="input mono" placeholder="claude-sonnet-4-6, gpt-5.4, gemini-2.5-pro" value={modelsInput} onChange={(e) => setModelsInput(e.target.value)} />
            </div>
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8, marginTop: 12 }}>
              <button type="button" className="btn" onClick={() => setShowAdd(false)}>取消</button>
              <button type="submit" className="btn btn-primary" disabled={saving}>保存别名组</button>
            </div>
          </form>
        )}

        <div className="table-wrap">
          {groups.length === 0 ? (
            <div className="empty-state">
              <p className="empty-title">尚未定义别名组</p>
              <p className="empty-desc">通过虚拟别名可将同一请求自动故障转移到多个上游模型。</p>
            </div>
          ) : (
            <table className="data-table">
              <thead>
                <tr>
                  <th>别名</th>
                  <th>名称</th>
                  <th>候选模型故障转移链</th>
                  <th>模型策略</th>
                  <th>会话亲和</th>
                  <th className="right">操作</th>
                </tr>
              </thead>
              <tbody>
                {groups.map((g) => (
                  <tr key={g.id}>
                    <td className="mono" style={{ fontWeight: 600 }}>{g.alias}</td>
                    <td>{g.name}</td>
                    <td>
                      <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
                        {g.models.map((m, idx) => (
                          <span key={`${g.id}-${idx}-${m}`} className="code-tag">{idx + 1}. {m}</span>
                        ))}
                      </div>
                    </td>
                    <td>
                      <select className="input" style={{ width: 105, height: 28 }} value={g.strategy || "priority"} onChange={(e) => void updateGroup(g, { strategy: e.target.value }, "模型策略")}>
                        <option value="priority">priority</option>
                        <option value="round-robin">round-robin</option>
                      </select>
                    </td>
                    <td>
                      <select className="input" style={{ width: 105, height: 28 }} value={g.affinity || "inherit"} onChange={(e) => void updateGroup(g, { affinity: e.target.value === "inherit" ? "" : e.target.value }, "会话亲和")}>
                        <option value="inherit">跟随全局</option>
                        <option value="session">session</option>
                        <option value="turn">turn</option>
                        <option value="auto">auto</option>
                        <option value="off">off</option>
                      </select>
                    </td>
                    <td className="right">
                      <button type="button" className="btn btn-sm btn-ghost btn-danger" onClick={() => removeGroup(g.id)}>
                        <Trash2 size={13} />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </section>

      <section className="section">
        <div className="section-header">
          <h2 className="section-title">并发队列限制（热生效）</h2>
          {concurrency && (
            <span className="section-note num">
              活跃 {concurrency.activeTotal} · 排队 {concurrency.waiting} · 拒流 {concurrency.totalRejectedFull}
            </span>
          )}
        </div>
        <form className="form-group" onSubmit={saveConcurrency}>
          <div className="form-row">
            <div>
              <span className="form-row-label">单凭证最大并发</span>
              <span className="form-row-hint">0 表示不限制并发数</span>
            </div>
            <div className="form-row-control">
              <input type="number" min={0} className="input mono" style={{ width: 90 }} value={maxConc} onChange={(e) => setMaxConc(Number(e.target.value))} />
            </div>
          </div>
          <div className="form-row">
            <span className="form-row-label">共享等待队列上限</span>
            <div className="form-row-control">
              <input type="number" min={1} className="input mono" style={{ width: 90 }} value={maxQueue} onChange={(e) => setMaxQueue(Number(e.target.value))} />
            </div>
          </div>
          <div className="form-row">
            <span className="form-row-label">排队超时（毫秒）</span>
            <div className="form-row-control">
              <input type="number" min={1000} step={1000} className="input mono" style={{ width: 100 }} value={timeoutMs} onChange={(e) => setTimeoutMs(Number(e.target.value))} />
            </div>
          </div>
          <div className="form-row" style={{ background: "var(--bg-subtle)", justifyContent: "flex-end", minHeight: 40 }}>
            <button type="submit" className="btn btn-primary" disabled={saving}>应用配置</button>
          </div>
        </form>
      </section>
    </div>
  )
}
