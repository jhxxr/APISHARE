/* Admin model overview: every model, its configured upstream sources and 24h uptime. */
let modelOverviewCache = null;
const availableModelNames = new Set();
const listedModelNames = new Set();

function modelAvailability(model) {
  if (!modelOverviewCache) return "来源待确认";
  if (availableModelNames.has(model)) return "有可用来源";
  if (!listedModelNames.has(model)) {
    if (modelOverviewCache.models_loading) return "来源刷新中";
    if (upsCache.some((item) => item.enabled && item.weight > 0 && !item.models?.trim())) return "通配来源待确认";
  }
  return "暂无可用来源";
}

function syncModelOverview(data) {
  modelOverviewCache = data;
  const models = data?.models || [];
  availableModelNames.clear();
  listedModelNames.clear();
  for (const item of models) {
    listedModelNames.add(item.model);
    if (item.sources?.some((source) => source.healthy && !source.rate_limited)) availableModelNames.add(item.model);
  }
  for (const id of ["navModelCount", "upstreamModelCount", "modelTotal"]) {
    $(id).textContent = data ? models.length : "—";
    $(id).setAttribute("aria-label", data ? models.length + " 个模型" : "模型数待确认");
  }
  document.querySelectorAll(".key-model-option [data-source-state]").forEach((badge) => {
    const model = badge.closest("label").querySelector("input").dataset.model;
    badge.textContent = modelAvailability(model);
    badge.classList.toggle("is-bound", availableModelNames.has(model));
  });
  renderKeyScope("key");
  renderKeyScope("keyEdit");
}

const modelStatusText = { operational: "运行正常", incident: "最近调用失败", idle: "暂无近期调用" };
const modelStatusBadge = { operational: "on", incident: "error", idle: "off" };

function fmtModelRate(value) {
  return value === null || value === undefined ? "—" : Number(value).toFixed(2) + "%";
}

function fmtModelTPS(value) {
  return value === null || value === undefined ? "—" : Number(value).toFixed(1) + " tok/s";
}

// A model can be served by many upstreams, so each source is a compact chip and
// only the first few stay visible; the rest open on demand instead of stretching
// the row down the page.
const modelSourceVisible = 4;

function modelSourceStatus(source) {
  if (!source.healthy) return '<span class="model-source-state warn" title="冷却中"><span class="sr-only">冷却中</span></span><span class="model-source-note">冷却</span>';
  if (source.rate_limited) return '<span class="model-source-state warn" title="限流冷却"><span class="sr-only">限流冷却</span></span><span class="model-source-note">限流</span>';
  return '<span class="model-source-state on" title="可用"><span class="sr-only">可用</span></span>';
}

function modelSourceDetail(source, model) {
  return [
    source.type,
    source.upstream_model && source.upstream_model !== model ? "→ " + source.upstream_model : "",
    source.explicit ? "显式" : "通配",
    source.cooldown ? "冷却" : "",
    source.rate_limited ? "限流" : "",
  ].filter(Boolean).join(" · ");
}

function inspectModel(model) {
  return investigate("models", () => {
    const search = $("modelSearch"), filter = $("modelStatusFilter");
    const before = [search.value, filter.value, search.dataset.exact];
    search.value = model;
    search.dataset.exact = model;
    filter.value = "";
    return () => {
      [search.value, filter.value] = before;
      if (before[2]) search.dataset.exact = before[2];
      else delete search.dataset.exact;
      renderModelOverview();
    };
  });
}

function showModelFailures(model) {
  const end = modelOverviewCache.updated_at;
  const start = new Date(new Date(end).getTime() - modelOverviewCache.window_hours * 3600000);
  return openRelatedLogs({model, status: "failed", start, end});
}

function renderSourceHint(model, overview) {
  const hint = $("modelSourceHint");
  hint.classList.toggle("hidden", !model);
  if (!model) return;
  hint.textContent = overview.models_loading ? "正在刷新通配模型，请稍后重试。" : "当前总览没有这个模型的来源。请检查上游是否启用、权重、模型映射和通配目录。";
  for (const item of upsCache) {
    let mapped = false;
    try { mapped = Object.hasOwn(JSON.parse(item.model_map || "{}"), model); } catch { /* Invalid legacy mapping. */ }
    if (!mapped && !parseAllowlist(item.models).includes(model)) continue;
    const button = document.createElement("button");
    button.className = "text-btn";
    button.textContent = item.name + (!item.enabled ? "（已停用）" : !item.weight ? "（权重为零）" : "");
    button.onclick = () => inspectUpstream(item.id);
    hint.append(button);
  }
  const all = document.createElement("button");
  all.className = "text-btn";
  all.textContent = "检查上游配置";
  all.onclick = () => investigate("upstreams");
  hint.append(all);
}

function modelSourceChip(source, model, extra) {
  const name = source.name || ("上游 #" + source.upstream_id);
  const detail = modelSourceDetail(source, model);
  const uptime = fmtModelRate(source.uptime_percent);
  return '<button type="button" onclick="inspectUpstream(' + source.upstream_id + ')" class="model-source' + (extra ? " model-source-extra" : "") + '" title="' + esc([name, detail, uptime].filter(Boolean).join(" · ")) + '">'
    + providerIcon(source.type)
    + '<span class="model-source-name">' + esc(name) + '</span>'
    + '<span class="model-source-rate">' + (source.uptime_percent === null || source.uptime_percent === undefined ? "—" : Math.round(source.uptime_percent) + "%") + '</span>'
    + modelSourceStatus(source) + '</button>';
}

