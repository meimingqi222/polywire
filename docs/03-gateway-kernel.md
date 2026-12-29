# 03. 网关微内核与双形态运行架构（Kernel, Performance & Dual Mode）

## 1. 数据面双路径：为什么能做到极低内存与高吞吐

代理网关的 90% 本地 CPU 与堆分配开销来自**对大上下文请求体和每个 SSE Chunk 的反复反序列化/深拷贝**。Polywire 数据面强制拆为两条路径：

### 1.1 Fast Path（同协议原生转发）
当客户端入口协议与选定上游原生端点一致（如 `chat → chat`、`messages → messages`、`responses → responses`、`gemini → gemini`），且未触发跨协议翻译或代理侧 Web Search 编排时：
1. **顶层局部改写，主体字节零解包**：
   - 将请求 JSON 仅做顶层 `map[string]json.RawMessage` 解析（不深入解析数 MB 的 `messages` / `input` 数组内容）；
   - 只替换 `model`、钳制后的 `reasoning_effort`、以及该 Provider Dialect 声明需要修改的极少数键；
   - 未触碰的巨型字段按原字节直接流式拼接写出，避免 4–8 倍的 AST 堆膨胀。
2. **流式响应零拷贝 Tee 观察者**：
   - 响应流使用 `sync.Pool` 复用的 16KB/32KB 缓冲逐帧读取，同时走两条线：
     - **主线**：经过可选的轻归一化器（如 Chat 推理别名归并、Responses 流 ID 水合）直接 Flush 给下游；
     - **旁路观察者**：在不二次反序列化整包的前提下提取首字时间（Output TTFT / Visible-text Latency）、最终 `usage`、以及终结状态，喂给异步统计队列。
   - **首帧错误拦截**：流式响应在向下游提交 HTTP 200 头之前，先预读首个有效数据帧（带可配首字节超时），若命中上游软错误（如 JSON 错误帧、CodeBuddy 业务码、Qoder 外层信封非 200），直接中止并 Failover，客户端完全无感。

### 1.2 Slow Path（跨协议转换）
当 `RouteTarget.IsTranslated == true` 或启用代理侧搜索时：
1. 调用独立包 `polywire/proto` 完成 `DecodeRequest → PlanTranslation → Replay.Restore → EncodeRequest → Dialect.TransformRequest`；
2. 若 `PlanTranslation` 判定 `Accepted == false`，返回 `ErrLocalPayloadUnsupported`——**调度层立即换下一个候选重试，且绝不给当前连接/凭据加冷却**；
3. 流式输出走无 Goroutine 的同步 Push 状态机链（`TargetDecoder → ReplayObserver → SourceEncoder`），单请求仍保持单一消费循环，客户端断连时 `ctx.Done()` 毫秒级级联关闭上游 TCP/HTTP2 流。

### 1.3 `/v1/responses` HTTP + WebSocket 与 `/responses/compact` 统一抽象
- **HTTP 续接**。对 `POST /v1/responses` 和 `POST /responses`，网关在跨协议转换、连接启用 `stripPreviousResponseId` 或方言会删除该字段时，按认证用户查找历史。原生支持续接的同协议 HTTP 连接直接透传。HTTP 的 `store: false` 禁止记录本轮，仍可引用已保存的上一轮。
- **WebSocket 续接**。在相同路径用 GET 升级，沿用推理鉴权。发送带 `model` 的 `response.create` 文本帧，网关通过现有 HTTP/SSE 上游执行，每个响应事件单独返回一个 JSON 文本帧。`generate: false` 只在本地建立可续接的输入历史。每条连接独享一个内存缓存，即使设置 `store: false` 也可在本连接内续接。断开后取消上游请求并释放历史。上游 WebSocket 连接池仍属规划。
- **并发**。相同 `stream_id` 或未指定该字段的请求在各自队列内依次执行，不同队列可并发。每个连接最多 32 个队列、8 个待处理请求，单帧消息上限 32 MiB。上游仍受网关并发限制。
- **历史恢复**。复用 `StatelessTranscript`，在翻译前组合历次输入、输出与本轮增量。只保存含输出数组的最终结果。默认内存缓存上限为 2048 条、8 MiB，单条历史有效期 2 小时。历史缺失、淘汰、过期或连接重建时返回 `400 previous_response_not_found`，客户端应去掉该 ID 并重发完整输入（含工具调用和结果）。WebSocket 的请求错误通过 `error` 事件返回，连接可继续使用。
- **`/responses/compact` 与内联 `compaction_trigger`**：对声明 `compact` 特性的协议（`codex`, `xai`, `openai-responses-compatible`）优先走 `/responses/compact`；兼容端点 404/405 时自动回落到带 `compaction_trigger` 的 `/responses`。
- **代理侧 Web Search 编排**：独立留在 `kernel/dispatch/search.go`，仅当请求含搜索意图、目标 Wire 不原生支持且连接池存在可用 Searcher 时触发（可通过系统配置开关关闭）。

