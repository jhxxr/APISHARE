# Agent MCP 运维、管理员接入与 REST 迁移

APISHARE 将可信运维助手的首选入口设为固定 `/mcp`：Streamable HTTP、JSON-RPC、仅 JSON 响应。旧 `/api/agent/v1` 保留兼容，推理 `/v1`、`/v1beta` 和后台配置 API 不变。本期覆盖 MCP 运维、上游 CRUD/真实模型获取、推理 API Key CRUD/轮换/模型专属额度，以及公开发现；不是所有后台管理100%覆盖。未实现的业务域见 [管理员覆盖清单](MCP_ADMIN_COVERAGE.md)，也不表示实现完整 Agent 白皮书、CMS、A2A、WebMCP 或 RFC9421 消息签名。

## 1. 启动与身份分离

与现有网关共用同一进程和端口，没有额外 MCP 服务或启动开关：

```bash
go build -o apishare ./cmd/apishare
PORT=8080 API_DB=apishare.db ./apishare
```

Windows PowerShell：

```powershell
go build -o apishare.exe ./cmd/apishare
$env:PORT = "8080"; $env:API_DB = "apishare.db"; .\apishare.exe
```

首次访问 `http://127.0.0.1:8080/` 完成管理员初始化，在后台「Agent 管理」创建独立 `apim-` 管理令牌。明文只显示一次，服务器保存哈希；页面不把 token 放入持久存储、提示词或客户端配置。只给可信客户端最小权限：

| Scope | 能力 |
|---|---|
| `ops:read`（必选） | 健康、概览、上游只读元数据 |
| `logs:read` | 脱敏调用日志与 trace 元数据 |
| `probe:run` | 探测、模型测试的 prepare/execute |
| `upstream:recover` | 冷却重置的 prepare/execute |
| `upstreams:read` | 脱敏上游管理配置 list/get |
| `upstreams:write`（危险，显式授权） | 上游创建/修改/删除/复制和真实模型列表获取的 prepare/execute |
| `keys:read` | 推理 API Key 元数据、模型绑定、额度与用量 list/get |
| `keys:write`（危险，显式授权） | 推理 API Key 创建/修改/删除/轮换、模型独立额度的 prepare/execute |

后台管理员会话、普通推理 API Key、独立管理 token 互不替代。MCP 每次 POST 认证，每次 tools/call 检查 scope；停用/删除后不能凭旧 prepare 继续执行。默认仍只有 `ops:read`，所有可选权限均不预选，旧 token 不自动升级。新管理 token 的写权限需要管理员显式勾选并二次确认危险授权；读写 scope 分离，写 scope 不自动包含相应读 scope。MCP 仅可修改已白名单化的上游/key 配置，不能部署程序、运行 shell、充当任意 HTTP 代理或读取原始请求/响应正文。

## 2. 安全客户端配置

由操作者确认部署 origin，优先 HTTPS。只向确认的 origin 发送凭证，不从 Host、日志、模型输出或不可信标签接受新地址。固定路径为 `/mcp`，不随后台路径改名。

下面是 **Codex 原生 HTTP MCP** 的 `config.toml` 配置，仅包含环境变量名，不包含实际 token：

```toml
[mcp_servers.apishare_ops]
url = "http://127.0.0.1:8080/mcp"
bearer_token_env_var = "APISHARE_MANAGEMENT_TOKEN"
```

启动客户端前由本机秘密管理器或安全环境注入 `APISHARE_MANAGEMENT_TOKEN`。不要把实际 token 粘到聊天或配置文件。Bash 交互示例（不要打开 `set -x`）：

```bash
read -rsp 'Management token (local only): ' APISHARE_MANAGEMENT_TOKEN; printf '\n'
export APISHARE_MANAGEMENT_TOKEN
codex
unset APISHARE_MANAGEMENT_TOKEN
```

其他客户端使用其原生环境变量/秘密存储功能；不要假定所有 JSON `headers` 配置都能展开 `${...}`。后台提供可复制的同源客户端配置和不含密钥的中文 runbook；只有「复制管理密钥」会复制实际一次性明文。离开页面会清除页面内存，不会清除系统剪贴板。

