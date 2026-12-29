# 05. 全量 44 个协议/Provider 分型矩阵与分阶段落地路线图

## 1. 全量盘点：5 通用协议 + 39 内置 Provider 精确分型总表

基于现有 `copilot-api` 代码库（`builtins.ts` 与 `types.ts`）全量核对，所有 **44 个协议/Provider**（5 通用 + 39 内置）归属与落地波次如下：

### 1.1 通用协议适配器（5 个，全部 Track 1：4 个 Wave 1 + 1 个 Wave 2）

| # | 协议 ID | 原生端点 | 核心职责与方言依赖 | 轨道 | 波次 |
|---:|---|---|---|---|---|
| 1 | `openai-compatible` | `chat`, `embeddings` | 通用 OpenAI v1、`data` 信封解包、`freeOnly` 模型过滤、`dialect/openaicompat` | Track 1 | Wave 1 |
| 2 | `openai-responses-compatible` | `chat`, `responses`, `embeddings` | Responses 直连、`/responses/compact` 与内联降级、无状态续接（`stripPreviousResponseId`）、DeepSeek 明文思考 | Track 1 | Wave 1 |
| 3 | `anthropic-compatible` | `messages` | 标准 Anthropic Messages 透传、`anthropic-version`/`beta` 头转发、模型发现 | Track 1 | Wave 1 |
| 4 | `gemini-compatible` | `gemini` | 标准 Gemini `generateContent`/`streamGenerateContent` | Track 1 | Wave 1 |
| 5 | `opencode-zen-free` | `chat`, `responses` | 免费车道指纹头、四件组工具白名单补齐与还原、稳定降序 session 缓存、强制流式聚合、TLS Profile | Track 1 | Wave 2 |

---

### 1.2 内置原生 Provider（39 个，按运行时特征分层落地）

#### A. 主力高并发 HTTP / SSE / WS 渠道（Track 1 — Wave 1 & Wave 2）

| # | Provider ID | 协议 | 原生端点 | 认证/登录方式 | 特殊技术点 | 轨道 | 波次 |
|---:|---|---|---|---|---|---|---|
| 1 | `copilot` | `copilot-native` | `chat`, `messages`, `responses`, `embeddings` | Device Flow + Token 交换 | `dialect/copilot`、`X-Initiator`、429 私退避 | Track 1 | **Wave 1** |
| 2 | `codex` | `codex-native` | `responses`, `images` *(Chat 经 proto)* | OAuth PKCE + Callback | `dialect/codex`、HTTP+WS 共享传输、`/responses/compact`、Reasoning Replay Cache | Track 1 | **Wave 1** |
| 3 | `claude` *(HTTP 通道)* | `claude-native` | `messages` | OAuth + 直连建号 | `dialect/anthropic`、CCH 计费指纹头、CC 系统提示与 `_` 工具名前缀 *(CLI v2 拆至 Track 2)* | Track 1 *(HTTP)* + Track 2 *(CLI)* | **Wave 1** *(HTTP)* / **Wave 2** *(CLI)* |
| 4 | `xai` | `xai-native` | `responses`, `images`, `videos` | OAuth PKCE + Callback | `dialect/xai`、WS/HTTP、`/responses/compact`、视频亲和 | Track 1 | **Wave 1** |
| 5 | `gemini` | `gemini-native` | `gemini` | OAuth PKCE + Callback | Google OAuth 刷新 + `dialect/geminischema` | Track 1 | **Wave 1** |
| 6 | `kimi` | `kimi-native` | `chat` | Device Flow + OAuth | 标准 Chat 扩展 + OAuth 刷新 | Track 1 | **Wave 1** |
| 7 | `minimax` | `minimax-native` | `messages` | Device Flow + OAuth | Anthropic 兼容 + `TranslationTraits` | Track 1 | **Wave 1** |
| 8 | `codebuff` | `codebuff-native` | `chat` | 直连凭证 | 轻量 Chat 封装 | Track 1 | **Wave 2** |
| 9 | `commandcode-plan` | `commandcode-native` | `chat`, `messages`, `responses` | OAuth PKCE + Callback | 端点锁定模型族、重写式适配器 | Track 1 | **Wave 2** |
| 10 | `factory` | `factory-native` | `chat`, `messages`, `responses` | Device Flow + OAuth | 重写式多端点适配器 | Track 1 | **Wave 2** |
| 11 | `fireworks-nexus` | `fireworks-nexus-native` | `chat`, `messages`, `responses` | 直连凭证 | 重写式多端点适配器 | Track 1 | **Wave 2** |
| 12 | `dimagent` | `dimagent-native` | `chat` | OAuth PKCE + Callback | 重写式 Chat 适配器 | Track 1 | **Wave 2** |
| 13 | `openkodo` | `openkodo-native` | `chat` | 直连凭证 | 模型级配额、DeepSeek 明文思考支持 | Track 1 | **Wave 2** |
| 14 | `croli` | `croli-native` | `chat` | OAuth PKCE + Callback | 自定义 `Admit()` 钩子（每账号 2s 节流） | Track 1 | **Wave 2** |
| 15 | `zed` | `zed-native` | `messages` | OAuth PKCE + Callback | Messages 协议 + OAuth 回调 | Track 1 | **Wave 2** |
| 16 | `omp-pass` | `omp-pass-native` | `chat`, `messages`, `responses` | OAuth PKCE + Callback | 多端点转发与签名头 | Track 1 | **Wave 2** |
| 17 | `stepfun` | `stepfun-native` | `chat` | Device Flow + OAuth | 专属活动动作走 `Hooks.Actions()` | Track 1 | **Wave 2** |
| 18 | `raccoon` | `raccoon-native` | `chat` | OAuth Callback + 建号 | JWT 过期调度 + 专属目录 | Track 1 | **Wave 2** |
| 19 | `meoo` | `meoo-native` | `chat` | OAuth PKCE + 建号 | 标准 HTTP Chat + OAuth | Track 1 | **Wave 2** |
| 20 | `codearts` | `codearts-native` | `chat` | OAuth Callback | 站点选择 + 私有排队 + 流式解析 | Track 1 | **Wave 2** |
| 21 | `lobsterai` | `lobsterai-native` | *(已移除)* | — | 存在封号风险，Polywire 明确不再迁移 | **Dropped** | — |
| 22 | `codebuddy` | `codebuddy-native` | `chat`, `messages` | OAuth / JWT 建号 | `/v2`→`/console` 渠道校验回落、首条补 system、模型级冷却 6004、确定性会话 ID、共享 Adapter | Track 1 | **Wave 2** |
| 23 | `codebuddy-cn` | `codebuddy-native` | `chat`, `messages` | OAuth / JWT 建号 | 与 `codebuddy` 共享 Adapter，仅默认域名/站点配置不同 | Track 1 | **Wave 2** |

