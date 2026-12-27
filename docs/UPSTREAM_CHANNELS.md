# 上游渠道与协议矩阵

本文档说明 API Share 支持哪些入站协议、如何配置上游渠道，以及 Cline 与 OpenCode 免费模型渠道的细节。

## 客户端接入矩阵（入站）

| 协议格式 | 接入端点 | 推荐认证请求头 | 典型适配客户端 |
|---|---|---|---|
| **OpenAI Chat Completions** | `POST /v1/chat/completions` | `Authorization: Bearer sk-xxx` | OpenAI SDK、Chatbox、LobeChat、NextChat |
| **OpenAI Responses** | `POST /v1/responses` | `Authorization: Bearer sk-xxx` | 新版 OpenAI SDK、OpenAI Codex CLI |
| **OpenAI Responses WebSocket** | `GET /v1/responses`（WebSocket Upgrade） | `Authorization: Bearer sk-xxx` | Codex 长连接、多轮增量续接；需原生 Responses WS 上游或 CLIProxyAPI 账号池 |
| **OpenAI Embeddings** | `POST /v1/embeddings` | `Authorization: Bearer sk-xxx` | 各类 RAG 知识库检索客户端 |
| **OpenAI Audio** | `POST /v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/audio/translations` | `Authorization: Bearer sk-xxx` | TTS、语音识别、音频翻译 |
| **OpenAI Realtime WebSocket** | `GET /v1/realtime?model={model}`（WebSocket Upgrade） | Bearer 或浏览器凭证子协议 | 双向实时音频、文本与工具事件 |
| **OpenAI Realtime WebRTC** | `POST /v1/realtime/calls`；兼容 `POST /v1/realtime?model={model}` | `Authorization: Bearer sk-xxx` | 浏览器 SDP 建连 |
| **Anthropic Messages** | `POST /v1/messages` | `x-api-key` 或 `Authorization` | Claude Code CLI、Anthropic SDK |
| **Google Gemini** | `POST /v1beta/models/{model}:generateContent`<br>`POST /v1beta/models/{model}:streamGenerateContent` | `x-goog-api-key`、`Authorization` 或 `?key=` | Gemini CLI、google-genai SDK |
| **模型目录 / 详情** | `GET /v1/models`<br>`GET /v1/models/{model}` | OpenAI Bearer 或 Claude `x-api-key` | OpenAI SDK、Claude 客户端 |

## 上游请求协议矩阵（出站）

