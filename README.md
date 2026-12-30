# Polywire

[![CI](https://github.com/meimingqi222/polywire/actions/workflows/ci.yml/badge.svg)](https://github.com/meimingqi222/polywire/actions/workflows/ci.yml)

Polywire 是一个用 Go 编写的高性能、低内存多协议 LLM 网关，同时提供 Web 服务和原生桌面客户端。

它把不同厂商的模型账号统一成一个本地网关：下游客户端继续使用 OpenAI、Anthropic 或 Gemini 协议，Polywire 负责鉴权、选路、故障转移、协议转换、请求统计和 Agent 一键接入。

## 特性

- **多协议入口**：OpenAI Chat Completions、OpenAI Responses（HTTP + WebSocket）、Anthropic Messages、Gemini `generateContent`、Embeddings，支持 SSE 流式响应。
- **协议转换**：同协议请求走 Fast Path 直接透传；跨协议请求走独立 Go 模块 `polywire/proto` 的 IR 转换管线。
- **多 Provider 插件**：28 个内置 Provider 插件（Track 1，编译期内置），以及基于 UDS 的外部插件 SDK（Track 2）。
- **账号与凭证管理**：支持 OAuth / 设备码 / API Key、本机已登录账号导入、模型自动发现、额度与账号信息查询。
- **路由与稳定性**：优先级/权重选路、虚拟模型别名组、跨账号故障转移、429/5xx 冷却、鉴权失败退避、单凭证并发队列。
- **可观测性**：SQLite WAL 请求日志、Token 用量、延迟、首字延迟、协议转换耗时；支持 `none` / `metadata` / `headers` / `full` 采集力度。
- **桌面客户端**：Wails v3 原生窗口 + 系统托盘，共享同一套 Go 内核；支持本机网关、LAN 访问开关和 Agent 一键接入。
- **Agent 一键接入**：Claude Code、Codex CLI、CodeBuddy、WorkBuddy、OpenAI SDK；写入前自动备份，无损合并原配置。
- **隐私优先**：默认只监听 `127.0.0.1`，无遥测；开启局域网访问时可自动生成网关 API Key。

## 支持的协议与 Provider

### 兼容协议

- `openai-compatible` — 任意 OpenAI Chat Completions 兼容服务
- `openai-responses-compatible` — OpenAI Responses 兼容服务
- `anthropic-compatible` — Anthropic Messages 兼容服务
- `gemini-compatible` — Gemini 兼容服务

### 内置原生 Provider

GitHub Copilot、OpenAI Codex、Claude、xAI、Google Gemini、Kimi、MiniMax、OpenCode Zen、CodeBuddy / CodeBuddy CN、WorkBuddy、Qoder / Qoder CN、Command Code Plan、Factory (Droid)、Fireworks Nexus、DimAgent、OpenKodo、Codebuff、StepFun、Raccoon（小浣熊）、Meoo、Zed Cloud、OMP Pass、Astron Studio、Zcode。

> 各 Provider 的接口和授权方式可能随上游变化；请遵守对应服务的使用条款。

### 外部插件

`plugins/sdk/udsplugin` 提供 Track 2 外部插件 SDK；`plugins/legacy-bridge` 是一个基于 Bun 的 UDS 桥接插件示例。

## 快速开始

### 环境要求

- Go 1.26+
- Bun 1.x（构建前端；也可用 npm 替代）
- macOS 构建桌面 `.app` 需要 Xcode Command Line Tools；Linux/Windows 桌面版使用 Wails v3 purego 后端

### 构建

```bash
# 构建 CLI（同时构建前端静态资源）
make build

# 构建桌面客户端
make build-desktop

# 运行测试与静态检查
make test
make test-race
make vet
```

构建产物：

- CLI：`bin/polywire`
- macOS 桌面应用：`bin/Polywire.app`
- 其他平台桌面二进制：`bin/polywire-desktop`
- Windows 安装包：`dist/Polywire-Setup-<version>-windows-amd64.exe`（由 `scripts/installer-windows.nsi` 生成；同时仍提供便携 zip）

### 启动

```bash
# Web / 服务器模式，默认监听 127.0.0.1:4141
./bin/polywire serve --port 4141

# 也可以直接运行
go run ./cmd/polywire serve --port 4141
```

然后打开 <http://127.0.0.1:4141>，在「模型来源」中添加 Provider 并完成授权。

macOS 用户可以直接打开 `bin/Polywire.app`，桌面端会自动启动本机网关并显示在系统托盘中。

Windows/Linux 桌面端关闭窗口后也会留在系统托盘运行，不会中断网关；退出请使用托盘菜单里的「退出 Polywire」。桌面端启动约 5 秒后会自动检查更新，之后每 24 小时检查一次；发现新版本会弹出更新窗口并自动下载，点击「重启并应用」即可完成更新。CLI 仍可手动执行 `polywire update --apply`。

每次发版可在 `release-notes/v<version>.md` 写入 Markdown 发布说明，发布时会写入 `update.json` 并显示在桌面端更新窗口。

### 数据目录

默认数据目录为 `~/.local/share/polywire`，可通过 `--data-dir` 或环境变量 `POLYWIRE_DATA_DIR` 覆盖：

```text
provider-connections.json   # Provider 连接、模型映射、凭证
routing-groups.json         # 虚拟模型别名组
gateway.json                # 网关监听地址、API Key 等设置
stats.db                    # SQLite WAL 请求统计与日志
users.json                  # 多用户 API Key（可选）
```

## 使用示例

### 列出模型

```bash
curl http://127.0.0.1:4141/v1/models
```

### OpenAI Chat Completions

```bash
curl http://127.0.0.1:4141/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer <gateway-api-key>' \
  -d '{"model":"<model-id>","messages":[{"role":"user","content":"hello"}]}'
```

### Anthropic Messages

```bash
curl http://127.0.0.1:4141/v1/messages \
  -H 'Content-Type: application/json' \
  -H 'x-api-key: <gateway-api-key>' \
  -H 'anthropic-version: 2023-06-01' \
  -d '{"model":"<model-id>","max_tokens":256,"messages":[{"role":"user","content":"hello"}]}'
```

如果网关未设置 API Key（仅本机免密模式），可以省略鉴权头。

### 支持的入口路径

```text
POST /v1/chat/completions
POST /v1/messages
POST /v1/messages/count_tokens
POST /v1/responses
GET  /v1/responses          # Responses WebSocket
POST /v1/embeddings
POST /v1beta/models/<model>:generateContent
POST /v1beta/models/<model>:streamGenerateContent
GET  /v1/models

# WorkBuddy CLI 会使用 /v2 前缀
POST /v2/chat/completions
POST /v2/messages
POST /v2/responses
GET  /v2/models
```

## Agent 一键接入

在首页的「接入你的编码工具」卡片中选择 Agent，点击「一键写入配置」即可：

- **Claude Code**：写入 `~/.claude/settings.json` 的 `env`（`ANTHROPIC_BASE_URL` / `ANTHROPIC_AUTH_TOKEN`）。
- **Codex CLI**：写入 `~/.codex/config.toml` 的 `model_provider = "polywire"` 与 `[model_providers.polywire]`。
- **CodeBuddy / WorkBuddy**：写入 `CODEBUDDY_BASE_URL` / `CODEBUDDY_AUTH_TOKEN` / `CODEBUDDY_API_KEY`，并在对应的 `models.json` 中添加一个 Polywire 自定义模型。WorkBuddy 桌面端「自定义模型」会直接读取该文件。
- **OpenAI SDK**：复制 `OPENAI_BASE_URL` / `OPENAI_API_KEY` 环境变量即可。

所有写入都会保留未知字段，并在修改前生成 `.bak-polywire-*` 备份。首页的「可用模型 ID」卡片可以按 Provider 分组查看模型并复制模型 ID。

## 配置与安全

- 默认只监听 `127.0.0.1`；开启局域网访问后，建议设置网关 API Key（界面会自动生成 `pw_*` Key）。
- 服务器模式可通过 `--api-key` / `POLYWIRE_API_KEY` 设置推理 Key，通过 `--admin-key` / `POLYWIRE_ADMIN_KEY` 设置控制面 Key。
- 控制面 `/api/v1/*` 默认使用管理员 Key；桌面客户端在本机模式免登。
- 请求日志支持采集力度与保留时长配置；`none` 会停止记录请求数据。
- Google Gemini OAuth 默认使用 Gemini CLI 的公开 installed-app OAuth client（与官方 `google-gemini/gemini-cli` 源码一致）；如需覆盖，可设置 `GEMINI_OAUTH_CLIENT_ID` / `GEMINI_OAUTH_CLIENT_SECRET`，或改用 `gemini-compatible` + API Key。
- 本项目的所有配置、凭证和统计都保存在本机数据目录，不会上传到第三方服务。

## 开发

仓库使用 Go Workspace（`go.work`）管理两个 Go 模块：

- 根模块 `github.com/meimingqi222/polywire`
- 独立协议模块 `github.com/meimingqi222/polywire/proto`（零网关依赖，可单独复用）

常用命令：

```bash
make test          # 全量测试
make test-race     # 竞态检测
make vet           # go vet
make build-web     # 仅构建前端
make build         # 构建 CLI
make build-desktop # 构建桌面客户端
make build-release # 生成当前平台发布包
```

目录结构：

```text
cmd/polywire/             CLI 入口（serve / import / update / version）
cmd/polywire-desktop/     Wails v3 桌面客户端
kernel/                   网关内核：ingress、dispatch、routing、resilience、pluginbus、store、security、agentcfg、update
plugins/builtin/          Track 1 内置 Provider 插件
plugins/sdk/udsplugin/    Track 2 外部 UDS 插件 SDK
plugins/legacy-bridge/    Track 2 UDS 桥接插件示例
proto/                    独立协议转换模块（IR、wire codec、dialect、pipeline、conformance）
web/                      React + TypeScript + Vite 前端
docs/                     早期设计文档与 UI 规范（部分内容为规划稿，当前实现以源码和本 README 为准）
scripts/                  构建、打包与发布脚本
.github/workflows/        CI 与 Release 工作流
```

## 设计文档

`docs/` 目录保留了早期架构设计、协议核心、插件架构、控制面和 Provider 矩阵等文档，供深入了解设计思路参考；其中部分内容是规划稿，可能与当前实现存在差异。

## 免责声明

Polywire 是一个本地协议网关，不提供任何模型账号或额度。各内置 Provider 的接入方式基于其公开接口或客户端行为实现，可能随上游变更而失效；请自行确认并遵守对应服务的使用条款。