#### B. 私有编解码 / Protobuf / 复杂 WebSocket 协议（Track 1 推理 — Wave 3，登录解耦）

| # | Provider ID | 协议 | 原生端点 | 认证/登录方式 | 特殊技术点 | 轨道 | 波次 |
|---:|---|---|---|---|---|---|---|
| 24 | `windsurf` | `windsurf-native` | `chat`, `messages` | OAuth Callback + 建号 | Protobuf + Connect/gRPC、SKU 变体折叠、结构化输出工具映射校验、内容策略清洗、会话保活（Go 处理 PB/HTTP2 更轻更快） | Track 1 | **Wave 3** |
| 25 | `qoder` | `qoder-native` | `chat` | Device Flow + OAuth | 自定义 base64+1/3 换位编解码、COSY 签名、流式 `<tool_call>` XML 提取器、强制流式聚合 | Track 1 | **Wave 3** |
| 26 | `qoder-cn` | `qoder-native` | `chat` | Device Flow + OAuth | 与 `qoder` 共享 Adapter，国内站点配置 | Track 1 | **Wave 3** |
| 27 | `trae-cn` | `trae-cn-native` | `chat` | OAuth PKCE + Callback | 私有会话/工具归一化与文本工具解析 | Track 1 | **Wave 3** |
| 28 | `trae-global` | `trae-cn-native` | `chat` | OAuth PKCE + Callback | 与 `trae-cn` 共享 Adapter，海外站点配置 | Track 1 | **Wave 3** |
| 29 | `mimo-aistudio` | `mimo-native` | *(已弃用移除)* | — | 渠道已过时，Polywire 明确不再迁移 | **Dropped** | — |
| 30 | `antigravity` | `antigravity-native` | *(已移除)* | — | 存在封号风险，Polywire 明确不再迁移 | **Dropped** | — |
| 31 | `gemini-app` | `gemini-app-native` | `chat` | OAuth PKCE + Callback | 私有 Web 传输、续接与媒体上传、TLS Profile | Track 1 | **Wave 3** |

#### C. 依赖无头浏览器扫码 / 过检的渠道（推理进 Track 1，登录统一委托 Track 2 `browser-login` 按需插件）

