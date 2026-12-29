# 01. 核心协议转换内核（`github.com/meimingqi222/polywire/proto`）设计规格

## 1. 定位与边界红线

`github.com/meimingqi222/polywire/proto`（简称 `polywire/proto`）是一个**完全独立、零业务耦合的 Go Module**，专注于解决“多标准 LLM 协议互转 + 主流 Provider 方言清洗 + 跨轮推理/签名状态桥接”问题。

### 纳入范围（In Scope）
1. **星型中间表示（IR）**：`RequestIR`、`ResultIR`、`StreamEvent`、`Usage`、`Stop`。
2. **能力预检与语义损失计划（Planner）**：`WIRE_CAPABILITIES`、`TargetProfile`、`PlanTranslation()`、`LossReport`。
3. **4 大公开 Wire 编解码器**：`chat`（OpenAI Chat Completions）、`messages`（Anthropic Messages）、`responses`（OpenAI Responses）、`gemini`（Google Gemini `generateContent`），以及 `sse` 帧解析与聚合器。
4. **响应流归一化器**：Chat 推理别名收敛、Responses 流 ID/事件水合与 `custom_tool_call` 解码、SSE 聚合为完整结果。
5. **纯协议方言拦截器（Dialect）**：OpenAI 严格兼容后端归一化、Codex 字段裁剪、xAI namespace tools 与字段清洗、Anthropic Prompt Cache 断点编排、Copilot effort 钳制、Gemini JSON Schema 降级修复。
6. **有状态跨轮桥接（可插拔 Store 接口）**：不透明签名/密文溯源（`OpaqueProvenance`）、Responses 工具调用密文推理透传（`call_rp_`）、Gemini `thoughtSignature` 跨协议恢复、Responses 无状态 `previous_response_id` 历史展开。

### 明确排除（Out of Scope）
- HTTP 路由框架、网络连接池、重试/Failover/熔断、账号池与凭证刷新。
- 代理侧多轮 Web Search 编排（依赖账号池发起额外网络调用，留在 `kernel/dispatch` 层，通过回调接入）。
- 计费、请求日志上下文、脱敏中间件、本地文件读取或 DNS 查询（如现有 `openai-compat-payload.ts` 中的图片 URL/本地文件内联逻辑，必须抽为可选 I/O Hook，不直接写死在纯协议包内）。
- 私有加密封套/逆向风控/CLI/PTY/浏览器协议（归属各 Provider 插件）。

---

## 2. 星型 IR 数据模型

避免 $N \times (N-1)$ 两两硬编码转换，任意跨协议请求遵循统一路径：

```text
Source Wire ──[DecodeRequest]──► RequestIR ──[PlanTranslation]──► Target Wire ──[Dialect.TransformRequest]──► Upstream
Upstream    ──[Dialect.Wrap]───► Target Wire ──[DecodeResult/Stream]──► ResultIR / StreamEvent ──[Encode]──► Source Wire
```

### 2.1 四种 Wire 与 8 种统一 Part

```go
package ir

type Wire string

const (
    WireChat      Wire = "chat"
    WireMessages  Wire = "messages"
    WireResponses Wire = "responses"
    WireGemini    Wire = "gemini"
)

type Source struct {
    Wire       Wire   `json:"wire"`
    Issuer     string `json:"issuer,omitempty"`     // 关键：用于隔离签名、密文推理、file_id 归属
    ProviderID string `json:"provider_id,omitempty"`
    Model      string `json:"model,omitempty"`
}
```