---

## 2. 分层调度、并发队列与韧性引擎

完整保留并纯化 `copilot-api` 经过线上验证的调度纪律，彻底消除历史遗留的标量偏移 hack：

### 2.1 分层选路（RouteTarget Selection）
每次请求将所有匹配模型的 `(connection, credential, modelMapping, endpoint)` 展平为 `[]RouteTarget`，按严格层级排序与过滤：
```text
1. 专用候选 vs 通配候选（仅有通配可用时才降级，Session Affinity 绝不粘住通配目标）
2. 健康与容量门控（排除 disabled / auth_error / 冷却中 / 模型级冷却 / 已耗尽 / 并发已满车道）
3. 精细额度分档（同档优先较空闲车道；遵守 QuotaAllowance.windows 与 scope.models）
4. connectionPriority（显式优先级高于是否需要协议转换）
5. 原生端点 > 跨协议翻译端点（同一连接多端点时，Chat 翻译优先 Responses 再 Messages）
6. 组内策略（加权轮询 / Fill-First / Session Affinity）
```

### 2.2 共享有界并发等待队列与限流
- **饱和车道跳过**：多候选时，并发已满的车道直接跳过，不阻塞等待；所有候选均满载时进入**HTTP 与 Responses WS 共享的有界 FIFO 等待队列**（默认容量 100、超时 30s，支持热更新不重启）。
- **槽位预留与无损取消**：释放的槽位直接交付给队首匹配等待者，防止新请求插队；客户端取消时立刻摘除等待者或释放槽位，**绝不误伤健康上游冷却**；出队后重新校验凭据健康状态再发上游。
- **凭据与模型双层状态机**：
  - 凭据态：`ready` / `cooldown` / `auth_error` / `quota_exhausted`（默认 24h 自动恢复或手动重置）/ `disabled`；
  - 模型态：支持单模型短期冷却（如 CodeBuddy 6004）与零积分模型豁免。
- **路由组（Routing Groups）**：支持基于规则、时间窗口与轻量分类器的动态路由组，保留所有性能指标归因。

---

## 3. 全局内存预算池与低内存工程纪律

要让 Polywire 长期高负载运行也稳定压在极低 RSS，必须从基础设施层做死以下 4 条内存约束：

### 3.1 统一内存预算池（Global Memory Budget）
废除现有各模块各自维护无统一上限 Map 的做法，引入统一的 `ByteBudgetCache`（分片锁 + LRU + 精确字节记账），由总预算按比例配额（可按 Server/Desktop 档位配置）：

| 缓存域 | Desktop 默认预算 | Server 默认预算 | 淘汰策略与说明 |
|---|---:|---:|---|
| `opaque_provenance`（签名/密文归属） | 4 MB | 16 MB | 按字节 + TTL LRU，冲突即删 |
| `responses_tool_replay`（`call_rp_` 批次） | 4 MB | 16 MB | 单批上限 120 KB，持久化可选 |
| `gemini_signature_replay` | 4 MB | 16 MB | 按作用域隔离 LRU |
| `stateless_transcript`（Responses 续接历史） | 8 MB | 32 MB | WS 断连即回收该 Socket 作用域 |
| `ring_logs` & `stream_diagnostics`（近期内存日志） | 4 MB | 16 MB | 固定环形缓冲，超限即覆盖 |
| **进程内缓存总上限** | **24 MB** | **96 MB** | **硬封顶，绝不随运行时间无限增长** |

