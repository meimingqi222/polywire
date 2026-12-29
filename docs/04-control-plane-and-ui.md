# 04. 全新控制面 API、Schema 驱动前端与平滑迁移方案

## 1. 控制面彻底减熵：从 184 个历史接口收敛到 ~35 个

现有 `copilot-api` 控制面最大的历史包袱有三处：
1. **`accounts` 与 `provider-connections` 双轨视图**：为了向后兼容早期前端，大量接口在两个路由族里重复实现转换与 CRUD；
2. **Provider 专属路由散落**：如 `/admin/api/zcode/*`、`/admin/api/stepfun/*`、`/admin/api/web-login/*`、`/admin/api/device-flow/*`、`/admin/api/oauth/*`、`/admin/api/plan-quota/*`、`/admin/api/balance/*` 各自为政；
3. **前端硬编码大量 Provider 特判逻辑**：每加一个新渠道往往既改后端又改多个前端视图文件。

既然 Polywire 可以彻底重构前端，控制面直接回归**单一资源模型 + 插件元数据驱动**：

### 1.1 统一领域模型（唯一事实源：`connections.json` / SQLite）
- **废除 `Account` 概念**，所有上游统一为 **`Connection`**（通过 `pluginId` + `protocol` 标识来源，无论官方 API Key 还是 OAuth/扫码账号都是同一张表、同一套 UI 卡片）。
- 每条 `Connection` 下挂载：
  - `credentials []Credential`（支持多凭据轮换、独立优先级/权重、状态机、加密存储的 `secret`/`context`、标准化 `QuotaSnapshot`）；
  - `models []ModelMapping`（含 `publicId`, `upstreamId`, `aliases`, `hidden`, `endpoints`, `efforts`）；
  - `discovery ModelDiscoveryConfig`、`proxyUrl`、`modelPrefix`、`stripPreviousResponseId`、`headers`。

---

## 2. 标准化控制面 API 清单（`/api/v1/*`，约 35 个端点）

所有响应统一 JSON 信封或标准 SSE，错误统一结构 `{ "error": { "code", "message", "details" } }`：

| 资源域 | 端点（共 ~35 个） | 核心职责 |
|---|---|---|
| **系统与模式** (3) | `GET /api/v1/meta`<br>`GET /api/v1/system/config`<br>`PATCH /api/v1/system/config` | 返回运行模式（`desktop`/`server`）、版本、功能开关、端口与内存概览；读写系统设置（队列上限、超时、默认策略、详细指标开关等） |
| **认证与用户** (6) | `POST /api/v1/auth/login` · `logout`<br>`GET /api/v1/auth/me`<br>`POST /api/v1/auth/totp/{setup,verify}`<br>`GET/POST/PATCH/DELETE /api/v1/users` *(含 API Keys 管理)* | Server 模式支持多用户/RBAC/TOTP；Desktop 模式本地自动签发受保护本机 Session，前端自动隐藏多用户菜单 |
| **插件总线** (5) | `GET /api/v1/plugins`<br>`POST /api/v1/plugins/reload`<br>`POST /api/v1/plugins/{id}/{enable,disable}`<br>`GET /api/v1/plugins/{id}/health`<br>`POST /api/v1/plugins/{id}/actions/{action}` | **核心入口**：返回全部已加载插件的 `Manifest`（含配置与登录 JSON Schema、图标、分类、动作声明）；统一承接插件热重载、健康状态与所有专属动作（消灭 `/zcode/*`, `/stepfun/*` 等散落路由） |
| **统一登录流** (4) | `POST /api/v1/auth-flows/start`<br>`GET /api/v1/auth-flows/{flowId}` *(支持 SSE 推送状态/二维码)*<br>`POST /api/v1/auth-flows/{flowId}/submit`<br>`DELETE /api/v1/auth-flows/{flowId}` | **统一 OAuth PKCE / Callback / Device Flow / Web QR / 手动回调提交**：一套状态机覆盖全部登录形态，取消 4 套独立登录路由 |
| **连接与凭据** (8) | `GET/POST /api/v1/connections`<br>`GET/PATCH/DELETE /api/v1/connections/{id}`<br>`POST /api/v1/connections/{id}/{test,discover-models,refresh-quota}`<br>`POST/PATCH/DELETE /api/v1/connections/{id}/credentials/{credId}`<br>`POST /api/v1/connections/{id}/credentials/{credId}/{refresh,reset-status}`<br>`POST /api/v1/connections/import` · `GET /api/v1/connections/export` | 统一连接 CRUD、联通测试、模型发现、配额刷新、凭据增删改与状态重置、标准化导入导出（自动按 Manifest 脱敏） |
| **模型与路由组** (4) | `GET /api/v1/models/catalog` · `GET/PUT /api/v1/model-aliases`<br>`GET/POST/PATCH/DELETE /api/v1/routing-groups`<br>`POST /api/v1/routing-groups/simulate` | 聚合公开模型目录（含 `efforts` 交集）、模型别名、路由组 CRUD 及**路由模拟测试**（输入模型+协议即可查看候选排序与是否走翻译） |
| **观测、统计与日志** (5) | `GET /api/v1/stats/overview` · `usage` · `performance`<br>`GET /api/v1/logs/requests` *(支持 SSE 实时流)*<br>`GET /api/v1/traces/{requestId}` *(含协议翻译 `LossReport` 与重试链路)* | Dashboard 概览、分模型/连接/用户用量与成本、P50/P95 延迟与 TPS、实时请求日志流、单请求完整链路与语义损失诊断 |
| **安全与策略** (4) | `GET/PUT /api/v1/guard/config` · `GET /api/v1/guard/events`<br>`GET/PUT /api/v1/redaction/rules` · `GET /api/v1/redaction/history` | Client Guard（白名单/黑名单/滥用评分）与双向脱敏规则/命中历史 |
| **迁移与桌面助手** (2) | `POST /api/v1/migrate/copilot-api`<br>`GET /api/v1/client-snippets` | 在线导入旧 `copilot-api` 数据目录；生成一键对接 Claude Code / Codex / OpenAI SDK 的配置片段 |

