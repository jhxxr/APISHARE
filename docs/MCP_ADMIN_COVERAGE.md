# MCP 管理员能力覆盖清单

> 本轮是「运维 + 上游 + 推理 API Key 管理」，**不是所有后台管理100% MCP 化**。没有通用 HTTP/SQL/shell 代理，也不通过它们冒充覆盖。旧 REST 全部兼容；敏感未覆盖功能仍需已登录管理员后台，而不是将管理 token 当管理员会话。

## 扫描依据与判定方法

以 `cmd/apishare/admin.go` 的 `registerAdminRoutes` 为入口，核对其直接路由与以下注册链：`registerClientVersionRoutes`、`registerClineOAuthRoutes`、`registerCLIProxyRoutes`（含全局及每上游池的 handlers、accounts、operations、attempts、sessions、jobs、quota）、`registerDeploymentRoutes`、`registerOutboundProxyRoutes`、`registerAnnouncementRoutes`、`registerUpstreamOverviewRoutes`、`registerDashboardRoutes`、`registerClientStatsRoutes`、`registerSiteBrandingAdmin`、`registerXAuthAdminRoutes`、`registerAgentKeyAdminRoutes`、`registerAgentPromptAdminRoutes`、`registerAgentPurgeAdminRoutes`、`registerAdminRequestRedactionRoutes`、`registerWebSearchAdminRoutes`、`registerPricingAdminRoutes`，以及后续 `registerModelTestRoutes`、`registerModelOverviewRoutes`、`registerFailureLogAdminRoutes`。

下表 REST 路径相对于动态 `<admin_path>/api`（默认 `/admin/api`）。这是**业务能力**对照，不是字节级 REST 适配器：MCP 的分页/脱敏/字段白名单/两阶段规则刻意更严格，不能据某个工具存在推断后台整域、所有字段或批量端点都已覆盖。参数与凭据边界见 [接入文档](AGENT_MCP.md)，认证后的 `tools/list` 是运行时权威。

## 本轮覆盖与仍需 REST

