/* Request records: server-wide filters, configurable columns and detail drawer. */
const logColumnDefinitions = [
  ["time", "时间", 73], ["status", "状态", 76], ["model", "模型", 142], ["performance", "耗时 / 首 Token", 112], ["cost", "费用", 70],
  ["upstream", "上游", 90], ["key", "密钥", 64], ["ip", "请求 IP", 99], ["client", "客户端", 88], ["tokens", "Tokens", 89],
];
let visibleLogColumns = new Set(logColumnDefinitions.map(([id]) => id));
try {
  const hasV2 = localStorage.getItem("apishare_log_columns_v2");
  const saved = JSON.parse(hasV2 || localStorage.getItem("apishare_log_columns"));
  if (Array.isArray(saved)) {
    const list = hasV2 ? saved : saved.concat("ip");
    visibleLogColumns = new Set(list.filter((id) => logColumnDefinitions.some(([name]) => name === id)).concat("time", "status"));
  }
} catch { /* Ignore a stale or malformed display preference. */ }
let logPeriod = "today", logSearchTimer = null, logAbortController = null, ipStatsTimer = null, ipStatsAbortController = null;
const logFeatures = new Set();
const logFilterFields = [
  ["q", "logSearch", "搜索"], ["status", "logStatusFilter", "状态"], ["key_id", "logKeyFilter", "密钥"],
  ["ip", "logIPFilter", "IP"], ["upstream_id", "logUpstreamFilter", "上游"], ["model", "logModelFilter", "模型"],
  ["client_id", "logClientFilter", "客户端"], ["client_version", "logClientVersionFilter", "版本"],
];
let logTraceID = "";
let logDetailRecord = null, logDetailTab = "overview";