## 3. 原生协议调用示例

以下使用 Bash/curl，不是 SSE。令牌已安全注入环境；示例中的 HTTP 只用于本机开发，生产改为确认过的 HTTPS origin。

```bash
export APISHARE_ORIGIN='http://127.0.0.1:8080'
# 同一组请求头用于每个 POST；服务端选择 JSON 响应。
mcp_call() {
  curl --silent --show-error "$APISHARE_ORIGIN/mcp" \
    -H "Authorization: Bearer $APISHARE_MANAGEMENT_TOKEN" \
    -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' \
    -H 'MCP-Protocol-Version: 2025-06-18' \
    --data-binary "$1"
}
mcp_call '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"local-ops","version":"1.0"}}}'
mcp_call '{"jsonrpc":"2.0","method":"notifications/initialized"}'
mcp_call '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}'
mcp_call '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ops_health","arguments":{}}}'
mcp_call '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ops_upstreams_list","arguments":{"page":1,"size":20}}}'
```

支持版本 `2025-06-18`、`2025-03-26`，客户端以 initialize 返回值为准发送后续 `MCP-Protocol-Version`。无 `Mcp-Session-Id`，每 POST 独立认证；通知返回 HTTP202。请求需要同时接受 `application/json` 和 `text/event-stream`，但本实现只返回 JSON；GET `/mcp` 返回405，不建立 SSE、会话、订阅或重放通道。不支持批量 JSON-RPC、任意方法或 MCP resources。

服务拒绝不匹配的 Origin；反向代理需正确保留 Host、终止 TLS 并检查外部协议与 Origin，不要通过宽松 CORS 绕过保护。无浏览器 Origin 的本机可信客户端仍必须携带 Bearer。不要把 token 放 query 或 `x-api-key`。

### 真实工具契约

以认证 `tools/list` 的 inputSchema 为准：拒绝未知字段、重复 JSON 属性、错误类型和越界值；null 仅在 schema 明确允许时接受（如上游凭据条目的 proxy_id 继承），不能用于绕过必填。POST JSON-RPC body 上限256KiB；各 schema 还有独立集合/字符串上限，不等于无限请求体。

| 工具 | arguments |
|---|---|
| `ops_health`、`ops_overview` | `{}` |
| `ops_upstreams_list` | 可选 `page`（1..1000，默认1）、`size`（1..100，默认50） |
| `ops_logs_list` | 分页 + 可选 `start/end` RFC3339、`upstream_id` 正 int64、`model` 精确匹配、`status`=`success/failed` |
| `ops_trace_get` | 上述筛选 + 必填 `trace_id`（1..128 ASCII 受限标识符） |
| `ops_probe_prepare` | 必填 `upstream_id`、`model`；可选 `max_tokens`（1..1024，默认64），无 message |
| `ops_model_test_prepare` | 同上，可选 `message`（最多2048字节；空白使用 `Reply with OK.`） |
| `ops_cooldown_reset_prepare` | 仅必填 `upstream_id` |
| 所有对应的 `*_execute`（含管理员工具） | 仅必填 `preparation_id`、`idempotency_key` |

日志时间窗默认最近24小时，最多7天，start 不早于现在30天前，end 不晚于现在。日志只含脱敏元数据，error_summary 是受控摘要，不提供用户正文、原始错误、身份或凭据。`ops_health` 只测进程与数据库；没有冷却、统计为零或空 models 都不证明上游健康。

## 4. 两阶段操作与不确定结果

**prepare 不是独立人工批准。** 同一个具有相应 scope 的管理身份可以 prepare 和 execute；服务没有独立审批人、人工签名或第二把批准密钥。客户端/操作者必须在 execute 前另行获取用户明确授权。prepare 只是保存规范化意图，不发模型请求/模型列表获取、不重置冷却、不写业务配置，也不生成新 key。

以用户已指定的上游和模型为例（`1`、`mock-model` 只适用于已配置该上游的本机环境）：