`Part` 采用 Go sealed interface（非导出标记方法 `isIRPart()`）加显式 `Kind` 字段，覆盖现有 8 种语义块：
1. `TextPart`：`Text`, `ID`, `CacheControl` (`ephemeral`, `5m`/`1h`), `Signature` (`PartSignature`)
2. `ImagePart`：`Source` (`url`+`detail` 或 `base64`+`mediaType`), `ID`, `Signature`（兼用于生图输出与历史图片）
3. `FilePart`：`Source` (`url` / `base64`+`name` / `file_id`+`issuer`), `ID`, `Signature`
4. `ThinkingPart`：`Text`, `ID`, `Signature`, `SignedText`（校验原文是否被篡改）, `Sealed`（`SealedReasoning`: `by` + `issuer` + `json.RawMessage` 原样密文块）, `Source`
5. `ToolCallPart`：`ID`, `Name`, `Arguments`, `Namespace`, `OriginalName`, `ResponsesType` (`custom` / `tool_search`), `Signature`
6. `ToolResultPart`：`CallID`, `Content` (`[]ToolResultContent`: Text/Image/File), `IsError`, `ID`
7. `ServerToolUsePart`：`ID`, `Name` (如 `web_search`), `Input` (raw JSON text)
8. `WebSearchResultPart`：`ToolUseID`, `Results` (`[]WebSearchResult`)

### 2.2 顶层请求、响应与流事件

- **`RequestIR`**：`Model`, `Source`, `Instructions` (`[]Instruction`: `system`/`developer`), `Turns` (`[]Turn`: `user`/`assistant`/`tool`), `Tools` (`[]Tool`), `ToolChoice` (`auto`/`none`/`required`/`tool`/`allowed`), `Generation` (`MaxOutputTokens`, `Temperature`, `TopP`, `TopK`, `StopSequences`, `ParallelToolCalls`, `MaxToolCalls`, `Reasoning`, `TextFormat`, `ServiceTier`, `Store`, `Background`, `PreviousResponseID`, `Truncation`, `Metadata`, `User`, `PromptCacheKey`, `WebSearch`, `WebSearchOptions`), `DecodeLosses`。
- **`ResultIR`**：`ID`, `Model`, `Source`, `Parts`, `Stop`（统一枚举：`complete`/`max_tokens`/`tool_calls`/`stop_sequence`/`refusal`/`pause`/`error`/`incomplete`/`unknown` + `Raw`）, `Usage`, `Status`, `Error`, `CreatedAt`。
- **`StreamEvent`**：8 种增量事件（`message_start`, `part_start`, `part_delta`, `part_end`, `usage`, `heartbeat`, `message_end`, `error`），其中 `part_delta` 支持 `text`/`thinking`/`signature`/`sealed`/`tool_arguments`。
- **`Usage` 与累积合并 (`MergeUsage`)**：区分 `Source` (`reported`/`estimated`/`mixed`) 与 `UsagePending`；缺失字段保持 `nil`（绝不伪造 `0`），后续帧的占位 0 不可覆盖早先已报告的真实计数。

---

## 3. 能力预检（Capability Preflight）与语义损失系统

在发向上游前必须先执行纯函数 `PlanTranslation(req *RequestIR, target TargetProfile) ConversionPlan`：

### 3.1 四大 Wire 基线能力矩阵

| 能力项 | `chat` | `messages` | `responses` | `gemini` |
|---|:---:|:---:|:---:|:---:|
| `StructuredOutput` | ✅ | ✅ (`json_schema` only) | ✅ | ✅ |
| `Images` | ✅ | ✅ | ✅ | ✅ |
| `ToolResultImages` | ✅ *(挪至紧随 user turn)* | ✅ | ✅ | ❌ |
| `Files` | ❌ *(可由 Trait 覆盖)* | ❌ | ✅ | ✅ |
| `FileIDs` | ❌ | ❌ | ✅ *(仅同 issuer)* | ❌ |
| `SignedThinking` | ❌ | ✅ *(仅 Anthropic 签名)* | ❌ | ✅ *(仅 Gemini 签名)* |
| `SealedReasoning` | ✅ *(OpenRouter 等)* | ✅ (`redacted_thinking`) | ✅ (`encrypted_content`) | ❌ |
| `CacheControl` | ❌ | ✅ | ❌ | ❌ |
| `NamespaceTools` | ❌ *(可逆展平)* | ❌ *(可逆展平)* | ✅ | ❌ *(可逆展平)* |
| `AllowedTools` | ❌ *(过滤声明)* | ❌ | ✅ | ✅ |
| `WebSearch` | ❌ *(网关可编排)* | ✅ | ✅ | ✅ |
| `ServerToolUse` / `WebSearchResults` | ❌ | ✅ | ✅ | ❌ |

