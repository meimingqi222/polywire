import { useCallback, useEffect, useState } from "react"
import {
  Activity,
  Check,
  Copy,
  Cpu,
  GitBranch,
  LayoutGrid,
  Moon,
  Plug,
  Settings,
  SlidersHorizontal,
  Sun,
} from "lucide-react"
import { ApiError, api, setStoredAdminKey } from "./api/client"
import type {
  MetaResponse,
  ModelStats,
  PluginManifest,
  ProviderConnection,
  QueueStats,
  RoutingGroup,
  SpeedStats,
  StatsBucket,
  StatsOverview,
  SupervisedStatus,
} from "./api/types"
import { BrandMark } from "./components/BrandMark"
import { ToolbarContext } from "./components/ToolbarContext"
import { loadThemePref, resolveTheme, systemPrefersDark, type ThemePref } from "./lib/theme"
import { ConnectionsView } from "./views/ConnectionsView"
import { OverviewView } from "./views/OverviewView"
import { PluginsView } from "./views/PluginsView"
import { RoutingView } from "./views/RoutingView"
import { SettingsView } from "./views/SettingsView"
import { TrafficView } from "./views/TrafficView"

type NavTab = "overview" | "connections" | "routing" | "traffic" | "plugins" | "settings"

function resolveInitialAdvanced(): boolean {
  try {
    const saved = localStorage.getItem("polywire_advanced_mode")
    if (saved === "1") return true
    if (saved === "0") return false
  } catch {
    // ignore
  }
  return false
}

const TAB_META: Record<NavTab, { title: string; subtitle: string }> = {
  overview: { title: "概览", subtitle: "运行状态与编码工具接入" },
  connections: { title: "模型来源", subtitle: "订阅账号与 API Key" },
  routing: { title: "路由与并发", subtitle: "模型别名故障转移与队列策略" },
  traffic: { title: "请求记录", subtitle: "实时请求状态、耗时与 Token" },
  plugins: { title: "插件", subtitle: "内置协议插件与外部进程插件" },
  settings: { title: "设置", subtitle: "外观、本机网关与 API Key" },
}