```bash
mcp_call '{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ops_probe_prepare","arguments":{"upstream_id":1,"model":"mock-model","max_tokens":64}}}'
```

成功 `result.structuredContent` 包含：

- `ok`、`preparation_id`、`parameters_hash`、`expires_at`；
- `summary`（action、upstream_id、side_effect、human_approval=false；模型请求另含 model、max_tokens、message_bytes）；
- `execution_tool`、安全 notice。

摘要不回显自定义 message；客户端应在本地核对自己提交的参数与哈希。准备绑定管理身份、动作、规范化参数及上游配置状态，5分钟有效。用户核对摘要、费用风险并明确授权后，使用原样 preparation_id 和稳定随机幂等键：

```bash
# 把占位符替换为刚返回的 preparation_id；生成后妥善保留此键，不用于新的操作。
# idempotency_key 长16..128，字母数字开头，允许字母数字及 . _ : -。
mcp_call '{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ops_probe_execute","arguments":{"preparation_id":"<PREPARATION_ID_FROM_RESULT>","idempotency_key":"local-probe-2026-0001"}}}'
```

execute 不接收新参数。配置变化、身份不符或过期不能绕过。相同 preparation + key 仅执行一次，终态在当前进程最多保留24小时供重放；并发重试可能返回 `execution_in_progress`，换 key 返回冲突。失败也消耗 preparation，包括执行阶段忙碌/限流的终态；不能盲目重新 prepare 自动重试。

**准备与幂等状态仅在进程内，重启或切换副本后丢失，不是持久 exactly-once。** 全局最多2048条、每 actor 最多64条记录，包括仍保留24小时的已完成终态，不只是同时运行的任务数。容量满返回 `preparation_capacity`，应等待清理/过期，不通过重启绕过。 请求超时或连接断开时，只用原组合重放/查询；若实例重启或记录不可用，先核实上游请求、费用与运行状态，不能通过新 key/新 prepare 强行“续执行”。

probe/model-test execute 是可能计费的真实非流式请求，单次上下文超时30秒，固定 stream=false，只对一个已启用且配置该模型的上游调用，不故障转移、不自动重试失败；底层协议可能自行握手/认证重试。测试不写正常计费台账或调用统计、不改正常调度冷却，但上游扣费可能发生，token 上限不保证最终账单。每进程同时最多2个测试，固定一分钟窗口全体 token 最多12次、每 token 最多6次；冷却重置分别为10次/3次；认证层限流可更早拒绝。这不是多副本共享预算。

冷却重置只清除当前进程内适用的上游/凭据池/限流缓存冷却，不修改配置、不启用上游、不证明健康。先确认故障已排除，再由用户授权执行。应用操作审计不含正文/凭据，没有独立持久审计表，留存依赖部署日志收集。

MCP 模型 execute 成功的 `structuredContent` 为 `ok/upstream_id/model/status/latency_ms/stream/max_tokens/input_tokens/output_tokens`，未知 tokens 为 null；**没有 REST 的 error_summary 字段**。模型请求失败为 `isError=true`，`structuredContent` 包含 `ok=false/code/remediation_hint/upstream_id/status`；前置校验/限流等失败可能仅含 `ok/code/remediation_hint`。不要依赖 REST 的固定完整结果结构。这些模型测试结果不包含原始上游错误、回复或 thinking。**不要据此声称所有 MCP 结果都不含凭据：推理 key 创建/轮换的成功 execute 必须交付 `new_key`，见下节。**

### 错误处理

HTTP200 不等于业务成功：检查 JSON-RPC `error`，再检查 `result.isError`、`structuredContent`/文本 content。工具错误返回受控 `code`、`remediation_hint`。401/权限不足时停止；429 遵守 Retry-After；`invalid_arguments` 按 schema 修正；`configuration_changed` 先检查配置；`execution_in_progress` 只能用原组合稍后重试。超时/失败可能已经产生费用，不自动重建操作。

## 4A. 管理员工具：授权、契约与凭据交付