### 3.2 纯 Go 零 CGO SQLite WAL + 异步批量落盘
- 驱动选型：`modernc.org/sqlite`（纯 Go，零 CGO，跨 macOS / Linux / Windows 静态交叉编译零痛苦）。
- 写入架构：**请求热路径绝不同步写磁盘**——使用量（Usage）、性能指标（`performance_json`：TTFT / Visible-text Latency / Post-output TPS / 翻译耗时 / 失败重试耗时）与摘要日志投入有界 Channel（如 4096 条），由单个后台 Writer Goroutine 按 **每 200ms 或每 100 条** 合并在一个 SQLite WAL 事务内批量落盘；停机时优雅 Flush + `PRAGMA wal_checkpoint(TRUNCATE)`。
- 统计队列满载时按策略丢弃低优先级诊断详情而非阻塞推理热路径。

### 3.3 Go 运行时内存控制
- 显式利用 `GOMEMLIMIT`（Server 端可通过 `automemlimit` 自动对齐容器 cgroup 85%；Desktop 端默认软限 `160MiB`）与合理的 `GOGC`（默认 100，低内存桌面模式可设 50–75），让 GC 主动把闲置堆归还给操作系统。
- 所有请求体与 SSE 解析复用 `sync.Pool` 缓冲区，限制池内归还对象最大尺寸（超过 256KB 的大 buffer 直接弃回给 GC，防止单次大请求污染对象池常驻内存）。

### 3.4 安全与可观测性模块（内置微内核）
- **Redaction（双向脱敏）**：保留敏感词/规则双向替换与流式状态机脱敏，但流式替换使用轻量 Aho-Corasick / Trie 状态机按 `[]byte` 处理，避免频繁正则与字符串分配。
- **Client Guard**：UA 白名单、IP 黑名单、滥用评分。
- **Trace & Performance**：完整保留 `performance-metrics.md` 定义的指标口径（区分 HTTP/WS、流/非流、原生/翻译，P50/P95 分位汇总），关闭详细指标时完全零分配旁路。

---

## 4. 双形态统一运行架构：Web 服务器 + 桌面本地客户端

核心原则：**100% 共享同一 `kernel` 包与 `pluginbus`，两种外壳只是不同的进程入口与交互界面，业务逻辑零分叉。**

```text
                    ┌──────────────────────────────────────────┐
                    │      kernel.Engine（统一核心引擎）         │
                    │  Start(ctx) / Stop(ctx) / Handler() /    │
                    │  Status() / Events() / PluginSupervisor  │
                    └─────────────┬──────────────┬─────────────┘
                                  │              │
         ┌────────────────────────▼──┐        ┌──▼────────────────────────────┐
         │  cmd/polywire (Server)    │        │  cmd/polywire-desktop (App)   │
         │  • polywire serve         │        │  • macOS .app / Win .exe      │
         │  • 0.0.0.0:4141 监听      │        │  • 127.0.0.1:4141 本地监听    │
         │  • 多用户 / API Key / TOTP│        │  • 系统托盘 + 按需 WebView    │
         │  • CORS 白名单 / Docker   │        │  • 开机自启 / 一键配置工具    │
         │  • 数据目录 /var/lib/...  │        │  • 本地 OAuth/QR 弹窗无缝衔接 │
         └───────────────────────────┘        └───────────────────────────────┘
```

### 4.1 Web 服务器形态（`cmd/polywire`）
- **交付产物**：单一静态编译二进制（含 `go:embed` 的前端静态资源与 Track 1 内置插件），Alpine / Distroless Docker 镜像体积 **< 30 MB**。
- **CLI 子命令**：
  - `polywire serve`：启动 HTTP/WS 网关与控制面（支持 `--port`, `--host`, `--data-dir`, `--config`, `--api-key`, `--admin-password`, `--proxy-env`）。
  - `polywire import copilot-api --from <dir>`：一键导入旧版配置、连接与统计数据。
  - `polywire plugin list|install|enable|disable|doctor`：管理 Track 2 外部插件。
  - `polywire doctor`：输出内存、连接健康、插件状态、端口与网络诊断。