function toggleModelSources(button) {
  const list = button.closest(".model-source-list");
  if (!list) return;
  const expanded = list.classList.toggle("expanded");
  button.setAttribute("aria-expanded", expanded ? "true" : "false");
  button.textContent = expanded ? "收起" : button.dataset.more;
}

async function loadModelOverview(quiet = false) {
  const version = requestVersions.modelOverview = (requestVersions.modelOverview || 0) + 1;
  try {
    const result = await api("api/models/overview");
    if (version !== requestVersions.modelOverview) return;
    syncModelOverview(result);
    if (!quiet || activeTab === "models") { renderModelOverview(); stampRefresh(); }
  } catch (error) {
    if (version !== requestVersions.modelOverview) return;
    syncModelOverview(null);
    if (quiet && activeTab !== "models") return;
    $("modelsOverviewTable").querySelector("tbody").innerHTML = emptyRow(6, "加载失败", error.message, "refreshCurrent()", "重新加载", "info");
    if (!quiet) reportError(error, "模型总览加载失败");
  }
}

function renderModelOverview() {
  const overview = modelOverviewCache || { models: [] };
  const models = overview.models || [];
  const query = ($("modelSearch").value || "").trim().toLowerCase();
  const status = $("modelStatusFilter").value;
  const exact = $("modelSearch").dataset.exact;
  renderSourceHint(exact && !models.some((item) => item.model === exact) ? exact : "", overview);
  const list = models.filter((item) => {
    if (status && item.status !== status) return false;
    if (exact) return item.model === exact;
    if (!query) return true;
    const haystack = [item.model, item.family, item.status, ...(item.sources || []).map((source) => [source.name, source.type, source.upstream_model].join(" "))].join(" ").toLowerCase();
    return haystack.includes(query);
  });
  $("modelOperational").textContent = models.filter((item) => item.status === "operational").length;
  $("modelIncident").textContent = models.filter((item) => item.status === "incident").length;
  $("modelListCount").textContent = list.length + (list.length !== models.length ? " / " + models.length : "");
  $("modelOverviewUpdated").textContent = overview.updated_at ? "更新于 " + fmtTime(overview.updated_at) + " · 最近 24 小时" : "";
  if (overview.models_loading) {
    $("modelOverviewUpdated").textContent += (overview.updated_at ? " · " : "") + "部分通配模型正在后台刷新";
  }
  $("modelsOverviewTable").querySelector("tbody").innerHTML = list.map((item) => {
    const sources = item.sources || [];
    const hidden = Math.max(0, sources.length - modelSourceVisible);
    const sourceCell = sources.length
      ? '<div class="model-source-list">'
        + sources.map((source, index) => modelSourceChip(source, item.model, index >= modelSourceVisible)).join("")
        + (hidden ? '<button type="button" class="model-source-more" onclick="toggleModelSources(this)" aria-expanded="false" aria-label="展开其余 ' + hidden + ' 个来源" title="展开其余 ' + hidden + ' 个来源" data-more="+' + hidden + '">+' + hidden + "</button>" : "")
        + "</div>"
      : '<span class="muted">暂无来源</span>';
    return '<tr><td><div class="provider-cell">' + modelIcon(item.model, item.family) + '<span class="cell-stack"><strong>' + esc(item.model) + '</strong><small>' + esc(item.family || "") + (item.last_call ? " · 最近 " + esc(fmtTime(item.last_call).slice(5)) : "") + '</small></span></div></td>'
      + '<td class="model-sources-cell">' + sourceCell + '</td>'
      + '<td><code>' + fmtModelRate(item.uptime_percent) + '</code><span class="cell-stack"><small>' + number(item.successes) + " / " + number(item.calls) + '</small></span></td>'
      + '<td><code>' + number(item.calls) + '</code></td>'
      + '<td><code>' + fmtModelTPS(item.avg_tps) + '</code></td>'
      + '<td><span class="badge ' + (modelStatusBadge[item.status] || "off") + '">' + esc(modelStatusText[item.status] || item.status) + '</span>' + (item.last_status ? '<span class="cell-stack"><small>最近 ' + item.last_status + '</small></span>' : "") + (item.calls > item.successes ? '<button type="button" class="text-btn" data-model="' + esc(item.model) + '" onclick="showModelFailures(this.dataset.model)">查看失败请求</button>' : "") + '</td></tr>';
  }).join("") || emptyRow(6, query || status ? "没有匹配的模型" : "还没有可用模型", query || status ? "调整搜索条件或状态筛选。" : overview.models_loading ? "通配上游的模型正在后台刷新，稍后点击右上角刷新重试。" : "连接上游并配置模型后，会在这里展示来源与状态。", query || status ? "" : "openCreateUpstream()", "添加上游");
  labelTableCells("modelsOverviewTable");
}
