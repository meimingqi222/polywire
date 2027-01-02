import { useEffect, useState } from "react"
import { Check, Copy, Plus, Trash2 } from "lucide-react"
import { api, getStoredAdminKey, setStoredAdminKey } from "../api/client"
import type { GatewayAuthStatus, LogConfig, MetaResponse, MigrationReport, UpdateCheckResponse, UserRecord } from "../api/types"
import { fmtUptime } from "../lib/format"
import type { ThemePref } from "../lib/theme"

interface Props {
  meta: MetaResponse | null
  onChanged: () => void
  advanced: boolean
  themePref: ThemePref
  onThemeChange: (t: ThemePref) => void
}

export function SettingsView({ meta, onChanged, advanced, themePref, onThemeChange }: Props) {
  const [users, setUsers] = useState<UserRecord[]>([])
  const [newUserName, setNewUserName] = useState("")
  const [newUserRole, setNewUserRole] = useState<"user" | "admin">("user")
  const [createdKey, setCreatedKey] = useState<string | null>(null)

  const [adminKeyInput, setAdminKeyInput] = useState(getStoredAdminKey())
  const [migText, setMigText] = useState("")
  const [migReport, setMigReport] = useState<MigrationReport | null>(null)
  const [notice, setNotice] = useState<{ kind: "ok" | "err"; text: string } | null>(null)
  const [copiedAddr, setCopiedAddr] = useState(false)
  const [gatewayAuth, setGatewayAuth] = useState<GatewayAuthStatus | null>(null)
  const [gatewayBusy, setGatewayBusy] = useState(false)
  const [showGatewayKey, setShowGatewayKey] = useState(false)
  const [copiedKey, setCopiedKey] = useState(false)
  const [copiedLanUrl, setCopiedLanUrl] = useState<string | null>(null)
  const [logConfig, setLogConfig] = useState<LogConfig | null>(null)
  const [logBusy, setLogBusy] = useState(false)
  const [updateCheck, setUpdateCheck] = useState<UpdateCheckResponse | null>(null)
  const [updateBusy, setUpdateBusy] = useState(false)

  const isDesktop = meta?.mode === "desktop"
  const showServerAdmin = !isDesktop || advanced

  const loadUsers = () => {
    api
      .listUsers()
      .then((res) => setUsers(res.users || []))
      .catch(() => {})
  }

  useEffect(() => {
    if (showServerAdmin) loadUsers()
  }, [showServerAdmin])

  useEffect(() => {
    api
      .gatewayAuth()
      .then((st) => setGatewayAuth(st))
      .catch(() => {})
    api
      .getLogConfig()
      .then((cfg) => setLogConfig(cfg))
      .catch(() => {})
  }, [])

  const checkForUpdate = async () => {
    setUpdateBusy(true)
    try {
      const st = await api.checkUpdate()
      setUpdateCheck(st)
      setNotice({
        kind: "ok",
        text: st.updateAvailable
          ? isDesktop
            ? `发现新版本 ${st.latestVersion}；桌面端将弹出更新窗口，确认后才会下载安装`
            : `发现新版本 ${st.latestVersion}；可运行 'polywire update --apply' 更新`
          : `当前版本 ${st.currentVersion} 已是最新`,
      })
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setUpdateBusy(false)
    }
  }

  const updateLogConfig = async (patch: Partial<LogConfig>) => {
    setLogBusy(true)
    setNotice(null)
    try {
      const cfg = await api.updateLogConfig(patch)
      setLogConfig(cfg)
      setNotice({ kind: "ok", text: "日志采集设置已保存" })
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setLogBusy(false)
    }
  }

  const copyText = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      return false
    }
  }

  const handleGenerateGatewayKey = async () => {
    setGatewayBusy(true)
    setNotice(null)
    try {
      const st = await api.setGatewayAPIKey()
      setGatewayAuth(st)
      setShowGatewayKey(true)
      setNotice({ kind: "ok", text: "已生成新的网关 API Key" })
      onChanged()
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setGatewayBusy(false)
    }
  }

  const handleClearGatewayKey = async () => {
    setGatewayBusy(true)
    setNotice(null)
    try {
      const st = await api.clearGatewayAPIKey()
      setGatewayAuth(st)
      setNotice({ kind: "ok", text: "已清除网关 API Key" })
      onChanged()
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setGatewayBusy(false)
    }
  }

  const handleToggleLAN = async () => {
    if (!gatewayAuth) return
    setGatewayBusy(true)
    setNotice(null)
    try {
      const st = await api.setGatewayLAN(!gatewayAuth.lanEnabled)
      setGatewayAuth(st)
      if (st.lanEnabled && !gatewayAuth.hasApiKey && st.apiKey) {
        setShowGatewayKey(true)
        setNotice({ kind: "ok", text: "已开启局域网访问，并自动生成 API Key（请复制给局域网客户端）" })
      } else {
        setNotice({ kind: "ok", text: st.lanEnabled ? "已开启局域网访问" : "已关闭局域网访问（仅本机可访问）" })
      }
      onChanged()
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    } finally {
      setGatewayBusy(false)
    }
  }

  const copyGatewayAddr = async () => {
    try {
      await navigator.clipboard.writeText(window.location.origin)
      setCopiedAddr(true)
      setTimeout(() => setCopiedAddr(false), 1500)
    } catch {
      // ignore
    }
  }

  const handleCreateUser = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!newUserName.trim()) return
    setNotice(null)
    try {
      const u = await api.createUser(newUserName.trim(), newUserRole)
      setNewUserName("")
      setCreatedKey(u.apiKey || null)
      loadUsers()
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    }
  }

  const handleDeleteUser = async (id: string) => {
    try {
      await api.deleteUser(id)
      loadUsers()
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : String(err) })
    }
  }

  const runMigration = async (apply: boolean) => {
    setNotice(null)
    setMigReport(null)
    try {
      const parsed = JSON.parse(migText)
      const rep = await api.migrateCopilotAPI(parsed, apply, false)
      setMigReport(rep)
      if (apply) {
        setNotice({ kind: "ok", text: `已导入 ${rep.totalConnections} 条连接` })
        onChanged()
      }
    } catch (err) {
      setNotice({ kind: "err", text: err instanceof Error ? err.message : "请粘贴有效的 JSON 配置" })
    }
  }

  return (
    <div className="settings-layout">
      {notice && (
        <div className={`notice ${notice.kind === "err" ? "notice-err" : ""}`}>
          <strong>{notice.kind === "err" ? "错误" : "完成"}</strong>
          {notice.text}
        </div>
      )}

      <section>
        <div className="settings-group-label">外观</div>
        <div className="settings-group">
          <div className="settings-row">
            <div>
              <span className="settings-row-label">外观模式</span>
            </div>
            <div className="settings-row-control">
              <div className="segmented segmented-sm">
                {(
                  [
                    ["light", "浅色"],
                    ["dark", "深色"],
                    ["system", "跟随系统"],
                  ] as const
                ).map(([value, label]) => (
                  <button
                    key={value}
                    type="button"
                    className={`segmented-btn ${themePref === value ? "active" : ""}`}
                    onClick={() => onThemeChange(value)}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>
          </div>
        </div>
      </section>

      <section>
        <div className="settings-group-label">本机网关</div>
        <div className="settings-group">
          <div className="settings-row">
            <div>
              <span className="settings-row-label">网关地址</span>
              <span className="settings-row-hint">
                Claude Code / Anthropic 直接填此地址；OpenAI SDK / Codex 填 此地址/v1；Gemini 使用 /v1beta
              </span>
            </div>
            <div className="settings-row-control">
              <span className="mono" style={{ fontSize: 12, color: "var(--ink-secondary)" }}>
                {window.location.origin}
              </span>
              <button type="button" className="btn btn-sm" onClick={copyGatewayAddr}>
                {copiedAddr ? <Check size={12} /> : <Copy size={12} />}
                {copiedAddr ? "已复制" : "复制"}
              </button>
            </div>
          </div>
          <div className="settings-row">
            <div>
              <span className="settings-row-label">访问范围</span>
              <span className="settings-row-hint">
                {gatewayAuth?.lanEnabled
                  ? `局域网可访问（监听 ${gatewayAuth.host}:${gatewayAuth.port}）`
                  : "仅本机访问（监听 127.0.0.1）"}
              </span>
            </div>
            <div className="settings-row-control">
              <button
                type="button"
                role="switch"
                aria-checked={gatewayAuth?.lanEnabled ?? false}
                className={`switch ${gatewayAuth?.lanEnabled ? "on" : ""}`}
                disabled={gatewayBusy || !gatewayAuth}
                onClick={handleToggleLAN}
                title={gatewayAuth?.lanEnabled ? "关闭局域网访问" : "开启局域网访问"}
              />
            </div>
          </div>
          <div className="settings-row">
            <div>
              <span className="settings-row-label">网关 API Key</span>
              <span className="settings-row-hint">
                设置后所有推理请求都需携带该 Key；开启局域网访问时会自动生成
              </span>
            </div>
            <div className="settings-row-control" style={{ flex: "0 1 460px", maxWidth: "56%", flexWrap: "wrap" }}>
              <input
                type={showGatewayKey ? "text" : "password"}
                className="input mono"
                readOnly
                placeholder="尚未设置"
                value={gatewayAuth?.apiKey || ""}
                style={{ flex: 1, minWidth: 160 }}
              />
              <button
                type="button"
                className="btn btn-sm"
                disabled={!gatewayAuth?.hasApiKey}
                onClick={() => setShowGatewayKey((v) => !v)}
              >
                {showGatewayKey ? "隐藏" : "显示"}
              </button>
              <button
                type="button"
                className="btn btn-sm"
                disabled={gatewayBusy || !gatewayAuth?.hasApiKey}
                onClick={async () => {
                  if (!gatewayAuth?.apiKey) return
                  if (await copyText(gatewayAuth.apiKey)) {
                    setCopiedKey(true)
                    setTimeout(() => setCopiedKey(false), 1500)
                  }
                }}
              >
                {copiedKey ? <Check size={12} /> : <Copy size={12} />}
                {copiedKey ? "已复制" : "复制"}
              </button>
              <button type="button" className="btn btn-sm" disabled={gatewayBusy} onClick={handleGenerateGatewayKey}>
                {gatewayAuth?.hasApiKey ? "重置" : "生成"}
              </button>
              <button
                type="button"
                className="btn btn-sm btn-ghost btn-danger"
                disabled={gatewayBusy || !gatewayAuth?.hasApiKey || gatewayAuth?.lanEnabled}
                title={gatewayAuth?.lanEnabled ? "请先关闭局域网访问" : "清除 API Key"}
                onClick={handleClearGatewayKey}
              >
                <Trash2 size={12} />
              </button>
            </div>
          </div>
          {gatewayAuth?.lanEnabled && (
            <div className="settings-row">
              <div>
                <span className="settings-row-label">局域网地址</span>
                <span className="settings-row-hint">同一局域网的设备用下面的地址 + API Key 接入</span>
              </div>
              <div className="settings-row-control" style={{ flexDirection: "column", alignItems: "flex-end", gap: 6 }}>
                {(gatewayAuth.lanUrls || []).length === 0 ? (
                  <span style={{ fontSize: 12, color: "var(--ink-muted)" }}>未检测到局域网地址</span>
                ) : (
                  (gatewayAuth.lanUrls || []).map((u) => (
                    <div key={u} style={{ display: "flex", alignItems: "center", gap: 6 }}>
                      <span className="mono" style={{ fontSize: 12, color: "var(--ink-secondary)" }}>{u}</span>
                      <button
                        type="button"
                        className="btn btn-sm"
                        onClick={async () => {
                          if (await copyText(u)) {
                            setCopiedLanUrl(u)
                            setTimeout(() => setCopiedLanUrl(null), 1500)
                          }
                        }}
                      >
                        {copiedLanUrl === u ? <Check size={12} /> : <Copy size={12} />}
                      </button>
                    </div>
                  ))
                )}
              </div>
            </div>
          )}
          <div className="settings-row">
            <div>
              <span className="settings-row-label">运行模式</span>
              {isDesktop && (
                <span className="settings-row-hint">
                  关闭窗口后仍在系统托盘运行，编码工具不会断；可从托盘菜单退出
                </span>
              )}
            </div>
            <span style={{ fontSize: 12, color: "var(--ink-secondary)", whiteSpace: "nowrap" }}>
              {isDesktop ? "桌面客户端（本机免登）" : "服务器模式"}
            </span>
          </div>
          <div className="settings-row">
            <div>
              <span className="settings-row-label">版本与更新</span>
              <span className="settings-row-hint">
                当前 {meta?.version || "-"}
                {updateCheck?.updateAvailable
                  ? ` · 可更新至 ${updateCheck.latestVersion}`
                  : isDesktop
                    ? " · 启动后自动检查，每 24 小时检查一次"
                    : ""}
              </span>
            </div>
            <div className="settings-row-control">
              <button type="button" className="btn btn-sm" disabled={updateBusy} onClick={checkForUpdate}>
                {updateBusy ? "检查中…" : "检查更新"}
              </button>
            </div>
          </div>
          <div className="settings-row settings-row-status">
            <span className={`status-inline ${meta ? "status-ok" : ""}`}>
              <span className="status-dot" />
              {meta ? `网关运行中 · 已运行 ${fmtUptime(meta.uptimeSec)}` : "正在连接网关…"}
            </span>
          </div>
        </div>
      </section>

      <section>
        <div className="settings-group-label">请求日志与数据采集</div>
        <div className="settings-group">
          <div className="settings-row">
            <div>
              <span className="settings-row-label">采集力度</span>
              <span className="settings-row-hint">
                {logConfig?.captureLevel === "none"
                  ? "已关闭请求记录：概览统计也会停止更新，直到重新开启"
                  : "控制每条请求记录保存多少内容；正文按下方上限截断"}
              </span>
            </div>
            <div className="settings-row-control">
              <select
                className="input"
                style={{ width: "auto", minWidth: 180 }}
                disabled={logBusy || !logConfig}
                value={logConfig?.captureLevel || "full"}
                onChange={(e) => updateLogConfig({ captureLevel: e.target.value })}
              >
                <option value="full">完整（元数据 + 头 + 正文）</option>
                <option value="headers">仅头信息（元数据 + 头）</option>
                <option value="metadata">仅元数据（状态/耗时/Token）</option>
                <option value="none">关闭（不记录任何请求数据）</option>
              </select>
            </div>
          </div>
          <div className="settings-row">
            <div>
              <span className="settings-row-label">保留时长</span>
              <span className="settings-row-hint">超过时长的请求记录会自动清理</span>
            </div>
            <div className="settings-row-control">
              <select
                className="input"
                style={{ width: "auto", minWidth: 140 }}
                disabled={logBusy || !logConfig}
                value={String(logConfig?.retentionDays ?? 7)}
                onChange={(e) => updateLogConfig({ retentionDays: Number(e.target.value) })}
              >
                <option value="1">保留 1 天</option>
                <option value="3">保留 3 天</option>
                <option value="7">保留 7 天</option>
                <option value="14">保留 14 天</option>
                <option value="30">保留 30 天</option>
                <option value="0">永久保留</option>
              </select>
            </div>
          </div>
          <div className="settings-row">
            <div>
              <span className="settings-row-label">最多保留条数</span>
              <span className="settings-row-hint">超出后自动删除最旧的记录</span>
            </div>
            <div className="settings-row-control">
              <select
                className="input"
                style={{ width: "auto", minWidth: 140 }}
                disabled={logBusy || !logConfig}
                value={String(logConfig?.maxRows ?? 5000)}
                onChange={(e) => updateLogConfig({ maxRows: Number(e.target.value) })}
              >
                <option value="1000">最多 1,000 条</option>
                <option value="5000">最多 5,000 条</option>
                <option value="20000">最多 20,000 条</option>
                <option value="0">不限条数</option>
              </select>
            </div>
          </div>
          <div className="settings-row">
            <div>
              <span className="settings-row-label">单条正文上限</span>
              <span className="settings-row-hint">请求/响应正文超过上限会被截断保存</span>
            </div>
            <div className="settings-row-control">
              <select
                className="input"
                style={{ width: "auto", minWidth: 140 }}
                disabled={logBusy || !logConfig}
                value={String(logConfig?.maxBodyBytes ?? 65536)}
                onChange={(e) => updateLogConfig({ maxBodyBytes: Number(e.target.value) })}
              >
                <option value="16384">16 KB</option>
                <option value="65536">64 KB</option>
                <option value="262144">256 KB</option>
                <option value="1048576">1 MB</option>
              </select>
            </div>
          </div>
        </div>
      </section>

      <p className="settings-footer-note">
        {!isDesktop
          ? "更多运维选项（路由、插件、RBAC、迁移）已在下方展开；服务器 Web 模式默认全量显示。"
          : advanced
            ? "更多运维选项（路由、插件、RBAC、迁移）已在下方展开；关闭侧栏底部的高级模式可收起。"
            : "更多运维选项（路由、插件、RBAC、迁移）可在侧栏底部打开高级模式，或使用服务器 Web 模式。"}
      </p>

      {showServerAdmin && (
        <section>
          <div className="settings-group-label">服务端管理凭证（Admin Key）</div>
          <div className="settings-group">
            <div className="settings-row">
              <div>
                <span className="settings-row-label">Admin Key</span>
                <span className="settings-row-hint">仅服务端配置了 --admin-key 时需要</span>
              </div>
              <div className="settings-row-control" style={{ flex: 1, maxWidth: 360 }}>
                <input
                  type="password"
                  className="input mono"
                  placeholder="留空表示免密"
                  value={adminKeyInput}
                  onChange={(e) => setAdminKeyInput(e.target.value)}
                />
                <button
                  type="button"
                  className="btn"
                  onClick={() => {
                    setStoredAdminKey(adminKeyInput.trim())
                    setNotice({ kind: "ok", text: "管理密钥已保存" })
                    onChanged()
                  }}
                >
                  应用
                </button>
              </div>
            </div>
          </div>
        </section>
      )}

      {showServerAdmin && (
        <section>
          <div className="settings-group-label">API 用户与密钥（RBAC）</div>
          {createdKey && (
            <div className="notice">
              <strong>新密钥（仅显示一次）</strong>
              <span className="mono" style={{ userSelect: "text" }}>
                {createdKey}
              </span>
            </div>
          )}
          <form className="settings-group" onSubmit={handleCreateUser} style={{ marginBottom: 12 }}>
            <div className="settings-row">
              <span className="settings-row-label">签发新密钥</span>
              <div className="settings-row-control" style={{ flex: 1 }}>
                <input
                  className="input"
                  style={{ maxWidth: 200 }}
                  placeholder="设备 / 用户名"
                  value={newUserName}
                  onChange={(e) => setNewUserName(e.target.value)}
                />
                <select
                  className="select"
                  value={newUserRole}
                  onChange={(e) => setNewUserRole(e.target.value as "user" | "admin")}
                >
                  <option value="user">user</option>
                  <option value="admin">admin</option>
                </select>
                <button type="submit" className="btn btn-primary">
                  <Plus size={12} />
                  生成
                </button>
              </div>
            </div>
          </form>
          {users.length > 0 && (
            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>名称</th>
                    <th>角色</th>
                    <th>密钥</th>
                    <th className="right">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {users.map((u) => (
                    <tr key={u.id}>
                      <td>{u.name}</td>
                      <td>
                        <span className="code-tag">{u.role}</span>
                      </td>
                      <td className="mono" style={{ fontSize: 11, color: "var(--ink-muted)" }}>
                        {u.apiKey}
                      </td>
                      <td className="right">
                        <button
                          type="button"
                          className="btn btn-sm btn-ghost btn-danger"
                          onClick={() => handleDeleteUser(u.id)}
                        >
                          <Trash2 size={12} />
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}

      {showServerAdmin && (
        <section>
          <div className="settings-group-label">从 copilot-api 导入旧配置</div>
          <div className="panel panel-pad">
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 10 }}>
              <span style={{ fontSize: 12, color: "var(--ink-secondary)" }}>
                粘贴 provider-connections.json 或选择文件：
              </span>
              <input
                type="file"
                accept=".json,application/json"
                onChange={async (e) => {
                  const file = e.target.files?.[0]
                  if (file) setMigText(await file.text())
                }}
              />
            </div>
            <textarea
              className="textarea"
              placeholder='{"version": 2, "connections": [...]}'
              value={migText}
              onChange={(e) => setMigText(e.target.value)}
            />
            <div style={{ display: "flex", gap: 8, marginTop: 10 }}>
              <button type="button" className="btn" onClick={() => runMigration(false)} disabled={!migText.trim()}>
                预览兼容性
              </button>
              <button type="button" className="btn btn-primary" onClick={() => runMigration(true)} disabled={!migText.trim()}>
                合并导入
              </button>
            </div>
            {migReport && (
              <div className="notice" style={{ marginTop: 12, marginBottom: 0 }}>
                共解析 {migReport.totalConnections} 条，支持 {migReport.supportedConnections} 条。
              </div>
            )}
          </div>
        </section>
      )}
    </div>
  )
}
