# 02. 双轨插件化架构设计（Plugin Architecture）

## 1. 为什么采用“双轨插件化”而不是单一方案

在 Go 中做“高性能 + 插件化”，不同机制的工程现实差异极大：

| 机制 | 性能开销 | 热插拔 / 隔离 | 跨平台 / 维护性 | Polywire 决策 |
|---|---:|---|---|---|
| **Go 官方 `plugin` (`.so`)** | 极低 | 不可卸载、易泄漏 | 极差（无 Windows、强制 CGO、依赖树须逐字节一致） | **否决** |
| **内嵌脚本 (Yaegi / Lua / JS)** | 慢 5–20x | 热加载 | 较好 | **否决**（扛不住高并发流式协议与复杂 PB/签名） |
| **Track 1：编译期原生 Go 插件** *(Caddy 模式)* | **零开销（纳秒级直调）** | 构建期自由增删裁剪 | **极好（单二进制、零 CGO）** | **核心轨道**：承载全部高频 HTTP/SSE/WS/PB Provider（覆盖 90%+ 流量） |
| **Track 2：进程外动态插件** *(UDS / Named Pipe + HTTP/2 SSE)* | 极低（单跳 UDS ~0.1–0.4ms，相对 LLM 几百 ms TTFT 可忽略） | **真热插拔 + 崩溃隔离 + 按需启停 0 常驻内存 + 多语言** | **极好** | **隔离与扩展轨道**：承载无头浏览器登录、CLI/PTY/桌面桥接、过渡期旧 TS 桥接、第三方社区插件 |
| **Track 3：WASM (`wazero` 零 CGO)** *(可选)* | 较高（原生 ~1/2–1/3） | 沙箱热加载 | **极好** | **辅助轨道**：仅用于无状态路由规则、自定义脱敏/Guard 策略扩展 |

**核心架构原则**：对网关微内核而言，**Track 1 与 Track 2 实现完全相同的 6 维 `ProviderPlugin` Go 接口**。内核通过统一的 `PluginBus` 调度，彻底不感知某个 Provider 是编译在进程内还是跑在外部 UDS 进程中。

---

## 2. 统一 6 维 `ProviderPlugin` 接口契约

将现有 `copilot-api` 中 `ProviderModule` 的优秀实践进一步正交化，所有 Provider（含 5 个通用兼容协议与 39 个内置原生 Provider）统一声明为如下 6 维契约：

```go
package pluginbus

type ProviderPlugin interface {
    // 1. 静态元数据（纯数据，可在 Runtime 启动前读取，直接驱动前端 UI）
    Manifest() PluginManifest

    // 2. 推理传输层（原生端点执行 + 翻译特征 + 可选自定义 Transport）
    Transport() TransportCapability

    // 3. 认证与登录生命周期（可选：纯 API Key 渠道可返回 nil）
    Auth() AuthCapability

    // 4. 模型目录发现与兜底（可选）
    Catalog() CatalogCapability

    // 5. 配额采集（可选）
    Quota() QuotaCapability

    // 6. 调度与控制面钩子（可选：私有限流闸门、模型冷却、插件专属动作）
    Hooks() HooksCapability
}
```

### 各维度职责细节

#### 2.1 `Manifest()` —— 单一事实源（驱动路由校验 + 持久化 + 前端渲染）
- `ID`（如 `"copilot"`, `"codex"`, `"codebuddy-cn"`）、`Version`、`DisplayName`、`Category`、`Icon`、`Protocols []string`。
- `Features`：`native_chat`, `native_messages`, `native_responses`, `native_gemini`, `embeddings`, `images`, `videos`, `compact`, `quota`, `model_scoped_quota`, `model_discovery`, `oauth`, `device_flow`, `web_qr`, `cooldown`。
- `AuthFlows []AuthFlowSpec`：声明支持哪些登录/建号方式（`api_key`, `oauth_pkce`, `oauth_callback`, `device_flow`, `web_qr`, `bundle_import`），附带前端渲染所需的 **JSON Schema 表单定义** 与引导提示。
- `CredentialSchema`：声明主凭据字段、可迁移 context 白名单键（`ContextKeys`）、必需身份键（`RequiredContextKeys`）、固定导出字段——**导入/导出/脱敏全部自动派生，禁止在核心代码里按 Provider ID 写 `switch`**。
- `Actions []ActionSpec`：声明专属管理动作（如 `zcode` 领取计划、`stepfun` 活动领取）的入参 JSON Schema。