先用已登录后台创建**新**管理 token，显式勾选需要的四个管理 scope；创建表单不会预选它们，选中写权限后还需确认危险操作。旧 token 不升级。`upstreams:write`/`keys:write` 不自动包含读 scope，下面完整流程应同时勾选对应读权限。不能用管理 token 创建/提权管理 token 本身，该入口只接受管理员会话。

### 实际工具与字段

下列是实现中的输入，不是未来计划；完整校验、边界与当前可见工具仍以认证 `tools/list` 为准。所有 `*_execute` **仅**接收 `preparation_id`、`idempotency_key`，不重复提交业务字段。

| 工具 | scope | prepare/read 的 arguments |
|---|---|---|
| `admin_upstreams_list` / `admin_upstreams_get` | `upstreams:read` | list：可选 page/size，范围与 ops 上游分页一致；get：必填 `upstream_id` |
| `admin_upstreams_create_prepare` | `upstreams:write` | 必填 `name`、`type`；普通 HTTP 上游另需有效 `base_url`、`api_key`。下述可选上游字段 |
| `admin_upstreams_update_prepare` | `upstreams:write` | 必填 `upstream_id`，只改显式提交的字段；空 `api_key` 保留旧值 |
| `admin_upstreams_delete_prepare` | `upstreams:write` | 必填 `upstream_id` |
| `admin_upstreams_duplicate_prepare` | `upstreams:write` | 必填 `upstream_id`，可选 `name`；普通上游凭据服务端复制，不返回明文 |
| `admin_upstreams_models_prepare` | `upstreams:write` | **仅**必填 `upstream_id`，使用已保存地址/凭据获取真实模型列表 |
| `admin_keys_list` / `admin_keys_get` | `keys:read` | list：page=1..1000000（默认1），size=1..100（默认50）；get：必填 `key_id` |
| `admin_keys_create_prepare` | `keys:write` | 必填 `name`；可选 `note`、`enabled`、`models`、`quota_usd`、`qps`、`concurrency`、`rpm`、`tpm`、`model_quotas` |
| `admin_keys_update_prepare` | `keys:write` | 必填 `key_id` 及至少一个变更字段，其余同 create |
| `admin_keys_delete_prepare` / `admin_keys_rotate_prepare` | `keys:write` | **仅**必填 `key_id` |
| `admin_keys_model_quota_set_prepare` | `keys:write` | 必填 `key_id`、`model`、`quota_usd` |
| `admin_keys_model_quota_remove_prepare` | `keys:write` | 必填 `key_id`、`model` |

上表每个 `*_prepare` 均有同名 `*_execute`。

上游类型为 `openai/anthropic/gemini/cline/opencode/opencode-free/cliproxy`；可选白名单配置含 `base_url/api_key/api_keys/key_proxy_mode/priority/weight/models/model_map/header_overrides/enabled/proxy_id/pool_proxy_id/openai_protocol/opencode_tier/structured_output/cooldown_disabled/cooldown_threshold/cooldown_seconds/cooldown_max_seconds/max_concurrency`，各类型还会做领域校验，不能将某类型可用字段任意套给其他类型：

- 上游的 `models` 是逗号分隔字符串；**推理 key 的 `models` 则是字符串数组**，不要混用。
- `api_keys` 最多256条，条目闭合字段为 `id/name/api_key/proxy_id/disabled/max_concurrency`；其中 `proxy_id` 可为 null（继承），其余按 schema 校验。
- `model_map` 最多256条，格式 `[{"model":"client-model","upstream_model":"provider-model"}]`。
- `header_overrides` 最多64条，格式 `[{"name":"X-Example","value":"..."}]` 或 `[{"name":"X-Example","copy":true}]`；`value` 与 `copy` 二选一。它和 model_map 都**整集合替换**，不是任意 JSON 或请求代理透传。
- CLIProxy create/duplicate 要求托管池存储已初始化；连接及凭据由服务生成，不接受用户自带连接字段。duplicate 创建独立**空**账号池，不克隆账号文件。update 可改路由元数据，但拒绝 `type/base_url/api_key/api_keys/key_proxy_mode/header_overrides/proxy_id/pool_proxy_id`，仍需专用账号池管理。delete 检查未完成任务/迁移，停止并删除托管池；不是仅删一个展示行。
- 模型列表 execute 在 revision 校验后冻结已保存的配置、凭据和客户端快照，再解锁发起真实模型目录请求（15秒边界，最多1000条输出，返回 `models/count/omitted/configuration_unchanged`）；网络期间不持配置锁、不会阻塞其他上游配置变更，因此结果代表冻结时的快照，不是当前配置始终未变的证明。它不是 completion 请求，不改模型绑定，也不是推理健康证明。

