import { useMemo, useState } from "react"
import { Check, Copy, Search } from "lucide-react"
import { ProviderIcon } from "./ProviderIcon"

export interface ModelIdGroup {
  key: string
  providerName: string
  pluginId?: string
  protocol?: string
  monogram?: string
  brandColor?: string
  accountCount: number
  modelIds: string[]
}

interface Props {
  groups: ModelIdGroup[]
  selectedModel: string
  onSelect: (id: string) => void
}

export function ModelIdsCard({ groups, selectedModel, onSelect }: Props) {
  const [query, setQuery] = useState("")
  const [copied, setCopied] = useState<string | null>(null)

  const total = useMemo(() => groups.reduce((n, g) => n + g.modelIds.length, 0), [groups])

  const filteredGroups = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return groups
    return groups
      .map((g) => {
        const providerMatch = g.providerName.toLowerCase().includes(q)
        const modelIds = providerMatch ? g.modelIds : g.modelIds.filter((id) => id.toLowerCase().includes(q))
        return { ...g, modelIds }
      })
      .filter((g) => g.modelIds.length > 0)
  }, [groups, query])

  const choose = async (id: string) => {
    onSelect(id)
    try {
      await navigator.clipboard.writeText(id)
      setCopied(id)
      setTimeout(() => setCopied((cur) => (cur === id ? null : cur)), 1500)
    } catch {
      // selection still works without clipboard
    }
  }

  return (
    <div className="panel panel-pad">
      <div className="section-header" style={{ alignItems: "center", marginBottom: 10, gap: 8, flexWrap: "wrap" }}>
        <h2 className="section-title" style={{ whiteSpace: "nowrap" }}>
          可用模型 ID
        </h2>
        <span className="section-note" style={{ margin: 0 }}>
          共 {total} 个 · 按 Provider 分组，同 Provider 多账号已合并 · 点击选择并复制
        </span>
        <div style={{ marginLeft: "auto", position: "relative", flexShrink: 0 }}>
          <Search
            size={13}
            style={{ position: "absolute", left: 8, top: "50%", translate: "0 -50%", color: "var(--ink-muted)" }}
          />
          <input
            className="input"
            style={{ width: 210, paddingLeft: 26, height: 28, fontSize: 12 }}
            placeholder="搜索模型 ID / Provider"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
      </div>

      {selectedModel && (
        <div className="section-note" style={{ margin: "0 0 8px" }}>
          已选：<span className="mono" style={{ color: "var(--ink-primary)" }}>{selectedModel}</span>
        </div>
      )}

      {groups.length === 0 ? (
        <div className="empty-state" style={{ padding: "20px 8px" }}>
          <p className="empty-desc" style={{ marginBottom: 0 }}>
            暂无可用模型，请先添加模型来源。
          </p>
        </div>
      ) : filteredGroups.length === 0 ? (
        <div className="section-note">没有匹配「{query.trim()}」的模型 ID</div>
      ) : (
        <div style={{ maxHeight: 320, overflowY: "auto", paddingRight: 4 }}>
          {filteredGroups.map((group, idx) => (
            <div
              key={group.key}
              style={{
                paddingTop: idx === 0 ? 0 : 12,
                marginTop: idx === 0 ? 0 : 12,
                borderTop: idx === 0 ? undefined : "1px solid var(--border-subtle, #eee)",
              }}
            >
              <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 6 }}>
                <ProviderIcon
                  pluginId={group.pluginId}
                  protocol={group.protocol}
                  monogram={group.monogram}
                  brandColor={group.brandColor}
                  size={22}
                  iconSize={15}
                />
                <span style={{ fontSize: 12.5, fontWeight: 600 }}>{group.providerName}</span>
                <span className="section-note" style={{ margin: 0 }}>
                  {group.modelIds.length} 个模型
                  {group.accountCount > 1 ? ` · ${group.accountCount} 个账号已合并` : ""}
                </span>
              </div>
              <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
                {group.modelIds.map((id) => {
                  const active = selectedModel === id
                  return (
                    <button
                      key={id}
                      type="button"
                      className={`btn btn-sm ${active ? "btn-primary" : ""}`}
                      title={active ? "已选择并复制" : "点击选择并复制模型 ID"}
                      onClick={() => choose(id)}
                    >
                      <span className="mono">{id}</span>
                      {copied === id ? <Check size={11} /> : <Copy size={11} />}
                    </button>
                  )
                })}
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
