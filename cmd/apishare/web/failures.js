// Failure events have their own retention and may not match final request counts.
let failureLogsCache = [];
let failureLogSettingsCache = { enabled: true, max_mb: 32, entry_kib: 64, full_content: false };
let failureLogSelected = "";
let failureLogRequestVersion = 0, failureDetailVersion = 0;
let failureView = "groups", failureGroup = null, failureTrace = "";
let failurePageCache = null, failureListController = null, failureDetailController = null;
let failureDetailName = "";
const failureFields = [["start", "failureStart"], ["end", "failureEnd"], ["model", "failureModel"], ["channel", "failureChannel"], ["kind", "failureKind"]];

function initFailures() {
  warnFullContentScope();
  $("failureDetailDialog").addEventListener("cancel", (event) => {
    event.preventDefault();
    closeFailurePanel();
  });
}

function warnFullContentScope() {
  const note = $("failureLogSettingsNote");
  if (!note) return;
  note.textContent = $("failureLogFullContent").value === "true"
    ? "完整原文会保存请求体、响应体以及 Authorization 等请求头，仅在你需要精确复现问题期间开启。请求强制脱敏策略优先，命中时仍不保存正文与请求头，但保留安全的失败原因。"
    : "脱敏模式下保存结构、状态码、错误类型与安全的错误摘要；请求强制脱敏时不保存正文与请求头，但保留安全的失败原因。";
}

function failureLogSettingsFromCache() {
  $("failureLogEnabled").value = failureLogSettingsCache.enabled ? "true" : "false";
  $("failureLogMaxMB").value = String(failureLogSettingsCache.max_mb);
  $("failureLogEntryKiB").value = String(failureLogSettingsCache.entry_kib);
  $("failureLogFullContent").value = String(failureLogSettingsCache.full_content);
  warnFullContentScope();
}

function toggleFailureSettings() {
  const panel = $("failureLogSettingsPanel");
  const open = panel.classList.contains("hidden");
  panel.classList.toggle("hidden", !open);
  $("failureLogSettingsButton").setAttribute("aria-expanded", String(open));
}

async function saveFailureSettings(changedField = "") {
  const error = $("failureLogSettingsError");
  error.classList.add("hidden");
  const body = {
    enabled: $("failureLogEnabled").value === "true",
    max_mb: Number($("failureLogMaxMB").value),
    full_content: $("failureLogFullContent").value === "true",
  };
  // Let the server apply the mode-specific default. Sending the current value
  // here would make it look explicitly pinned and prevent the default change.
  if (changedField !== "full_content") body.entry_kib = Number($("failureLogEntryKiB").value);
  if (!Number.isInteger(body.max_mb) || body.max_mb < 1 || body.max_mb > 16384) {
    error.textContent = "最多保存容量需在 1 到 16384 MB 之间";
    error.classList.remove("hidden");
    return;
  }
  if (body.entry_kib !== undefined && (!Number.isInteger(body.entry_kib) || body.entry_kib < 1 || body.entry_kib > 1024)) {
    error.textContent = "单条记录上限需在 1 到 1024 KiB 之间";
    error.classList.remove("hidden");
    return;
  }
  try {
    const saved = await api("api/failure-logs/settings", { method: "PUT", body: JSON.stringify(body) });
    failureLogSettingsCache = { enabled: saved.enabled, max_mb: saved.max_mb, entry_kib: saved.entry_kib, full_content: saved.full_content };
    failureLogSettingsFromCache();
    await loadFailureLogs(1);
  } catch (err) {
    error.textContent = err.message || "保存失败";
    error.classList.remove("hidden");
  }
}

function setFailureView(view) {
  failureView = view;
  applyFailureFilters();
}

function applyFailureFilters() {
  failureGroup = null;
  failureLogSelected = "";
  return loadFailureLogs(1);
}

function clearFailureTrace() {
  failureTrace = "";
  applyFailureFilters();
}

function resetFailureFilters() {
  $("failureFilters").reset();
  clearFailureTrace();
}