| # | Provider ID | 协议 | 原生端点 | 认证/登录方式 | 特殊技术点 | 轨道 | 波次 |
|---:|---|---|---|---|---|---|---|
| 32 | `astudio` | `astudio-native` | `chat`, `responses` | Web QR 扫码 (`web-login`) + 建号 | 推理走 Track 1；扫码登录按需拉起 Track 2 `browser-login`，登录完销毁 Chromium | Track 1 *(推理)* + Track 2 *(登录)* | **Wave 3** |
| 33 | `dumate` | `dumate-native` | `chat` | Web QR 扫码 / 桌面 Cookie 导入 | 同上；桌面 Cookie 解密可作为纯 Go 逻辑 | Track 1 *(推理)* + Track 2 *(登录)* | **Wave 3** |
| 34 | `inkstone` | `inkstone-native` | `chat` | Web QR 扫码 (`uaa::code::` Fetch 拦截) | 同上；`browser-login` 支持 CDP Fetch 拦截登录码 | Track 1 *(推理)* + Track 2 *(登录)* | **Wave 3** |
| 35 | `wps-lingxi` | `wps-lingxi-native` | `chat` | Web QR 扫码 (`web-login`) + 建号 | 推理（含 cowork-web 流解析）进 Track 1；扫码进 Track 2 | Track 1 *(推理)* + Track 2 *(登录)* | **Wave 3** |
| 36 | `zcode` | `zcode-native` | `messages` | Device Flow + 浏览器过检/领取 | 推理进 Track 1；CDP 验证码/领取计划动作通过 `Hooks.Actions()` 按需调用 Track 2 `browser-login` | Track 1 *(推理)* + Track 2 *(动作)* | **Wave 3** |
| 37 | `aistudio` | `aistudio-native` | `gemini` | Cookie 建号 | RPC 编解码 + WAA 签名。纯算法可渐进 Go 化，初期放 Track 2 保证行为 100% 一致 | Track 2 → Track 1 | **Wave 4** |

#### D. 强异构外部进程 / 桌面端桥接（永久驻留 Track 2 隔离运行）

| # | Provider ID | 协议 | 原生端点 | 外部依赖 | 轨道与生命周期 | 波次 |
|---:|---|---|---|---|---|---|
| 38 | `aws-quick` | `aws-quick-native` | `chat` | 桌面端附着 + Socket 桥接 + OAuth | **Track 2 (`on-demand` / `resident`)**，崩溃隔离、闲时可回收 | **Wave 4** *(Day 1 由 `legacy-bridge` 承接)* |
| 39 | `doubao-work` | `doubao-work-native` | *(当前已禁用)* | 本地桌面进程桥接 | **保留 Schema 兼容**（与现有 `getDisabledDoubaoWorkModule` 一致），若后续重新启用归入 Track 2 | 兼容保留 |
| *(附加模式)* | `claude` *(CLI v2 模式)* | `claude-native` | `messages` | `claude` 二进制 + PTY + 内部 MCP 回调 | **Track 2 (`resident`)**，隔离进程与 PTY，不污染主 Go 网关 | **Wave 2** *(复用/重包)* |

---

## 2. 五阶段绞杀者落地路线图（避免“闭门半年烂尾”）

最关键的策略是：**Phase 2 就通过 `plugins/legacy-bridge`（Track 2 薄桥接）让全部 39 个 Provider 在 Polywire 上可用**，然后再按波次把高频与复杂渠道逐批原生 Go 化，每个阶段都可独立发布和真实使用。

```mermaid
flowchart LR
    P0["Phase 0<br/>Golden 黄金测试集<br/>(1-2周)"] --> P1["Phase 1<br/>polywire/proto<br/>独立 Go 内核包<br/>(3-4周)"]
    P1 --> P2["Phase 2<br/>微内核 + Track 2 总线<br/>+ 新前端 MVP + Wave 1<br/>+ Legacy Bridge<br/>(4-5周)"]
    P2 --> P3["Phase 3<br/>Desktop 桌面端<br/>+ Wave 2 & 3 原生插件<br/>+ browser-login 插件<br/>(4-6周)"]
    P3 --> P4["Phase 4<br/>Wave 4 收口<br/>+ 下线 Legacy Bridge<br/>+ 全链路压测验收<br/>(2-3周)"]
```

### Phase 0：Conformance-First 黄金测试集（先锁语义，再写 Go）
- **交付物**：从现有 `copilot-api` 提取 `proto/conformance/fixtures/`（覆盖 Chat/Messages/Responses/Gemini 四协议互转、流式归一化、结构化输出、Web Search、Replay 缓存、核心 Dialect 规则），并用现有 TS 代码跑通基线 100% 绿灯。
- **门禁**：黄金测试集覆盖 `protocol-translation-pitfalls.md` 全部关键条款。

### Phase 1：独立 Go 协议包 `github.com/meimingqi222/polywire/proto`
- **交付物**：
  - `ir/`、`wire/{chat,messages,responses,gemini,sse}`、`dialect/{openaicompat,anthropic,codex,xai,copilot,geminischema}`、`pipeline/`（含 `ReplayStore` 接口与内存 LRU）。
  - 完整 Benchmark（分配次数 `B/op`、`allocs/op` 与大包吞吐基准）。
