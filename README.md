<p align="center">
  <img src="cmd/apishare/web/public/brand/apishare-icon-v2.png" alt="API Share Logo" width="128" height="128" />
</p>

<h1 align="center">API Share</h1>

<p align="center">
  <strong>轻量级 AI 分发网关 · 全协议双向转换 · 会话粘性 · 单二进制零外部依赖</strong>
  <br />
  <em>Universal AI routing gateway with bi-directional protocol conversion and prompt-cache stickiness</em>
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-GPL--3.0--or--later-blue.svg?style=flat-square" alt="License"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat-square&logo=go" alt="Go Version"></a>
  <a href="https://github.com/jhxxr/APISHARE/pkgs/container/apishare"><img src="https://img.shields.io/badge/Docker-GHCR-2496ED?style=flat-square&logo=docker" alt="Docker Support"></a>
  <a href="https://sqlite.org/"><img src="https://img.shields.io/badge/Storage-Pure_Go_SQLite_(WAL)-003B57?style=flat-square&logo=sqlite" alt="SQLite"></a>
  <img src="https://img.shields.io/badge/Platform-Linux%20|%20macOS%20|%20Windows-lightgrey?style=flat-square" alt="Platform">
  <img src="https://img.shields.io/badge/PRs-Welcome-brightgreen.svg?style=flat-square" alt="PRs Welcome">
</p>

<p align="center">
  <a href="#-核心特性">核心特性</a> •
  <a href="#-支持的协议">支持的协议</a> •
  <a href="#-快速开始">快速开始</a> •
  <a href="#-客户端接入">客户端接入</a> •
  <a href="#-文档">文档</a> •
  <a href="#-本地开发">本地开发</a> •
  <a href="#-许可证">许可证</a>
</p>

---

## 📖 项目简介

API Share 是一个用 Go 编写的 AI 网关。它统一接收 OpenAI Chat Completions、OpenAI Responses、Anthropic Messages 和 Google Gemini 四种协议，再把请求转发到对应的上游服务，并在转发过程中完成鉴权、计费、限流、会话粘性路由、故障转移与跨协议转换。

客户端只需要一个网关签发的 API Key，就可以用 Claude Code 驱动 DeepSeek、用 Codex CLI 驱动 Gemini，或者让任意 OpenAI 兼容客户端接入不同厂商的模型。

> [!NOTE]
> 支持官方 API 上游（OpenAI、Anthropic、Gemini、xAI、DeepSeek、GLM、Qwen 或私有部署的 vLLM / Ollama 等标准端点），并通过内置 CLIProxyAPI SDK 接入订阅账号 OAuth 凭据，无需额外安装核心或使用其 WebUI。OpenCode 免费模型流量会模拟官方客户端所用 Bun 运行时的 HTTP/1.1 请求格式与 TLS 握手特征，以通过官方免费入口的客户端校验；`/zen/go`、付费模型及其他上游不受影响。不包含网页 Cookie 抓取。

---

## ✨ 核心特性

