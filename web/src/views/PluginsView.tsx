import { useState } from "react"
import { RefreshCw } from "lucide-react"
import { api } from "../api/client"
import type { PluginManifest, SupervisedStatus } from "../api/types"
import { ToolbarPortal } from "../components/ToolbarContext"

interface Props {
  plugins: PluginManifest[]
  externalStatus: SupervisedStatus[]
  onChanged: () => void
}

export function PluginsView({ plugins, externalStatus, onChanged }: Props) {
  const [filter, setFilter] = useState<"all" | "builtin" | "external_uds">("all")
  const [reloading, setReloading] = useState(false)
  const [notice, setNotice] = useState<string | null>(null)

  const statusById = new Map(externalStatus.map((s) => [s.id, s]))

  const filtered = plugins.filter((p) => (filter === "all" ? true : p.track === filter))
  const builtinCount = plugins.filter((p) => p.track === "builtin").length
  const externalCount = plugins.filter((p) => p.track === "external_uds").length

  const handleReload = async () => {
    setReloading(true)
    setNotice(null)
    try {
      const res = await api.reloadPlugins()
      setNotice(
        `重载完成：加载 ${res.loaded?.length ?? 0} 个，卸载 ${res.unloaded?.length ?? 0} 个${
          res.errors?.length ? `（告警 ${res.errors.length} 条）` : ""
        }`,
      )
      onChanged()
    } catch (err) {
      setNotice(`重载失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setReloading(false)
    }
  }

  return (
    <div>
      <ToolbarPortal>
        <div className="segmented segmented-sm">
          <button
            type="button"
            className={`segmented-btn ${filter === "all" ? "active" : ""}`}
            onClick={() => setFilter("all")}
          >
            全部 {plugins.length}
          </button>
          <button
            type="button"
            className={`segmented-btn ${filter === "builtin" ? "active" : ""}`}
            onClick={() => setFilter("builtin")}
          >
            内置 {builtinCount}
          </button>
          <button
            type="button"
            className={`segmented-btn ${filter === "external_uds" ? "active" : ""}`}
            onClick={() => setFilter("external_uds")}
          >
            外部 UDS {externalCount}
          </button>
        </div>
        <button
          type="button"
          className="toolbar-btn"
          onClick={handleReload}
          disabled={reloading}
          title={reloading ? "扫描中…" : "热重载外部插件"}
          style={{ marginLeft: 4 }}
        >
          <RefreshCw size={15} />
        </button>
      </ToolbarPortal>

      {notice && (
        <div className="notice">
          <strong>状态</strong>
          {notice}
        </div>
      )}

      <div className="view-bar">
        <div className="view-bar-left">
          <span>显示 {filtered.length} 个插件</span>
          <span>·</span>
          <span>Track 1 编译期内置 · Track 2 独立进程按需启动</span>
        </div>
      </div>

      <div className="table-wrap">
        <table className="data-table">
          <thead>
            <tr>
              <th>插件</th>
              <th>轨道</th>
              <th>分类</th>
              <th>声明协议</th>
              <th>运行态</th>
            </tr>
          </thead>
          <tbody>
            {filtered.map((p) => {
              const sup = statusById.get(p.id)
              return (
                <tr key={p.id}>
                  <td>
                    <div className="row-title">{p.displayName}</div>
                    <div className="row-sub">
                      {p.id} · v{p.version}
                    </div>
                  </td>
                  <td style={{ whiteSpace: "nowrap", fontSize: 12, color: "var(--ink-secondary)" }}>
                    {p.track === "builtin" ? "内置 Go (in-proc)" : "外部进程 (UDS)"}
                  </td>
                  <td style={{ color: "var(--ink-secondary)" }}>{p.category}</td>
                  <td>
                    <div style={{ display: "flex", flexWrap: "wrap", gap: 4, maxWidth: 420 }}>
                      {p.protocols.slice(0, 6).map((proto) => (
                        <span key={proto} className="code-tag">
                          {proto}
                        </span>
                      ))}
                      {p.protocols.length > 6 && (
                        <span className="code-tag">+{p.protocols.length - 6}</span>
                      )}
                    </div>
                  </td>
                  <td>
                    {p.track === "builtin" ? (
                      <span className="status-inline status-ok">
                        <span className="status-dot" />
                        常驻内核
                      </span>
                    ) : sup ? (
                      <span
                        className={`status-inline ${sup.state === "running" ? "status-ok" : ""}`}
                      >
                        <span className="status-dot" />
                        {sup.state === "running"
                          ? `运行中 (PID ${sup.pid})`
                          : `待命 (${sup.lifecycle})`}
                      </span>
                    ) : (
                      <span className="status-inline">未知</span>
                    )}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </div>
  )
}
