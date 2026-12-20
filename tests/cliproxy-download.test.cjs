const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const read = name => fs.readFileSync(path.join(__dirname, "../cmd/apishare/web", name), "utf8");
const app = read("app.js");
const api = app.slice(app.indexOf("async function api("), app.indexOf("function stampRefresh("));

function fixture() {
  const requests = [], downloads = [], errors = [], revoked = [];
  const context = vm.createContext({
    token: "fixture", esc: String, icon: () => "", askAction: async () => true, editorIsOpen: () => true,
    setBusy() {}, updateConnection() {}, reportError: error => errors.push(error.message),
    document: {
      addEventListener() {}, body: { append() {} },
      createElement: () => ({click() { downloads.push(this.download); }, remove() {}}),
    },
    URL: {createObjectURL: () => "blob:fixture", revokeObjectURL: url => revoked.push(url)},
    setTimeout: fn => fn(),
    fetch: async (path, options) => {
      requests.push({path, options});
      const count = JSON.parse(options.body).names.length;
      return new Response("fixture", {headers: {"Content-Type": count > 1 ? "application/zip" : "application/json"}});
    },
  });
  for (const source of [api, read("cliproxy.js"), read("cliproxy-cards.js"), read("cliproxy-manage.js")]) {
    vm.runInContext(source, context);
  }
  const run = code => vm.runInContext(code, context);
  run("coreUI.poolID = 7; coreUI.status = {running: false}");
  return {context, run, requests, downloads, errors, revoked};
}

test("only persisted accounts offer download; single and bulk use the selected pool and release blob URLs", async () => {
  const {run, requests, downloads, errors, revoked} = fixture();
  assert.match(run(`poolCardMenuHTML({name:"a.json"},0)`), /data-core-action="download"/);
  assert.doesNotMatch(run(`poolCardMenuHTML({name:"a.json",runtime_only:true},0)`), /下载凭据/);
  assert.doesNotMatch(run(`poolCardMenuHTML({name:"a.json",pending:true},0)`), /下载凭据/);
  await run(`coreAccountAction("download",{name:"账号 + A.json"},{})`);
  await run(`downloadPoolCredentials(["a.json","b.json"],{})`);
  assert.deepEqual(downloads, ["账号 + A.json", "cliproxy-pool-7.zip"]);
  assert.deepEqual(revoked, ["blob:fixture", "blob:fixture"]);
  assert.deepEqual(errors, []);
  assert.equal(requests.length, 2);
  for (const {path, options} of requests) {
    assert.equal(path, "api/upstreams/7/cliproxy/credentials/download");
    assert.equal(options.headers.Authorization, "Bearer fixture");
    assert.equal(options.method, "POST");
    assert.equal(options.cache, "no-store");
  }
  assert.deepEqual(JSON.parse(requests[1].options.body).names, ["a.json", "b.json"]);
});

test("cancel, changed pool and failed responses never save a credential file", async () => {
  const {context, run, requests, downloads, errors} = fixture();
  const download = () => run(`downloadPoolCredentials(["a.json"],{})`);
  context.askAction = async () => false;
  await download();
  context.askAction = async () => { run("coreUI.poolID = 8; coreUI.epoch++"); return true; };
  await download();
  assert.equal(requests.length, 0);
  context.askAction = async () => true;
  context.fetch = async () => new Response('{"error":"凭据已移除"}', {status:404});
  await download();
  assert.deepEqual(errors, ["凭据已移除"]);
  context.fetch = async () => {
    run("coreUI.epoch++");
    return new Response("{}", {headers: {"Content-Type":"application/json"}});
  };
  await download();
  assert.deepEqual(downloads, []);
});