- **全协议双向转换** — OpenAI Chat / Responses、Anthropic Messages、Gemini 四种格式任意入站与出站组合。
- **会话粘性** — 通过请求头或对话指纹把同一会话绑定到同一上游，提升 Prompt Cache 命中率。
- **优先级与加权路由** — 先按 `priority` 取最高可用层（数值越小越优先，主力 0、备用 1），同层内再按权重分流；上游返回 `401 / 403 / 408 / 429 / 5xx / 529` 或网络异常时自动切换；连续故障触发指数退避冷却。
- **可选个性化提示词** — 完整内置 Agent Purge 与默认 some-magic 人设库共 21 份模板，用户可选择；管理员按「模型 × 上游」授权，用户按客户端与模型组合自行开启，支持追加、近似替换身份行和严格替换，默认关闭。[配置与边界](docs/AGENT_PURGE.md)
- **可选请求脱敏（实验性）** — 默认关闭；个人控制台独立开关，普通 API Key 使用管理员策略，支持文本替换、试运行和处理回执。附件、远端历史、音频与 Realtime 等内容存在检查边界。[实现与覆盖范围](docs/REQUEST_REDACTION_DESIGN.md)
- **计费与配额** — 每日同步 LiteLLM 价格库，支持每 Key 的 QPS、并发、共享额度与模型专属额度；另支持独立的上游总并发与上游每把密钥并发上限（默认 0 不限）。
- **独立代理池** — 每个上游可单独绑定 HTTP / HTTPS / SOCKS5 / SOCKS5h 代理（均支持用户名密码），OpenCode 免费流量同样经所选代理出站；内置订阅账号池也可从同一代理池选择核心出站代理。代理列表可逐个测试连通性与延迟。
- **MCP 运维与管理接入** — 固定 `/mcp` 提供独立管理 Bearer、最小权限运维工具，以及显式授权的上游 CRUD/真实模型获取、推理 API Key CRUD/轮换/模型专属额度管理；副作用统一 prepare/execute 两阶段操作；公开 `/llms.txt`、`/llms-full.txt`、`/agents.json` 仅作静态发现，不授予匿名工具权限。旧 `/api/agent/v1` 保留兼容，推理和后台配置 API 不变。[接入、安全边界与迁移](docs/AGENT_MCP.md)
- **单二进制部署** — 纯 Go SQLite（WAL）与 `go:embed` 静态前端，无需 Redis、MySQL 或 Nginx。
- **内置订阅账号池** — CLIProxyAPI SDK 随程序编译、默认启动，在现有后台完成 OAuth 登录、凭据导入与账号管理，核心版本随 API Share 发版更新。[使用与升级](docs/CLIPROXY.md)
- **管理与监控** — 初始化向导、热重命名后台路径、公开状态页、自定义站点标题与图标、调用日志与速度指标；仪表盘提供实时 RPM、消费/请求趋势、缓存命中分析与密钥 / 模型 / 上游排行，并自动识别请求客户端，记录版本与 User-Agent，支持客户端筛选和长期用量统计。
- **公开模型排行** — 首页「查看模型排行」进入 `/public/rankings/`，完整展示 Arena 官方历史数据集的 Text、Vision、WebDev、Agent、图像及视频分榜，保留原始名次（含并列）、评分、区间与样本量；站点启用渠道的模型加「本站已接入」标记，支持“只看本站已接入”、名称搜索和提供方筛选。后台每日北京时间 04:00 同步一次、持久化本地缓存；页面操作不请求外部源。无真实数据时不生成排名，源站故障保留上次成功快照，不把路由启发式分数或 Bandit 后验当成公开榜单。
- **公开模型排行榜** — 展示本地缓存的官方 Arena 分榜、源榜分数和本站接入情况，保留版本与思考配置差异说明。[排行榜说明](docs/ARENA_RANKINGS.md)

---

## 🏗️ 支持的协议

### 入站

| 协议 | 端点 | 认证方式 |
|---|---|---|
| OpenAI Chat Completions | `POST /v1/chat/completions` | `Authorization: Bearer` |
| OpenAI Responses | `POST /v1/responses`、`/v1/responses/compact` | `Authorization: Bearer` |
| OpenAI Responses WebSocket | `GET /v1/responses`（WebSocket Upgrade） | `Authorization: Bearer` |
| OpenAI Embeddings / Audio | `POST /v1/embeddings`、`/v1/audio/*` | `Authorization: Bearer` |
| OpenAI Realtime | `GET /v1/realtime`（WebSocket）、`POST /v1/realtime/calls`（WebRTC） | Bearer 或子协议 |
| Anthropic Messages | `POST /v1/messages` | `x-api-key` 或 Bearer |
| Google Gemini | `POST /v1beta/models/{model}:generateContent`<br>`POST /v1beta/models/{model}:streamGenerateContent` | `x-goog-api-key`、Bearer 或 `?key=` |
| 模型目录 | `GET /v1/models`、`GET /v1/models/{model}` | Bearer 或 `x-api-key` |

### 出站