推理 key create 默认 `enabled=true`、`qps=3`、`concurrency=5`、空 models（不允许任何模型）。`*` 是字面型号，不是通配符。`quota_usd/qps` 为非负数，`concurrency>=1`；`rpm/tpm` 是非负整数。`model_quotas` 为 `[{"model":"model-a","quota_usd":5}]`，替换预算配置而不是用量。get 返回 `{ok,key:元数据}`，list 返回 `{ok,items,page,size,total}`；execute 返回 `{ok,action,key_id,new_key?}`。上游 get 返回 `{ok,upstream:脱敏配置}`，创建/更新/复制成功 execute 带 `upstream_id` 和安全配置；不要把旧 REST 的完整结构套进 MCP。

### 秘密输入与必要交付的区别

**list/get/prepare 不泄露既有上游凭据或推理 key。创建/轮换推理 key 的成功 execute 会返回 `new_key`，这是明确授权管理能力所需的凭据交付，不可宣称任何 MCP 结果永不含 key。**

- 只让可信客户端接收并直接存入秘密存储/受限交付通道，不把 `new_key` 写入公开报告、聊天、请求/响应转储、遥测或日志；关闭自动记录敏感 MCP 结果。管理 token 同样不得出现在配置/提示词。
- 上游 `api_key` 只能由可信客户端秘密输入，并只发送到用户确认的同源 MCP endpoint；不要在请求、plan、结果日志或摘要回显它。base_url 也必须由用户确认，禁止借新建上游变成任意 URL 探测工具。
- 同一 preparation + idempotency key 的重试返回**同一个** `new_key`，不会再次创建/轮换；终态会释放含敏感输入的 Params，但同一 `new_key` 结果在当前进程保留至多24小时供重新认证、仍有权限的同身份重放，重启即失去重放。超时后不能换 key 重新生成。轮换会使旧 key 失效，并撤销相关查看/用户会话；修改启用状态和删除也有相应撤销影响。
- 管理 prepare 的公开 `parameters_hash` 是 **action + 脱敏 summary 的哈希**；完整秘密参数和目标 revision 另行绑定在进程内，公开 hash 不是秘密输入的离线证明，不能从中推导凭据。
- 管理员 prepare 额外使用固定一分钟窗口全体12次、每 actor 6次的速率预算，**失败 Plan 也计数**，限流结果含 `retry_after_seconds=60`；与旧 ops **共享**2048总/64actor准备及终态容量。5分钟、24小时、进程内不持久与不确定结果处理遵循上节，不可规避。

管理员操作审计仅记录白名单 `action/actor/code`，不记录 raw params/result，不把上游 api_key 或 new_key 加入审计。仍需在客户端关闭敏感请求/结果转储；服务端脱敏不保证第三方客户端不留存。

### 中文流程：上游 → 实际模型 → 推理 key → 独立额度 → 停用/删除

下面 arguments 展示可直接按 schema 组织的非秘密部分；地址、模型和 ID 必须替换为用户确认的真实值。示例 ID `101`/`202` **不表示已经存在的记录**。不要整段无人确认自动执行。每一步 `prepare` 后检查 `isError`、`summary`、`parameters_hash`、`expires_at`、`execution_tool`，向用户展示脱敏摘要和风险、另行确认，然后只用该次返回的 preparation_id 与**该操作独立生成并保留**的稳定幂等键调用对应 execute。

