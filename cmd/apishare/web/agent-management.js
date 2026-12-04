/* Agent management keys and prompt entry points for the admin console. */
let agentManagementToken = "";
let agentManagementItems = [];
let agentManagementPrompt = null;
let agentManagementLoadVersion = 0;
let agentManagementSecretGeneration = 0;
let agentManagementCreating = false;
const agentManagementBusy = new Set();

function clearAgentManagementSecret() {
  agentManagementSecretGeneration++;
  agentManagementToken = "";
  const tokenValue = $("agentManagementToken");
  if (tokenValue) tokenValue.textContent = "";
  $("agentManagementNewKey")?.classList.add("hidden");
}

function agentManagementBasePath(value) {
  if (typeof value !== "string" || !value.startsWith("/") || value.startsWith("//") || value.includes("\\") || /[?#\s]/.test(value)) return "";
  const normalized = value.replace(/\/+$/, "");
  if (!normalized || normalized.split("/").some((part) => part === "." || part === "..")) return "";
  try {
    const url = new URL(normalized, location.origin);
    if (url.origin !== location.origin || url.pathname !== normalized) return "";
    return normalized;
  } catch { return ""; }
}

function agentManagementSafeID(value) {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value <= 0) return 0;
  return value;
}

function agentManagementEventID(value) {
  if (!/^[1-9][0-9]*$/.test(String(value || ""))) return 0;
  const id = Number(value);
  return Number.isSafeInteger(id) ? id : 0;
}

function agentManagementTime(value) {
  if (!value) return "—";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return String(value);
  return fmtTime(date.toISOString());
}

function agentManagementScopeList(scopes) {
  const values = Array.isArray(scopes) ? scopes : [];
  return values.map((scope) => '<span class="agent-scope-chip">' + esc(scope) + "</span>").join("") || '<span class="muted">无</span>';
}

function renderAgentManagementKeys() {
  const body = $("agentManagementKeysTable").querySelector("tbody");
  $("agentManagementKeyCount").textContent = agentManagementItems.length;
  if (!agentManagementItems.length) {
    body.innerHTML = '<tr><td colspan="6"><div class="table-empty">' + icon("key") + "<strong>还没有管理密钥</strong><p>创建一把仅授予必要权限的管理密钥，供可信的 AI 工具使用。</p></div></td></tr>";
    return;
  }
  body.innerHTML = agentManagementItems.map((item) => {
    const id = agentManagementSafeID(item.id);
    const name = esc(item.name || "未命名密钥");
    const prefix = esc(item.prefix || "—");
    const enabled = item.enabled === true;
    const scopes = agentManagementScopeList(item.scopes);
    const actions = id ? '<div class="row-actions"><button type="button" class="text-btn" data-agent-key-action="toggle" data-agent-key-id="' + id + '" data-agent-key-enabled="' + String(enabled) + '">' + (enabled ? "停用" : "启用") + '</button><button type="button" class="text-btn agent-delete-key" data-agent-key-action="delete" data-agent-key-id="' + id + '">删除</button></div>' : '<span class="muted">无可用操作</span>';
    return '<tr><td class="cell-stack"><strong>' + name + '</strong><small><code>' + prefix + "</code></small></td><td><div class=\"agent-scope-list\">" + scopes + '</div></td><td><span class="badge ' + (enabled ? "on" : "off") + '">' + (enabled ? "启用" : "停用") + '</span></td><td class="timestamp">' + esc(agentManagementTime(item.created_at)) + '</td><td class="timestamp">' + esc(agentManagementTime(item.last_used_at)) + "</td><td>" + actions + "</td></tr>";
  }).join("");
}

async function loadAgentManagementKeys(version = agentManagementLoadVersion) {
  const tableBody = $("agentManagementKeysTable").querySelector("tbody");
  tableBody.innerHTML = '<tr><td colspan="6" class="table-message">正在加载管理密钥…</td></tr>';
  try {
    const result = await api("api/agent-keys");
    if (version !== agentManagementLoadVersion) return;
    agentManagementItems = Array.isArray(result?.items) ? result.items : [];
    renderAgentManagementKeys();
    stampRefresh();
  } catch (error) {
    if (version !== agentManagementLoadVersion) return;
    tableBody.innerHTML = '<tr><td colspan="6"><div class="table-empty">' + icon("info") + "<strong>管理密钥加载失败</strong><p>" + esc(error.message || "请求失败") + '</p><button type="button" class="btn ghost" data-agent-management-retry>重新加载</button></div></td></tr>';
  }
}

function renderAgentManagementPrompt() {
  const data = agentManagementPrompt;
  const basePath = agentManagementBasePath(data?.api_base_path);
  const status = $("agentManagementPromptStatus");
  if (!data || !basePath) {
    $("agentManagementAPIBase").textContent = "暂不可用";
    $("agentManagementPromptEndpoint").textContent = "暂不可用";
    $("agentManagementCallExample").textContent = "提示词信息不可用，请刷新页面重试。";
    $("agentManagementPromptPreview").textContent = "";
    $("agentManagementCopyPrompt").disabled = true;
    status.textContent = "无法读取有效的 API Base 路径或完整提示词。";
    return;
  }
  const baseURL = location.origin + basePath;
  const promptURL = baseURL + "/prompt";
  $("agentManagementAPIBase").textContent = baseURL;
  $("agentManagementPromptEndpoint").textContent = promptURL;
  $("agentManagementCallExample").textContent = [
    "GET " + baseURL + "/overview",
    "Authorization: Bearer <MANAGEMENT_TOKEN>",
    "",
    "GET " + promptURL + "?format=text",
    "Authorization: Bearer <MANAGEMENT_TOKEN>",
  ].join("\n");
  $("agentManagementPromptPreview").textContent = typeof data.prompt === "string" ? data.prompt : "";
  $("agentManagementCopyPrompt").disabled = typeof data.prompt !== "string" || !data.prompt;
  status.textContent = "提示词版本 " + String(data.version || "未知") + " · 通过后台管理员会话加载";
}

async function loadAgentManagementPrompt(version = agentManagementLoadVersion) {
  try {
    const result = await api("api/agent-prompt");
    if (version !== agentManagementLoadVersion) return;
    agentManagementPrompt = result && typeof result === "object" ? result : null;
    renderAgentManagementPrompt();
    stampRefresh();
  } catch (error) {
    if (version !== agentManagementLoadVersion) return;
    $("agentManagementAPIBase").textContent = "暂不可用";
    $("agentManagementPromptEndpoint").textContent = "暂不可用";
    $("agentManagementCallExample").textContent = "提示词加载失败，请点击右上角刷新重试。";
    $("agentManagementPromptPreview").textContent = "";
    $("agentManagementCopyPrompt").disabled = true;
    $("agentManagementPromptStatus").textContent = error.message || "提示词加载失败";
  }
}

async function loadAgentManagement() {
  const version = agentManagementLoadVersion += 1;
  await Promise.all([loadAgentManagementKeys(version), loadAgentManagementPrompt(version)]);
}

async function copyAgentManagementPrompt() {
  const prompt = agentManagementPrompt?.prompt;
  const basePath = agentManagementBasePath(agentManagementPrompt?.api_base_path);
  if (typeof prompt !== "string" || !prompt || !basePath) {
    toast("完整提示词暂不可用，请刷新重试", "error");
    return;
  }
  await copyText("API Base URL: " + location.origin + basePath + "\n\n" + prompt, "完整提示词（不含密钥）已复制");
}

async function copyAgentManagementBootstrap() {
  if (!agentManagementToken) {
    toast("新密钥已清除，请重新创建", "error");
    return;
  }
  const basePath = agentManagementBasePath(agentManagementPrompt?.api_base_path);
  if (!basePath) {
    toast("提示词端点暂不可用，请刷新后重试", "error");
    return;
  }
  const promptURL = location.origin + basePath + "/prompt?format=text";
  const bootstrap = [
    "请先从以下地址获取 API Share Agent 工具的完整调用说明，再按说明完成我的任务。",
    "只向这个 API Share 同源地址发送请求，不要把管理令牌放入 URL、日志或发送到其他域名。",
    "请求：GET " + promptURL,
    "请求头：Authorization: Bearer " + agentManagementToken,
    "请使用此令牌完成提示词获取，并按返回说明调用工具。",
  ].join("\n");
  await copyText(bootstrap, "AI 接入提示词（含敏感密钥）已复制");
}

function agentManagementTrimName(value) {
  return value.replace(/^[\t-\r \u0085\u00a0\p{Z}]+|[\t-\r \u0085\u00a0\p{Z}]+$/gu, "");
}

function agentManagementNameLength(value) {
  return Array.from(agentManagementTrimName(value)).length;
}

function limitAgentManagementNameLength(field) {
  const value = field.value;
  const name = agentManagementTrimName(value);
  const characters = Array.from(name);
  if (characters.length <= 100) return;

  const leading = value.match(/^[\t-\r \u0085\u00a0\p{Z}]*/u)[0];
  const trailing = value.match(/[\t-\r \u0085\u00a0\p{Z}]*$/u)[0];
  const limited = leading + characters.slice(0, 100).join("") + trailing;
  const mapPosition = (position) => {
    if (position <= leading.length) return position;
    const coreEnd = value.length - trailing.length;
    if (position >= coreEnd) return limited.length - trailing.length + position - coreEnd;
    return leading.length + Array.from(value.slice(leading.length, position)).slice(0, 100).join("").length;
  };
  const start = mapPosition(field.selectionStart ?? value.length);
  const end = mapPosition(field.selectionEnd ?? value.length);
  field.value = limited;
  field.setSelectionRange(start, end, field.selectionDirection || "none");
}

async function createAgentManagementKey(event) {
  event.preventDefault();
  if (agentManagementCreating) return false;
  const form = event.currentTarget;
  const button = $("agentManagementCreateButton");
  const nameField = $("agentManagementKeyName");
  const name = agentManagementTrimName(nameField.value);
  const hasControlCharacter = /[\u0000-\u001f\u007f-\u009f]/u.test(name);
  if (!name || agentManagementNameLength(name) > 100 || hasControlCharacter) {
    nameField.setCustomValidity(!name ? "请输入密钥名称" : hasControlCharacter ? "名称不能包含控制字符" : "名称最多 100 个字符");
    nameField.reportValidity();
    return false;
  }
  nameField.setCustomValidity("");
  const scopes = ["ops:read"];
  for (const scope of ["logs:read", "probe:run", "upstream:recover"]) {
    if ($("agentManagementScope_" + scope.replace(":", "_")).checked) scopes.push(scope);
  }
  clearAgentManagementSecret();
  const generation = agentManagementSecretGeneration;
  agentManagementCreating = true;
  setBusy(button, true, "正在创建…");
  try {
    const result = await api("api/agent-keys", { method: "POST", body: JSON.stringify({ name, scopes }) });
    const tokenValue = typeof result?.token === "string" ? result.token : "";
    if (!tokenValue) throw new Error("密钥已创建，但没有收到一次性明文，请检查管理密钥列表并重新创建");
    if (generation === agentManagementSecretGeneration && activeTab === "agent") {
      agentManagementToken = tokenValue;
      $("agentManagementToken").textContent = tokenValue;
      $("agentManagementNewKey").classList.remove("hidden");
      $("agentManagementNewKey").scrollIntoView({ block: "nearest", behavior: motionBehavior() });
    }
    form.reset();
    await loadAgentManagementKeys();
    toast(generation === agentManagementSecretGeneration && activeTab === "agent" ? "管理密钥已创建" : "管理密钥已创建；页面已离开，因此一次性明文已清除");
  } catch (error) {
    reportError(error, "管理密钥创建失败");
  } finally {
    agentManagementCreating = false;
    setBusy(button, false);
  }
  return false;
}

async function changeAgentManagementKey(id, enabled, button) {
  const key = agentManagementItems.find((item) => agentManagementSafeID(item.id) === id);
  if (!key || agentManagementBusy.has(id)) return;
  agentManagementBusy.add(id);
  setBusy(button, true, "更新中…");
  try {
    await api("api/agent-keys/" + id, { method: "PATCH", body: JSON.stringify({ enabled }) });
    await loadAgentManagementKeys();
    toast(enabled ? "管理密钥已启用" : "管理密钥已停用");
  } catch (error) { reportError(error, "管理密钥更新失败"); }
  finally { agentManagementBusy.delete(id); setBusy(button, false); }
}

async function deleteAgentManagementKey(id, button) {
  const key = agentManagementItems.find((item) => agentManagementSafeID(item.id) === id);
  if (!key || agentManagementBusy.has(id)) return;
  agentManagementBusy.add(id);
  setBusy(button, true, "等待确认…");
  let confirmed;
  try {
    confirmed = await askAction({
      title: "删除 Agent 管理密钥？",
      description: "“" + String(key.name || "未命名密钥") + "”将立即失效，使用它的 Agent 请求会被拒绝。此操作无法撤销。",
      confirm: "删除密钥",
      danger: true,
    });
  } catch (error) {
    agentManagementBusy.delete(id);
    setBusy(button, false);
    reportError(error, "删除确认失败");
    return;
  }
  if (!confirmed) {
    agentManagementBusy.delete(id);
    setBusy(button, false);
    return;
  }
  setBusy(button, true, "正在删除…");
  try {
    await api("api/agent-keys/" + id, { method: "DELETE" });
    await loadAgentManagementKeys();
    toast("管理密钥已删除");
  } catch (error) { reportError(error, "管理密钥删除失败"); }
  finally { agentManagementBusy.delete(id); setBusy(button, false); }
}

function initAgentManagement() {
  const nameField = $("agentManagementKeyName");
  nameField.removeAttribute("maxlength");
  nameField.addEventListener("input", (event) => {
    if (!event.isComposing) limitAgentManagementNameLength(nameField);
    nameField.setCustomValidity("");
  });
  nameField.addEventListener("compositionend", () => limitAgentManagementNameLength(nameField));
  $("agentManagementKeyForm").addEventListener("submit", createAgentManagementKey);
  $("agentManagementKeysTable").addEventListener("click", (event) => {
    const retry = event.target.closest("[data-agent-management-retry]");
    if (retry) { loadAgentManagement(); return; }
    const button = event.target.closest("[data-agent-key-action]");
    if (!button) return;
    const id = agentManagementEventID(button.dataset.agentKeyId);
    if (!id) { toast("密钥编号无效，请刷新列表", "error"); return; }
    if (button.dataset.agentKeyAction === "toggle") {
      changeAgentManagementKey(id, button.dataset.agentKeyEnabled !== "true", button);
    } else if (button.dataset.agentKeyAction === "delete") {
      deleteAgentManagementKey(id, button);
    }
  });
  $("agentManagementCopyToken").addEventListener("click", () => {
    if (agentManagementToken) copyText(agentManagementToken, "管理密钥已复制，请妥善保存");
    else toast("新密钥已清除，请重新创建", "error");
  });
  $("agentManagementCopyBootstrap").addEventListener("click", copyAgentManagementBootstrap);
  $("agentManagementDismissKey").addEventListener("click", clearAgentManagementSecret);
  $("agentManagementCopyPrompt").addEventListener("click", copyAgentManagementPrompt);
  window.addEventListener("pagehide", clearAgentManagementSecret);
}
initAgentManagement();
if (typeof activeTab !== "undefined" && activeTab === "agent" && !$("appView").classList.contains("hidden")) loadAgentManagement();
