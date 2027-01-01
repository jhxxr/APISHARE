const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const read = name => fs.readFileSync(path.join(__dirname, "../cmd/apishare/web", name), "utf8");

function browser(link) {
  const location = new URL(link);
  const writes = [];
  const window = { getSelection: () => ({isCollapsed: true}) };
  const history = {
    state: {existing: true},
    replaceState(state, _, url) {
      assert.equal(state, history.state);
      location.href = url.href;
      writes.push(location.href);
    },
  };
  vm.runInNewContext(read("public/view.js"), {location, history, window, URL, URLSearchParams});
  return {view: window.APIShareView, location, writes, window};
}

test("public view updates preserve unrelated parameters and anchors", () => {
  const {view, location, writes} = browser("https://example.test/?lang=zh#models");
  view.write({q: "abc + 模型", status: "idle", page: false});
  assert.equal(view.read().get("q"), "abc + 模型");
  assert.equal(location.searchParams.get("lang"), "zh");
  assert.equal(location.hash, "#models");
  view.write({q: "abc + 模型", page: false});
  assert.equal(writes.length, 1);
  view.write({q: "", status: null});
  assert.equal(location.search, "?lang=zh");
});

test("private filters stay in the fragment at a custom admin path", () => {
  const {view, location} = browser("https://example.test/team-space/#logs");
  view.write({q:"a&b #1", page:3, ip:"192.0.2.1"}, "logs");
  assert.equal(location.pathname, "/team-space/");
  assert.equal(location.search, "");
  assert.equal(view.read(true).get("q"), "a&b #1");
  assert.equal(view.read(true).get("page"), "3");
  view.write({panel:"routing"}, "upstreams/9");
  assert.equal(location.hash, "#upstreams/9?panel=routing");
});

test("invalid pages and unsupported menu options fall back to a valid default", () => {
  const {view} = browser("https://example.test/");
  for (const input of [null, -1, "x", "0", "1.5", "Infinity", "9007199254740992"]) assert.equal(view.page(input), 1);
  assert.equal(view.page("8"), 8);
  const select = {options:[{value:"today"}, {value:"30d",defaultSelected:true}]};
  view.select(select, "invalid");
  assert.equal(select.value, "30d");
  view.select(select, "today");
  assert.equal(select.value, "today");
});

test("row activation leaves selection, modifiers and independent actions alone", () => {
  const {view, window} = browser("https://example.test/");
  let click, calls = 0;
  const button = {focus() {}, click() { calls++; }};
  const row = {contains: () => true, querySelector: () => button};
  const table = {contains: () => true, addEventListener(_, fn) { click = fn; }};
  view.rows(table, "tr", "button");
  const target = {closest: selector => selector === "tr" ? row : null};
  click({target});
  click({target, ctrlKey:true});
  click({target:{closest: () => button}});
  window.getSelection = () => ({isCollapsed:false, anchorNode:row});
  click({target});
  assert.equal(calls, 1);
});

test("trend paths are linear and render a single observation with a square marker", () => {
  const source = read("app.js");
  const chart = vm.createContext({});
  vm.runInContext(source.slice(source.indexOf("function dashLine("),source.indexOf("function dashNiceMax(")),chart);
  assert.match(chart.dashSparkline([4]), /<rect /);
  assert.equal(chart.dashSparkline([]), "");
  assert.match(chart.dashLine([[0,2],[5,3]], "currentColor", 2), /M0\.0 2\.0 L5\.0 3\.0/);
});

test("search links omit pasted credential-shaped values", () => {
  const {view, location} = browser("https://example.test/#logs?q=old");
  for (const q of ["sk-test-value", "apim-test-value", "Bearer example-token"]) {
    view.write({q, status:"failed"}, "logs");
    assert.equal(location.hash, "#logs?status=failed");
  }
});

test("console links keep log status and paging without exposing investigation details", () => {
  const {view, location, window} = browser("https://example.test/team-space/#logs");
  const fields = {logIPFilter: "192.0.2.1", logSearch: "#452", logStatusFilter: "failed"};
  const trail = [];
  const state = vm.createContext({
    window, location, investigationTrail: trail, activeTab: "logs", logPeriod: "today",
    logsPage: 2, failuresPage: 1, pricingPage: 1, logFeatures: new Set(["slow"]),
    $: id => ({value: fields[id] || ""}),
  });
  vm.runInContext(read("navigation.js"), state);
  state.saveConsoleView("logs");
  assert.equal(view.read(true).get("status"), "failed");
  assert.equal(view.read(true).get("page"), "2");
  assert.equal(view.read(true).get("features"), "slow");
  assert.equal(view.read(true).has("ip"), false);
  assert.equal(view.read(true).has("q"), false);
  trail.push({from: "dashboard"});
  location.hash = "#logs";
  state.saveConsoleView("logs");
  assert.equal(location.hash, "#logs");
});