### 3.2 关键解耦与判定红线
- **消除全局状态依赖**：现有 TS 版 `capabilities.ts` 直接调用 `effortsForModel()` 读取全局 `state.models`。Go 版通过 `TargetProfile` 显式传入：
  ```go
  type TargetProfile struct {
      Wire                    Wire
      ProviderID              string
      Model                   string
      Issuer                  string
      SupportedEfforts        []string              // 由调用方注入，proto 不依赖全局模型目录
      SupportsOverride        *WireCapabilitiesMask // 允许 Provider Trait 覆盖（如 acceptsFiles）
      ReplayReasoningText     bool                  // 如 DeepSeek / Windsurf 接受明文思考历史
      PreserveReasoningEffort bool                  // 如目标按 effort 自选模型档位，不收窄
      CacheControlPolicy      CacheControlPolicy    // Caller / Target
      OrchestratedWebSearch   bool                  // 宿主已确认存在可用 searcher
  }
  ```
- **铁律**：
  1. `LossRecord` **只记录结构路径与元数据**（`Path`, `Feature`, `Action`, `ReasonCode`, `Reason`, `Target`, `Stage`），绝不写入提示词文本、图片字节、签名或密文。
  2. 40+ 个 `ReasonCode` 采用强类型常量枚举，避免观测指标高基数漂移。
  3. 当前轮关键语义不可表达（如不支持图片、空必选 `allowed_tools`、跨发行方 `file_id`、无原生且无编排的 `web_search`、工具名映射冲突）必须返回 `Action: Reject`，由网关触发 **不冷却凭据的语义 Failover**。
  4. **绝不伪造**任何上游签名（`signature` / `thoughtSignature`）或密文推理（`encrypted_content`）。

---

## 4. Go 语言落地必须统一的 4 项基础规范

### 4.1 未知字段保留（Forward Compatibility）
LLM 协议字段迭代极快，Go 强类型 `struct` 默认反序列化会静默丢弃未知字段。统一采用：
- **基础方案**：虽然当前工具链已升级至 Go 1.25（提供实验性 `GOEXPERIMENT=jsonv2`），但为保证外部项目无需任何实验 flag 即可直接 `go get github.com/meimingqi222/polywire/proto`，稳定期统一使用标准库 `encoding/json` + Wire 顶层及关键嵌套对象内嵌 `Extra map[string]json.RawMessage`，配合轻量编解码 helper 自动收集/回写未知键，保证**同构字段与厂商扩展字段零丢失**；待未来 `encoding/json/v2` 正式默认稳定后再无痛切换内部实现。

### 4.2 三态字段泛型 `Opt[T]`
解决 Go 零值无法区分“未传 / 显式 `null` / 有效零值”（如 `temperature: 0`、`assistant.content: null`、`stream: false`）：
```go
type Opt[T any] struct {
    Set   bool // JSON 中是否出现该键
    Null  bool // 出现时值是否为 null
    Value T    // 非 null 时的值
}
```

### 4.3 无 Goroutine 同步 Push 流式状态机
放弃“每层转换起一个 goroutine + channel”的写法（客户端断连时极易泄漏 goroutine 且难以做确定性单测），所有流式编解码器、归一化器、方言包装器统一实现**零 Goroutine 同步状态机**：

```go
type SSEFrame struct {
    Event string
    Data  []byte
    ID    string
}

type StreamDecoder interface {
    Feed(frame SSEFrame) ([]ir.StreamEvent, error)
    Flush() ([]ir.StreamEvent, error)
}

type StreamEncoder interface {
    Encode(ev ir.StreamEvent) ([]SSEFrame, error)
    Flush() ([]SSEFrame, error)
}
```
- **优势**：1 个 HTTP 请求只占 1 个主 goroutine，天然背压；`io.EOF` 或 `ctx.Done()` 时立即释放资源零泄漏；直接同时适配 HTTP SSE、Responses WebSocket 和纯内存黄金单元测试。