function inspectFailures(log) {
  return investigate("failures", () => {
    const restore = rememberFailureView();
    $("failureFilters").reset();
    failureTrace = log.trace_id || "";
    if (!failureTrace) $("failureModel").value = log.model;
    failureView = "records";
    failureLogSelected = "";
    failureGroup = null;
    failuresPage = 1;
    return () => restore(false);
  });
}

function rememberFailureView() {
  const fields = [...failureFields.map(([, id]) => id), "failureLogPageSize"].map((id) => [id, $(id).value]);
  const group = failureGroup, trace = failureTrace, view = failureView, page = failuresPage;
  const selected = failureLogSelected, data = failurePageCache, top = $("failureLogList").scrollTop;
  const panel = $("failureDetailDialog").open, detailTop = $("failureLogDetail").scrollTop;
  return async (visible = true) => {
    failureGroup = group; failureTrace = trace; failureView = view; failuresPage = page;
    failureLogSelected = selected;
    failurePageCache = data;
    failureLogsCache = data?.items || [];
    renderFailureControls(data);
    for (const [id, value] of fields) $(id).value = value;
    if (!visible) return;
    if (!data) return loadFailureLogs(page, selected);
    const pending = renderFailureLogList(data, selected, panel);
    $("failureLogList").scrollTop = top;
    await pending;
    if (activeTab !== "failures" || selected !== failureLogSelected) return;
    if (!panel) focusFailureRow();
    $("failureLogDetail").scrollTop = detailTop;
  };
}

async function showFailureGroup(name) {
  const row = failureLogsCache.find((item) => item.name === name);
  if (!row?.count || name !== failureDetailName) return;
  failureGroup = { name, page: failuresPage, top: $("failureLogList").scrollTop };
  closeFailurePanel(false);
  await loadFailureLogs(1, name);
  focusFailureRow();
}

async function backToFailureGroups() {
  const group = failureGroup;
  if (!group) return;
  failureGroup = null;
  await loadFailureLogs(group.page, group.name);
  $("failureLogList").scrollTop = group.top;
  focusFailureRow();
}

function renderFailureControls(data) {
  const grouped = failureView === "groups" && !failureGroup;
  for (const [id, active] of [["failureGroups", grouped], ["failureRecords", !grouped]]) {
    $(id).classList.toggle("active", active);
    $(id).setAttribute("aria-pressed", String(active));
  }
  $("failureGroupBack").classList.toggle("hidden", !failureGroup);
  $("failureTraceFilter").classList.toggle("hidden", !failureTrace);
  $("failureTraceFilter").textContent = "请求编号 · " + failureTrace + " ×";
  if (!data) return;
  const kind = $("failureKind"), current = kind.value;
  const kinds = new Set(data.kinds || []);
  if (current) kinds.add(current);
  kind.replaceChildren(new Option("全部类型", ""), ...[...kinds].map((value) => new Option(value, value)));
  kind.value = current;
  const models = new Set([...(modelOverviewCache?.models || []).map((item) => item.model), ...failureLogsCache.map((item) => item.model)]);
  const channels = new Set([...upsCache.map((item) => item.name), ...failureLogsCache.map((item) => item.channel)]);
  for (const [id, options] of [["failureModels", models], ["failureChannels", channels]]) {
    $(id).replaceChildren(...[...options].filter(Boolean).sort().map((value) => new Option(value, value)));
  }
}

// A detail is actionable only after the matching file has finished loading.
// Invalidate even when reselecting the same file (A -> B -> A).
function clearFailureDetail(message) {
  failureDetailVersion++;
  failureDetailController?.abort();
  failureDetailController = null;
  failureDetailName = "";
  $("failureLogDetail").innerHTML = '<div class="failure-detail-empty">' + esc(message) + '</div>';
}

function leaveFailureView() {
  failureLogRequestVersion++;
  failureListController?.abort();
  $("failureLogList").inert = false;
  $("failureLogList").setAttribute("aria-busy", "false");
  closeFailurePanel(false);
  clearFailureDetail("请选择记录");
}

