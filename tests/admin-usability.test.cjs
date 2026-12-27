const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const read = (file) => fs.readFileSync(path.join(__dirname, "../cmd/apishare/web", file), "utf8");
const app = read("app.js");
const section = (start, end) => app.slice(app.indexOf(start), app.indexOf(end, app.indexOf(start)));

function consoleContext(extra = {}) {
  const fields = new Map();
  function $(id) {
    if (!fields.has(id)) fields.set(id, {
      value: "", textContent: "", checked: false, disabled: false, dataset: {},
      classList: { toggle() {}, contains() { return true; }, add() {} },
      setAttribute(key, value) { this[key] = value; },
      setCustomValidity(value) { this.message = value; },
      replaceChildren() { this.children = []; },
      append(child) { this.children.push(child); },
      focus() {}, reportValidity() {},
    });
    return fields.get(id);
  }
  const context = vm.createContext({ $, URLSearchParams, ...extra });
  return context;
}

test("log shortcuts use one final status and preserve model, time, features and column preferences", () => {
  const c = consoleContext({
    localStorage: { getItem: () => JSON.stringify(["model", "cost"]) },
    document: { querySelectorAll: () => [c.$("quick")], createElement: () => ({ setAttribute() {} }) },
  });
  vm.runInContext(read("logs.js"), c);
  const { $ } = c;
  $("quick").dataset.logFeature = "failed";
  $("logModelFilter").value = "sample";
  $("logStart").value = "2026-01-01T00:00";
  $("logEnd").value = "2026-01-01T23:59";
  $("logStatusFilter").value = "success";
  c.loadLogs = () => c.syncLogFilters();
  c.toggleLogFeature("slow");
  c.toggleLogFeature("failed");
  assert.equal($("quick")["aria-pressed"], "true");
  assert.equal($("logStatusFilter").value, "failed");
  const query = c.logQueryParams();
  assert.equal(query.get("status"), "failed");
  assert.equal(query.get("features"), "slow");
  assert.equal(query.get("model"), "sample");
  assert.equal(query.get("end"), "2026-01-01T23:59:59+08:00");
  $("logStatusFilter").value = "success";
  c.syncLogFilters();
  assert.equal($("quick")["aria-pressed"], "false");
  assert.equal(c.logQueryParams().get("features"), "slow");
  assert.ok($("logActiveFilters").children.some((button) => button.textContent.includes("sample")));
  c.toggleLogFeature("failed");
  c.toggleLogFeature("failed");
  assert.equal(c.logQueryParams().has("status"), false);
  c.resetLogFilters();
  assert.equal(c.logQueryParams().has("model"), false);
  assert.equal(c.logQueryParams().has("features"), false);
  assert.equal(c.logQueryParams().get("start"), query.get("start"));
  assert.deepEqual([...vm.runInContext("visibleLogColumns", c)], ["model", "cost", "time", "status"]);
  assert.equal(vm.runInContext('logColumnDefinitions.slice(0, 5).map(([id]) => id).join(",")', c), "time,status,model,performance,cost");
});

test("dashboard windows preserve the exact last included second, including zero seconds", () => {
  const c = consoleContext({ localStorage: { getItem: () => null } });
  vm.runInContext(read("logs.js"), c);
  vm.runInContext('logPeriod = "exact"', c);
  c.$("logEnd").value = "2026-01-01T12:40";
  assert.equal(c.logQueryParams().get("end"), "2026-01-01T12:40:00+08:00");
  c.$("logEnd").value += ":17";
  assert.equal(c.logQueryParams().get("end"), "2026-01-01T12:40:17+08:00");
});

test("single-key regeneration always names the key and waits for the final confirmation", async () => {
  const requests = [];
  const c = consoleContext({
    keysCache: [{ id: 31, name: "Test client" }],
    api: async (path, options) => { requests.push([path, options.method]); return {}; },
    setBusy() {}, showNewKeyBanner() {}, loadKeys() {}, toast() {},
  });
  vm.runInContext(section("async function regenerateKey(", "async function regenerateSelectedKeys("), c);
  c.askAction = async (dialog) => {
    assert.ok(dialog.danger);
    assert.match(dialog.description, /Test client.*立即失效.*客户端/);
    assert.equal(dialog.confirm, "重新生成密钥");
    return false;
  };
  await c.regenerateKey(31);
  assert.equal(requests.length, 0);
  c.askAction = async () => true;
  await c.regenerateKey(31);
  assert.deepEqual(requests, [["api/keys/31/refresh", "POST"]]);
  assert.doesNotMatch(section("function renderKeys()", "async function createKey("), /regenerateKey\(|refreshKey\(/);
  assert.equal((app.match(/onclick="regenerateKey\(/g) || []).length, 1);
});

test("empty key permissions deny all; removing the last upstream model does not implicitly allow all", () => {
  const c = consoleContext({
    document: { querySelectorAll: () => [] }, editProbe: { selected: new Set() }, jumpEditor() {},
  });
  vm.runInContext(section("function parseAllowlist(", "function providerIcon(") + read("keys.js") + read("model-overview.js") + read("models.js"), c);
  const { $ } = c;
  c.syncModelOverview({ models: [
    { model: "a", sources: [{healthy: true}] },
    { model: "b", sources: [{healthy: false}] },
  ] });
  assert.equal($("keyNone").checked, true);
  assert.equal($("keyCreate").textContent, "创建暂不可用的密钥");
  for (const id of ["navModelCount", "upstreamModelCount", "modelTotal"]) assert.equal($(id).textContent, 2);
  $("keyModels").value = "a,b,retired,a";
  c.renderKeyScope("key");
  assert.match($("keyScopeSummary").textContent, /已选 3 个.*1 个有可用来源/);
  assert.equal($("keyCreate").textContent, "创建密钥");
  $("upstreamAll").checked = true;
  assert.equal(c.validateUpstreamScope(), true);
  $("upstreamAll").checked = false;
  c.editProbe.selected.add("a");
  $("editModelMap").value = '{"alias":"a"}';
  c.renderUpstreamScope();
  assert.match($("upstreamScopeSummary").textContent, /已选 1 个.*1 个别名/);
  c.editProbe.selected.clear();
  assert.equal(c.validateUpstreamScope(), false);
  assert.match($("editModelInput").message, /允许全部/);
});

test("settings refresh preserves unsaved groups, including filtered-out prompt selections", async () => {
  const loads = [];
  const c = consoleContext({
    agentPurgePolicyState: { pairs: [{enabled: false}, {enabled: true}] },
    document: { querySelector: () => ({ classList: {toggle() {}}, querySelector: () => ({}) }) },
    loadAgentPurgePolicy: () => loads.push("prompts"),
    loadRequestRedactionPolicy: () => loads.push("redaction"),
    loadWebSearchSettings: () => loads.push("search"),
    loadGeneralSettings: () => loads.push("general"),
  });
  vm.runInContext(read("settings.js"), c);
  c.renderSettingsDrafts = () => {};
  c.updateSettingsDraft("prompts", true);
  c.agentPurgePolicyState.pairs[1].enabled = false;
  c.updateSettingsDraft("prompts");
  await c.loadSettings();
  assert.deepEqual(loads.sort(), ["general", "redaction", "search"]);
  c.agentPurgePolicyState.pairs[1].enabled = true;
  c.updateSettingsDraft("prompts");
  assert.equal(vm.runInContext("dirtySettings.size", c), 0);
});