| 上游类型 | 管理 API `type` | 说明 |
|---|---|---|
| OpenAI Chat Completions | `openai` + `openai_protocol: "chat"` | OpenAI 官方及各类兼容商 |
| OpenAI Responses | `openai` + `openai_protocol: "responses"` | 支持 Responses 协议的上游 |
| Anthropic Messages | `anthropic` | Claude 官方端点 |
| Google Gemini | `gemini` | AI Studio 官方端点 |
| Cline 免费模型 | `cline` | 账号登录、令牌刷新与免费模型发现 |
| CLIProxyAPI 订阅账号池 | `cliproxy` | 内置 OAuth 账号池，四种模型协议按客户端原生格式转交核心 |
| OpenCode 免费模型 | `opencode-free` | 自动发现免费模型、按模型选择原生协议，并对官方免费入口模拟 Bun TLS/HTTP 指纹 |

渠道配置、Cline / OpenCode 登录流程与路由优先级见 **[上游渠道文档](docs/UPSTREAM_CHANNELS.md)**。

---

## 模型调用与公开排行

客户端指定站点实际提供的模型名，网关按管理员设置的渠道优先级、权重与健康状态分配请求，并在同模型渠道间故障切换。公开 Arena 排行用于查看官方榜单和本站接入情况，不参与请求选模。[排行榜说明](docs/ARENA_RANKINGS.md)

升级后，旧智能路由和用户自带渠道配置保留在数据库中但不再使用；专用决策渠道自动停用。原先使用虚拟模型的客户端和密钥需改为真实模型及对应权限，已有历史账单和额度不会自动迁移。

---

## 🚀 快速开始

### Docker 部署（推荐）

镜像发布在 GitHub Container Registry，支持 `linux/amd64` 与 `linux/arm64`：

```bash
docker run -d \
  --name apishare \
  --restart unless-stopped \
  -p 8080:8080 \
  -v apishare-data:/data \
  ghcr.io/jhxxr/apishare:latest
```

或使用 `docker-compose.yml`：

```yaml
services:
  apishare:
    image: ghcr.io/jhxxr/apishare:latest
    container_name: apishare
    restart: unless-stopped
    ports:
      - "8080:8080"
    volumes:
      - ./data:/data
    environment:
      - PORT=8080
      - API_DB=/data/apishare.db
```

### 本地编译

环境要求：Go 1.26.2+，无需 CGO。

```bash
git clone https://github.com/jhxxr/APISHARE.git && cd APISHARE
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o apishare ./cmd/apishare
PORT=8080 API_DB=apishare.db ./apishare
```

Windows PowerShell：

```powershell
go build -trimpath -ldflags="-s -w" -o apishare.exe ./cmd/apishare
$env:PORT = "8080"; $env:API_DB = "apishare.db"; .\apishare.exe
```

### 首次初始化

1. 打开 `http://127.0.0.1:8080/`，按向导设置管理员密码与后台路径（默认 `/admin`）。
2. 进入「上游服务」添加上游：选择接口类型，填写 Base URL、API Key、优先级、权重与模型白名单。
3. 进入「API 密钥」创建访问令牌，绑定可用模型并设置额度。
4. 在「设置」中检查 LiteLLM 价格库同步状态，按需配置自定义价格。