async function loadFailureLogs(page = failuresPage, selected = failureLogSelected) {
  const version = ++failureLogRequestVersion;
  clearFailureDetail("正在读取列表…");
  $("failureLogList").inert = true;
  failureLogSelected = selected;
  failureListController?.abort();
  failureListController = new AbortController();
  const size = Number($("failureLogPageSize").value) || 50;
  const target = Math.max(1, Number(page) || 1);
  const query = new URLSearchParams({limit: size, offset: (target - 1) * size, view: failureGroup ? "records" : failureView});
  if (failureGroup) query.set("group", failureGroup.name);
  if (failureTrace) query.set("request_id", failureTrace);
  for (const [field, id] of failureFields) {
    const value = $(id).value.trim();
    if (value) query.set(field, field === "start" || field === "end" ? logDateISO(value, field === "end", false) : value);
  }
  renderFailureControls();
  $("failureLogSummary").textContent = "正在查找失败事件…";
  if (!failureLogsCache.length) $("failureLogList").textContent = "";
  $("failureLogList").setAttribute("aria-busy", "true");
  try {
    const data = await api("api/failure-logs?" + query, {signal: failureListController.signal});
    if (version !== failureLogRequestVersion) return;
    if (target > 1 && (target - 1) * size >= data.total) return loadFailureLogs(Math.max(1, Math.ceil(data.total / size)), selected);
    failureLogsCache = data.items || [];
    failurePageCache = data;
    if (failuresPage !== target || !failureLogSelected) $("failureLogList").scrollTop = 0;
    failuresPage = target;
    saveConsoleView("failures");
    failureLogSettingsCache = { ...failureLogSettingsCache, ...(data.settings || {}), enabled: Boolean(data.enabled) };
    failureLogSettingsFromCache();
    renderFailureControls(data);
    return renderFailureLogList(data, selected);
  } catch (err) {
    if (version !== failureLogRequestVersion || err.name === "AbortError") return;
    failureLogSelected = "";
    failurePageCache = null;
    failureLogsCache = [];
    $("failureLogSummary").textContent = "查找失败";
    $("failureLogList").innerHTML = '<div class="failure-empty">' + esc(err.message || "无法加载失败记录") + '</div>';
    $("failureLogDetail").replaceChildren();
    $("failureLogDetail").hidden = $("failureLogPager").hidden = true;
    $("failureLogPrev").disabled = $("failureLogNext").disabled = true;
    $("failureLogRange").textContent = "";
  } finally {
    if (version === failureLogRequestVersion) {
      $("failureLogList").inert = false;
      $("failureLogList").setAttribute("aria-busy", "false");
    }
  }
}