| 业务域 / 路由来源 | 现有后台 REST 代表入口 | 本轮 MCP | 尚未覆盖 / 重要差异 |
|---|---|---|---|
| 上游配置（`admin.go`） | `GET/POST /upstreams`、`PATCH/DELETE /upstreams/:id`、`POST /upstreams/:id/duplicate` | `admin_upstreams_list/get`；create/update/delete/duplicate 的 prepare/execute | list/get 脱敏，不提供凭据或原始头。白名单配置非任意对象透传；代理只引用已存在 ID，不提供代理 CRUD。CLIProxy 限制见下文 |
| 真实上游模型获取（`admin.go` 的 saved-target probe） | `POST /upstreams/:id/probe`，另有 `/upstream-probe` 临时输入入口 | `admin_upstreams_models_prepare/execute`，仅已保存 upstream_id，调用真实模型目录 | 不是 `ops_probe` 的 completion；不自动改 models，不支持临时 URL/Key/代理探测。目录成功不代表推理成功 |
| 模型测试 / 运行恢复（`model_testing.go`、`admin.go`） | `/upstreams/:id/model-test`、`/upstreams/:id/test`，`recover/reset-health/health/reset/reset-cooldown/cooldown/reset` 别名 | `ops_probe_prepare/execute`、`ops_model_test_prepare/execute`、`ops_cooldown_reset_prepare/execute` | 有意限制单上游/单模型/小额请求，不能导出正文、批量重试或任意启用上游；不是所有 REST 测试模式等价映射 |
| 推理 API Key（`admin.go`） | `GET/POST /keys`、`PATCH/DELETE /keys/:id`，`refresh/regenerate/rotate` 别名 | `admin_keys_list/get`；create/update/delete/rotate 的 prepare/execute | 不读取既有 key 明文/前缀或关联用户身份。create/rotate 成功执行必要交付 new_key；不包含 `/keys/batch-refresh`、`/keys/batch-models` 批量能力、`show_on_home` 等非白名单配置 |
| Key 模型绑定 / 配额（`admin.go`、`key_quotas.go`） | `POST/PATCH /keys` 的 models/model_quotas/quota_usd 等配置；`GET /keys/models` | create/update 的模型数组、共享 USD 和限流字段；`admin_keys_model_quota_set/remove_prepare/execute` | 独立额度不是共享池；0 无限；仅已绑定模型可设置，移除恢复未来共享且不清历史。usage 不可写。`/keys/models` 的全站可用模型集合入口尚未单独 MCP 化 |
| Agent 管理身份（`agent_keys.go`、`agent_ops_prompt.go`） | `GET/POST /agent-keys`、`PATCH/DELETE /agent-keys/:id`、`GET /agent-prompt` | 后台 UI 可显式创建带8种 scope 子集的新 token；认证旧 prompt + MCP initialize/tools/list 说明能力 | **没有**通过 MCP 创建/提权管理 token 的工具，避免自我提权。token 的新增/启停/删除仍需管理员会话；管理员可授予 scopes 不等于 token 实际权限 |
| 健康 / 仪表盘 / 概览（`dashboard.go`、`upstream_overview.go`、`model_overview.go`、`admin.go`） | `/dashboard`、`/stats`、`/upstreams/overview`、`/models/overview` | `ops_health`、`ops_overview`、`ops_upstreams_list` 的受限运行快照 | 后台完整排行榜、每 key/模型/上游钻取、调度详情等未完整映射；health 只检查进程/数据库 |
| 调用日志 / trace / 客户端统计（`admin.go`、`client_stats.go`） | `/logs`、`/clients`、`/client-stats`、`/ip-stats` | `ops_logs_list`、`ops_trace_get` 最小分页和时间窗 | 只有受控错误摘要与脱敏元数据，无用户正文、IP/UA、密钥身份或原始错误；客户端/IP统计未 MCP 化 |
| 故障正文与策略（`failure_log_admin.go`） | `/failure-logs`、`/failure-logs/settings`、`/failure-logs/:name` 的查询/删除/配置 | 无专用管理工具 | 文件下载、full-content 日志、删除与保留策略仍 REST；不能用 ops logs 冒充覆盖 |
| Cline OAuth（`cline_oauth.go`） | `/cline/oauth/start`、`/cline/oauth/:session/complete`、查询/删除 session | 无 | 浏览器授权、回调/凭据交付需专用受控流程，仍 REST |
| CLIProxy 账号池 / OAuth / 任务（`cliproxy*.go`） | `/cliproxy/*` 与 `/upstreams/:id/cliproxy/*`：start/stop/status、proxy、credentials import/status/refresh/delete/proxy/settings/models/test/quota/batch、routing、pools、attempts、oauth start/status/callback/session/sessions/confirm、jobs/query/cancel/retry 等 | **仅**上游工具提供托管池新建、复制空池、有限路由元数据更新与受保护删除 | 账号导入/刷新/测试/配额、OAuth、会话、路由策略、池代理更改、跨池任务/迁移与执行记录仍 REST，不能声称完整账号池管理。CLIProxy update 的连接/凭据/类型/头/代理字段明确拒绝；删除拒绝未完成任务/迁移 |
| 出站代理（`outbound_proxy.go`） | `GET/POST /proxies`、`PATCH/DELETE /proxies/:id`、`POST /proxies/:id/test` | 无代理 CRUD/测试工具 | 上游可引用已保存代理并绑定其配置 revision，不代表能管理代理密码或任意网络探测 |
| 价格 / 费率 / 缓存（`pricing_admin.go`、`admin.go`） | `/settings/pricing`、`/settings/pricing/model`、`/settings/pricing/refresh`、`/settings/pricing/lookup` | 无 | 价格表读取、覆盖、删除、刷新及汇率/缓存等站点设置仍 REST；key quota 是预算，不是模型费率 |
| 站点 / 公告 / 图标（`admin.go`、`site_branding.go`、`announcements.go`） | `GET/PUT /settings`、`POST/DELETE /settings/icon`、`/announcements` CRUD | 无 | 站点标题、图标、状态与注册等配置、公告均仍 REST；公开发现不读取这些运行配置 |
| 部署 / 管理员登录（`deployment.go`、`admin.go`） | `GET/PUT /deployment`、`/login`、`/logout`、`/me`；另有 `/setup/api/deployment` | 无 | 后台路径、密码、部署配置、初始化均未 MCP 化；没有 shell、部署、任意文件/数据库访问 |
| XAuth / 用户默认策略（`xauth.go`、`admin.go`） | `/settings/xauth/test`、`/keys/batch-models`、`/settings` 的用户注册/默认模型与额度 | 无 | 用户认证配置、测试、默认配额/模型、批量变更仍 REST；公开 `/api/auth` 与 `/api/user` 不是管理员 MCP |
| Agent Purge / 请求脱敏（`agent_purge.go`、`request_redaction.go`） | `/agent-purge/license`、`/agent-purge/policy`、`/request-processing/redaction`、`/catalog`、`/dry-run` | 无 | 模板授权、策略更新、规则目录/干跑仍 REST，不能通过上游/key工具修改 |
| Web Search（`web_search_settings.go`） | `GET/PUT /settings/web-search` | 无 | 搜索 endpoint/凭据/策略仍 REST |
| 客户端版本（`client_versions.go`） | `/client-versions`、`/client-versions/refresh` | 无 | 版本聚合、上游刷新仍 REST |

## 安全与后续缺口

- 八种 scope：旧 `ops:read/logs:read/probe:run/upstream:recover` 保留，新增 `upstreams:read/upstreams:write/keys:read/keys:write`。默认只 `ops:read`，旧 token 不升级。新 token 写权限要显式确认；MCP 不具备自我创建管理身份能力。
- 所有已实现副作用都是闭合 schema 的 prepare/execute。prepare 非人工批准，5分钟 actor/action/参数/revision 绑定，与旧 ops 共享2048总/64actor记录；终态重放24小时，状态只在进程内。管理 prepare 的速率额外为全体12/actor6每分钟，失败计划也消耗，限流含 retry_after_seconds=60。JSON-RPC body 上限256KiB；终态释放敏感输入 Params，但必要 new_key 结果保留至多24小时供重新认证、仍获授权的同身份重放。管理员审计仅白名单 action/actor/code，不含 raw params/result。
- list/get/prepare 不泄露既有凭据；创建/轮换推理 key 的 execute 和授权重放交付同一 `new_key`，应由可信客户端安全接收，不写公开报告或日志。上游秘密只输入到确认的同源 MCP endpoint，不写 plan/request/result 日志。
- 后续若要扩大到 OAuth、账号池、代理、费率、部署等域，必须分别设计最小 scope、闭合参数、revision/事务或生命周期绑定、秘密交付与审计、可重试边界，并添加对应测试。不能引入危险 generic HTTP 代理把所有 REST 直接透传成一个工具。
- 本清单描述源码实现，不证明生产 token 已授权、实例已升级、外部服务可用或所有功能已经实际执行成功。