#### 2.2 `Transport()` —— 兼顾极致性能与反风控扩展
```go
type TransportCapability interface {
    SupportedEndpoints() []Endpoint
    TranslationTraits() proto.TranslationTraits
    Dialect() dialect.Dialect // 可为 nil

    // 统一原始字节/流执行接口，支持 Fast Path 零多余反序列化
    Invoke(ctx context.Context, req *InvokeRequest) (*InvokeResponse, error)
}
```
- **关键防坑设计：可自定义 `http.RoundTripper` 与原始 Header 写入**
  - Go `net/http` 默认会对 Header 名称做 `CanonicalMIMEHeaderKey` 规范化，且标准 `crypto/tls` 的 JA3/JA4 指纹与 Chrome/Node 不同，部分严格反爬/WAF 上游会直接 403 或验签失败。
  - 底座提供两个可复用工具库给 Track 1 插件按需启用：
    1. `rawheader`：保留原始大小写与 Header 顺序的传输封装；
    2. `tlsprofile`：基于 `utls`（Chrome/Safari/Firefox 指纹）+ HTTP/2 SETTINGS 模拟的可选 `RoundTripper` 工厂（只对需要反风控的插件开启，普通官方 API 走零额外开销的标准 `net/http`）。

#### 2.3 `Auth()` —— 并发安全的差量刷新模型
完整继承并强化现有 `copilot-api` 最成功的认证设计：
- **登录建号**：登录流程完成后返回未注册的 `ConnectionDraft`，由宿主统一执行身份判重、原地重认证、持久化与初始化模型发现；**插件绝不直接写宿主连接库**。
- **差量刷新 (`RefreshAuth`)**：
  ```go
  type AuthPatch struct {
      CredentialValue *string
      ContextPatch    map[string]any // nil 值表示删除键
      ExpiresAtMs     *int64
      Status          *CredentialStatus
      DisplayPatch    map[string]string
  }
  ```
  刷新逻辑运行在只读快照上，返回 `AuthPatch` 差量，由宿主在版本/CAS 保护下合并，彻底避免“刷新覆盖并发修改的模型/额度/开关”或“旧刷新结果污染已轮换的新凭据”。

#### 2.4 `Catalog()` 与 `Quota()`
- `Catalog()` 返回标准化 `[]ModelMapping`（含 `PublicID`, `UpstreamID`, `Aliases`, `Hidden`, `Endpoints`, `Efforts []string`），其中 `Efforts` 作为模型思考档位唯一权威来源投影到网关目录与 `proto.TargetProfile`。
- `Quota()` 返回必填 `QuotaAllowance`（`state`: `known` / `unknown` / `unsupported` / `unlimited` / `not-included` + 标准化 `[]QuotaWindow` + 可选 `scope.models`）。**不允许把缺失字段补成 `0` 或 `unlimited`**，路由只看标准化 `QuotaAllowance`，不再猜测厂商原始 `details`。

#### 2.5 `Hooks()`
- `Admit(ctx, conn)`：私有并发/节奏闸门（例如 `croli` 的每账号 2 秒节流），拒绝时返回 `ErrLocalConcurrencyLimit` 或 `ErrRateLimitQueueFull`，驱动调度层换候选而不误伤冷却。
- `RecordModelRateLimit(...)` & `IsModelCreditExempt(...)`：支持模型级冷却（如 CodeBuddy 6004）与零积分模型豁免。
- `ExecuteAction(ctx, conn, actionName, params)`：统一承接所有 Provider 专属操作，彻底消灭 `/admin/api/zcode/*`、`/admin/api/stepfun/*` 这类硬编码散落路由。

---

## 3. Track 1：编译期原生插件装配

采用类似 Caddy 的零侵入装配模式：
- 每个内置插件是独立的 Go package（位于 `plugins/builtin/<id>`），在包内提供 `Register(bus *pluginbus.Registry)`（显式装配，避免 `init()` 隐式副作用导致测试隔离困难）。
- 通过单一装配文件 `plugins/builtin/all.go`（及可选 Go Build Tags，如 `-tags minimal` 只编入 5 通用协议 + 主力 6 家，`-tags full` 编入全部 T1/T2）实现：
  - **桌面精简版 / 云端极小版**：按需裁剪体积与功能；
  - **完整版**：全量零开销直调。
- 启动注册阶段执行 `ValidateAll()` 静态自检（沿用现有 `validateProviderModules` 铁律）：检查重复 ID、Manifest 与协议一致性、OAuth 必需刷新器、Callback 配置完整性、轮询配额必须声明 `quota` 特性。

---

## 4. Track 2：进程外动态插件协议（UDS + HTTP/2 SSE）