function logDateISO(value, end = false, exact = logPeriod === "exact") {
  if (!value) return "";
  const seconds = exact ? (value.slice(16, 19) || ":00") : end ? ":59" : ":00";
  return value.slice(0, 16) + seconds + "+08:00";
}
function logInputTime(date, exact = false) { return fmtTime(date.toISOString()).slice(0, exact ? 19 : 16).replace(" ", "T"); }
function updateLogPeriods() {
  for (const id of ["logStart", "logEnd"]) $(id).step = logPeriod === "exact" ? "1" : "60";
  document.querySelectorAll("[data-log-period]").forEach((button) => button.setAttribute("aria-pressed", String(button.dataset.logPeriod === logPeriod)));
}
function setLogPeriod(period, reload = true) {
  logPeriod = period;
  const today = dateKey(new Date());
  let first = today, last = today;
  const [year, month, day] = today.split("-").map(Number);
  if (period === "week") {
    const weekday = new Date(today + "T12:00:00+08:00").getUTCDay();
    first = addDays(today, -((weekday + 6) % 7)); last = addDays(first, 6);
  }
  if (period === "month") {
    first = `${year}-${String(month).padStart(2, "0")}-01`;
    last = new Date(Date.UTC(year, month, 0)).toISOString().slice(0, 10);
  }
  $("logStart").value = first + "T00:00";
  $("logEnd").value = last + "T23:59";
  $("logDateError").classList.add("hidden");
  updateLogPeriods();
  if (reload) loadLogs(1);
}
function shiftLogPeriod(direction) {
  if (!$("logStart").value || !$("logEnd").value) { setLogPeriod("today"); return; }
  const start = new Date(logDateISO($("logStart").value)), end = new Date(logDateISO($("logEnd").value));
  if (start > end) { changeLogDates(); return; }
  if (logPeriod === "month") {
    const [year, month] = $("logStart").value.split("T")[0].split("-").map(Number);
    const first = new Date(Date.UTC(year, month - 1 + direction, 1));
    const last = new Date(Date.UTC(year, month + direction, 0));
    $("logStart").value = first.toISOString().slice(0, 10) + "T00:00";
    $("logEnd").value = last.toISOString().slice(0, 10) + "T23:59";
  } else {
    const exact = logPeriod === "exact";
    const duration = end.getTime() - start.getTime() + (exact ? 1000 : 60000);
    $("logStart").value = logInputTime(new Date(start.getTime() + duration * direction), exact);
    $("logEnd").value = logInputTime(new Date(end.getTime() + duration * direction), exact);
  }
  updateLogPeriods(); loadLogs(1);
}
function changeLogDates() { if (logPeriod !== "exact") logPeriod = "custom"; updateLogPeriods(); loadLogs(1); }
function logQueryParams(page = 1) {
  const params = new URLSearchParams({page: String(Math.max(1, page)), size: $("logPageSize").value});
  const start = logDateISO($("logStart").value), end = logDateISO($("logEnd").value, true);
  if (start && end && new Date(start) > new Date(end)) throw new Error("开始时间不能晚于结束时间");
  if (start) params.set("start", start);
  if (end) params.set("end", end);
  if (logTraceID) params.set("trace_id", logTraceID);
  for (const [field, id] of logFilterFields) {
    const value = $(id).value.trim(); if (value) params.set(field, value);
  }
  if (logFeatures.size) params.set("features", [...logFeatures].join(","));
  return params;
}
async function loadLogs(page = 1) {
  clearTimeout(logSearchTimer);
  syncLogFilters();
  if (page === 1 && $("logIPStatsPanel") && !$("logIPStatsPanel").classList.contains("hidden")) loadIPStats();
  let params;
  try { params = logQueryParams(page); }
  catch (error) {
    requestVersions.logs = (requestVersions.logs || 0) + 1;
    if (logAbortController) logAbortController.abort();
    $("logsTable").setAttribute("aria-busy", "false");
    $("logDateError").textContent = error.message; $("logDateError").classList.remove("hidden"); return;
  }
  $("logDateError").classList.add("hidden");
  const version = requestVersions.logs = (requestVersions.logs || 0) + 1;
  if (logAbortController) logAbortController.abort();
  logAbortController = new AbortController();
  $("logsTable").setAttribute("aria-busy", "true");
  if (!logsCache.length) $("logsTable").querySelector("tbody").innerHTML = '<tr><td colspan="' + visibleLogColumns.size + '" class="table-message" role="status">正在加载调用日志…</td></tr>';
  loadClientOptions().catch((error) => reportError(error, "客户端选项加载失败"));
  $("logPrev").disabled = true; $("logNext").disabled = true;
  try {
    const result = await api("api/logs?" + params, {signal: logAbortController.signal});
    if (version !== requestVersions.logs) return;
    const last = Math.max(1, Math.ceil(result.total / result.size));
    if (result.page > last && page > last) return loadLogs(last);
    logsPage = result.page; logsCache = result.items || [];
    saveConsoleView("logs");
    $("logPage").textContent = result.page;
    $("logTotal").textContent = number(result.total) + " 条记录";
    $("logRange").textContent = result.total ? "第 " + ((result.page - 1) * result.size + 1) + "–" + Math.min(result.page * result.size, result.total) + " 条，共 " + number(result.total) + " 条" : "暂无调用记录";
    $("logPrev").disabled = result.page <= 1;
    $("logNext").disabled = result.page * result.size >= result.total;
    const summary = result.summary;
    $("logQuerySummary").textContent = summary ? "成功 " + number(summary.successes) + " / " + number(summary.calls) + " 次，" + number(summary.prompt_tokens + summary.completion_tokens) + " Tokens，" + fmtUSD(summary.cost_usd) : "";
    $("logUpdated").textContent = "更新于 " + new Date().toLocaleTimeString("zh-CN", {timeZone: "Asia/Shanghai", hour12: false});
    renderLogs(); stampRefresh();
  } catch (error) {
    if (error.name === "AbortError" || version !== requestVersions.logs) return;
    logsCache = [];
    $("logTotal").textContent = "加载失败"; $("logRange").textContent = "请刷新后重试"; $("logQuerySummary").textContent = "";
    errorRow("logsTable", visibleLogColumns.size, error); reportError(error, "日志加载失败");
  } finally { if (version === requestVersions.logs) $("logsTable").setAttribute("aria-busy", "false"); }
}
function scheduleLogSearch() {
  // Invalidate pending results immediately; debounce only the next request.
  requestVersions.logs = (requestVersions.logs || 0) + 1;
  if (logAbortController) logAbortController.abort();
  clearTimeout(logSearchTimer); logSearchTimer = setTimeout(() => loadLogs(1), 300);
}
async function refreshLogs() {
  setBusy($("logRefreshButton"), true, "刷新中…");
  try { await loadLogs(logsPage); } finally { setBusy($("logRefreshButton"), false); }
}
function syncLogFilters() {
  document.querySelectorAll("[data-log-feature]").forEach((button) => {
    const feature = button.dataset.logFeature;
    button.setAttribute("aria-pressed", String(feature === "failed" ? $("logStatusFilter").value === "failed" : logFeatures.has(feature)));
  });
  const active = $("logActiveFilters");
  active.replaceChildren();
  function chip(label, clear) {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = label + " ×";
    button.setAttribute("aria-label", "清除" + label);
    button.onclick = () => { clear(); loadLogs(1); };
    active.append(button);
  }
  for (const [, id, label] of logFilterFields) {
    const field = $(id);
    if (field.value.trim()) chip(label + " · " + (field.selectedOptions?.[0]?.textContent || field.value), () => { field.value = ""; });
  }
  if (logTraceID) chip("请求编号 · " + logTraceID, () => { logTraceID = ""; });
  if (logPeriod === "exact") {
    const time = document.createElement("span");
    time.textContent = "北京时间 " + [$("logStart").value, $("logEnd").value].map((v) => v ? logDateISO(v).slice(0, 19).replace("T", " ") : "不限").join(" 至 ");
    active.prepend(time);
  }
  active.classList.toggle("hidden", !active.childElementCount);
}
function toggleLogFeature(feature) {
  if (feature === "failed") {
    const status = $("logStatusFilter");
    status.value = status.value === "failed" ? "" : "failed";
  } else if (logFeatures.has(feature)) logFeatures.delete(feature);
  else logFeatures.add(feature);
  loadLogs(1);
}
function populateLogFilterOptions() {
  for (const [id, items, label] of [["logKeyFilter", keysCache, "全部密钥"], ["logUpstreamFilter", upsCache, "全部上游"]]) {
    const field = $(id), selected = field.value;
    field.replaceChildren(new Option(label, ""));
    items.forEach((item) => field.add(new Option(item.name || "#" + item.id, String(item.id))));
    if (selected && !items.some((item) => String(item.id) === selected)) field.add(new Option("已删除配置 #" + selected, selected));
    field.value = selected;
  }
}
function toggleLogFilters() {
  const panel = $("logAdvancedFilters"), opening = panel.classList.contains("hidden");
  populateLogFilterOptions();
  panel.classList.toggle("hidden", !opening); $("logFilterButton").setAttribute("aria-expanded", String(opening));
  if (opening) $("logStatusFilter").focus();
}
function resetLogFilters(reload = true) {
  for (const [, id] of logFilterFields) $(id).value = "";
  logFeatures.clear();
  logTraceID = "";
  if (reload) loadLogs(1);
}