function renderFailureLogList(data, selected = failureLogSelected, showPanel = false) {
  const items = data.items || [];
  const total = data.total || 0, stored = data.stored ?? total;
  const grouped = failureView === "groups" && !failureGroup && data.matched !== undefined;
  const size = Number($("failureLogPageSize").value) || 50;
  $("navFailureCount").hidden = stored === 0;
  $("failureLogDetail").hidden = !items.length;
  $("failureLogPager").hidden = total <= 50 && failuresPage === 1;
  $("navFailureCount").textContent = stored > 999 ? "999+" : String(stored);
  const unit = grouped ? "组" : "条";
  const result = grouped ? "筛选后 " + data.matched + " 条事件，按模型、原因和北京时间整点小时分为 " + total + " 组，次数最多的在前" :
    (failureGroup ? "本组 " : "筛选后 ") + total + " 条事件";
  $("failureLogSummary").textContent = result + " · 已保存 " + stored + " 条" +
    (data.enabled ? " · 最多保存 " + failureLogSettingsCache.max_mb + " MB" : " · 已关闭记录，历史事件仍可查看") +
    (data.skipped ? " · " + data.skipped + " 条无法读取" : "");
  $("failureLogPage").textContent = String(failuresPage);
  $("failureLogPrev").disabled = failuresPage <= 1;
  $("failureLogNext").disabled = failuresPage * size >= total;
  const from = (failuresPage - 1) * size + 1;
  $("failureLogRange").textContent = total ? "第 " + from + "–" + Math.min(failuresPage * size, total) + " " + unit + "，共 " + total + " " + unit : "";
  failureLogSelected = items.some((item) => item.name === selected) ? selected : "";
  if (!failureLogSelected) clearFailureDetail(grouped ? "选择分组查看最近一次失败样本和组内明细。" : "选择一条记录查看失败详情。");
  if (!items.length) {
    $("failureLogList").innerHTML = '<div class="failure-empty">' + (failureTrace ? "没有保存对应事件。记录可能已过期，或请求发生时未开启诊断。" : stored ? "没有匹配的失败事件，请调整筛选条件。" : "暂无失败记录。") + '</div>';
    return;
  }
  $("failureLogList").innerHTML = items.map((item) => {
    const active = item.name === failureLogSelected;
    return `<button type="button" class="failure-row${active ? " active" : ""}" aria-pressed="${active}" data-failure="${esc(item.name)}" onclick="openFailureLog(this.dataset.failure)">
      <span class="failure-row-top"><span class="failure-kind">${esc(item.failure_kind || "unknown")}</span><span class="failure-status">${esc(item.gateway_status || 0)}</span>
      ${item.count ? `<strong class="failure-count">${item.count} 次</strong>` : ""}</span>
      <span class="failure-row-model">${esc(item.model || "（未识别模型）")}</span>
      <span class="failure-row-summary">${esc(failureLogSummary(item.summary, item.failure_kind) || item.route || "")}</span>
      <span class="failure-row-meta">${item.count ? "最近一次 " : ""}${esc(failureLogTime(item.time))}${item.count ? " · 查看样本" : ` · ${esc(item.channel || "未分配上游")} · ${fmtFailureDuration(item.duration_ms)} · ${fmtFailureSize(item.size)}`}</span>
    </button>`;
  }).join("");
  if (failureLogSelected) return openFailureLog(failureLogSelected, showPanel);
}

function fmtFailureDuration(ms) {
  const value = Number(ms) || 0;
  return value >= 1000 ? (value / 1000).toFixed(2) + " s" : value + " ms";
}

function fmtFailureSize(bytes) {
  const value = Number(bytes) || 0;
  return value >= 1024 ? (value / 1024).toFixed(1) + " KB" : value + " B";
}

function failureLogTime(value) {
  if (!value) return "";
  return new Date(value).toLocaleString("zh-CN", { timeZone: "Asia/Shanghai", hour12: false });
}

function showFailurePanel() {
  const panel = $("failureDetailDialog");
  if (!matchMedia("(max-width: 1100px)").matches || panel.open) return;
  panel.append($("failureLogDetail"));
  panel.showModal();
  syncModalLock();
  $("failureDialogHeading").focus({preventScroll: true});
}

function focusFailureRow() {
  const row = $("failureLogList").querySelector(".active");
  row?.focus({preventScroll: true});
  row?.scrollIntoView({block: "nearest"});
}

function closeFailurePanel(restore = true) {
  const panel = $("failureDetailDialog");
  if (!panel.open) return;
  panel.close();
  $("failureLayout").append($("failureLogDetail"));
  syncModalLock();
  if (restore) focusFailureRow();
}

async function openFailureLog(name, showPanel = true) {
  if (!name || !failureLogsCache.some((item) => item.name === name)) return;
  clearFailureDetail("正在读取…");
  const version = failureDetailVersion;
  failureDetailController = new AbortController();
  failureLogSelected = name;
  document.querySelectorAll("[data-failure]").forEach((row) => {
    const matched = row.dataset.failure === name;
    row.classList.toggle("active", matched);
    row.setAttribute("aria-pressed", String(matched));
  });
  const detail = $("failureLogDetail");
  if (showPanel) showFailurePanel();
  detail.scrollTop = 0;
  try {
    const entry = await api("api/failure-logs/" + encodeURIComponent(name), {signal: failureDetailController.signal});
    if (failureLogSelected !== name || version !== failureDetailVersion) return;
    if (entry.name !== name) throw new Error("返回的记录与所选文件不一致，请刷新重试");
    renderFailureLogDetail(entry);
    failureDetailName = entry.name;
  } catch (err) {
    if (failureLogSelected !== name || version !== failureDetailVersion) return;
    detail.innerHTML = `<div class="failure-detail-empty">${esc(err.message || "无法读取该记录")}</div>`;
  }
}