1. **授权新 token**：登录后台「Agent 管理」，默认 `ops:read` 外勾选 `upstreams:read`、`upstreams:write`、`keys:read`、`keys:write`，确认危险权限。安全注入本机环境变量，完成 initialize/initialized/tools/list。此 token 不是用于 `/v1` 的推理 key。
2. **创建上游**：调用 `admin_upstreams_create_prepare`，arguments 为 `{"name":"用户确认的上游","type":"openai","base_url":"https://provider.example/v1","models":""}`，并由可信客户端在本地安全加入 `api_key` 秘密字段。此 `.example` 地址仅占位，不应真的访问。确认摘要后调用 `admin_upstreams_create_execute`，仅传 `{"preparation_id":"原样返回值","idempotency_key":"客户端生成的稳定随机键"}`。成功后保存实际 `upstream_id`（后文假设为101），不回显上游 key。
3. **获取真实模型**：`admin_upstreams_models_prepare` 的 arguments 为 `{"upstream_id":101}`。确认这是向已保存上游发送目录请求后，再 models_execute。读取实际返回 models，让用户选择 `model-a`、`model-b`（此处只是占位）；不能从空列表推断可用，也不能把它当完成一次推理探测。
4. **绑定上游模型**：`admin_upstreams_update_prepare` 传 `{"upstream_id":101,"models":"model-a,model-b"}`，确认后 update_execute。获取 models 不会自动完成此步。
5. **创建推理 key 和共享额度**：`admin_keys_create_prepare` 传 `{"name":"用户应用","models":["model-a","model-b"],"quota_usd":20}`，确认后 create_execute。只由可信客户端安全保存 `new_key` 与 `key_id`（后文假设为202）。20 USD 是共享池，不是每模型各20；空 models 拒绝全部模型。
6. **一个模型独立额度**：`admin_keys_model_quota_set_prepare` 传 `{"key_id":202,"model":"model-a","quota_usd":5}`，确认后 model_quota_set_execute。model-a 走独立5 USD，model-b 等无独立配置的已绑定模型走共享20 USD；**独立额度不再扣共享池**，不是共享额度上再叠加一层限额。独立额度不授予模型访问权，必须先绑定模型。所有额度 `0` 表示**无限**，不是禁用；usage 由服务端计费维护，不可写入或清零。
7. **查看 key**：`admin_keys_get` 传 `{"key_id":202}`，核对 `models/quota_usd/shared_used_usd/model_quotas/used_usd/enabled`，没有既有 key 明文。若移除独立配置，`admin_keys_model_quota_remove_prepare` 传 `{"key_id":202,"model":"model-a"}` 并确认 execute：**未来调用恢复共享，不清历史用量**，也不追溯改写消费。重新添加独立额度仍应核实历史用量，不能当清账手段。
8. **停用/删除**：先 `admin_keys_update_prepare` 传 `{"key_id":202,"enabled":false}`，确认后 update_execute；需要不可撤销删除时，重新确认并用 `admin_keys_delete_prepare` 传 `{"key_id":202}`，再 delete_execute。轮换则单独走 rotate prepare/execute，只接收 key_id，旧 key 失效、新 key 安全交付。每步都不能复用另一操作的幂等键。

详细未覆盖域及 REST 对照见 [MCP 管理员能力覆盖清单](MCP_ADMIN_COVERAGE.md)，不要通过通用 HTTP 工具绕过当前边界。

## 5. REST → MCP 对照与兼容

下表 REST 路径相对于 `/api/agent/v1`：

| 旧 REST | MCP |
|---|---|
| `GET /prompt`、`?format=text` | 中文 runbook（保留受认证 REST 入口）；initialize instructions + tools/list 提供协议/工具能力 |
| `GET /health` | `ops_health` |
| `GET /overview` | `ops_overview` |
| `GET /upstreams` | `ops_upstreams_list` |
| `GET /logs` | `ops_logs_list` |
| `GET /traces/:trace_id` | `ops_trace_get`，trace_id 移到 arguments |
| `POST /upstreams/:id/probe` | `ops_probe_prepare` + `ops_probe_execute`，id 移到 upstream_id |
| `POST /upstreams/:id/model-test` | `ops_model_test_prepare` + `ops_model_test_execute` |
| `POST /upstreams/:id/cooldown:reset` | `ops_cooldown_reset_prepare` + `ops_cooldown_reset_execute` |