function rememberLogView() {
  const fields = ["logStart", "logEnd", "logPageSize", ...logFilterFields.map(([, id]) => id)];
  const values = fields.map((id) => [id, $(id).value]);
  const features = [...logFeatures], period = logPeriod, trace = logTraceID, page = logsPage;
  const detailID = logDetailRecord?.id, detailTab = logDetailTab, scroll = $("logDetailBody").scrollTop;
  const expanded = $("logFilterButton").getAttribute("aria-expanded") === "true";
  const showIP = !$("logIPStatsPanel").classList.contains("hidden");
  const left = $("logsTable").parentElement.scrollLeft;
  return async (visible = true) => {
    for (const [id, value] of values) $(id).value = value;
    logFeatures.clear();
    features.forEach((feature) => logFeatures.add(feature));
    logPeriod = period;
    logTraceID = trace;
    updateLogPeriods();
    $("logAdvancedFilters").classList.toggle("hidden", !expanded);
    $("logFilterButton").setAttribute("aria-expanded", String(expanded));
    $("logIPStatsPanel").classList.toggle("hidden", !showIP);
    $("logIPStatsButton").setAttribute("aria-expanded", String(showIP));
    logsPage = page;
    if (!visible) return;
    await loadLogs(page);
    $("logsTable").parentElement.scrollLeft = left;
    if (detailID && activeTab === "logs") {
      openLogDetails(detailID);
      if (logDetailRecord && detailTab !== "overview") setLogDetailTab(detailTab);
      $("logDetailBody").scrollTop = scroll;
    }
  };
}