- **企业/多人部署能力**：默认开启完整多用户隔离（`ownerUserId` 连接池隔离）、管理员与普通用户 RBAC、TOTP 双因素认证、登录防爆破保护、`API_ALLOWED_ORIGINS` 白名单、Prometheus `/metrics` 指标导出与平滑重载（`SIGHUP` / Graceful Shutdown）。

### 4.2 桌面本地客户端形态（`cmd/polywire-desktop` — 已定选 Wails v3）
#### 技术定型说明

已正式选定 **Wails v3** 作为 Polywire 桌面端框架（纯 Go 单二进制直连 `kernel.Engine` 零 IPC 损耗，跨 macOS `WKWebView` / Windows `WebView2` / Linux `WebKitGTK`，原生内置系统托盘与多窗口管理，安装包 ~15–25 MB）：

| 运行态 | 预期内存占用 (RSS) | 机制说明 |
|---|---:|---|
| **主窗口打开（WebView 活跃）** | **60–90 MB** | 复用系统原生 WebView 渲染 `web/`（内嵌于 Wails `AssetOptions`） |
| **关闭主窗口驻留托盘** | **25–40 MB** | 利用 Wails v3 窗口生命周期，关闭窗口时**直接销毁 WebView 实例**，仅保留 `application.SystemTray` 与后台 `kernel.Engine` |
| **对比放弃方案** | Electron (250–400 MB) / Tauri (双语言维护成本) | Wails v3 在低内存与纯 Go 工程统一性上最契合 |

*(工具链备注：Wails v3 需要独立安装 `wails3` CLI，与本机已有的 v2 `wails` 命令并存不冲突，在进入 Phase 3 时安装即可。)*

#### Wails v3 桌面端关键实现设计
1. **Wails v3 应用装配**：
   - `application.New(...)` 内直接挂载 `kernel.Engine` 生命周期钩子（`OnStartup` / `OnShutdown`），前端静默走内置 HTTP 控制面或 Wails v3 `Service` 绑定；
   - 通过 `app.SystemTray.New()` 提供常驻托盘菜单：显示网关状态与端口、活跃连接数/今日用量、一键启停、打开控制台（按需重建窗口）、一键复制代理环境变量、安全退出。
2. **常驻托盘 + 按需销毁 WebView（极致省内存）**：
   - 拦截主窗口关闭事件为“隐藏并销毁 WebView”而非退出进程，确保平时在后台代理时常驻内存稳定回落到 **~25–40 MB**。
3. **本地单用户免繁琐鉴权**：
   - 仅绑定 `127.0.0.1` 时默认免登录密码（生成一次性本机 Desktop Session Token 给内置 WebView；用户若在设置中开启“局域网共享 `0.0.0.0`”，自动强制要求设置 API Key 与管理密码，防止误暴露）。
4. **一键接管本机 AI 编程工具**：
   - 内置配置生成/一键写入向导，支持一键生成或安全更新 **Claude Code**（`ANTHROPIC_BASE_URL` / `ANTHROPIC_AUTH_TOKEN`）、**Codex CLI**、**Cursor / Cline / OpenCode / Crush** 的配置片段，并提供一键联通测试。
5. **本地认证与外部插件无缝协同**：
   - OAuth 回调：桌面端通过 Wails v3 `Browser.OpenURL` 拉起系统默认浏览器完成登录并监听本地 Loopback 回调端口，自动写回连接；
   - Web-Login 扫码 / 本地 CLI 桥接：自动按需拉起 Track 2 外部插件，前端直接展示二维码或状态，登录完成后自动销毁 Chromium 进程回收内存；
   - 本地凭据安全存储：优先接入系统钥匙串（macOS Keychain / Windows Credential Manager / Linux Secret Service）保管主加密密钥，加密本地连接文件。
6. **标准操作系统数据目录**：
   - macOS：`~/Library/Application Support/Polywire`
   - Windows：`%APPDATA%\Polywire`
   - Linux：`$XDG_DATA_HOME/polywire`（默认 `~/.local/share/polywire`）
   - 支持通过 `--data-dir` 或 `POLYWIRE_DATA_DIR` 覆盖，便携/U盘/多实例运行无障碍。