| 后台选项 | 管理 API 参数 | 请求生成端点 | 典型适用上游 |
|---|---|---|---|
| **OpenAI Chat Completions** | `type: "openai"`<br>`openai_protocol: "chat"` | `/v1/chat/completions` | OpenAI 官方、xAI Grok、DeepSeek、GLM、通义千问、vLLM、Ollama |
| **OpenAI Responses** | `type: "openai"`<br>`openai_protocol: "responses"` | `/v1/responses` | OpenAI 官方 Responses 端点或支持 Responses 协议的兼容商 |
| **Cline** | `type: "cline"`<br>`openai_protocol: "chat"` | 固定 Chat Completions，支持账号令牌刷新及免费模型发现 | Cline 账号 / 官方 API |
| **CLIProxyAPI 账号池** | `type: "cliproxy"` | 跟随客户端原生模型协议 | 内置 SDK 管理的 OAuth 账号池；渠道代理不用于回环连接，核心出站代理在「订阅账号 → 核心设置」配置，见 [使用说明](CLIPROXY.md#出站代理) |
| **OpenCode 免费模型** | `type: "opencode-free"`<br>`openai_protocol: "auto" / "chat" / "responses" / "anthropic"` | 自动发现免费模型，按模型选择 Chat、Responses 或 Messages 端点 | OpenCode Zen 免费模型，匿名或自有 Zen Key |
| **Anthropic Messages** | `type: "anthropic"` | `/v1/messages` | Anthropic 官方 Claude 端点 |
| **Gemini generateContent** | `type: "gemini"` | `:generateContent`<br>`:streamGenerateContent` | Google AI Studio 官方端点 |

## 路由匹配优先级

会话绑定的上游仍然可用且有容量时，网关优先复用它，保护上游的 Prompt Cache。若健康上游临时满载，网关可将本次请求转给备用渠道，保留原绑定。

需要重新选路时，`pickUpstream` 先排除停用、权重为 0、冷却中、已满载或不支持目标模型的上游，然后按以下顺序选择。

1. **优先级**。优先选择 `priority` 最小的一层，0 最高。主力、备用和应急渠道可分别设为 0、1 和 2。
2. **格式与白名单**。同一优先级内，按原生格式 + 显式模型白名单、转换格式 + 显式模型白名单、原生格式 + 通配符、转换格式 + 通配符的顺序选择。结构化输出请求在同层转换渠道中优先选择支持目标 Schema 的渠道。
3. **自适应权重**。同层候选以 `weight` 为基础，按在途请求数、并发余量、连续失败次数和相对延迟调整权重，再加权随机选择。延迟取成功请求的指数加权移动平均值（EWMA），流式转发优先使用首个 token 耗时。超过 10 分钟没有更新的延迟样本不参与计算。

**冷却与恢复**。启用冷却时，网关会读取可重试响应中的 `Retry-After`。同批请求在冷却开始前已经发出，其失败在冷却期间返回时不会反复加倍退避时间。达到失败阈值的上游在冷却到期后进入半开状态，权重乘以 15%。重新选路时，若已有探测请求在途，优先使用其他可用渠道。没有替代渠道时仍可选择正在探测的上游，并发上限依旧生效。

## 单供应商多密钥

在上游的「连接与认证」中将「密钥配置」设为「多密钥 · 会话粘性」，可逐条或按每行一把批量添加密钥，并设置备注、启停状态。编辑已保存的密钥时留空保留原值，列表只返回脱敏信息。

- **并发上限**：供应商与每把密钥均可设置 `max_concurrency`，0 表示不限；两层同时约束在途推理，饱和密钥（包括粘性绑定）会被跳过，本地容量拒绝不触发冷却。
- **统一代理**：全部密钥使用供应商的统一代理。
- **单独配置**：每把密钥可选择自己的代理、跟随供应商默认代理，或使用系统环境连接；模型调用和所选密钥的模型探测使用同一代理。
- **粘性会话**。网关按 API Key 隔离会话，将供应商和密钥绑定保存到 SQLite，按会话 TTL 续期。健康密钥临时满载时可以借用其他密钥，保留原绑定。
- **首次分配**。有会话标识时，使用加权 Rendezvous 哈希选择密钥。候选集合和权重相同时，同一会话会选中同一把密钥。没有会话标识时，按权重随机选择。两种方式均考虑在途负载、并发余量、失败次数和近期延迟。
- **密钥冷却**：认证失败、限流、网络异常和可重试的服务端错误仅使当前密钥进入冷却。首次冷却 30 秒，连续失败指数延长，基础退避最多 10 分钟；上游 `Retry-After` 要求更长时按其要求等待。不会因单把密钥失败而冷却整个供应商。
- **失败切换**：在工作空间设置的重试次数内，优先尝试同供应商的其他可用密钥并重新绑定会话；全部不可用后按原有优先级选择其他供应商。已经向客户端输出的流式内容不会重放。上游的「恢复冷却」可一并恢复其密钥。

管理 API 使用 `api_keys: [{id, name, api_key, proxy_id, disabled}]` 和 `key_proxy_mode: "shared" | "individual"`。密钥的 `proxy_id: null` 表示继承默认代理，`0` 表示跟随系统环境。PATCH 时提交完整密钥列表，已有条目通过 `id` 保留留空的密钥；`api_keys: []` 回到单密钥并保留第一把密钥，也可同时传 `api_key` 替换。模型探测可通过 `probe_key_id` 指定密钥，支持尚未保存的编辑。CLIProxyAPI 继续使用独立账号池管理多账号。

## Cline 免费模型渠道

在「添加上游」选择 **Cline 免费模型**，保留默认地址 `https://api.cline.bot/api/v1`。选择代理后，点击 **登录 Cline 账号**，打开授权页并核对验证码，在浏览器登录自己的 Cline 账号；完成后网关自动将账号凭据填回当前编辑器，无需本地安装 CLI，也无需手动读取 Token。随后点击「获取模型」，勾选需要的模型并保存连接。支持粘贴单个账号 JSON（`{"refreshToken":"..."}` 或 `{"refresh_token":"..."}`）；可从已登录的 Cline 客户端凭据或 cline2api 导出账号中取得。需要代理时，在同一连接中选择代理，认证刷新、模型发现、正式转发和模型测试均使用该代理。

- **账号与 API Key 区别**：默认把凭据作为 RefreshToken，刷新后发送 `Authorization: Bearer workos:<accessToken>`。普通官方 API Key 需填成 `api-key:你的密钥`；已有短期访问令牌可填 `workos:你的访问令牌`，但短期令牌无法自动续期。Cline [官方免费模型说明](https://github.com/cline/cline/blob/main/docs/getting-started/free-models.mdx) 指出促销免费额度仅用于扩展和 CLI，普通 API Key 不享有该额度；本渠道账号协议参考 [cline2api](https://github.com/luawei1/cline2api)，实际可用性、免费额度和区域限制由 Cline 决定。
- **浏览器登录**：通过 WorkOS 设备授权和 Cline `/auth/register` 完成登录；由网关轮询授权，浏览器无需提供回调地址，服务器远程部署也可使用。授权状态仅当前管理员会话可读取，链接及凭据响应禁止缓存；可取消、重新发起登录，切换连接类型、地址、代理或手动修改凭据会停止等待，关闭编辑器也会取消。登录成功只填入当前编辑器，点击保存后才绑定到上游；登录凭据仍按下述规则保存在 SQLite。
- **手动授权与回填**：授权方式选择「手动授权并回填」，点击登录生成链接，可复制到其他浏览器打开。登录授权后，把完整的 `http://127.0.0.1:48801/auth?code=...` 回调地址或其中的授权码粘贴回来，点击「完成回填」。浏览器提示本地页面无法访问时，复制地址栏即可，不需要安装 CLI 或启动本地回调服务。网关通过官方 `/auth/token` 换取凭据，使用发起授权时选择的代理；授权码通常一次有效，失效后需重新授权。完整回调地址只在网关内解析，不会访问其中的网址。已取得的 RefreshToken 仍可直接填入账号凭据栏。
- **自动续期**：调用 `/auth/refresh`，在官方认证入口明确拒绝凭据时尝试 WorkOS 刷新；并发请求和复制的相同账号连接共享刷新锁。轮换后的 RefreshToken 和 AccessToken 保存在 SQLite 的 `cline_tokens` 表，服务重启及“获取模型”后不会丢失轮换结果；401 在输出正文前最多刷新重试一次。
- **模型发现**：账号模式读取 `/ai/cline/recommended-models` 的 `free` 数组，不使用写死的免费模型清单，沿用 5 分钟缓存。官方 API Key 模式读取 `/models` 的全部目录。获取模型代表凭据可刷新、目录可访问，具体模型能否调用需使用「测试模型」确认；模型白名单和别名映射沿用现有功能，可手动指定付费或订阅模型，但可能消耗账号额度。
- **客户端标识**：账号模式对齐参考项目的默认请求头，包括 `User-Agent: Cline/3.0.47`、`X-CLIENT-TYPE: cline-cli`、`X-CLIENT-VERSION`、`X-PLATFORM`、`X-CORE-VERSION`、`HTTP-Referer` 和 `X-Title`。宽泛透传不会覆盖这些标识，仍可用固定请求头显式修改；该兼容版本随程序内置，不自动跟随 npm。
- **请求与响应**：固定使用 Chat Completions，保留工具声明、工具历史和客户端参数，发送一致的 `session_id` / `X-Task-ID`。省略 `reasoning_effort: none`，将 `max_completion_tokens` 转为 `max_tokens`，低于 16 的正数输出预算提高到 16。JSON 和 SSE 中的 `{data: ...}` 完成响应会解包，跨格式请求继续由现有协议转换器处理。
- **会话隔离**：优先使用请求体 `session_id` / `metadata.session_id` / `conversation_id`，再取 `X-Task-ID` / `X-Session-Id` 或转换前的会话标识，缺失时取第一条用户消息指纹，并按网关 Key 和上游隔离。开头相同的独立会话请提供显式会话 ID。

参考实现：[认证与刷新](https://github.com/luawei1/cline2api/blob/main/auth.go)、[请求构造与响应处理](https://github.com/luawei1/cline2api/blob/main/proxy.go)、[动态免费模型目录](https://github.com/luawei1/cline2api/blob/main/models_sync.go)、[默认客户端请求头](https://github.com/luawei1/cline2api/blob/main/admin.go)。

## OpenCode 免费模型渠道

在「添加上游」选择 **OpenCode 免费模型**，保留默认地址 `https://opencode.ai/inference`，选择需要的代理后，点击「获取模型」，勾选模型并保存即可。无需安装 CLI，也无需选择 Zen / Go 套餐。API Key 可留空，网关默认使用匿名凭据 `public`；如需使用自己的 Zen Key，可以在同一连接中填写。编辑已有免费连接时留空保留凭据，填写 `public` 可切回匿名。已有免费连接的官方 `/zen`、`/zen/v1` 地址在请求时按新版 `/inference` 处理，无需批量修改配置；自定义网关地址保持不变。

- **免费目录**：从官方目录识别免费模型，只展示免费条目；填写实际 Key 后仍只提供免费模型。正式调用和模型测试都会先检查映射后的模型 ID，手动白名单和别名不会绕过免费限制。目录短暂不可用时沿用缓存，已有目录中的 `-free` 条目可由端点文档补充识别。
- **模型名称**：Zen 免费版的 ID 为 `space-bunny-free`；`space-bunny` 是 Go 目录中的另一个模型，不会自动视为免费。客户端可继续使用自己的名称，在模型映射中配置 `{"space-bunny":"space-bunny-free"}`。请以「获取模型」返回的最新目录为准。
- **协议与代理**：默认自动识别模型原生协议，也可手动指定 Chat、Responses 或 Messages；免费资格仍由官方目录检查。目录刷新、模型获取、正式请求和模型测试使用所选代理；模型列表访问成功不代表某个推理请求一定被上游放行。
- **TLS / HTTP 指纹**：仅对官方 `https://opencode.ai` 的免费模型流量生效。新的免费入口及旧官方免费地址使用 `/inference` 的 2.1.1 格式（版本头优先使用后台已检测的稳定版本，缺失时回退到 2.1.1）；保留的旧非匿名 `/zen` 请求仍使用 OpenCode 1.19.3 格式。免费请求通过 Bun 兼容传输发送：TLS ClientHello 对齐 Bun/BoringSSL（JA4 `t13d1713h1`，仅 ALPN `http/1.1`，X25519MLKEM768 优先，无 GREASE），HTTP/1.1 头部按 Bun fetch 的顺序、拼写和默认值写出。`Content-Length` 在公共头块中自动计算，v2 的 `Accept: */*` 由运行时补齐；声明 `gzip, deflate, br, zstd` 后由网关解压。官方 `/zen/go`、付费模型、目录与文档请求仍走普通传输。
- **新版请求细节**：官方 `/inference` 的 Chat / Responses 路径分别为 `/inference/openai/v1/chat/completions`、`/inference/openai/v1/responses`，Messages 为 `/inference/anthropic/v1/messages?beta=true`。自定义网关保留配置的路径。v2 Chat 未指定输出上限时补充 `max_completion_tokens: 32000`，客户端显式指定的上限与工具 `strict` 设置优先；官方 2.x 工具声明包含 `strict: false`，客户端工具的原有字段按原样保留。请求体按客户端顺序编码，不转义 `<`、`>`、`&`，并保留大整数精度；shell 工具描述随网关宿主平台选择 bash / powershell。
- **出站代理**：直连模式沿用部署的 `HTTP(S)_PROXY` / `NO_PROXY`；选择代理后，HTTP、HTTPS、SOCKS5 与 SOCKS5h 均支持用户名密码认证，TLS 指纹流量也经同一代理出口，不会绕过代理直连。
- **官方提示词**：免费请求注入对应 CLI 代际的基础提示词、模型 / 工作目录 / 平台 / UTC 日期环境信息及内置技能说明。Chat 合并 system / developer 指令后前置，Messages 在 system 前追加官方块，Responses 前置 instructions；保留调用方指令与缓存块，已有官方标记时不重复注入。付费请求不做此整形。
- **工具兼容**：每个客户端工具改为可逆的不透明名称（普通工具命名空间 + 原名称 SHA-256 的前 12 位十六进制摘要），保留参数定义、严格模式及附加字段，处理长度限制和碰撞后缀；原名称仅加前缀仍会暴露客户端工具特征。同步改写工具选择、旧版 `functions` / `function_call` 及历史调用。`/zen` 补齐 11 个官方 1.x 工具，`/inference` 补齐 13 个 2.x 工具，普通请求的空工具列表也会补齐。JSON / SSE 在转发或跨协议转换前还原客户端名称；官方工具名按本次请求实际声明的等价工具还原，例如 `shell` → `Bash`、`read` → `Read`，仅大小写或分隔符不同的名称只有在无歧义时才匹配。历史中未声明且没有等价工具的调用连同配对结果移除，相应失效工具选择也会清除。Chat 工具名分片尚未收齐时扣留参数，名称确定或收到结束边界后按顺序释放；事件边界 EOF 会释放已收到的数据，但仍报告流提前结束。工具参数和结果中的任意 JSON 内容不会被改写；未匹配的响应名称保持原样，网关不执行工具。客户端自定义工具不再触发自动切换到 `/zen`。
- **标题请求**：在注入提示词和工具集前，识别 OpenCode 的 1.x / 2.x 标题生成与标题更新提示，并适配 Chat / Responses / Messages 的提示和输入字段。仅无工具声明、最多三条消息且不含 assistant / tool / function 轮次或工具结果的已知标题请求跳过工具补齐，保留原提示和显式输出上限；普通 agent 流量仍照常整形。
- **传输重放安全**：复用连接在返回首字节前断开时，仅 GET / HEAD / OPTIONS / TRACE 等安全方法允许自动重试一次；POST、PATCH 等写请求不会因丢响应而自动重放，即使调用方附带幂等键也不例外，避免上游已受理后被重复提交或扣费。
- **会话与限流**：复用 OpenCode 客户端头、官方降序格式会话标识和会话持久化；保持对话亲和性。优先读取 OpenCode 会话头、Codex 的 `session_id` / `conversation_id` 头与请求体，以及 Claude Code `metadata.user_id` 中的 `_session_<uuid>`；客户端自带的合法官方会话原样保留。网关自行生成的会话和路由亲和都按 API Key 与对话起点隔离，开头相同的不同用户不会共享会话、上游 Key 或代理出口。`/zen` 的 `x-opencode-request` 使用按用户轮次固定的 `msg_` + 12 位 hex + 14 位 Base62，`/inference` 不发送该头；旧 `/zen` 持久化的不合法会话标识会在读取时原子修复。匿名请求按代理出口共享 429 冷却；相同实际 Key 在同一服务和套餐下共享冷却。遵守上游 `Retry-After`，诊断不更新生产冷却。
- **项目标识**：未提供 `x-opencode-project` 的请求在设置出站请求头时生成随机 40 位小写 hex，不再共享固定默认项目；同一出站请求经过普通请求头透传或克隆重试时保留已生成的标识，管理员显式覆盖仍优先。显式命名项目仍稳定映射，合法 40 位项目标识原样保留；旧 `/zen` 显式传入的 `global` 仍兼容。
- **出口封禁**：上游 403 明确提示 IP 滥用或当前网络不可用时，同一配置代理出口的官方免费模型连接共享至少 15 分钟冷却，较长的 `Retry-After` 优先。调度沿用现有其他可用连接或渠道的故障转移规则；全部不可用时返回带 `Retry-After` 的 503 和出口封禁说明。其他出口、Go、付费模型与自建网关不受此冷却影响，后台「恢复」可清除出口冷却，模型测试不写入该状态。免费请求不再因 `FreeTierError` 在 Zen / inference 之间重复发送；普通请求校验错误、400 / 413 / 422 等仍保留上游状态和详情。
- **会话时间戳**：除官方降序编码外，还检查 ID 中截断的 36 位毫秒时间戳是否处于近期窗口；过旧或明显来自未来的客户端 ID 会映射到新 ID，数据库中的旧会话以原子方式修复。正常会话保持持久化和按 API Key 隔离，避免把错误时间戳引起的 429 当成真实免费额度耗尽。
- **升级提示**：免费流量改为 HTTP/1.1 后连接数会高于旧版；升级后网关会重新计算一次会话标识，进行中的对话可能切换上游 Key 或代理，上游 Prompt Cache 需要重新建立。
- **错误详情**：`403 FreeTierError` 表示上游拒绝当前免费请求，仍受其客户端校验、账号与区域策略影响。正式转发保留脱敏后的上游错误详情，并显示实际模型和请求路径；没有其他可用渠道时也不会只剩一个没有原因的 `403`。
- **旧配置兼容**：已有 `type: "opencode"` 的 Zen / Go 连接保留原套餐、Key 和模型；仅匿名 `public` Zen 连接的官方 `/zen`、`/zen/v1` 地址在请求时使用新版免费入口，非匿名旧连接仍保留原路由。编辑器显示为「OpenCode · 旧配置」。新建入口使用 `opencode-free`；旧连接可改选「OpenCode 免费模型」，重新获取免费模型并保存。切换时默认使用匿名凭据，若需要自己的 Zen Key，请显式填写；Go 地址不能用于新的免费渠道。

- **增量核对（2026-10-29）**：在上述 10 月 25 日资产基线上核对上游至 [`58f5667`](https://github.com/jasonxu114514/opencode2api/commit/58f56676ba1438adb30604b889bf36db2a1542a1)。根据 [`54fe16e`](https://github.com/jasonxu114514/opencode2api/commit/54fe16ebb759b0b314610354c93297660b24c448)，统一官方免费入口至 v2 并移除跨入口重试；本地另修复 Chat 工具名称分片提前命中及无参数结束时的名称丢失。对应 [`5371ada`](https://github.com/jasonxu114514/opencode2api/commit/5371ada2ebe3322378423b583d0c3703e40bf8b6) 的推理空白保留，本地已有正确实现，补充 JSON / SSE 跨协议回归测试。模型测试已有独立会话并且不修改生产亲和、计费或冷却。该次对齐未替换提示词/工具资产和 Bun 传输基线；工具名摘要隐藏在 10 月 31 日补齐，工具别名、历史清洗和随机项目标识在 11 月 19 日补齐；进程盐会话及根据网络写超时猜测 413 的行为未引入。

- **工具名指纹修复（2026-10-31）**：补齐上游 [`4a4db10` / #161](https://github.com/jasonxu114514/opencode2api/commit/4a4db10387ac6272c1e1ce754400870eed9c29f8)。旧的 `clint_ReportFindings` / `clint_ScheduleWakeup` 仍能被上游识别为外部客户端工具组合，而后台文本测试不携带这组工具，所以测试成功不等于真实工具请求可用。现将所有客户端工具统一映射为不透明摘要，并同步处理工具选择、历史调用、旧版函数及 JSON / SSE 名称还原；工具参数和结果中的任意 JSON 内容保持原样。回归测试覆盖同一 Key、官方端点及本地 SOCKS/TLS 链路上的纯文本测试和 Chat / Responses / Messages 工具请求。

- **兼容性增量核对（2026-11-19）**：针对上游 [`v1.5.0 / e2b2a7c`](https://github.com/jasonxu114514/opencode2api/commit/e2b2a7c28114d08a28cc5250ae7d4c0a2b16f470) 移植五项修复：[#182](https://github.com/jasonxu114514/opencode2api/pull/182) 的普通工具命名空间、[#166](https://github.com/jasonxu114514/opencode2api/pull/166) 的官方工具别名还原 / 历史清洗 / 参数分片扣留、bunhttp 安全重放、整形前标题分类以及无名请求随机项目标识。保留本地更保守的 POST 重放限制、精确 JSON 数字与 SSE 边界处理，不盲目去掉未知名称的前缀。此增量未替换提示词/工具资产，也未引入上游管理、OAuth、WARP 等其他功能。

免费模型、额度和访问策略由 OpenCode 决定。内置工具定义与 MIT 许可见 `cmd/apishare/third_party/opencode/`；Bun 兼容传输的 GPL-3.0-or-later 来源与修改说明见 `internal/bunhttp/NOTICE`。提示词/工具资产兼容层基线为 opencode2api 截至 2026-10-25 的 `b8b1454`，当时新增 [官方提示词](https://github.com/jasonxu114514/opencode2api/commit/97cdb297135cd216ad4c7cace3881bda4ead0b4a)、[完整工具及名称还原](https://github.com/jasonxu114514/opencode2api/commit/fd4c1c6d40a4cc5fe5f9bd376e09be344e2bfbc0)、[会话时间戳窗口](https://github.com/jasonxu114514/opencode2api/commit/953310117d6172a0f4c47739cdebb1f1551ba3ac)。此前同步的变化包括 [2.1.1 路由](https://github.com/jasonxu114514/opencode2api/commit/f9ef5693ab58d4c2c03f63329399732f8b0e9007)、[Chat 请求体](https://github.com/jasonxu114514/opencode2api/commit/5c5100c47076f675712b50d36fd5aa27833d3216)、[HTTP 头顺序](https://github.com/jasonxu114514/opencode2api/commit/4e2edbf1e678ab6e770c056a9bf5c4b028fac5d3) 和 [出口封禁及重试](https://github.com/jasonxu114514/opencode2api/commit/0bb23c7a7f0b7cbe08c475e7148c56bc477abcf9)。另见 [OpenCode 官方模型目录](https://opencode.ai/v2/docs/console/models/) 与 [会话编码修复](https://github.com/jasonxu114514/opencode2api/pull/70)。