### 4.4 关键协议边界与陷阱锁定（继承自 `protocol-translation-pitfalls.md`）
以下已踩过的真实生产坑作为 `polywire/proto` 的强制规范：
1. **Chat → Messages 剥空兜底**：无有效签名的历史 `thinking` 必须剥离；合并连续 assistant turn 后若整 turn 为空，仅在末尾注入非空白占位符 `"(no content)"`。DeepSeek / Windsurf 明文思考目标通过 `ReplayReasoningText` 显式放行，绝不放宽 Claude 签名校验。
2. **Chat → Messages 缓存断点**：当目标 `Traits.OwnsPromptCache == false` 时，自动提升字符串 `system` 并按上限 4 断点补 `{type: "ephemeral"}`（默认 5m，不擅自加 `1h` TTL），且优先保留客户端传入的断点并修正 TTL 顺序。
3. **Chat `json_object` → Messages 降级**：仅在目标声明 `Traits.PromptsForJsonObject == true` 时注入系统提示、强制上游非流式并对最终纯文本（排除 thinking）做 `JSON.parse` 对象校验，失败返回可重试错误。
4. **Chat 推理别名收敛**：顶层 `reasoning_content` / `reasoning_text` / `reasoning` / `thinking` 优先级一致且空串视为缺失；收敛到 `reasoning_content` 后删除源别名防止前端双份渲染；不重复拼接 content parts。
5. **Responses 流归一化 (`wire/responses/normalize.go`)**：补齐上游省略的 `item_id`/`content_index`/`summary_index`；处理 `custom_tool_call` 参数流式解码；记录 `output_item.done` 并在 `response.completed`/`incomplete` 中水合缺失的尾部 item（保留权威前缀，不重复追加）。
6. **生成图片语义**：Responses 用原生 `image_generation_call`（流式只转发最终图，不发预览图且去重），Chat 用 `message.images`/`delta.images`，Gemini 用 `inlineData`/`fileData`；Messages 无图片响应块，遇到生成图片明确返回不支持错误而非静默丢图。
7. **Tool Result 图片转 Chat**：将图片紧随对应 `tool` 消息之后注入 `user` turn 保持因果顺序，不可替换成纯文字占位。
8. **`service_tier` 规则**：Chat ↔ Responses 保留；Messages 仅编码 `auto`/`standard_only`；不可表达的值记 `drop` 损失，不伪装映射。

---

## 5. `Dialect` 纯协议方言层

标准协议之上的各家差异（非私有传输层）全部收敛到可组合的 `Dialect` 接口，归入 `proto/dialect/` 子包：

```go
type TranslationTraits struct {
    OwnsPromptCache           bool // 上游自行放置缓存断点（如 claude-native）
    RejectsHistoricalReasoning bool // 拒绝历史推理回放
    PreservesReasoningOrder   bool // 保留多块推理原始顺序
    PreservesReasoningEffort  bool // 目标按 effort 自选 SKU，不收窄
    PromptsForJsonObject      bool // Messages 无原生 JSON mode 时改用提示+校验
    AcceptsFiles              bool // Chat 扩展支持 base64 file parts
}

type Dialect interface {
    Name() string
    Traits() TranslationTraits
    TransformRequest(ctx DialectContext, wire ir.Wire, raw []byte) ([]byte, DialectState, error)
    TransformResult(state DialectState, wire ir.Wire, raw []byte) ([]byte, error)
    WrapStream(state DialectState, wire ir.Wire) StreamFrameTransformer // 同样为无 goroutine Push 变换器
}
```

