// Filter state stays in the fragment, separate from the private API and the admin prefix.
const consoleFields = {
  dashboard: {period: "clientStatsPeriod"},
  keys: {q: "keySearch", source: "keySourceFilter"},
  upstreams: {q: "upstreamSearch", status: "upstreamStatusFilter", type: "upstreamTypeFilter", sort: "upstreamSort"},
  models: {q: "modelSearch", status: "modelStatusFilter"},
  proxies: {q: "proxySearch"},
  announcements: {q: "announcementSearch", status: "announcementFilter"},
  pricing: {q: "pricingSearch", scope: "pricingScopeFilter", source: "pricingSourceFilter"},
  failures: {size: "failureLogPageSize", start: "failureStart", end: "failureEnd", kind: "failureKind"},
  logs: {
    size: "logPageSize", status: "logStatusFilter", model: "logModelFilter",
    key: "logKeyFilter", upstream: "logUpstreamFilter",
    client: "logClientFilter", version: "logClientVersionFilter", sort: "ipStatsSort",
  },
};
let restoringView = false;

function saveConsoleView(name) {
  if (restoringView || activeTab !== name || !consoleFields[name]) return;
  const route = location.hash.slice(1).split("?")[0] || "dashboard";
  // Investigation state is restored from memory. Never serialize a diagnostic
  // search, trace, IP address, or a shortcut's temporary filters.
  if (route !== name || investigationTrail.length) return;
  const values = {};
  for (const [key, id] of Object.entries(consoleFields[name])) {
    const field = $(id);
    const initial = field.options && (Array.from(field.options).find(o => o.defaultSelected) || field.options[0]);
    if (field.value !== initial?.value) values[key] = field.value;
  }
  if (name === "dashboard") {
    values.metric = trendMetric !== "cost" && trendMetric;
    values.dimension = trendDimension !== "overview" && trendDimension;
    for (const key of Object.keys(rankMetrics)) values[key] = rankMetrics[key] !== "cost" && rankMetrics[key];
  }
  if (name === "upstreams") {
    values.order = upstreamSortDescending && "desc";
    values.view = upstreamView;
  }
  if (name === "failures") values.view = failureView === "records" && "records";
  if (name === "logs") {
    values.features = [...logFeatures].join(",");
    values.start = $("logStart").value;
    values.end = $("logEnd").value;
    values.period = logPeriod;
  }
  const page = {logs: logsPage, failures: failuresPage, pricing: pricingPage}[name];
  if (page > 1 && !(name === "failures" && failureGroup)) values.page = page;
  window.APIShareView.write(values, name);
}

function restoreConsoleView(name) {
  if (!consoleFields[name]) return;
  const view = window.APIShareView, params = view.read(true);
  restoringView = true;
  try {
    if (name === "logs") resetLogFilters(false);
    if (name === "failures") {
      $("failureFilters").reset();
      failureTrace = "";
      failureGroup = null;
      failureLogSelected = "";
      failureView = params.get("view") === "records" ? "records" : "groups";
    }
    for (const [key, id] of Object.entries(consoleFields[name])) {
      const field = $(id), value = params.get(key) || "";
      // Log options arrive independently of the page request.
      const dynamic = name === "logs" && (key === "client" ||
        (["key", "upstream"].includes(key) && /^[1-9]\d*$/.test(value)));
      if ((dynamic || id === "failureKind") && value &&
          !Array.from(field.options).some(option => option.value === value)) {
        field.add(new Option(value, value));
      }
      if (field.options) view.select(field, value);
      else field.value = value;
    }
    if (name === "dashboard") {
      setTrendMetric(params.get("metric") === "calls" ? "calls" : "cost");
      const dimension = params.get("dimension");
      setTrendDimension(Object.hasOwn(rankListIDs, dimension) ? dimension : "overview");
      for (const key of Object.keys(rankMetrics)) setRankMetric(key, params.get(key) === "calls" ? "calls" : "cost");
    }
    if (name === "upstreams") {
      const layout = params.get("view");
      if (layout === "cards" || layout === "table") upstreamView = layout;
      setUpstreamDirection(params.get("order") === "desc");
    }
    if (name === "pricing") pricingPage = view.page(params.get("page"));
    if (name === "failures") failuresPage = view.page(params.get("page"));
    if (name === "logs") {
      logsPage = view.page(params.get("page"));
      const period = params.get("period");
      setLogPeriod(["week", "month"].includes(period) ? period : "today", false);
      if (period === "custom" || period === "exact") logPeriod = period;
      for (const key of ["start", "end"]) {
        const field = key === "start" ? $("logStart") : $("logEnd");
        if (params.has(key) || period === "custom") field.value = params.get(key) || "";
      }
      updateLogPeriods();
      const features = (params.get("features") || "").split(",");
      logFeatures.clear();
      document.querySelectorAll("[data-log-feature]").forEach(button => {
        const feature = button.dataset.logFeature;
        if (feature !== "failed" && features.includes(feature)) logFeatures.add(feature);
        button.setAttribute("aria-pressed", String(logFeatures.has(feature)));
      });
      const advanced = ["status", "model", "key", "upstream", "client", "version"].some(key => params.has(key));
      $("logAdvancedFilters").classList.toggle("hidden", !advanced);
      $("logFilterButton").setAttribute("aria-expanded", String(advanced));
      populateLogFilterOptions();
    }
  } finally {
    restoringView = false;
  }
}

function initConsoleViews() {
  for (const [name, fields] of Object.entries(consoleFields)) {
    for (const id of Object.values(fields)) {
      const field = $(id);
      if (name === "failures" || (name === "logs" && id !== "ipStatsSort")) continue;
      field.addEventListener(field.options ? "change" : "input", () => saveConsoleView(name));
    }
  }
  const {rows} = window.APIShareView;
  rows($("logsTable"), "tbody tr", ".log-time");
  rows($("upsTable"), "tbody tr", ".upstream-name");
  rows($("upstreamCardsView"), ".upstream-item-card", ".upstream-name");
  rows($("pricingTableBody"), "tr", "[data-pricing-edit]");
  rows($("keysTable"), "tbody tr", ".row-actions button:first-child");
  rows($("announcementsTable"), "tbody tr", ".announcement-actions button:first-child");
  rows($("proxiesTable"), "tbody tr", "[data-proxy-edit]");
}

const poolFilters = {
  status: "poolStatusFilter", sort: "poolAccountSort",
  provider: "poolProviderFilter", proxy: "poolProxyFilter",
};
function restorePoolView() {
  const params = window.APIShareView.read(true);
  setPoolWorkspace(params.get("panel"));
  $("poolAccountSearch").value = params.get("q") || "";
  $("poolOnlyErrors").checked = params.get("errors") === "1";
}
function restorePoolFilters() {
  const view = window.APIShareView, params = view.read(true);
  syncPoolAccountFilterOptions(coreUI.credentials);
  for (const [name, id] of Object.entries(poolFilters)) view.select($(id), params.get(name));
  poolAccountList.page = view.page(params.get("page"));
}
function savePoolView() {
  const route = "upstreams/" + coreUI.poolID;
  if (coreUI.loadingAccounts || location.hash.split("?")[0] !== "#" + route) return;
  const values = {
    q: $("poolAccountSearch").value.trim(), errors: $("poolOnlyErrors").checked && "1",
    panel: poolManagement.view !== "accounts" && poolManagement.view,
    page: poolAccountList.page > 1 && poolAccountList.page,
  };
  for (const [name, id] of Object.entries(poolFilters)) values[name] = $(id).value;
  window.APIShareView.write(values, route);
}