用一条请求验证：

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-your-apishare-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}'
```

---

## 🔌 客户端接入

### 可信运维助手（MCP）

MCP 与推理客户端使用不同身份。在后台「Agent 管理」创建独立 `apim-` 管理令牌，将其安全注入客户端本机环境变量 `APISHARE_MANAGEMENT_TOKEN`，不要粘贴到对话、提示词或配置文件。Codex 原生 HTTP MCP 配置：

```toml
[mcp_servers.apishare_ops]
url = "https://your-gateway.example/mcp"
bearer_token_env_var = "APISHARE_MANAGEMENT_TOKEN"
```

传输为 Streamable HTTP、仅 JSON 响应，无 SSE/持久会话；先 `initialize`、`tools/list`，副作用先 prepare，再在另行获得用户授权后 execute。**prepare 不是独立人工批准**，准备与幂等记录仅进程内，不跨重启或副本持久化；旧 REST POST 仍直接执行，不具备 MCP 两阶段保障。**升级前若后台路径已为 `/mcp`，须先在旧版本中改名**；新版本将该路径保留给 MCP，不自动迁移已有配置。默认仍只有 `ops:read`，旧 token 不自动升级；新建管理员 token 需显式勾选 `upstreams:read/write`、`keys:read/write`（实际 scope 分别为 `upstreams:read`、`upstreams:write`、`keys:read`、`keys:write`）。推理 key 创建/轮换成功 execute 会向可信客户端交付 `new_key`，勿写公开报告或日志；list/get/prepare 不泄露既有 key。完整启动、中文管理流程、curl 协议示例、工具映射与限制见 **[Agent MCP 文档](docs/AGENT_MCP.md)**，尚未覆盖的 OAuth/账号池/代理/费率/站点/部署等见 **[管理员能力覆盖清单](docs/MCP_ADMIN_COVERAGE.md)**，不宣称后台100% MCP 化。

### Claude Code

```bash
export ANTHROPIC_BASE_URL="http://127.0.0.1:8080"
export ANTHROPIC_API_KEY="sk-your-apishare-key"
claude
```

### Codex CLI

```toml
model = "deepseek-v4-flash"
model_provider = "apishare"
web_search = "disabled"

[model_providers.apishare]
name = "API Share"
base_url = "https://your-gateway.example/v1"
env_key = "APISHARE_API_KEY"
wire_api = "responses"
requires_openai_auth = false
```

```bash
export APISHARE_API_KEY="sk-your-apishare-key"
codex
```

### OpenAI SDK

```python
from openai import OpenAI

client = OpenAI(
    api_key="sk-your-apishare-key",
    base_url="http://127.0.0.1:8080/v1",
)

response = client.chat.completions.create(
    model="gpt-4o",
    messages=[{"role": "user", "content": "Hello!"}],
    stream=True,
)
for chunk in response:
    print(chunk.choices[0].delta.content or "", end="")
```

Claude Code 结构化输出、Codex 配置说明、Gemini 与 cURL 示例、音频和 Realtime 接入见 **[客户端接入指南](docs/CLIENTS.md)**。

---

## ⚙️ 常用配置

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `PORT` | `8080` | 服务监听端口 |
| `API_DB` | `apishare.db` | SQLite 数据库路径 |
| `ADMIN_PATH` | `admin` | 空数据库首次启动时的默认后台路径 |
| `UPSTREAM_HEADER_TIMEOUT_SEC` | `180` | 等待上游响应头的超时（秒） |
| `UPSTREAM_IDLE_TIMEOUT_SEC` | `300` | 上游数据空闲超时（秒，0 为不限） |
| `UPSTREAM_NONSTREAM_DISCONNECT_TIMEOUT_SEC` | `1800` | 非流式客户端断开后继续等待上游完成的最长时间（秒，0 为关闭并恢复断开即取消） |

完整环境变量、代理池、动态请求头、模型映射与日志保留见 **[配置参考](docs/CONFIGURATION.md)**。

---

## 📚 文档

| 文档 | 内容 |
|---|---|
| [上游渠道与协议矩阵](docs/UPSTREAM_CHANNELS.md) | 入站 / 出站协议、路由优先级、Cline 与 OpenCode 渠道 |
| [内置 CLIProxyAPI](docs/CLIPROXY.md) | 订阅账号、持久化数据、SDK 版本与随发行版升级 |
| [Agent MCP 运维、管理与迁移](docs/AGENT_MCP.md) | 独立管理令牌、上游/key 管理中文流程、额度与凭据交付、两阶段/幂等边界、公开发现与 REST 兼容 |
| [MCP 管理员能力覆盖清单](docs/MCP_ADMIN_COVERAGE.md) | 按后台路由业务域核对已支持能力、仍需 REST 的功能与安全限制 |
| [客户端接入指南](docs/CLIENTS.md) | Codex、Claude Code、OpenAI SDK、Gemini、音频与 Realtime |
| [协议转换引擎](docs/PROTOCOL_CONVERSION.md) | 工具调用、推理内容、流式保活与已知边界 |
| [会话粘性、计费与配额](docs/BILLING.md) | Prompt Cache、价格同步、Usage 采集、日志清理 |
| [配置参考](docs/CONFIGURATION.md) | 环境变量、代理、请求头、模型映射 |
| [本地开发与测试](docs/DEVELOPMENT.md) | 目录结构、构建、Mock 上游、测试 |
| [全格式审计](docs/SUB2API_ALL_FORMATS_AUDIT.md) | 跨协议行为与 sub2api 问题对照 |
| [Responses 审计](docs/SUB2API_RESPONSES_AUDIT.md) | Responses / Codex 兼容性明细 |
| [计费审计](docs/SUB2API_BILLING_AUDIT.md) | Token 分类与计费口径 |

---

## 🛠️ 本地开发

```bash
# 启动两个 Mock 上游
go run ./cmd/mockupstream -addr :18081 -name mockA
go run ./cmd/mockupstream -addr :18082 -name mockB