- **门禁**：100% 通过 Phase 0 全部黄金测试用例；零非标准库重依赖；可被外部 Go 项目独立 `go get github.com/meimingqi222/polywire/proto` 复用。

### Phase 2：微内核底座 + Track 2 插件总线 + 新前端 MVP + Wave 1 + Day-1 全覆盖
- **交付物**：
  - `kernel/` 完整数据面（Fast/Slow Path、分层选路、共享并发队列、冷却、全局内存预算池、SQLite WAL 异步统计、Auth/Guard/Redaction、~35 控制面 API）。
  - `cmd/polywire` 服务端二进制（含 `import copilot-api` 一键迁移）。
  - `web/` 全新 Manifest 驱动前端 MVP（`go:embed` 内嵌）。
  - **Wave 1 原生插件**（4 个标准通用协议 + `copilot`, `codex`, `claude(HTTP)`, `xai`, `gemini`, `kimi`, `minimax`，共 11 个核心入口）。
  - **Track 2 `legacy-bridge`**：将尚未重写的其余 32 个活跃渠道（`opencode-zen-free` + Wave 2/3/4 的 31 个内置 Provider，以及 `claude(CLI)`/`antigravity(ACP)` 模式）以极薄的 UDS HTTP/2+SSE 适配器挂载——**此时 Polywire 已可替代旧版投入日常灰度，且所有高频主流量已享受 Go 原生性能**。

### Phase 3：桌面客户端发布 + Wave 2 & 3 原生 Go 化 + `browser-login`
- **交付物**：
  - `cmd/polywire-desktop`（Wails v3 桌面 App + 托盘驻留模式 + 一键对接编码工具 + 系统钥匙串）。
  - 独立 Track 2 `browser-login` 插件（Go + `chromedp`/`rod`，`on-demand` 用完即毁，彻底替代 `@puppeteer/browsers`）。
  - **Wave 2 全部 16 个内置 HTTP 原生插件 + `opencode-zen-free`**，以及 **Wave 3 的 13 个私有协议/扫码推理插件**（`windsurf`, `qoder`/`qoder-cn`, `trae-cn`/`trae-global`, `mimo-aistudio`, `antigravity(HTTP)`, `gemini-app`, `astudio`, `dumate`, `inkstone`, `wps-lingxi`, `zcode`）全部迁入 Track 1。

### Phase 4：Wave 4 收口、下线过渡桥接与全量验收
- **交付物**：
  - 独立打包 Track 2 长期外部插件（`claude-cli`, `antigravity-acp`, `aws-quick`, `aistudio`），正式下线 `legacy-bridge`（不再依赖 Bun 运行时）。
  - 可选开启 Track 3 `wazero` WASM 规则中间件。
  - 输出与旧版 `copilot-api` 同硬件/同流量回放对比基准报告。

---

## 3. 量化验收标准（Definition of Done）

所有重构收益必须通过可复现的实测基准验证，而非主观体感：

| 验收维度 | 目标指标 | 验证方式 |
|---|---|---|
| **协议语义一致性** | Conformance 黄金测试集 **100% 通过** | TS 基准与 Go `polywire/proto` 同夹具自动化比对 |
| **空载常驻内存 (RSS)** | Server / 托盘驻留 **≤ 40 MB**；Desktop 窗口打开 **≤ 90 MB** | 加载全部 Track 1 插件 + 50 条连接配置静置 10 分钟采样 |
| **高并发大上下文内存** | 50 路并发 2MB Context 模拟流式请求，峰值 RSS **≤ 250 MB**（且结束后 60s 内回落） | 本地 Mock SSE 上游压测脚本 + `pprof` 堆采样 |
| **代理自身延迟开销** | Fast Path P99 增加延迟 **≤ 1 ms**；Slow Path 跨协议单帧转换 **≤ 0.2 ms** | 本地回环压测（排除公网抖动） |
| **无泄漏与取消响应** | 1,000 次客户端中途断连后，活跃 Goroutine 数恢复基线（±5），上游连接在 **≤ 50 ms** 内关闭 | 自动化断连混沌测试 + `runtime.NumGoroutine()` 断言 |
| **重型插件隔离** | 触发 `web-login` 扫码完成后 60s 内 Chromium 退出、内存归 0；`kill -9` 任意 Track 2 插件，主网关存活且 0 影响其余请求 | 集成测试 + 进程监控 |
| **数据无缝迁移** | 真实 `provider-connections.json` (v2) 导入后，连接数、凭据脱敏、模型映射与路由模拟结果 100% 匹配 | 脱敏真实配置回归验证 |
