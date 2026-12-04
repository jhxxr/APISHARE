const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const root = path.resolve(__dirname, "..");
const read = (file) => fs.readFileSync(path.join(root, file), "utf8");
const html = read("cmd/apishare/web/index.html");
const script = read("cmd/apishare/web/agent-management.js");
const app = read("cmd/apishare/web/app.js");

test("Agent management tab and scripts are wired after app.js", () => {
  assert.match(html, /data-tab="agent"[\s\S]*?Agent 管理/);
  assert.match(html, /id="tab-agent" class="panel hidden"/);
  assert.match(html, /<link rel="stylesheet" href="static\/agent-management\.css">/);
  assert.ok(html.indexOf('<script src="static/app.js"></script>') < html.indexOf('<script src="static/agent-management.js"></script>'));
  assert.match(app, /agent:\s*"Agent 管理"/);
  assert.match(app, /activeTab === "agent"/);
});

test("management key form exposes least-privilege scopes and one-time secret actions", () => {
  for (const scope of ["ops:read", "logs:read", "probe:run", "upstream:recover"]) assert.match(html, new RegExp(scope.replace(":", "\\:")));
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
  assert.match(script, /Authorization: Bearer /);
  assert.match(script, /clearAgentManagementSecret/);
});

test("agent prompt display derives same-origin deployment URL and requires bearer auth", () => {
  assert.match(script, /location\.origin \+ basePath/);
  assert.match(script, /prompt\?format=text/);
  assert.match(script, /agentManagementBasePath/);
  assert.match(html, /必须带令牌/);
});
