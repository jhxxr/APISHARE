const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const root = path.resolve(__dirname, "..");
const read = (file) => fs.readFileSync(path.join(root, file), "utf8");
const html = read("cmd/apishare/web/index.html");
const script = read("cmd/apishare/web/agent-management.js");
const app = read("cmd/apishare/web/app.js");

const coverage = read("docs/MCP_ADMIN_COVERAGE.md");
const guide = read("docs/AGENT_MCP.md");

test("admin guide documents real schema differences, secret delivery and honest route coverage", () => {
  for (const text of ["new_key", "同一个", "公开报告", "parameters_hash", "脱敏 summary", "失败 Plan", "共享", "历史用量", "models", "model_quotas"]) assert.ok(guide.includes(text), text);
  for (const text of ["registerAdminRoutes", "registerCLIProxyRoutes", "registerAgentKeyAdminRoutes", "registerPricingAdminRoutes", "不是所有后台管理100%", "OAuth", "账号池", "代理", "费率", "站点", "部署", "generic HTTP", "REST"]) assert.ok(coverage.includes(text), text);
  assert.match(guide, /上游的 `models` 是逗号分隔字符串/);
  assert.match(guide, /推理 key 的 `models` 则是字符串数组/);
  assert.match(guide, /\*` 是字面型号，不是通配符/);
});

test("Agent management tab and scripts are wired after app.js", () => {
  assert.match(html, /data-tab="agent"[\s\S]*?Agent 管理/);
  assert.match(html, /id="tab-agent" class="panel hidden"/);
  assert.match(html, /<link rel="stylesheet" href="static\/agent-management\.css">/);
  assert.ok(html.indexOf('<script src="static/app.js"></script>') < html.indexOf('<script src="static/agent-management.js"></script>'));
  assert.match(app, /agent:\s*"Agent 管理"/);
  assert.match(app, /activeTab === "agent"/);
});

test("management key form exposes least-privilege scopes and one-time secret actions", () => {
  for (const scope of ["ops:read", "logs:read", "probe:run", "upstream:recover", "upstreams:read", "upstreams:write", "keys:read", "keys:write"]) assert.match(html, new RegExp(scope.replace(":", "\\:")));
  for (const scope of ["logs_read", "probe_run", "upstream_recover", "upstreams_read", "upstreams_write", "keys_read", "keys_write"]) {
    const input = html.match(new RegExp('<input id="agentManagementScope_' + scope + '"[^>]*>'));
    assert.ok(input, scope);
    assert.doesNotMatch(input[0], /checked/);
  }
  for (const warning of ["危险权限", "不是调用模型的推理 API Key", "旧 token 不会自动升级", "new_key", "OAuth", "部署"]) assert.ok(html.includes(warning), warning);
  assert.match(html, /id="agentManagementKeyName"/);
  assert.match(html, /id="agentManagementCopyBootstrap"/);
  assert.match(html, /id="agentManagementCopyPrompt"/);
  assert.match(html, /明文只在当前页面内存中保留/);
});

test("agent key name length follows trimmed Unicode code points", () => {
  const start = script.indexOf("function agentManagementTrimName(value) {");
  const end = script.indexOf("async function createAgentManagementKey(event) {", start);
  assert.ok(start >= 0 && end > start);
  const context = {};
  require("node:vm").runInNewContext(script.slice(start, end) + "globalThis.nameLength = agentManagementNameLength; globalThis.limitName = limitAgentManagementNameLength;", context);

  assert.equal(context.nameLength("  " + "😀".repeat(100) + "  "), 100);
  assert.equal(context.nameLength("😀".repeat(101)), 101);

  const field = {
    value: "😀".repeat(101), selectionStart: 202, selectionEnd: 202, selectionDirection: "none",
    setSelectionRange(start, end) { this.selectionStart = start; this.selectionEnd = end; },
  };
  context.limitName(field);
  assert.equal(Array.from(field.value).length, 100);
  assert.equal(field.selectionStart, field.value.length);
  assert.equal(field.selectionEnd, field.value.length);
  assert.match(script, /removeAttribute\("maxlength"\)/);
  assert.match(script, /addEventListener\("compositionend"/);
});

test("agent management uses admin api helper and does not persist or log plaintext tokens", () => {
  assert.match(script, /api\("api\/agent-keys"/);
  assert.match(script, /api\("api\/agent-prompt"/);
  assert.doesNotMatch(script, /localStorage|sessionStorage|console\.log|console\.debug/);
  assert.doesNotMatch(script, /fetch\(/);
  assert.match(script, /bearer_token_env_var = "APISHARE_MANAGEMENT_TOKEN"/);
  assert.match(script, /clearAgentManagementSecret/);
});

test("MCP guide exposes fixed same-origin endpoint, transport and explicit compatibility boundaries", () => {
  assert.match(script, /location\.origin \+ mcpPath/);
  assert.match(script, /data\?\.mcp_endpoint === "\/mcp"/);
  assert.match(script, /agentManagementBasePath/);
  for (const text of ["Streamable HTTP", "必须带令牌", "prepare 不是独立人工批准", "preparation_id", "idempotency_key", "旧 /api/agent/v1 保留兼容", "不具备 MCP 两阶段保障", "不代表匿名工具权限"]) assert.ok(html.includes(text), text);
  assert.match(html, /id="agentManagementCopyConfig"/);
  assert.doesNotMatch(html, /含密钥的短 bootstrap|接入提示词（含密钥）/);
});

function managementHarness() {
  const nodes = new Map();
  const copies = [];
  const $ = (id) => {
    if (!nodes.has(id)) nodes.set(id, { textContent: "", disabled: false });
    return nodes.get(id);
  };
  const context = { $, location: { origin: "https://gateway.example" }, URL, copyText: async (value) => copies.push(value), toast() {} };
  // Load real functions, excluding only browser event bootstrap.
  const end = script.lastIndexOf("\ninitAgentManagement();");
  assert.ok(end > 0);
  require("node:vm").runInNewContext(script.slice(0, end) + `
    globalThis.setPrompt = (value) => { agentManagementPrompt = value; };
    globalThis.setToken = (value) => { agentManagementToken = value; };
  `, context);
  return { context, $, copies };
}

test("rendered client config and all prompt copy paths never include the in-memory token", async () => {
  const { context, $, copies } = managementHarness();
  const payload = { version: "v1", api_base_path: "/api/agent/v1", mcp_endpoint: "/mcp", transport: "streamable-http", prompt: "完整 MCP runbook" };
  context.setPrompt(payload);
  context.setToken("apim-sensitive-must-not-be-in-prompts");
  context.renderAgentManagementPrompt();
  assert.equal($("agentManagementAPIBase").textContent, "https://gateway.example/mcp");
  assert.equal($("agentManagementPromptEndpoint").textContent, "https://gateway.example/api/agent/v1/prompt?format=text");
  assert.equal($("agentManagementCopyConfig").disabled, false);
  assert.match($("agentManagementCallExample").textContent, /\[mcp_servers\.apishare_ops\]/);
  assert.match($("agentManagementCallExample").textContent, /bearer_token_env_var = "APISHARE_MANAGEMENT_TOKEN"/);
  assert.doesNotMatch($("agentManagementCallExample").textContent, /Authorization: Bearer apim-/);
  await context.copyAgentManagementConfig();
  await context.copyAgentManagementPrompt();
  await context.copyAgentManagementBootstrap();
  assert.equal(copies.length, 3);
  for (const copy of copies) {
    assert.ok(copy.includes("https://gateway.example/mcp"));
    assert.ok(!copy.includes("apim-sensitive-must-not-be-in-prompts"));
  }
  assert.match(copies[2], /prepare 不是独立人工批准/);
  assert.match(copies[2], /idempotency_key/);
  // Safe config and prompts remain copyable without any live token in page memory.
  context.setToken("");
  await context.copyAgentManagementBootstrap();
  assert.equal(copies.length, 4);
});

test("management token scopes default to ops read and dangerous writes require explicit confirmation", async () => {
  for (const [selected, approved, expectedCalls, expectedConfirmation] of [
    [[], true, 1, 0],
    [["upstreams:read", "keys:read"], true, 1, 0],
    [["upstreams:write", "keys:write"], false, 0, 1],
    [["upstreams:read", "upstreams:write", "keys:read", "keys:write"], true, 1, 1],
  ]) {
    const { context, $ } = managementHarness();
    const calls = [], confirmations = [];
    for (const scope of ["logs:read", "probe:run", "upstream:recover", "upstreams:read", "upstreams:write", "keys:read", "keys:write"]) $("agentManagementScope_" + scope.replace(":", "_")).checked = selected.includes(scope);
    $("agentManagementKeyName").value = "Admin helper";
    $("agentManagementKeyName").setCustomValidity = () => {};
    $("agentManagementNewKey").classList = { add() {}, remove() {} };
    $("agentManagementNewKey").scrollIntoView = () => {};
    context.setBusy = () => {};
    context.activeTab = "agent";
    context.motionBehavior = () => "auto";
    context.reportError = (error) => { throw error; };
    context.loadAgentManagementKeys = async () => {};
    context.askAction = async (options) => { confirmations.push(options); return approved; };
    context.api = async (endpoint, options) => { calls.push({ endpoint, body: JSON.parse(options.body) }); return { token: "apim-new-test" }; };
    await context.createAgentManagementKey({ preventDefault() {}, currentTarget: { reset() {} } });
    assert.equal(calls.length, expectedCalls);
    assert.equal(confirmations.length, expectedConfirmation);
    if (calls.length) assert.deepEqual(calls[0].body.scopes, ["ops:read", ...selected]);
    if (confirmations.length) {
      assert.equal(confirmations[0].danger, true);
      assert.match(confirmations[0].description, /new_key/);
      assert.match(confirmations[0].description, /prepare 不是独立人工批准/);
    }
  }
});

test("untrusted or legacy-only MCP destinations fail closed for rendering and copying", async () => {
  for (const endpoint of ["https://evil.example/mcp", "//evil.example/mcp", "/other", "/mcp?token=x", "/mcp/", ""]) {
    const { context, $, copies } = managementHarness();
    context.setPrompt({ version: "v1", api_base_path: "/api/agent/v1", mcp_endpoint: endpoint, transport: "streamable-http", prompt: "runbook" });
    context.renderAgentManagementPrompt();
    assert.equal($("agentManagementCopyConfig").disabled, true, endpoint);
    assert.equal($("agentManagementCopyPrompt").disabled, true, endpoint);
    await context.copyAgentManagementConfig();
    await context.copyAgentManagementPrompt();
    await context.copyAgentManagementBootstrap();
    assert.equal(copies.length, 0, endpoint);
  }
});