# 运行测试
go test ./...

# Codex CLI 协议回路测试（需已安装 codex）
export APISHARE_CODEX_BINARY="codex"
go test ./cmd/apishare -run TestCodexCLIResponsesToolLoop -v -count=1
```

目录结构、前端资源与更多测试说明见 **[开发文档](docs/DEVELOPMENT.md)**。

---

## 🗺️ 路线图

- [x] OpenAI Chat / Responses、Anthropic Messages、Gemini 全协议覆盖
- [x] 会话粘性与 Prompt Cache 优化
- [x] LiteLLM 价格库每日同步
- [x] 独立代理池与动态请求头
- [x] 共享额度与模型专属配额
- [x] 音频与 Realtime（WebSocket / WebRTC）
- [ ] 分布式集群与 SQLite 异地备份

---

## 🤝 参与贡献

欢迎提交 Issue 与 Pull Request。

1. Fork 仓库并创建特性分支：`git checkout -b feature/amazing-feature`
2. 修改代码并通过测试：`go test ./...`
3. 提交：`git commit -m 'feat: add amazing feature'`
4. 推送并发起 Pull Request

---

## 📄 许可证

Copyright (C) 2026 API Share contributors.

本项目基于 [GNU General Public License v3.0 or later](LICENSE) 开源。

`internal/bunhttp` 移植自 [opencode2api](https://github.com/jasonxu114514/opencode2api)（GPL-3.0-or-later，Copyright (C) Jason Xu），修改说明见 [internal/bunhttp/NOTICE](internal/bunhttp/NOTICE)。`cmd/apishare/third_party/opencode` 中的 OpenCode 工具定义仍分别遵循其 MIT 许可。

前端内嵌的 Space Grotesk 与 Orbitron 字体遵循各自的 [SIL Open Font License](cmd/apishare/web/public/fonts/OFL.txt)。

感谢 [LiteLLM](https://github.com/BerriAI/litellm) 提供的模型价格规范，以及 [New API](https://github.com/QuantumNous/new-api)、[Sub2API](https://github.com/Wei-Shaw/sub2api) 在协议兼容设计上的探索。

内置 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) SDK 遵循 [MIT 许可](cmd/apishare/third_party/cliproxy/LICENSE)，后台上游的「账号池运行设置」提供许可原文，Docker 镜像同时携带该文件。

内置 Agent Purge 中性模板及改写方式源自 [ZiChuanLan/agent-purge](https://github.com/ZiChuanLan/agent-purge)，遵循 [MIT 许可](internal/agentpurge/LICENSE)。来源版本和改动见 [NOTICE](internal/agentpurge/NOTICE)；许可随程序内嵌并包含在 Docker 镜像中。

完整模板库还包括其默认拉取的 [some-magic](https://github.com/ZiChuanLan/some-magic) 全部 20 份模板。该快照未声明仓库许可，来源与许可状态单独记录在 [模板清单](internal/agentpurge/catalog.json)，不将 agent-purge 的 MIT 许可套用于这些文件。

<div align="center">
  <sub>Built with ❤️ by the API Share contributors.</sub>
</div>