function renderHeaderTable(headers) {
  const rows = Object.entries(headers || {});
  if (!rows.length) return '<p class="failure-muted">没有可显示的请求头</p>';
  return `<div class="failure-headers">${rows.map(([name, value]) => {
    const sensitive = /^(authorization|proxy-authorization|cookie|x-api-key|api-key)$/i.test(name);
    return `<div class="failure-header-row"><span class="failure-header-name">${esc(name)}</span><span class="failure-header-value${sensitive ? " is-sensitive" : ""}">${esc(value)}</span></div>`;
  }).join("")}</div>`;
}

function isLegacyFailureRedactionSummary(summary) {
  return summary === "upstream request failed; response omitted by request redaction policy";
}

function failureLogSummary(summary, kind) {
  return isLegacyFailureRedactionSummary(summary)
    ? (kind || "unknown") + "（旧记录未保存具体错误信息）"
    : (summary || "");
}

function renderFailureLogDetail(entry) {
  const request = entry.request || {};
  const upstream = entry.upstream || {};
  const bodyText = request.body && Object.keys(request.body).length
    ? JSON.stringify(request.body, null, 2)
    : (request.raw_body || "");
  const upstreamText = upstream.body || "";
  const rejection = entry.redaction_rejection;
  const contentOmitted = entry.content_omitted_reason === "request_redaction_policy"
    || isLegacyFailureRedactionSummary(upstream.summary);
  const summary = failureLogSummary(upstream.summary, upstream.failure_kind || upstream.error_type);
  const parts = [];
  parts.push(`<div class="failure-detail-head">
    <div><span class="failure-kind">${esc(upstream.failure_kind || upstream.error_type || "unknown")}</span><h2>${esc(request.model || "（未识别模型）")}</h2>
    <p class="failure-muted">${esc(request.method || "")} ${esc(request.route || "")} · ${esc(failureLogTime(entry.time))}</p></div>
    <button type="button" class="btn ghost" data-record="${esc(entry.name)}" onclick="deleteFailureLog(this.dataset.record)" aria-label="删除这条失败记录"><svg class="icon" aria-hidden="true"><use href="#i-close"/></svg> 删除</button>
  </div>`);
  if (summary) parts.push(`<section class="failure-section"><h3>失败摘要</h3><p class="failure-summary-text">${esc(summary)}</p></section>`);
  const group = failureLogsCache.find((item) => item.name === entry.name && item.count);
  parts.push(`<div class="failure-links">
    ${group ? `<button type="button" class="btn mini ghost" data-record="${esc(entry.name)}" onclick="showFailureGroup(this.dataset.record)">查看本组明细（${group.count}）</button>` : ""}
    ${request.model ? `<button type="button" class="text-btn" data-model="${esc(request.model)}" onclick="inspectModel(this.dataset.model)">查看模型来源</button>` : ""}
    ${upstream.channel_id ? `<button type="button" class="text-btn" data-id="${esc(upstream.channel_id)}" onclick="inspectUpstream(Number(this.dataset.id))">查看上游</button>` : ""}
    ${entry.request_id ? `<button type="button" class="text-btn" data-trace="${esc(entry.request_id)}" onclick="openRelatedLogs({trace:this.dataset.trace})">查看关联请求</button>` : ""}
  </div>`);
  parts.push(`<div class="failure-facts">
    <div><span>请求编号</span><strong class="failure-mono">${esc(entry.request_id || "—")}</strong></div>
    <div><span>网关状态</span><strong>${esc(entry.gateway_status || 0)}</strong></div>
    <div><span>上游状态</span><strong>${esc(upstream.http_status || "—")}</strong></div>
    ${rejection ? `<div><span>脱敏拦截阶段</span><strong>${esc(redactionStageLabel(rejection.stage))}</strong></div><div><span>脱敏错误码</span><strong class="failure-mono">${esc(rejection.code)}</strong></div>` : ""}
    <div><span>耗时</span><strong>${fmtFailureDuration(entry.duration_ms)}</strong></div>
    <div><span>上游</span><strong>${esc(upstream.channel || "—")}</strong></div>
    <div><span>上游模型</span><strong>${esc(upstream.model || "—")}</strong></div>
  </div>`);
  if (contentOmitted) parts.push('<p class="failure-muted">正文与请求头因请求强制脱敏策略未保存；这不是失败原因，切换“完整原文”也不会覆盖该策略。已省略的内容无法恢复。</p>');
  const requestCut = !contentOmitted && (request.truncated || request.raw_body_truncated);
  const cutoffNote = entry.truncated_reason === "entry_limit" || entry.truncated
    ? '<p class="failure-warning">该记录因超过单条记录上限而被压缩，正文可能仅保留开头部分或被省略。</p>' : "";
  const requestEmptyNote = contentOmitted
    ? "请求正文因请求强制脱敏策略未保存。"
    : request.redacted
      ? "脱敏保存模式下未保存请求正文。若无强制脱敏策略限制，可切换“完整原文”后重试；不会恢复已有记录。"
      : "该记录没有保存请求正文。";
  const upstreamEmptyNote = rejection
    ? "网关已在该阶段拦截请求。"
    : contentOmitted
    ? "上游响应正文因请求强制脱敏策略未保存，不代表上游没有返回正文。"
    : "该记录没有保存上游响应正文。";
  const upstreamCut = !contentOmitted && (upstream.body_truncated || upstream.truncated);
  parts.push(`<section class="failure-section"><h3>请求体${contentOmitted ? ' <span class="failure-badge">未保存</span>' : requestCut ? ' <span class="failure-badge">已截断</span>' : ""}</h3>
    ${cutoffNote}
    ${bodyText ? `<pre class="failure-pre">${esc(bodyText)}</pre>` : `<p class="failure-muted">${esc(requestEmptyNote)}</p>`}</section>`);
  parts.push(`<section class="failure-section"><h3>上游返回${contentOmitted ? ' <span class="failure-badge">未保存</span>' : upstreamCut ? ' <span class="failure-badge">已截断</span>' : ""}</h3>
    ${upstreamText ? `<pre class="failure-pre">${esc(upstreamText)}</pre>` : `<p class="failure-muted">${esc(upstreamEmptyNote)}</p>`}</section>`);
  parts.push(`<section class="failure-section"><h3>请求头</h3>${contentOmitted ? '<p class="failure-muted">请求头因请求强制脱敏策略未保存。</p>' : renderHeaderTable(request.headers)}</section>`);
  parts.push(`<section class="failure-section"><h3>原始记录</h3><pre class="failure-pre">${esc(JSON.stringify(entry, null, 2))}</pre></section>`);
  $("failureLogDetail").innerHTML = parts.join("");
}

async function deleteFailureLog(name) {
  const version = failureDetailVersion;
  const current = () => name && name === failureDetailName && name === failureLogSelected && version === failureDetailVersion;
  if (!current()) return;
  const row = failureLogsCache.find((item) => item.name === name);
  if (!row || !await askAction({
    title: "删除这条失败记录？",
    description: (row.model || "未识别模型") + " · " + failureLogTime(row.time) + "\n记录文件 " + name + "\n仅删除这一条记录，删除后无法恢复。",
    confirm: "删除", danger: true,
  }) || !current()) return;
  clearFailureDetail("正在删除这条记录…");
  const deletingVersion = failureDetailVersion;
  try {
    await api("api/failure-logs/" + encodeURIComponent(name), { method: "DELETE" });
    if (deletingVersion !== failureDetailVersion) return;
    closeFailurePanel(false);
    if (failureGroup?.name === name) {
      const page = failureGroup.page;
      failureGroup = null;
      return loadFailureLogs(page, "");
    }
    await loadFailureLogs(failuresPage, "");
  } catch (err) {
    if (deletingVersion === failureDetailVersion) await openFailureLog(name, false);
    toast(err.message || "删除失败", "error");
  }
}