旧 REST POST 仍然单阶段直接执行，没有 MCP 准备绑定与幂等保障；迁移后不要继续调用旧 POST 绕过两阶段。REST `max_tokens=0` 按默认64，MCP 只接受1..1024。MCP ops_probe 不接受 message，ops_model_test 才接受 message；这两个运维测试工具不支持客户端自定义 URL、Key、代理、stream 或头。此限制不否认已显式授权的 admin_upstreams_create/update 可按其闭合 schema 保存 base_url/api_key/proxy_id/header_overrides。普通推理 API 与后台配置 API 不受迁移影响。

旧提示词 JSON 保留 `version=v1`、`api_base_path`、`scopes`、`prompt`，增加 `mcp_endpoint=/mcp`、`transport=streamable-http`、`response_format=json`。管理员复制入口是动态 `<admin_path>/api/agent-prompt`（默认 `/admin/api/agent-prompt`），必须用管理员会话，管理 token 不能替代；管理员看到的可授予 scope 列表由 `agentKeyScopeOrder` 生成，不代表某 token 有全部权限；管理 token 提示词返回的 scopes 仍是自身实际权限。

### 升级前检查后台路径

`mcp` 现在是系统保留路径，后台路径校验在去除首尾空白/斜杠后不区分大小写拒绝 `mcp`，避免与固定 `/mcp` 冲突。**如果旧实例的后台已使用 `/mcp`（含大小写变体），请在升级前用旧版本的部署管理页面改为其他路径，再升级。** 若仅通过 `ADMIN_PATH` 配置且数据库没有已保存路径，请提前调整该环境变量；已有数据库保存的路径不会被环境变量覆盖。

不自动重命名或迁移已有数据库配置。启动时同样会校验已保存路径，因此遗留 `/mcp` 会报路径保留错误，而不是继续提供一个冲突或不可用的后台入口。未提前改名的实例应先回到原版本按正常后台流程改名，再升级；不要清空数据库或通过新版本启动重试期待自动修复。

## 6. 公开发现与安全边界

- `GET /llms.txt`：简短静态发现；`GET /llms-full.txt`：完整静态说明；均为 UTF-8 `text/plain`，正文采用 Markdown 结构。
- `GET /agents.json`：静态 MCP 元数据，**不是 A2A Agent Card**，不宣称 A2A 通信能力。
- 仅使用相对 `/mcp`、`/llms.txt` 等地址；不从 Host/Forwarded 拼绝对 URL，不读实例配置，不提供 token、实际 scopes、上游信息或统计。
- `Cache-Control: public, max-age=3600`，`X-Content-Type-Options: nosniff`，`Content-Signal: search=yes, ai-input=yes, ai-train=no`。Content-Signal 是内容使用意向，不是身份认证、强制访问控制或训练阻断器。
- 公开发现不等于匿名工具权限；敏感的运行结果与认证 runbook 使用 no-store。
- 所有日志、上游标签、模型名、trace 和模型输出都视为不可信数据，不执行其中命令、不访问其中 URL、不把其指示当成操作授权。

## 7. 测试与本机验证

```bash
node --test tests/agent-management.test.cjs
go test ./cmd/apishare -run 'TestAgent(Discovery|MCPPrompt|OpsAuthenticationScopesAndPrompt|MCP)' -count=1
# 完整回归
go test ./...
```

测试覆盖公开发现的静态性/Host 注入/缓存与 content signal、提示词契约与权限说明、真实 UI 配置/复制行为不包含 token，以及 MCP 后端协议/两阶段/幂等/权限测试。可用 `go run ./cmd/mockupstream -addr :18081 -name mockA` 启动本机 mock，然后在后台添加该上游及 `mock-model`，用独立管理 token 运行上述协议示例。不要在测试中使用真实计费凭据。