---

## 3. 全新 100% Manifest 驱动前端架构

### 3.1 技术选型与体量约束
- **技术栈**：TypeScript + Vite + **Preact 或 React** + Tailwind CSS + 轻量 ECharts/uPlot（替代重型图表库）+ Lucide Icons。
- **构建产物**：静态打包（目标 gzip 后 **< 350 KB**），构建阶段经 `go:embed` 直接打入 `cmd/polywire` 和 `cmd/polywire-desktop` 二进制，运行时零外部前端文件依赖。
- **实时性**：请求日志流、登录二维码状态、配额刷新进度统一走原生 `EventSource` (SSE)，彻底消灭前端高频轮询。

### 3.2 核心设计：新增插件，前端零代码改动
前端启动时拉取 `GET /api/v1/plugins`，所有 Provider 相关界面完全数据驱动：

1. **添加连接向导（通用表单引擎）**：
   - 按 `Manifest.Category`（官方标准 / 订阅账号 / 国内渠道 / 免费与社区 / 外部插件）分组展示；
   - 根据 `Manifest.AuthFlows` 自动呈现对应的 Tab：
     - `api_key` → 按 `formSchema` 渲染输入框（Base URL、Key、Header 名、Preset 快速填充）；
     - `oauth_pkce` / `oauth_callback` → 一键打开授权链接 + 监听 SSE 完成状态 + 折叠的“手动粘贴回调 URL”兜底框；
     - `device_flow` → 展示 User Code + 一键复制 + 自动轮询进度条；
     - `web_qr` → 宿主按需拉起 Track 2 `browser-login` 插件并通过 SSE 推送实时二维码图片，扫码完成后自动销毁浏览器；
     - `bundle_import` → 按 `CredentialSchema` 校验并预览导入。
2. **统一配额可视化组件**：
   - 只消费标准化的 `QuotaAllowance`（`windows[]` 进度条、`resetsAtMs` 倒计时、`scope.models` 标签、`state` 徽标），不再写任何按厂商解析原始字段的前端特判代码。
3. **通用插件动作面板**：
   - 若插件声明了 `Manifest.Actions`，在连接卡片的“更多操作”中自动生成按钮与入参弹窗，提交到 `/api/v1/plugins/{id}/actions/{action}`。
4. **双形态 UI 自适应**：
   - 读取 `/api/v1/meta` 的 `mode` 字段：
     - **`desktop` 模式**：顶部显示网关运行开关、本机监听地址、内存占用指示与“一键配置编码工具”入口；默认隐藏多用户管理、TOTP、复杂反向代理配置（可进高级设置开启）。
     - **`server` 模式**：展示完整的用户/API Key 管理、TOTP、Client Guard、外部插件进程监控与系统诊断。

### 3.3 精简后的 7 个主视图
1. **Overview（概览）**：实时吞吐、TTFT/TPS、今日用量与成本、活跃连接健康度、网关与外部插件内存监控。
2. **Connections（连接与账号）**：统一管理所有连接、多凭据、模型映射、配额窗口、冷却/测试与新增向导。
3. **Routing（路由组与模型目录）**：模型聚合目录、别名、Routing Groups 规则编排与**交互式路由模拟器**。
4. **Logs & Traces（实时请求与链路追踪）**：SSE 实时滚动日志，点击展开完整 Attempt Failover 过程、Fast/Slow Path 耗时拆分与 `proto` 翻译 `LossReport`。
5. **Plugins（插件中心）**：查看全部 Track 1 内置插件与 Track 2 外部进程插件的启停、运行态（`resident` / `on-demand` / `stopped`）、单进程 RSS、热重载与日志。
6. **Security（安全与脱敏）**：API Keys、用户管理（Server 模式）、Client Guard、双向 Redaction 规则。
7. **Settings（系统设置与集成）**：并发队列、默认超时、代理配置、旧 `copilot-api` 数据导入、编码工具一键配置片段。

---

## 4. 从现有 `copilot-api` 平滑无缝迁移

为了不让老用户重新配置几十个账号和模型映射，Polywire 内置一级兼容导入器（支持 CLI 与前端页面触发）：

```bash
polywire import copilot-api --from ~/.local/share/copilot-api --dry-run
polywire import copilot-api --from ~/.local/share/copilot-api --apply
```

导入覆盖清单与映射规则：
1. **`provider-connections.json`（v2 Schema）**：
   - 自动识别全部 5 种通用协议与 39 种内置 `ProviderProtocol`，映射到 Polywire 对应 `pluginId`；
   - 完整保留 `credentials`（含 `authMode`、`headerName`、`value`、`context`、`refresherType`、`quota`、`priority`、`weight`）、`models`（含 `publicId`/`upstreamId`/`aliases`/`hidden`/`endpoints`/`efforts`）、`proxyUrl`、`modelPrefix`、`stripPreviousResponseId`。
2. **模型别名与路由组**：直接导入 `model-aliases.json` 与 `routing-groups.json`，不丢现有分流规则。
3. **历史统计库（SQLite）**：可选只读导入现有 `stats.db` 中的历史 `request_stats` 记录（兼容 `performance_json` 列），保留历史看板连续性。
4. **安全保证**：默认 `--dry-run` 输出迁移报告（列出成功映射、需启用 Track 2 外部插件的渠道、以及已停用渠道如 `doubao-work`），绝不修改源目录任何文件。
