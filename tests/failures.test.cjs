const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const source = fs.readFileSync(path.join(__dirname, "../cmd/apishare/web/failures.js"), "utf8");

function setup() {
  const elements = new Map();
  const $ = (id) => {
    if (!elements.has(id)) elements.set(id, { innerHTML: "", textContent: "", value: "", disabled: false });
    return elements.get(id);
  };
  const esc = (value) => String(value).replace(/[&<>"']/g, (char) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[char]);
  const context = vm.createContext({ $, esc, failuresPage: 1 });
  vm.runInContext(source, context);
  return { context, $ };
}

function entry(extra = {}) {
  return { request: { model: "alias", redacted: true, truncated: true }, upstream: { failure_kind: "client_disconnected", http_status: 200, summary: "client_disconnected: request canceled or client disconnected (upstream HTTP 200)" }, ...extra };
}

test("redaction omission is separate from the actionable failure", () => {
  const { context, $ } = setup();
  context.renderFailureLogDetail(entry({ content_omitted_reason: "request_redaction_policy" }));
  const html = $("failureLogDetail").innerHTML;
  assert.match(html, /失败摘要.*client_disconnected: request canceled or client disconnected/s);
  assert.match(html, /切换“完整原文”也不会覆盖该策略/);
  assert.match(html, /不代表上游没有返回正文/);
  assert.match(html, /请求头因请求强制脱敏策略未保存/);
  assert.match(html, /failure-badge">未保存/);
  assert.doesNotMatch(html, /failure-badge">已截断/);
  assert.doesNotMatch(html, /请在“保存设置”中切换为完整原文/);
});

test("legacy redaction records show the retained failure kind without inventing details", () => {
  const { context, $ } = setup();
  const summary = "upstream request failed; response omitted by request redaction policy";
  context.renderFailureLogDetail(entry({ upstream: { failure_kind: "client_disconnected", summary } }));
  assert.match($("failureLogDetail").innerHTML, /失败摘要.*client_disconnected（旧记录未保存具体错误信息）/s);
  assert.match($("failureLogDetail").innerHTML, /已省略的内容无法恢复/);
  context.renderFailureLogList({ enabled: true, total: 1, items: [{ name: "legacy.json", summary, failure_kind: "client_disconnected" }] });
  assert.match($("failureLogList").innerHTML, /client_disconnected（旧记录未保存具体错误信息）/);
  assert.doesNotMatch($("failureLogList").innerHTML, /response omitted by request redaction policy/);
});

test("local redaction rejection shows its stage and error code alongside the safe reason", () => {
  const { context, $ } = setup();
  context.document = { readyState: "loading", addEventListener() {} };
  vm.runInContext(fs.readFileSync(path.join(__dirname, "../cmd/apishare/web/request-redaction.js"), "utf8"), context);
  context.renderFailureLogDetail(entry({
    content_omitted_reason: "request_redaction_policy",
    redaction_rejection: { stage: "headers", code: "request_redaction_rejected" },
    upstream: { failure_kind: "request_redaction", summary: "出站请求头包含敏感文本" },
  }));
  const html = $("failureLogDetail").innerHTML;
  assert.match(html, /脱敏拦截阶段.*出站请求头/s);
  assert.match(html, /脱敏错误码.*request_redaction_rejected/s);
  assert.match(html, /失败摘要.*出站请求头包含敏感文本/s);
  assert.match(html, /网关已在该阶段拦截请求/);
});

test("ordinary redacted and full-content records retain their distinct empty-body guidance", () => {
  const { context, $ } = setup();
  context.renderFailureLogDetail(entry());
  assert.match($("failureLogDetail").innerHTML, /若无强制脱敏策略限制/);
  assert.match($("failureLogDetail").innerHTML, /不会恢复已有记录/);
  assert.doesNotMatch($("failureLogDetail").innerHTML, /切换“完整原文”也不会覆盖该策略/);
  context.renderFailureLogDetail(entry({ request: { redacted: false } }));
  assert.match($("failureLogDetail").innerHTML, /该记录没有保存请求正文/);
  assert.doesNotMatch($("failureLogDetail").innerHTML, /脱敏保存模式下未保存请求正文/);
});

test("stored size truncation uses the server body_truncated flag and escapes diagnostics", () => {
  const { context, $ } = setup();
  context.renderFailureLogDetail(entry({ request: { body: { model: "alias" } }, upstream: { summary: "<script>unsafe</script>", body: "<private>", body_truncated: true } }));
  const html = $("failureLogDetail").innerHTML;
  assert.match(html, /上游返回 <span class="failure-badge">已截断/);
  assert.match(html, /&lt;script&gt;unsafe&lt;\/script&gt;/);
  assert.match(html, /&lt;private&gt;/);
  assert.doesNotMatch(html, /<script>unsafe/);
});

test("capture setting warns that request redaction takes precedence", () => {
  const { context, $ } = setup();
  for (const mode of ["true", "false"]) {
    $("failureLogFullContent").value = mode;
    context.warnFullContentScope();
    assert.match($("failureLogSettingsNote").textContent, /强制脱敏/);
    assert.match($("failureLogSettingsNote").textContent, /保留安全的失败原因/);
  }
});

// Use the real list/detail transitions. A group is addressed by its newest
// record A. Its second member B must never supply A's detail or delete action.
function groupedFailures() {
  const { context, $ } = setup();
  const deleted = [], confirmations = [];
  const A = { name: "a.json", model: "model", time: "2026-02-10T10:03:00Z" };
  const B = { ...A, name: "b.json", time: "2026-02-10T10:01:00Z" };
  const detail = (name) => entry({ name, request_id: "request-" + name });
  const list = $("failureLogList");
  list.setAttribute = () => {};
  list.querySelector = () => null;
  const pending = new Map();
  Object.assign(context, {
    URLSearchParams, AbortController, saveConsoleView() {},
    document: { querySelectorAll: () => [] },
    matchMedia: () => ({ matches: false }),
    renderFailureControls() {},
    failureLogSettingsFromCache() {},
    askAction: async (options) => { confirmations.push(options); return false; },
    api: async (path, options) => {
      if (options?.method === "DELETE") { deleted.push(path); return {}; }
      if (path.startsWith("api/failure-logs?")) {
        const query = new URLSearchParams(path.split("?")[1]);
        const items = query.has("group") ? [A, B] : [{ ...A, count: 2 }];
        return { total: items.length, items, enabled: true, matched: 2 };
      }
      const name = path.split("/").pop();
      // Ignore cancellation here to exercise the late-response guard too.
      if (pending.has(name)) return pending.get(name);
      return detail(name);
    },
  });
  function assertShown(name) {
    assert.equal(vm.runInContext("failureLogSelected", context), name);
    assert.equal(vm.runInContext("failureDetailName", context), name);
    const html = $("failureLogDetail").innerHTML;
    assert.ok(html.includes("request-" + name));
    assert.ok(html.includes('data-record="' + name + '" onclick="deleteFailureLog(this.dataset.record)"'));
  }
  return { context, $, A, B, detail, assertShown, pending, deleted, confirmations };
}

test("returning from a group restores its actual sample and binds deletion to the displayed file", async () => {
  const { context, $, A, B, assertShown, deleted, confirmations } = groupedFailures();
  await context.loadFailureLogs();
  await context.openFailureLog(A.name);
  for (const selectOther of [false, true]) {
    await context.showFailureGroup(A.name);
    assertShown(A.name);
    if (selectOther) {
      await context.openFailureLog(B.name);
      assertShown(B.name);
      await context.loadFailureLogs();
      assertShown(B.name);
    }
    const back = context.backToFailureGroups();
    assert.doesNotMatch($("failureLogDetail").innerHTML, /deleteFailureLog|request-b/);
    await back;
    assertShown(A.name);
    assert.match($("failureLogList").innerHTML, /aria-pressed="true" data-failure="a.json"/);
    assert.doesNotMatch($("failureLogDetail").innerHTML, /request-b/);
  }
  await context.deleteFailureLog(B.name);
  assert.equal(confirmations.length, 0);
  await context.deleteFailureLog(A.name);
  assert.match(confirmations[0].description, /a\.json/);
  assert.deepEqual(deleted, []);
  context.askAction = async () => true;
  await context.deleteFailureLog(A.name);
  assert.deepEqual(deleted, ["api/failure-logs/a.json"]);
});

test("late details, mismatched responses and stale confirmations cannot act on the current file", async () => {
  const { context, $, A, B, detail, assertShown, pending, deleted } = groupedFailures();
  await context.loadFailureLogs();
  await context.openFailureLog(A.name);
  await context.showFailureGroup(A.name);
  let release;
  pending.set(B.name, new Promise((resolve) => { release = resolve; }));
  const loadingB = context.openFailureLog(B.name);
  assert.doesNotMatch($("failureLogDetail").innerHTML, /deleteFailureLog/);
  await context.backToFailureGroups();
  release(detail(B.name));
  await loadingB;
  assertShown(A.name);
  let confirm;
  context.askAction = () => new Promise((resolve) => { confirm = resolve; });
  const deleting = context.deleteFailureLog(A.name);
  await context.loadFailureLogs();
  confirm(true);
  await deleting;
  assert.deepEqual(deleted, []);
  pending.set(A.name, detail(B.name));
  await context.loadFailureLogs();
  assert.doesNotMatch($("failureLogDetail").innerHTML, /deleteFailureLog|request-b/);
  assert.match($("failureLogDetail").innerHTML, /不一致/);
});