### 4.1 传输选型：Unix Domain Socket + HTTP/2 (h2c) + JSON/SSE
相比裸 gRPC/Protobuf，选 **UDS（Windows 上为 Named Pipe）+ HTTP/2 (h2c) + 标准 JSON/SSE** 的工程优势非常明显：
1. **流式推理天然零胶水**：LLM 上游响应本就是 JSON 或 SSE，直接按标准 `text/event-stream` 流式透传，支持双向取消（HTTP/2 `RST_STREAM` 毫秒级传播 `ctx.Done()`）。
2. **极低多语言开发门槛**：Go、TypeScript (Bun/Node)、Python、Rust 都能在 100 行代码内写出一个兼容插件——**这直接让现有 `copilot-api` 里尚未重写的边缘 Provider 可以零成本包装成 Sidecar 在 Day 1 上线**。
3. **单机零网络暴露**：UDS 文件权限 `0600` + 一次性启动 Handshake Token，杜绝本地其他进程越权访问。

### 4.2 进程外插件标准端点（Plugin RPC Surface）

每个外部插件监听宿主传入的 `--socket <uds-path>`（环境变量传递一次性 `POLYWIRE_PLUGIN_TOKEN`），实现统一子集：

| 方法与路径 | 用途 | 响应形态 |
|---|---|---|
| `GET /v1/health` | 存活探测与内存自报 | JSON `{ ok, rss_bytes, active_streams }` |
| `GET /v1/manifest` | 返回一个或多个 `PluginManifest`（支持单进程托管多插件） | JSON |
| `POST /v1/invoke` | 执行推理请求（Header 传 `X-Polywire-Endpoint`、`X-Polywire-Model`、脱敏后的单次上下文与凭据） | JSON 或 `text/event-stream` |
| `POST /v1/auth/start` / `poll` / `callback` / `refresh` | 启动扫码/OAuth/设备流、轮询、回调兑换、差量刷新 | JSON (`AuthPatch` / `ConnectionDraft`) |
| `POST /v1/catalog/discover` | 发现上游模型列表 | JSON `[]ModelMapping` |
| `POST /v1/quota/fetch` | 拉取标准化配额快照 | JSON `ProviderQuotaSnapshot` |
| `POST /v1/actions/{name}` | 执行插件专属动作 | JSON |

### 4.3 三种生命周期模式（治本解决内存与稳定性）

插件清单 `plugin.json` 声明自己的运行模式，由宿主 `ProcessSupervisor` 统一托管：

| 生命周期模式 | 启停策略 | 内存特征 | 典型适用场景 |
|---|---|---|---|
| **`on-demand`** *(重点)* | 闲置时不启动；收到请求时冷启动（~50–300ms），空闲超过 `idle_ttl`（默认 60s）自动优雅退出并释放全部内存 | **闲时 0 MB** | `browser-login`（Chromium 扫码/zcode CDP/aistudio WAA）、低频桌面桥接 |
| **`resident`** | 随网关按配置启动，带健康检查、指数退避自动重启与单进程 RSS 上限监控 | 独立进程受控常驻 | `claude-cli`（需维护会话池/MCP 回调）、`antigravity-acp`、过渡期 `legacy-bridge` |
| **`one-shot`** | 每次调用拉起单次子进程，任务完成即退出 | 用完即毁 | 一次性客户端本地数据库读取（如本地 SQLite 凭据导入） |

### 4.4 热插拔与故障隔离
- **热加载**：在插件目录 `~/.polywire/plugins/` 放入新插件包（二进制 + `plugin.json`），在前端点击“重新扫描/启用”或调用 `POST /api/v1/plugins/reload`，宿主无需重启即可加载 Manifest、注册路由并开放给前端。
- **崩溃隔离**：Track 2 插件 OOM 或 panic 只导致当次请求失败并触发宿主 Failover，**主网关与其余 38 个 Provider 零抖动**。
- **安全边界**：凭据明文由主网关加密保管，仅在当次 `Invoke`/`Refresh` 时通过受保护 UDS 注入，外部插件无权读取宿主全局配置库或其他连接凭据。

---

## 5. 可选 Track 3：`wazero` 零 CGO WASM 中间件

为满足高级用户的热更新规则需求（无需重编 Go 二进制，又不想起外部进程），在网关入口/路由链路预留轻量的 WASM Hook 点（使用纯 Go 零 CGO 的 `wazero` 运行时）：
- **路由分类器钩子**：自定义按 Prompt/Header/模型名决定 Routing Group。
- **Client Guard / Redaction 钩子**：热更新自定义风控规则或脱敏匹配器。
- **轻量 Payload 改写钩子**：针对特定私有代理的简单 JSON 字段注入。
- 严格限制单次执行时间（如 `< 5ms`）与线性内存上限（如 `8MB`），绝不用于长连接/IO 场景。