export function App() {
  const [tab, setTab] = useState<NavTab>("overview")
  const [themePref, setThemePref] = useState<ThemePref>(loadThemePref)
  const [systemDark, setSystemDark] = useState(systemPrefersDark)
  const [advanced, setAdvanced] = useState(resolveInitialAdvanced)
  const [modeInitialized, setModeInitialized] = useState(false)
  const [hours, setHours] = useState(24)
  const [wizardSignal, setWizardSignal] = useState(0)

  const [meta, setMeta] = useState<MetaResponse | null>(null)
  const [plugins, setPlugins] = useState<PluginManifest[]>([])
  const [extStatus, setExtStatus] = useState<SupervisedStatus[]>([])
  const [connections, setConnections] = useState<ProviderConnection[]>([])
  const [groups, setGroups] = useState<RoutingGroup[]>([])
  const [concurrency, setConcurrency] = useState<QueueStats | null>(null)
  const [overview, setOverview] = useState<StatsOverview | null>(null)
  const [buckets, setBuckets] = useState<StatsBucket[]>([])
  const [models, setModels] = useState<ModelStats[]>([])
  const [speedStats, setSpeedStats] = useState<SpeedStats | null>(null)

  const [refreshing, setRefreshing] = useState(false)
  const [authRequired, setAuthRequired] = useState(false)
  const [loginKey, setLoginKey] = useState("")
  const [loginErr, setLoginErr] = useState("")
  const [copiedAddr, setCopiedAddr] = useState(false)
  const [toolbarEl, setToolbarEl] = useState<HTMLDivElement | null>(null)

  const isDesktop = meta ? meta.mode === "desktop" : true
  const isFullMode = !isDesktop || advanced
  const theme = resolveTheme(themePref, systemDark)

  useEffect(() => {
    document.documentElement.dataset.theme = theme
  }, [theme])

  useEffect(() => {
    try {
      localStorage.setItem("polywire_theme", themePref)
    } catch {
      // ignore
    }
  }, [themePref])

  useEffect(() => {
    if (!window.matchMedia) return
    const mq = window.matchMedia("(prefers-color-scheme: dark)")
    const onChange = () => setSystemDark(mq.matches)
    mq.addEventListener("change", onChange)
    return () => mq.removeEventListener("change", onChange)
  }, [])

  useEffect(() => {
    try {
      localStorage.setItem("polywire_advanced_mode", advanced ? "1" : "0")
    } catch {
      // ignore
    }
  }, [advanced])

  const loadAll = useCallback(async () => {
    setRefreshing(true)
    try {
      const bucketMs = hours <= 1 ? 300_000 : hours <= 24 ? 3600_000 : 21600_000
      const [m, pl, st, conns, grps, conc, ov, ts, mods, speed] = await Promise.all([
        api.getMeta(),
        api.listPlugins(),
        api.pluginsStatus(),
        api.listConnections(),
        api.listRoutingGroups(),
        api.getConcurrency(),
        api.statsOverview(hours),
        api.statsTimeseries(hours, bucketMs),
        api.statsModels(hours),
        api.statsSpeed(hours, bucketMs, "connection"),
      ])
      setMeta(m)
      if (!modeInitialized) {
        // Server web defaults to full mode; desktop defaults to simple mode unless user opted in.
        try {
          if (localStorage.getItem("polywire_advanced_mode") === null && m.mode === "server") {
            setAdvanced(true)
          }
        } catch {
          if (m.mode === "server") setAdvanced(true)
        }
        setModeInitialized(true)
      }
      setPlugins(pl.plugins || [])
      setExtStatus(st.external || [])
      setConnections(conns.connections || [])
      setGroups(grps.groups || [])
      setConcurrency(conc)
      setOverview(ov)
      setBuckets(ts.buckets || [])
      setModels(mods.models || [])
      setSpeedStats(speed)
      setAuthRequired(false)
      setLoginErr("")
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setAuthRequired(true)
      }
    } finally {
      setRefreshing(false)
    }
  }, [hours, modeInitialized])

  useEffect(() => {
    loadAll()
  }, [loadAll])

  useEffect(() => {
    if (tab === "overview") loadAll()
    // Keep overview fresh while requests are being processed.
    const id = window.setInterval(() => {
      if (tab === "overview") loadAll()
    }, 5000)
    return () => window.clearInterval(id)
  }, [tab, loadAll])

  useEffect(() => {
    if (!isFullMode && (tab === "routing" || tab === "plugins")) {
      setTab("overview")
    }
  }, [isFullMode, tab])

  const handleLoginSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    setStoredAdminKey(loginKey.trim())
    setLoginErr("")
    try {
      await api.getMeta()
      setAuthRequired(false)
      loadAll()
    } catch (err) {
      setLoginErr(err instanceof Error ? err.message : "密钥校验失败")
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

  const openWizardFromOverview = () => {
    setTab("connections")
    setWizardSignal((n) => n + 1)
  }

  if (authRequired) {
    return (
      <div style={{ height: "100vh", display: "flex", alignItems: "center", justifyContent: "center", background: "var(--bg-grouped)", padding: 24 }}>
        <form className="auth-card" onSubmit={handleLoginSubmit}>
          <div style={{ display: "flex", flexDirection: "column", alignItems: "center", textAlign: "center", marginBottom: 22 }}>
            <div style={{ marginBottom: 12 }}>
              <BrandMark size={56} />
            </div>
            <strong style={{ fontSize: 16, fontWeight: 600 }}>Polywire 管理验证</strong>
            <p style={{ margin: "6px 0 0", fontSize: 12.5, color: "var(--ink-secondary)" }}>
              请输入 Admin Key 继续访问控制台。
            </p>
          </div>
          {loginErr && <div className="notice notice-err"><strong>失败</strong>{loginErr}</div>}
          <div className="field" style={{ marginBottom: 16 }}>
            <input type="password" className="input mono" placeholder="Admin Key" value={loginKey} onChange={(e) => setLoginKey(e.target.value)} autoFocus />
          </div>
          <button type="submit" className="btn btn-primary" style={{ width: "100%", height: 30 }}>解锁</button>
        </form>
      </div>
    )
  }

  const mainNavItems = [
    { id: "overview" as NavTab, label: "概览", icon: <LayoutGrid size={11} />, iconBg: "#007aff" },
    { id: "connections" as NavTab, label: "模型来源", icon: <Plug size={11} />, iconBg: "#28a745", count: connections.length },
    ...(isFullMode
      ? [{ id: "routing" as NavTab, label: "路由与并发", icon: <GitBranch size={11} />, iconBg: "#af52de", count: groups.length }]
      : []),
    { id: "traffic" as NavTab, label: "请求记录", icon: <Activity size={11} />, iconBg: "#ff9500" },
  ]

  const systemNavItems = [
    ...(isFullMode
      ? [{ id: "plugins" as NavTab, label: "插件总线", icon: <Cpu size={11} />, iconBg: "#5ac8fa", count: plugins.length }]
      : []),
    { id: "settings" as NavTab, label: "设置", icon: <Settings size={11} />, iconBg: "#8e8e93" },
  ]

  const metaInfo = TAB_META[tab]
  const hostLabel = window.location.host || "127.0.0.1:4141"

  return (
    <div className="app-shell">
      <aside className="rail">
        <div className="rail-top">
          <div className="brand">
            <BrandMark />
            <div>
              <div className="brand-title">Polywire</div>
              <div className="brand-meta">
                {meta ? `${meta.version} · ${isDesktop ? "客户端" : "服务端"}` : "连接中…"}
              </div>
            </div>
          </div>

          <div>
            <div className="sidebar-section-label">{isFullMode ? "网关管理" : "日常使用"}</div>
            <nav className="nav-list" aria-label="主导航">
              {mainNavItems.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className={`nav-item ${tab === item.id ? "active" : ""}`}
                  onClick={() => setTab(item.id)}
                >
                  <span className="nav-item-left">
                    <span className="nav-icon" style={{ background: item.iconBg, color: "#fff", borderRadius: 4.5, width: 19, height: 19 }}>
                      {item.icon}
                    </span>
                    <span>{item.label}</span>
                  </span>
                  {item.count !== undefined && <span className="nav-count">{item.count}</span>}
                </button>
              ))}
            </nav>
          </div>

          <div style={{ marginTop: 18 }}>
            <div className="sidebar-section-label">系统</div>
            <nav className="nav-list" aria-label="系统导航">
              {systemNavItems.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className={`nav-item ${tab === item.id ? "active" : ""}`}
                  onClick={() => setTab(item.id)}
                >
                  <span className="nav-item-left">
                    <span className="nav-icon" style={{ background: item.iconBg, color: "#fff", borderRadius: 4.5, width: 19, height: 19 }}>
                      {item.icon}
                    </span>
                    <span>{item.label}</span>
                  </span>
                  {item.count !== undefined && <span className="nav-count">{item.count}</span>}
                </button>
              ))}
            </nav>
          </div>
        </div>

        <div className="rail-footer">
          {isDesktop && (
            <button
              type="button"
              className={`adv-mode-btn ${advanced ? "on" : ""}`}
              onClick={() => setAdvanced((v) => !v)}
              title={advanced ? "收起高级运维功能" : "展开路由、插件、诊断与服务端迁移功能"}
            >
              <SlidersHorizontal size={13} />
              <span>{advanced ? "退出高级模式" : "高级模式"}</span>
              <span className={`mini-switch ${advanced ? "on" : ""}`} />
            </button>
          )}
          <div className="gateway-pill">
            <span className={`status-inline ${meta ? "status-ok" : ""}`}>
              <span className="status-dot" />
            </span>
            <div className="gateway-pill-copy">
              <div className="gateway-pill-title">{meta ? "网关运行中" : "正在连接网关"}</div>
              <div className="gateway-pill-sub" title={window.location.origin}>{hostLabel}</div>
            </div>
            <button
              type="button"
              className="icon-btn"
              onClick={() => setThemePref(theme === "light" ? "dark" : "light")}
              title={theme === "light" ? "切换深色外观" : "切换浅色外观"}
            >
              {theme === "light" ? <Moon size={14} /> : <Sun size={14} />}
            </button>
          </div>
        </div>
      </aside>

      <div className="main-column">
        <header className="toolbar">
          <div className="toolbar-title-group">
            <h1 className="toolbar-title">{metaInfo.title}</h1>
            <span className="toolbar-divider" />
            <span className="toolbar-subtitle">{metaInfo.subtitle}</span>
          </div>
          <div className="toolbar-actions" ref={setToolbarEl} />
        </header>

        <main className="workspace">
          <div className="workspace-inner">
            <ToolbarContext.Provider value={toolbarEl}>
              <div key={tab} className="view-stage">
              {tab === "overview" && (
                <OverviewView
                  meta={meta}
                  overview={overview}
                  buckets={buckets}
                  models={models}
                  speedStats={speedStats}
                  connections={connections}
                  plugins={plugins}
                  hours={hours}
                  onHoursChange={setHours}
                  onRefresh={loadAll}
                  refreshing={refreshing}
                  advanced={isFullMode}
                  onAddSource={openWizardFromOverview}
                  onGoConnections={() => setTab("connections")}
                  onGoTraffic={() => setTab("traffic")}
                />
              )}
              {tab === "connections" && (
                <ConnectionsView
                  connections={connections}
                  plugins={plugins}
                  onChanged={loadAll}
                  advanced={isFullMode}
                  openWizardSignal={wizardSignal}
                />
              )}
              {tab === "plugins" && isFullMode && (
                <PluginsView plugins={plugins} externalStatus={extStatus} onChanged={loadAll} />
              )}
              {tab === "routing" && isFullMode && (
                <RoutingView groups={groups} concurrency={concurrency} onChanged={loadAll} />
              )}
              {tab === "traffic" && <TrafficView advanced={isFullMode} />}
              {tab === "settings" && (
                <SettingsView
                  meta={meta}
                  onChanged={loadAll}
                  advanced={isFullMode}
                  themePref={themePref}
                  onThemeChange={setThemePref}
                />
              )}
              </div>
            </ToolbarContext.Provider>
          </div>
        </main>

        <footer className="statusbar">
          <div className="statusbar-group">
            <span className={`status-inline ${meta ? "status-ok" : ""}`}>
              <span className="status-dot" />
              {meta ? "网关运行中" : "连接中"}
            </span>
            <span className="statusbar-sep" />
            <button type="button" className="statusbar-link mono" onClick={copyGatewayAddr} title="点击复制网关地址">
              {copiedAddr ? <Check size={11} /> : <Copy size={11} />}
              {window.location.origin}
            </button>
          </div>
          <div className="statusbar-group">
            {isFullMode && (
              <>
                <span className="num">内存 {meta ? `${meta.heapAllocMB.toFixed(1)} MB` : "—"}</span>
                <span className="statusbar-sep" />
                <span className="num">
                  队列 {concurrency?.waiting ?? 0}/{concurrency?.maxQueueSize ?? 0}
                </span>
                <span className="statusbar-sep" />
                <span className="num">并发 {concurrency?.activeTotal ?? 0}</span>
                <span className="statusbar-sep" />
              </>
            )}
            <span>{connections.length} 个模型来源</span>
          </div>
        </footer>
      </div>
    </div>
  )
}