首批内置方言包：
- `dialect/openaicompat`：严格后端无损归一化（`developer→system`、`tool_choice` 字符串化、`max_completion_tokens→max_tokens`、`image_url` 对象化、空 `assistant.content: null → ""`、打断配对的 `tool_call ↔ tool` 重排与孤儿清理、可选 `tool_call_id` 确定性重写如 LobsterAI DeepSeek）。*(注：本地文件/URL 转 data URL 的 I/O 动作通过 `MediaResolver` Hook 注入，不绑死 `os`/`net`。)*
- `dialect/codex`：Responses 参数白名单裁剪、强制 `stream:true` + `store:false`、追加 `reasoning.encrypted_content` 到 `include`、按 Responses Lite 规则决定 `parallel_tool_calls`、末步统一 `system→developer`、service tier 归一（`priority`/`flex`/`ultrafast`）。
- `dialect/xai`：剥离 `stop`、namespace tools 展平与响应侧可逆还原、`custom` tool 归一、reasoning 密文校验与 stream 变换。
- `dialect/anthropic`：Prompt Cache 4 断点编排与 TTL 降序校验、可选工具名前缀加解密（`_` 前缀）。
- `dialect/copilot`：`reasoning_effort` 清洗（`none`/`auto` 剥离、`max→xhigh` 钳制）。
- `dialect/geminischema`：完整移植 `lib/gemini-schema/` 的 JSON Schema 降级修复（`$ref` 展开、`anyOf`/`oneOf` 联合类型收敛、不支持关键字剥离与 enum/约束提示保留）。

---

## 6. 有状态跨轮桥接（`pipeline/replay`）

四项跨轮桥接全部依赖统一的 `ReplayStore` 接口（支持按字节预算淘汰，默认提供进程内分片 LRU 实现，多实例部署可直接替换为 Redis）：

```go
type ReplayStore interface {
    Get(ctx context.Context, namespace, key string) ([]byte, bool)
    Set(ctx context.Context, namespace, key string, val []byte, ttl time.Duration)
    Delete(ctx context.Context, namespace, key string)
}
```

1. **Opaque Provenance**：按内容哈希记录签名和密文块的 `(wire, issuer)`，双发行方冲突时主动遗忘而非错授；跨发行方绝不回放。
2. **Responses Tool Replay (`call_rp_<token>_<idx>`)**：Chat/Messages 客户端调 Responses 上游时，在响应侧改写 `call_id` 并缓存原始 `reasoning`+`function_call` 批次，下一轮命中且参数一致时自动插回加密推理块并恢复原 `call_id`。
3. **Gemini Signature Replay**：按 `(callerScope, conn, cred, model)` 作用域和 `tool_call.id` / 文本 / 媒体内容哈希缓存 `thoughtSignature`，使非 Gemini 客户端能无感通过 Gemini 严格签名校验。
4. **Stateless Responses Transcript**：支持 Responses 客户端带 `previous_response_id` 访问无状态上游（或 `stripPreviousResponseId` 开启的同协议中转）。**HTTP 路径尊重 `store: false`；WebSocket 路径强制按单条 Socket 隔离保存历史**；未命中时返回标准 `400 previous_response_not_found` 引导客户端全量重放。

---

## 7. Conformance-First 跨语言黄金测试规范

在编写 Go 编解码器前，先从现有 `copilot-api` 单测（`ir-core`、`ir-messages-chat`、`ir-responses`、`ir-gemini`、`ir-structured-output`、`ir-web-search`、`normalize-responses-stream`、`reasoning-replay-cache`）导出语言无关的黄金测试集：

```text
proto/conformance/fixtures/
├── request/        # <source>_to_<target>_<case>.json  { input, targetProfile, expectedPlan, expectedOutput, expectError }
├── response/       # <target>_to_<source>_<case>.json  { request, upstream, expectedOutput }
├── stream/         # <target>_to_<source>_<case>.json  { request, upstreamFrames[], expectedFrames[], semanticAssertions }
└── dialect/        # <dialect>_<case>.json
```

验证原则（与 `translation-conventions.md` 一致）：
- 请求/非流式响应校验语义等价与精确 `LossReport`；
- 流式响应校验聚合后的终态语义、块顺序、工具调用完整性、Usage 与 Stop Reason，不要求无意义的文本分片切分点逐字节一致；
- 用同一份夹具驱动现有 TS 版本（基准）与新 Go `polywire/proto`（目标），确保 **100% 行为等价、零隐性回归**。