function openRelatedLogs({start, end, model, upstream, status, id, trace}) {
  return investigate("logs", () => {
    const restore = rememberLogView();
    resetLogFilters(false);
    populateLogFilterOptions();
    $("logModelFilter").value = model || "";
    $("logStatusFilter").value = status || "";
    $("logSearch").value = id ? "#" + id : "";
    logTraceID = trace || "";
    if (upstream) {
      const select = $("logUpstreamFilter");
      if (!upsCache.some((item) => item.id === upstream)) select.add(new Option("上游 #" + upstream, String(upstream)));
      select.value = String(upstream);
    }
    logPeriod = start || end ? "exact" : "custom";
    updateLogPeriods();
    $("logStart").value = start ? logInputTime(new Date(start), true) : "";
    $("logEnd").value = end ? logInputTime(new Date(end), true) : "";
    $("logAdvancedFilters").classList.add("hidden");
    $("logFilterButton").setAttribute("aria-expanded", "false");
    $("logIPStatsPanel").classList.add("hidden");
    $("logIPStatsButton").setAttribute("aria-expanded", "false");
    logsPage = 1;
    return () => restore(false);
  });
}
function filterLogsByIP(ip, keyId = "") {
  closeLogDetails();
  populateLogFilterOptions();
  $("logIPFilter").value = ip || "";
  if (keyId !== "") $("logKeyFilter").value = String(keyId);
  $("logAdvancedFilters").classList.remove("hidden");
  $("logFilterButton").setAttribute("aria-expanded", "true");
  loadLogs(1);
}
function toggleIPStatsPanel() {
  const panel = $("logIPStatsPanel"), opening = panel.classList.contains("hidden");
  panel.classList.toggle("hidden", !opening);
  $("logIPStatsButton").setAttribute("aria-expanded", String(opening));
  if (opening) loadIPStats();
}
function scheduleIPStatsLoad() {
  requestVersions.ipStats = (requestVersions.ipStats || 0) + 1;
  if (ipStatsAbortController) ipStatsAbortController.abort();
  clearTimeout(ipStatsTimer); ipStatsTimer = setTimeout(() => loadIPStats(), 280);
}
async function loadIPStats() {
  clearTimeout(ipStatsTimer);
  const table = $("ipStatsTable");
  if (!table) return;
  const params = new URLSearchParams();
  const start = logDateISO($("logStart").value), end = logDateISO($("logEnd").value, true);
  if (start && end && new Date(start) > new Date(end)) {
    $("ipStatsSummary").textContent = "开始时间不能晚于结束时间";
    return;
  }
  if (start) params.set("start", start);
  if (end) params.set("end", end);
  if (!start && !end) params.set("period", "today");
  const sort = $("ipStatsSort")?.value || "calls";
  params.set("sort", sort);
  const q = $("ipStatsSearch")?.value.trim() || "";
  if (q) params.set("q", q);
  const keyFilter = $("logKeyFilter")?.value.trim() || "";
  if (keyFilter) params.set("key_id", keyFilter);

  const version = requestVersions.ipStats = (requestVersions.ipStats || 0) + 1;
  if (ipStatsAbortController) ipStatsAbortController.abort();
  ipStatsAbortController = new AbortController();
  table.setAttribute("aria-busy", "true");
  try {
    const result = await api("api/ip-stats?" + params, {signal: ipStatsAbortController.signal});
    if (version !== requestVersions.ipStats) return;
    const items = result.items || [];
    $("ipStatsSummary").textContent = "共 " + number(result.unique_ips || 0) + " 个请求 IP · 多密钥共用 IP " + number(result.multi_key_ips || 0) + " 个 · 429 限流 " + number(result.rate_limited_calls || 0) + " 次，合计 " + number(result.summary?.calls || 0) + " 次调用 / " + fmtUSD(result.summary?.cost_usd || 0);
    table.querySelector("tbody").innerHTML = items.map((item) => {
      const multiKeyBadge = item.key_count > 1 ? '<span class="badge warn log-ip-multikey-badge" title="同一 IP 使用了多个密钥">' + number(item.key_count) + ' 个密钥</span>' : '';
      const keysHtml = (item.keys || []).map((k) => {
        const label = k.key_name || ("#" + k.key_id);
        return '<button type="button" class="log-ip-key-chip" data-filter-ip="' + esc(item.ip) + '" data-filter-key="' + esc(k.key_id || "") + '" title="筛选此 IP + 密钥 ' + esc(label) + ' 的调用记录">' + esc(label) + ' <span>(' + number(k.calls) + ')</span></button>';
      }).join("") + (item.key_count > (item.keys || []).length ? '<small class="muted">等 ' + number(item.key_count) + ' 个</small>' : '');
      const failBadge = item.failed > 0 ? '<span class="log-ip-fail">' + number(item.failed) + ' 失败</span>' : '<span class="muted">0</span>';
      const rlBadge = item.rate_limited > 0 ? ' <span class="badge error" title="触发 429 速率/并发限制">' + number(item.rate_limited) + ' 次 429</span>' : '';
      return '<tr class="' + (item.key_count > 1 || item.rate_limited >= 5 ? 'log-ip-suspect-row' : '') + '">'
        + '<td><button type="button" class="text-btn log-ip-code" data-filter-ip="' + esc(item.ip) + '">' + esc(item.ip) + '</button></td>'
        + '<td><div class="log-ip-keys-cell">' + multiKeyBadge + (keysHtml || '<span class="muted">—</span>') + '</div></td>'
        + '<td>' + number(item.calls) + ' / ' + number(item.successes) + '</td>'
        + '<td>' + failBadge + rlBadge + '</td>'
        + '<td>↑ ' + compactUpstreamNumber(item.prompt_tokens) + ' / ↓ ' + compactUpstreamNumber(item.completion_tokens) + '</td>'
        + '<td>' + fmtUSD(item.cost_usd) + '</td>'
        + '<td>' + esc(fmtTime(item.last_at) || "—") + '</td>'
        + '<td class="actions"><button type="button" class="btn mini ghost" data-filter-ip="' + esc(item.ip) + '">筛选此 IP</button></td>'
        + '</tr>';
    }).join("") || emptyRow(8, "当前范围没有带 IP 的调用记录", "产生模型请求后会自动采集请求来源 IP。", "", "", "shield");
    table.querySelectorAll("[data-filter-ip]").forEach((btn) => {
      btn.addEventListener("click", () => filterLogsByIP(btn.dataset.filterIp, btn.dataset.filterKey || ""));
    });
  } catch (error) {
    if (error.name === "AbortError" || version !== requestVersions.ipStats) return;
    $("ipStatsSummary").textContent = "IP 统计加载失败";
    errorRow("ipStatsTable", 8, error);
    reportError(error, "IP 统计加载失败");
  } finally {
    if (version === requestVersions.ipStats) table.setAttribute("aria-busy", "false");
  }
}
function logPerformance(log) {
  const first = Number(log.first_token_ms) || 0, total = Number(log.duration_ms) || Number(log.latency_ms) || 0;
  const duration = first > 0 && total - first >= total / 10 ? total - first : total;
  return {first, total, tps: duration > 0 && log.completion_tokens > 0 ? (log.completion_tokens / (duration / 1000)).toFixed(1) : null};
}
function logTimeLabel(value) {
  const age = Date.now() - new Date(value).getTime();
  if (age >= 0 && age < 60000) return Math.floor(age / 1000) + " 秒前";
  if (age >= 60000 && age < 3600000) return Math.floor(age / 60000) + " 分钟前";
  return fmtTime(value).slice(11);
}
function logAgentPurgeLabel(log) {
  const purge = log.billing?.agent_purge;
  if (!purge) return "";
  return purge.mode === "append" ? "角色追加成功" : "角色替换成功";
}
function renderLogs() {
  $("logsTable").querySelector("tbody").innerHTML = logsCache.map((log) => {
    const performance = logPerformance(log), usage = log.billing?.usage, failed = !(log.status >= 200 && log.status < 300);
    const open = 'onclick="openLogDetails(' + log.id + ')"';
    const cache = usage?.cache_read || usage?.cache_write ? '<small class="log-cache" title="缓存创建 / 缓存读取">' + icon("layers") + compactUpstreamNumber(usage.cache_write) + ' / ' + compactUpstreamNumber(usage.cache_read) + '</small>' : '';
    const ipValue = log.client_ip || log.client?.ip || "";
    const ipCell = ipValue
      ? '<span class="log-value log-ip-code" title="' + esc(ipValue) + '">' + esc(ipValue) + '</span><button type="button" class="log-ip-filter-btn" data-filter-ip="' + esc(ipValue) + '" title="筛选此 IP 的全部请求">筛选此 IP</button>'
      : '<span class="log-value muted">—</span>';
    const purge = log.billing?.agent_purge;
    const purgeBadge = purge ? '<small class="log-purge-status" title="' + esc(purge.name || purge.persona) + '">' + esc(logAgentPurgeLabel(log)) + '</small>' : '';
    const cells = {
      time: '<button class="log-cell-button log-time" aria-label="查看请求 #' + log.id + ' 详情" ' + open + ' title="' + esc(fmtTime(log.created_at)) + '">' + esc(logTimeLabel(log.created_at)) + '</button><small>' + esc(fmtTime(log.created_at).slice(5, 10)) + '</small>',
      model: '<span class="log-value log-model" title="' + esc(log.model) + '">' + modelIcon(log.model) + '<span>' + esc(log.model || "未识别模型") + '</span></span>' + purgeBadge,
      upstream: '<span class="log-value log-upstream" title="' + esc(log.upstream_name || "未分配上游") + '">' + esc(log.upstream_name || "未分配上游") + '</span><small class="log-endpoint" title="' + esc(log.endpoint) + '">' + esc(log.endpoint || '—') + '</small>',
      key: '<span class="log-value" title="' + esc(log.key_name) + '">' + esc(log.key_name || '—') + '</span>',
      ip: ipCell,
      client: '<span class="log-value" title="' + esc(log.client?.user_agent || logClientLabel(log)) + '">' + esc(logClientLabel(log)) + '</span><small class="log-client-note">' + esc(logClientNote(log)) + '</small>',
      tokens: '<span class="log-value log-token-count" title="输入 / 输出 Tokens">↑' + compactUpstreamNumber(log.prompt_tokens) + ' ↓' + compactUpstreamNumber(log.completion_tokens) + '</span>' + cache + (usage?.reasoning ? '<small class="log-reasoning">推理 ' + compactUpstreamNumber(usage.reasoning) + '</small>' : ''),
      performance: '<span class="log-value log-performance" title="总耗时 / 首 Token 延迟">' + (performance.total ? fmtDuration(performance.total) : '—') + '<span> / ' + (performance.first ? fmtDuration(performance.first) : '—') + '</span></span><small>' + (performance.tps ? performance.tps + ' TPS' : '暂无速度数据') + '</small>',
      cost: '<span class="log-value log-cost">' + fmtUSD(log.cost_usd) + '</span>' + (log.billing?.usage?.estimated_input || log.billing?.usage?.estimated_output ? '<small class="log-estimate">含估算用量</small>' : ''),
      status: '<button class="log-status-button" ' + open + ' aria-label="请求 #' + log.id + ' 详情，' + (failed ? '最终失败 ' : '请求成功 ') + Number(log.status) + '"><span class="badge ' + (failed ? 'error' : 'on') + '">' + '<span class="log-status-text">' + (failed ? "失败 " : "成功 ") + '</span>' + Number(log.status) + '</span></button>',
    };
    return '<tr>' + logColumnDefinitions.map(([id]) =>
      '<td data-log-column="' + id + '">' + cells[id] + '</td>'
    ).join("") + '</tr>';
  }).join("") || emptyRow(visibleLogColumns.size, "当前范围没有调用日志", "调整时间范围或筛选条件后重试。", "", "", "activity");
  $("logsTable").querySelectorAll("[data-filter-ip]").forEach((btn) => {
    btn.addEventListener("click", () => filterLogsByIP(btn.dataset.filterIp));
  });
  applyLogColumns();
}
function applyLogColumns() {
  document.querySelectorAll("#logsTable [data-log-column]").forEach((cell) => cell.classList.toggle("hidden", !visibleLogColumns.has(cell.dataset.logColumn)));
  let minWidth = 0;
  for (const [id, , width] of logColumnDefinitions) {
    $("logsTable").querySelector('th[data-log-column="' + id + '"]').style.width = width + "px";
    if (visibleLogColumns.has(id)) minWidth += width;
  }
  $("logsTable").style.minWidth = minWidth + "px";
  $("logsTable").querySelectorAll(".table-empty").forEach((empty) => { empty.closest("td").colSpan = visibleLogColumns.size; });
}
function toggleLogColumn(id, selected) {
  if (selected) visibleLogColumns.add(id); else visibleLogColumns.delete(id);
  visibleLogColumns.add("time"); visibleLogColumns.add("status");
  const saved = JSON.stringify([...visibleLogColumns]);
  localStorage.setItem("apishare_log_columns_v2", saved);
  localStorage.setItem("apishare_log_columns", saved);
  applyLogColumns();
}
function toggleLogColumns(button) {
  const menu = $("logColumnsMenu");
  if (menu.matches(":popover-open")) { menu.hidePopover(); return; }
  const mobile = matchMedia("(max-width: 768px)").matches;
  const columns = mobile ? logColumnDefinitions.slice(0, 5) : logColumnDefinitions;
  menu.innerHTML = '<strong>' + (mobile ? "手机摘要列" : "显示的列") + '</strong>' + columns.map(([id, label]) => '<label><input type="checkbox" ' + (visibleLogColumns.has(id) ? 'checked ' : '') + (["time", "status"].includes(id) ? 'disabled ' : '') + 'onchange="toggleLogColumn(\'' + id + '\',this.checked)"><span>' + label + '</span></label>').join("");
  menu.showPopover(); button.setAttribute("aria-expanded", "true");
  const rect = button.getBoundingClientRect();
  menu.style.left = Math.max(8, Math.min(innerWidth - menu.offsetWidth - 8, rect.right - menu.offsetWidth)) + "px";
  menu.style.top = Math.max(8, Math.min(innerHeight - menu.offsetHeight - 8, rect.bottom + 6)) + "px";
}
function openLogDetails(id) {
  const log = logsCache.find((item) => item.id === id);
  if (!log) return;
  logDetailRecord = log; logDetailTab = "overview";
  $("logDetailTitle").textContent = "请求 #" + log.id;
  $("logDetailSubtitle").textContent = fmtTime(log.created_at);
  renderLogDetails(); $("logDetailDialog").showModal(); syncModalLock();
}
function setLogDetailTab(tab) { logDetailTab = tab; renderLogDetails(); }
function renderLogDetails() {
  const log = logDetailRecord;
  if (!log) return;
  document.querySelectorAll("[data-log-detail-tab]").forEach((button) => button.setAttribute("aria-pressed", String(button.dataset.logDetailTab === logDetailTab)));
  if (logDetailTab === "raw") { const pre = document.createElement("pre"); pre.textContent = JSON.stringify(log, null, 2); $("logDetailBody").replaceChildren(pre); return; }
  const perf = logPerformance(log);
  if (logDetailTab === "billing") {
    $("logDetailBody").innerHTML = '<section class="log-detail-section"><h3>Token 用量</h3><div class="log-detail-numbers"><div><span>输入</span><strong>' + number(log.prompt_tokens) + '</strong></div><div><span>输出</span><strong>' + number(log.completion_tokens) + '</strong></div></div>' + (logUsageDetails(log) || '<p class="muted">这条记录没有额外的 Token 分类明细。</p>') + '</section><section class="log-detail-section"><h3>调用费用</h3><div class="log-detail-cost">' + fmtUSD(log.cost_usd) + '</div>' + (logCostDetails(log) || '<p class="muted">这条记录没有保存详细的计价信息。</p>') + '</section>';
    $("logDetailBody").querySelectorAll("details").forEach((detail) => { detail.open = true; });
    return;
  }
  const ipValue = log.client_ip || log.client?.ip || "";
  const purge = log.billing?.agent_purge;
  const purgeSection = purge ? '<section class="log-detail-section"><h3>个性化提示词</h3><p><strong>' + esc(logAgentPurgeLabel(log)) + '</strong> · ' + esc(purge.name || (purge.persona === "neutral" ? "中性模板" : purge.persona)) + ' · ' + esc(({ append: "追加模板", replace: "替换身份行", strict: "严格替换" })[purge.mode] || purge.mode) + '</p><p class="muted">该标记表示已将内置角色写入本次上游请求，调用结果以请求状态为准。</p></section>' : '';
  const fields = [["模型", log.model || "—"], ["上游服务", log.upstream_name || "未分配"], ["API 密钥", log.key_name || "—"], ["请求 IP", ipValue || "—"], ["请求端点", log.endpoint || "—"], ["总耗时", perf.total ? fmtDuration(perf.total) : "—"], ["首 Token 延迟", perf.first ? fmtDuration(perf.first) : "—"], ["输出速度", perf.tps ? perf.tps + " tok/s" : "—"], ["费用", fmtUSD(log.cost_usd)]];
  const rejection = log.billing?.request_redaction?.rejection;
  if (rejection) {
    fields.push(["脱敏拦截阶段", redactionStageLabel(rejection.stage)], ["脱敏错误码", rejection.code]);
    if (log.trace_id) fields.push(["请求编号", log.trace_id]);
  }
  $("logDetailBody").innerHTML = '<div class="log-detail-status">' + statusBadge(log.status) + '<strong>' + (log.status >= 200 && log.status < 300 ? "请求成功" : "请求失败") + '</strong></div><dl class="log-detail-fields">' + fields.map(([label, value]) => {
    let ddContent = esc(value);
    if (label === "模型") ddContent = modelLabel(log.model);
    else if (label === "请求 IP" && ipValue) ddContent = '<span class="log-ip-code">' + esc(ipValue) + '</span> <button type="button" class="text-btn log-detail-ip-btn" data-filter-ip="' + esc(ipValue) + '">筛选此 IP</button>';
    return '<div><dt>' + label + '</dt><dd>' + ddContent + '</dd></div>';
  }).join("") + '</dl>' + purgeSection + logClientDetails(log) + (log.error ? '<section class="log-error-box"><h3>错误信息</h3><pre>' + esc(log.error) + '</pre></section>' : '');
  $("logDetailBody").querySelectorAll("[data-filter-ip]").forEach((btn) => {
    btn.addEventListener("click", () => filterLogsByIP(btn.dataset.filterIp));
  });
  const actions = document.createElement("div");
  actions.className = "log-related";
  function addAction(label, action) {
    const button = document.createElement("button");
    button.className = "text-btn";
    button.textContent = label;
    button.onclick = action;
    actions.append(button);
  }
  if (log.model) addAction("查看模型来源", () => inspectModel(log.model));
  if (log.upstream_id) addAction("查看上游", () => inspectUpstream(log.upstream_id));
  if (!(log.status >= 200 && log.status < 300) && (log.trace_id || log.model)) {
    addAction(log.trace_id ? "查找对应诊断" : "查找同模型诊断", () => inspectFailures(log));
  }
  const note = document.createElement("small");
  note.className = "muted";
  note.textContent = "按网关最终状态计数，上游重试不另计请求。";
  actions.append(note);
  $("logDetailBody").querySelector(".log-detail-status").after(actions);
  renderGatewayAccountAttempts(log);
}
function closeLogDetails() {
  if (!$("logDetailDialog").open) return;
  $("logDetailDialog").close(); logDetailRecord = null; $("logDetailBody").replaceChildren(); syncModalLock();
}
function copyLogRecord() { if (logDetailRecord) copyText(JSON.stringify(logDetailRecord, null, 2), "请求记录已复制"); }
async function exportLogs() {
  let params;
  try { params = logQueryParams(1); } catch (error) { toast(error.message, "error"); return; }
  params.set("export", "csv");
  setBusy($("logExportButton"), true, "导出中…");
  try {
    const response = await fetch("api/logs?" + params, {headers: token ? {Authorization: "Bearer " + token} : {}});
    if (response.status === 401) { showLogin(); throw new Error("unauthorized"); }
    if (!response.ok) { const result = await response.json().catch(() => ({})); throw new Error(result.error || "导出失败，请稍后重试"); }
    const blob = await response.blob(), url = URL.createObjectURL(blob), link = document.createElement("a");
    link.href = url; link.download = "apishare-logs-" + dateKey(new Date()) + ".csv"; document.body.append(link); link.click(); link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000); toast("筛选范围内的记录已导出");
  } catch (error) { reportError(error, "导出失败"); }
  finally { setBusy($("logExportButton"), false); }
}
function initLogs() {
  $("logColumnHeaders").innerHTML = logColumnDefinitions.map(([id, label]) => '<th scope="col" data-log-column="' + id + '">' + label + '</th>').join("");
  setLogPeriod("today", false); applyLogColumns();
  $("logColumnsMenu").addEventListener("beforetoggle", (event) => { if (event.newState === "closed") $("logColumnsButton").setAttribute("aria-expanded", "false"); });
  $("logDetailDialog").addEventListener("cancel", (event) => { event.preventDefault(); closeLogDetails(); });
  $("logDetailDialog").addEventListener("click", (event) => {
    const rect = $("logDetailDialog").getBoundingClientRect();
    if (event.target === $("logDetailDialog") && (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom)) closeLogDetails();
  });
}
