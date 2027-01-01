(() => {
  const $ = (sel, root = document) => root.querySelector(sel);
  const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

  const state = {
    dash: null,
    keyVisible: false,
    snippetKind: "openai",
    trendDays: 7,
    trendMetric: "cost",
    logPage: 1,
    logSize: 20,
    logTotal: 0,
    logQuery: "",
    logStatus: "",
    toastTimer: 0,
    agentPurge: null,
    requestRedaction: null,
  };

  const numFmt = new Intl.NumberFormat("zh-CN");
  const compactFmt = new Intl.NumberFormat("zh-CN", { notation: "compact", maximumFractionDigits: 1 });

  const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (ch) => ({
    "&": "&amp;",
    "<": "&lt;",
    ">": "&gt;",
    '"': "&quot;",
    "'": "&#39;",
  }[ch]));

  const fmtInt = (n) => numFmt.format(Math.round(Number(n) || 0));
  const fmtCompact = (n) => {
    const v = Number(n) || 0;
    return v >= 10000 ? compactFmt.format(v) : fmtInt(v);
  };
  const fmtUSD = (n) => {
    const v = Number(n) || 0;
    if (v === 0) return "$0.00";
    if (v < 0.01) return "$" + v.toFixed(4);
    return "$" + v.toFixed(2);
  };
  const fmtQuotaNumber = (n) => {
    const v = Number(n) || 0;
    return v.toFixed(4).replace(/\.?0+$/, "");
  };
  const fmtBeijingTime = (iso) => {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso).replace("T", " ").slice(0, 19);
    return d.toLocaleString("zh-CN", {
      timeZone: "Asia/Shanghai",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hour12: false,
    });
  };
  const fmtBeijingDate = (iso) => {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso).slice(0, 10);
    return d.toLocaleDateString("zh-CN", {
      timeZone: "Asia/Shanghai",
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
    });
  };

  function toast(msg) {
    const el = $("#userToast");
    if (!el) return;
    el.textContent = msg;
    el.classList.remove("hidden");
    window.clearTimeout(state.toastTimer);
    state.toastTimer = window.setTimeout(() => el.classList.add("hidden"), 2600);
  }

  async function copyText(text, successMsg) {
    try {
      if (typeof window.copyToClipboard === "function") {
        await window.copyToClipboard(text);
      } else if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(text);
      }
      toast(successMsg || "已复制到剪贴板");
    } catch {
      toast("复制失败，请手动选择复制");
    }
  }

  function modelLabelHTML(modelName, familyName = "") {
    if (window.APIShareModelIcons?.labelHTML) {
      return window.APIShareModelIcons.labelHTML(modelName, familyName, { compact: true });
    }
    return `<code>${esc(modelName || "-")}</code>`;
  }

  async function loadBranding() {
    try {
      const res = await fetch("/api/public/branding", { cache: "no-store" });
      if (!res.ok) return;
      const b = await res.json();
      const title = String(b.title || "").trim() || "API Share";
      document.title = `${title} · 个人控制台`;
      $$("[data-site-brand-name]").forEach((el) => { el.textContent = title; });
      const iconHref = b.custom_icon && b.icon_url ? b.icon_url : "";
      if (iconHref) {
        $$("[data-site-brand-logo]").forEach((img) => { img.src = iconHref; });
        $$("[data-site-brand-icon]").forEach((link) => {
          link.href = iconHref;
          if (b.icon_type) link.type = b.icon_type;
        });
      }
    } catch {
      // ignore branding errors
    }
  }

  function renderProfile(user) {
    const chip = $("#userProfileChip");
    $("#userHomeLink").classList.toggle("hidden", !user);
    const logoutBtn = $("#logoutBtn");
    if (!user) {
      chip?.classList.add("hidden");
      logoutBtn?.classList.add("hidden");
      return;
    }
    const name = String(user.name || user.email || user.sub || "Auth 用户").trim();
    const email = String(user.email || "").trim();
    const initial = (name.replace(/^@/, "").trim()[0] || "U").toUpperCase();
    if ($("#userAvatar")) $("#userAvatar").textContent = initial;
    if ($("#userName")) $("#userName").textContent = name;
    if ($("#userEmail")) {
      $("#userEmail").textContent = email && email !== name ? email : "";
    }
    chip?.classList.remove("hidden");
    logoutBtn?.classList.remove("hidden");
  }

  function renderKeyCard() {
    const dash = state.dash;
    if (!dash?.key) return;
    const k = dash.key;
    if ($("#keyTitle")) $("#keyTitle").textContent = k.name || "API 密钥";
    const badge = $("#keyStatusBadge");
    if (badge) {
      const hasNoAccess = (!Array.isArray(k.models) || k.models.length === 0) && Number(k.quota_usd) === 0;
      if (!k.enabled) {
        badge.textContent = "已停用";
        badge.className = "status-pill off";
      } else if (hasNoAccess) {
        badge.textContent = "额度已清零";
        badge.className = "status-pill off";
      } else {
        badge.textContent = "启用中";
        badge.className = "status-pill on";
      }
    }
    const keyDisplay = $("#keyDisplay");
    if (keyDisplay) {
      keyDisplay.textContent = state.keyVisible ? k.key : (k.key_masked || "sk-••••••••••••••••");
    }
    const toggleBtn = $("#toggleKeyBtn");
    const toggleLabel = $("#toggleKeyLabel");
    if (toggleBtn) toggleBtn.setAttribute("aria-pressed", state.keyVisible ? "true" : "false");
    if (toggleLabel) toggleLabel.textContent = state.keyVisible ? "隐藏" : "显示";

    if ($("#keyQps")) $("#keyQps").textContent = k.qps > 0 ? `${k.qps} QPS` : "不限";
    if ($("#keyConc")) $("#keyConc").textContent = k.concurrency > 0 ? `${k.concurrency} 并发` : "不限";
    if ($("#keyCreatedAt")) $("#keyCreatedAt").textContent = fmtBeijingDate(k.created_at);

    renderSnippet();
  }

  function currentBoundModels(dash) {
    const bound = Array.isArray(dash?.key?.models) ? dash.key.models : [];
    if (!Array.isArray(dash?.available_models)) return bound;
    const available = new Set(dash.available_models);
    return bound.filter((model) => available.has(model));
  }

  function renderSnippet() {
    const dash = state.dash;
    const codeEl = $("#snippetCode");
    if (!codeEl || !dash?.key) return;
    const origin = window.location.origin;
    const keyText = state.keyVisible ? dash.key.key : (dash.key.key_masked || "sk-YOUR_API_KEY");
    const firstModel = currentBoundModels(dash)[0];
    $("#copySnippetBtn").disabled = !firstModel;
    $("#snippetCopyLabel").textContent = state.keyVisible ? "复制配置（含密钥）" : "复制示例";
    if (!firstModel) {
      codeEl.textContent = "暂无可用模型，请联系管理员。";
      return;
    }

    if (state.snippetKind === "claude") {
      codeEl.textContent = [
        `export ANTHROPIC_BASE_URL="${origin}"`,
        `export ANTHROPIC_AUTH_TOKEN="${keyText}"`,
        `claude --model ${firstModel}`,
      ].join("\n");
      return;
    }
    if (state.snippetKind === "codex") {
      codeEl.textContent = [
        `export OPENAI_BASE_URL="${origin}/v1"`,
        `export OPENAI_API_KEY="${keyText}"`,
        `codex --model ${firstModel}`,
      ].join("\n");
      return;
    }
    codeEl.textContent = [
      `curl ${origin}/v1/chat/completions \\`,
      `  -H "Authorization: Bearer ${keyText}" \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -d '{"model":"${firstModel}","messages":[{"role":"user","content":"Hello!"}]}'`,
    ].join("\n");
  }

  function renderQuotaAndTelemetry() {
    const dash = state.dash;
    if (!dash) return;
    const k = dash.key || {};
    const ov = dash.overview || {};
    const boundModels = currentBoundModels(dash);
    const remEl = $("#quotaRemaining");
    const subEl = $("#quotaSubtext");
    const barWrap = $("#quotaProgressWrap");
    const barFill = $("#quotaProgressFill");
    const usedLabel = $("#quotaUsedLabel");
    const totalLabel = $("#quotaTotalLabel");

    const independentModels = boundModels.filter((m) => ov.models?.[m]?.mode === "independent");
    const sharedModels = boundModels.filter((m) => ov.models?.[m]?.mode !== "independent");

    if (boundModels.length === 0) {
      if (remEl) remEl.textContent = "$0.00";
      if (subEl) subEl.textContent = Number(k.quota_usd) === 0
        ? "当前密钥暂无可用额度与绑定模型，如需开通请联系管理员。"
        : `共享额度池 $${fmtQuotaNumber(k.quota_usd)}（暂未绑定可用模型）`;
      barWrap?.classList.add("hidden");
    } else if (sharedModels.length === 0 && independentModels.length > 0) {
      // All bound models use independent quotas
      let totalQuota = 0;
      let totalUsed = 0;
      let anyUnlimited = false;
      independentModels.forEach((m) => {
        const pool = ov.models?.[m]?.pool;
        if (!pool || pool.unlimited) {
          anyUnlimited = true;
        } else {
          totalQuota += Number(pool.quota_usd) || 0;
          totalUsed += Number(pool.used_usd) || 0;
        }
      });
      if (anyUnlimited && totalQuota === 0) {
        if (remEl) remEl.textContent = "不限额度";
        if (subEl) subEl.textContent = `已绑定 ${boundModels.length} 个独立配额模型 · 累计已用 ${fmtUSD(k.used_usd)}`;
        barWrap?.classList.add("hidden");
      } else {
        const rem = Math.max(0, totalQuota - totalUsed);
        const pct = totalQuota > 0 ? Math.min(100, (totalUsed / totalQuota) * 100) : 0;
        if (remEl) remEl.textContent = fmtUSD(rem);
        if (subEl) subEl.textContent = `${independentModels.length} 个独立额度模型合计剩余${anyUnlimited ? "（部分模型不限额）" : ""}`;
        barWrap?.classList.remove("hidden");
        if (barFill) {
          barFill.style.width = `${pct.toFixed(1)}%`;
          barFill.className = pct >= 95 ? "danger" : pct >= 80 ? "warn" : "";
        }
        if (usedLabel) usedLabel.textContent = `已用 ${fmtUSD(totalUsed)}`;
        if (totalLabel) totalLabel.textContent = `独立总额 $${fmtQuotaNumber(totalQuota)}`;
      }
    } else if (ov.shared && !ov.shared.unlimited) {
      const rem = Number(ov.shared.remaining_usd) || 0;
      const quota = Number(ov.shared.quota_usd) || 0;
      const used = Number(ov.shared.used_usd) || 0;
      const pct = quota > 0 ? Math.min(100, (used / quota) * 100) : 0;
      if (remEl) remEl.textContent = fmtUSD(rem);
      if (subEl) {
        subEl.textContent = independentModels.length > 0
          ? `共享额度，另有 ${independentModels.length} 个模型使用独立额度`
          : `共享额度适用于 ${boundModels.length} 个可用模型`;
      }
      barWrap?.classList.remove("hidden");
      if (barFill) {
        barFill.style.width = `${pct.toFixed(1)}%`;
        barFill.className = pct >= 95 ? "danger" : pct >= 80 ? "warn" : "";
      }
      if (usedLabel) usedLabel.textContent = `已用 ${fmtUSD(used)}`;
      if (totalLabel) totalLabel.textContent = `总额 $${fmtQuotaNumber(quota)}`;
    } else {
      if (remEl) remEl.textContent = "不限额度";
      if (subEl) subEl.textContent = `已绑定 ${boundModels.length} 个可用模型 · 累计总花费 ${fmtUSD(k.used_usd)}`;
      barWrap?.classList.add("hidden");
    }

    const s = dash.summary || {};
    const calls = Number(s.calls) || 0;
    const succ = Number(s.successes) || 0;
    const promptTok = Number(s.prompt_tokens) || 0;
    const compTok = Number(s.completion_tokens) || 0;

    if ($("#statTotalCalls")) $("#statTotalCalls").textContent = fmtInt(calls);
    if ($("#statSuccessRate")) {
      $("#statSuccessRate").textContent = calls > 0
        ? `成功率 ${((succ / calls) * 100).toFixed(1)}%`
        : "尚无调用记录";
    }
    if ($("#statTotalCost")) $("#statTotalCost").textContent = fmtUSD(s.cost_usd);
    if ($("#statTodayCost")) $("#statTodayCost").textContent = `今日 ${fmtUSD(s.today_cost_usd)}`;
    if ($("#statTotalTokens")) $("#statTotalTokens").textContent = fmtCompact(promptTok + compTok);
    if ($("#statTokenSplit")) $("#statTokenSplit").textContent = `输入 ${fmtCompact(promptTok)} / 输出 ${fmtCompact(compTok)}`;
    if ($("#statTodayCalls")) $("#statTodayCalls").textContent = fmtInt(s.today_calls);
    if ($("#statUpdatedAt")) $("#statUpdatedAt").textContent = `更新于 ${fmtBeijingTime(dash.updated_at)}`;
  }

  function metricValue(point, metric) {
    if (!point) return 0;
    if (metric === "calls") return Number(point.calls) || 0;
    if (metric === "tokens") return (Number(point.prompt_tokens) || 0) + (Number(point.completion_tokens) || 0);
    return Number(point.cost_usd) || 0;
  }

  function formatMetric(val, metric) {
    if (metric === "calls") return `${fmtInt(val)} 次`;
    if (metric === "tokens") return `${fmtCompact(val)} Tokens`;
    return fmtUSD(val);
  }

  function renderTrendChart() {
    const dash = state.dash;
    const host = $("#userTrendChart");
    if (!host || !dash) return;
    const allDays = Array.isArray(dash.daily) ? dash.daily : [];
    const slice = allDays.slice(-state.trendDays);
    const values = slice.map((d) => metricValue(d, state.trendMetric));
    const total = values.reduce((a, b) => a + b, 0);
    const maxVal = Math.max(...values, 0);

    if ($("#trendWindowSum")) $("#trendWindowSum").textContent = formatMetric(total, state.trendMetric);
    if ($("#trendWindowLabel")) $("#trendWindowLabel").textContent = `近 ${slice.length} 天累计`;
    const hoverNote = $("#trendHoverNote");
    if (hoverNote) hoverNote.textContent = "选择日期查看明细";

    host.innerHTML = slice.map((d, idx) => {
      const val = values[idx];
      const pct = maxVal > 0 ? (val / maxVal) * 100 : 0;
      const shortDate = String(d.date || "").slice(5);
      const showLabel = slice.length <= 7 || idx === 0 || idx === slice.length - 1 || idx % 5 === 0;
      const summary = `${d.date} · 费用 ${fmtUSD(d.cost_usd)} · 调用 ${fmtInt(d.calls)} 次 · Tokens ${fmtCompact((d.prompt_tokens || 0) + (d.completion_tokens || 0))}`;
      return `<div class="trend-bar-col" tabindex="0" role="img" aria-label="${esc(summary)}" data-summary="${esc(summary)}" title="${esc(summary)}">
        <div class="trend-bar-track">
          <div class="trend-bar-fill ${val === 0 ? "zero" : ""}" style="height:${pct}%"></div>
        </div>
        <span class="trend-bar-date">${showLabel ? esc(shortDate) : ""}</span>
      </div>`;
    }).join("");

    $$(".trend-bar-col", host).forEach((col) => {
      const show = () => { if (hoverNote) hoverNote.textContent = col.dataset.summary; };
      const reset = () => { if (hoverNote) hoverNote.textContent = "选择日期查看明细"; };
      col.addEventListener("mouseenter", show);
      col.addEventListener("focus", show);
      col.addEventListener("click", show);
      col.addEventListener("mouseleave", reset);
      col.addEventListener("blur", reset);
    });
  }

  function renderModelsList() {
    const dash = state.dash;
    const host = $("#userModelsList");
    if (!host || !dash) return;
    const currentModels = new Set(currentBoundModels(dash));
    const availableModels = new Set(Array.isArray(dash.available_models) ? dash.available_models : currentModels);
    const items = Array.isArray(dash.model_usage)
      ? dash.model_usage.filter((item) => availableModels.has(item.model))
      : [];
    const boundCount = currentModels.size;
    if ($("#boundModelCount")) $("#boundModelCount").textContent = String(boundCount);

    if (!items.length) {
      host.innerHTML = `<div class="empty-cell">当前暂无可用模型；如需开通模型，请联系管理员。</div>`;
      return;
    }

    host.innerHTML = items.map((item) => {
      const pool = item.pool;
      let badgeHTML = `<span class="model-quota-tag">历史调用模型（当前未绑定）</span>`;
      let progressHTML = "";

      if (item.bound) {
        if (item.quota_mode === "independent") {
          if (pool && !pool.unlimited) {
            const rem = Number(pool.remaining_usd) || 0;
            const quota = Number(pool.quota_usd) || 0;
            const used = Number(pool.used_usd) || 0;
            const pct = quota > 0 ? Math.min(100, (used / quota) * 100) : 0;
            badgeHTML = `<span class="model-quota-tag independent">独立额度 · 剩余 ${fmtUSD(rem)} / $${fmtQuotaNumber(quota)}</span>`;
            progressHTML = `<div class="quota-bar"><span style="width:${pct.toFixed(1)}%" class="${pct >= 95 ? "danger" : pct >= 80 ? "warn" : ""}"></span></div>`;
          } else {
            badgeHTML = `<span class="model-quota-tag independent">独立额度 · 不限</span>`;
          }
        } else if (pool && !pool.unlimited) {
          badgeHTML = `<span class="model-quota-tag">共享额度剩余 ${fmtUSD(pool.remaining_usd)}</span>`;
        } else {
          badgeHTML = `<span class="model-quota-tag">共享额度不限</span>`;
        }
      }

      const tokens = (Number(item.prompt_tokens) || 0) + (Number(item.completion_tokens) || 0);
      return `<div class="user-model-item">
        <div class="user-model-top">
          <div class="user-model-name">${modelLabelHTML(item.model, item.family)}</div>
          ${badgeHTML}
        </div>
        ${progressHTML}
        <div class="user-model-meta">
          <span>调用 <strong>${fmtInt(item.calls)}</strong> 次</span>
          <span>Tokens <strong>${fmtCompact(tokens)}</strong></span>
          <span>累计花费 <strong>${fmtUSD(item.cost_usd)}</strong></span>
        </div>
      </div>`;
    }).join("");
  }

  async function loadDashboard() {
    const status = $("#dashboardStatus"), retry = $("#retryDashboard");
    retry.classList.add("hidden");
    if (!state.dash) {
      status.textContent = "正在加载个人控制台…";
      status.classList.remove("hidden");
    }
    try {
      const res = await fetch("/api/user/dashboard", { cache: "no-store" });
      if (res.status === 401) {
        state.dash = null;
        state.keyVisible = false;
        $("#keyDisplay").textContent = "";
        $("#snippetCode").textContent = "";
        renderProfile(null);
        status.classList.add("hidden");
        $("#refreshBtn").classList.add("hidden");
        const response = await fetch("/api/auth/status", {cache:"no-store"}).catch(() => null);
        if (response?.ok && (await response.json()).enabled === false) {
          $("#unauthCard h1").textContent = "本站未开放个人登录";
          $("#unauthMessage").textContent = "可在首页使用 API 密钥查看额度。";
          $("#unauthCard .ghost").href = "/#keyCard";
          $("#unauthCard .ghost").textContent = "查看额度";
          $("#unauthCard .primary").classList.add("hidden");
        }
        $("#dashboardContent")?.classList.add("hidden");
        $("#unauthCard")?.classList.remove("hidden");
        return false;
      }
      const data = await res.json().catch(() => ({}));
      if (!res.ok || !data.key) throw new Error("dashboard");
      state.dash = data;
      status.classList.add("hidden");
      $("#refreshBtn").classList.remove("hidden");
      $("#unauthCard")?.classList.add("hidden");
      $("#dashboardContent")?.classList.remove("hidden");
      renderProfile(data.user);
      renderKeyCard();
      renderQuotaAndTelemetry();
      renderTrendChart();
      renderModelsList();
      return true;
    } catch {
      status.textContent = state.dash ? "更新失败，仍显示上次数据。" : "无法加载个人控制台，请稍后重试。";
      status.classList.remove("hidden");
      retry.classList.toggle("hidden", !!state.dash);
      return false;
    }
  }

  let userLogRequest = 0;
  async function loadUserLogs() {
    const tbody = $("#userLogsBody");
    if (!tbody) return;
    savePersonalView();
    const request = ++userLogRequest;
    tbody.setAttribute("aria-busy", "true");
    $("#userLogRefresh").disabled = true;
    if (!state.logTotal) tbody.innerHTML = '<tr><td colspan="7" class="empty-cell">正在加载调用日志…</td></tr>';
    const params = new URLSearchParams({
      page: String(state.logPage),
      size: String(state.logSize),
    });
    if (state.logQuery) params.set("q", state.logQuery);
    if (state.logStatus) params.set("status", state.logStatus);

    try {
      const res = await fetch(`/api/user/logs?${params.toString()}`, { cache: "no-store" });
      if (request !== userLogRequest) return;
      if (!res.ok) {
        tbody.innerHTML = `<tr><td colspan="7" class="empty-cell">无法加载调用记录</td></tr>`;
        return;
      }
      const data = await res.json();
      if (request !== userLogRequest) return;
      const items = Array.isArray(data.items) ? data.items : [];
      state.logTotal = Number(data.total) || 0;
      const totalPages = Math.max(1, Math.ceil(state.logTotal / state.logSize));
      if (state.logPage > totalPages) { state.logPage = totalPages; return loadUserLogs(); }

      if ($("#userLogTotal")) $("#userLogTotal").textContent = fmtInt(state.logTotal);
      if ($("#userLogPageInfo")) $("#userLogPageInfo").textContent = `${state.logPage} / ${totalPages}`;
      if ($("#userLogPrev")) $("#userLogPrev").disabled = state.logPage <= 1;
      if ($("#userLogNext")) $("#userLogNext").disabled = state.logPage >= totalPages;
      if ($("#userLogSummaryText")) {
        const s = data.summary || {};
        $("#userLogSummaryText").textContent = state.logTotal > 0
          ? `合计费用 ${fmtUSD(s.cost_usd)}`
          : "";
      }

      if (!items.length) {
        tbody.innerHTML = `<tr><td colspan="7" class="empty-cell">暂无匹配的调用记录</td></tr>`;
        return;
      }

      tbody.innerHTML = items.map((row) => {
        const ok = row.status >= 200 && row.status < 300;
        const statusCls = ok ? "ok" : "err";
        const latency = row.latency_ms ? `${ (row.latency_ms / 1000).toFixed(2) }s` : "—";
        const ttft = row.first_token_ms ? `首字 ${(row.first_token_ms / 1000).toFixed(2)}s` : "";
        const errNote = !ok && row.error ? `<div class="muted" style="font-size:11px;max-width:240px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(row.error)}">${esc(row.error)}</div>` : "";
        const redaction = row.billing?.request_redaction;
        const redactionStates = { redacted: "已替换敏感文本", checked: "已检查，无命中", observed: "仅观察，原文仍发送", unchecked: "含未检查内容", rejected: "发送前已拒绝", disabled: "未启用请求脱敏" };
        const redactionNote = redaction ? `<div class="muted" style="font-size:11px">${esc(redactionStates[redaction.status] || "处理状态未知")}${redaction.unchecked?.length && redaction.status !== "unchecked" ? " · 含未检查内容" : ""}</div>` : "";
        return `<tr>
          <td><code>${esc(fmtBeijingTime(row.created_at))}</code></td>
          <td>${modelLabelHTML(row.model)}</td>
          <td><code>${esc(row.endpoint || "/v1/chat/completions")}</code></td>
          <td><code>${fmtInt(row.prompt_tokens)}</code> / <code>${fmtInt(row.completion_tokens)}</code></td>
          <td><code>${esc(latency)}</code>${ttft ? `<div class="muted" style="font-size:11px">${esc(ttft)}</div>` : ""}</td>
          <td><code>${fmtUSD(row.cost_usd)}</code></td>
          <td><span class="http-badge ${statusCls}">${esc(row.status || 0)}</span>${errNote}${redactionNote}</td>
        </tr>`;
      }).join("");
    } catch {
      if (request === userLogRequest) tbody.innerHTML = '<tr><td colspan="7" class="empty-cell">加载失败，请刷新调用日志。</td></tr>';
    } finally {
      if (request === userLogRequest) {
        tbody.setAttribute("aria-busy", "false");
        $("#userLogRefresh").disabled = false;
      }
    }
  }

  async function rotateUserKey() {
    const btn = $("#confirmRotateBtn");
    if (btn) btn.disabled = true;
    try {
      const res = await fetch("/api/user/key/regenerate", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-APIShare-Request": "user-console",
        },
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        toast(data.error || "轮换密钥失败");
        return;
      }
      $("#rotateDialog")?.close();
      state.keyVisible = true;
      await loadDashboard();
      toast("已生成新的专属密钥，请及时更新客户端配置");
    } catch {
      toast("网络异常，轮换密钥失败");
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  async function logoutUser() {
    try {
      await fetch("/api/auth/logout", {
        method: "POST",
        headers: { "X-APIShare-Request": "user-console" },
      });
    } finally {
      window.location.href = "/";
    }
  }

  // ---------- Personal prompt settings ----------

  async function loadAgentPurgeSettings() {
    const button = $("#saveAgentPurgeUser");
    if (button) button.disabled = true;
    try {
      const res = await fetch("/api/user/agent-purge", { cache: "no-store" });
      const view = await res.json();
      if (!res.ok) throw new Error(view.error || "加载提示词设置失败");
      state.agentPurge = view;
      renderAgentPurgeSettings();
    } catch (error) {
      state.agentPurge = null;
      const note = $("#agentPurgeUnavailable");
      if (note) { note.textContent = error.message; note.classList.remove("hidden"); }
    }
  }

  function renderAgentPurgeSettings() {
    const view = state.agentPurge;
    if (!view) return;
    const available = !!view.enabled;
    const note = $("#agentPurgeUnavailable");
    note.textContent = available ? "" : "管理员尚未开放此功能。你的原有请求将正常转发。";
    note.classList.toggle("hidden", available);
    $("#agentPurgeUserEnabled").checked = !!view.user_enabled;
    $("#agentPurgeUserEnabled").disabled = !available;
    $("#agentPurgeMode").value = view.mode || "append";
    $("#agentPurgeMode").disabled = !available;
    const templates = Array.isArray(view.personas) ? view.personas : [];
    const templateSelect = $("#agentPurgeTemplateSelect");
    $("#agentPurgeTemplateCount").textContent = String(templates.length);
    templateSelect.innerHTML = '<option value="" disabled>请选择内置模板</option>' + templates.map((item) => `<option value="${esc(item.id)}">${esc(item.name)} · ${esc(item.id)}</option>`).join("");
    templateSelect.value = view.persona_id || "neutral";
    templateSelect.disabled = !available || !templates.length;
    renderAgentPurgeTemplatePreview();
    const models = Array.isArray(view.models) ? view.models : [];
    $("#agentPurgeModels").innerHTML = models.length
      ? models.map((model) => `<li class="agent-purge-model">${esc(model)}</li>`).join("")
      : '<li class="muted">当前没有管理员开放且你有权使用的角色替换模型。</li>';
    $("#saveAgentPurgeUser").disabled = !available;
    updateAgentPurgeSelection();
  }

  function renderAgentPurgeTemplatePreview() {
    const view = state.agentPurge;
    if (!view) return;
    const id = $("#agentPurgeTemplateSelect").value;
    const selected = (view.personas || []).find((item) => item.id === id);
    $("#agentPurgeTemplateName").textContent = selected?.name || "未选择模板";
    $("#agentPurgeTemplateDescription").textContent = selected
      ? `${selected.description || ""} · ${fmtInt(selected.characters)} 字符`
      : "原选择不可用，请重新选择内置模板。";
    const source = selected?.source || {};
    $("#agentPurgeTemplateSource").textContent = selected
      ? `${source.repository} · ${source.path} · ${(source.revision || "").slice(0, 8)} · 原文仅去除 YAML 元数据`
      : "";
    $("#agentPurgePromptPreview").textContent = selected?.text || "";
  }

  function updateAgentPurgeSelection() {
    const view = state.agentPurge;
    if (!view) return;
    const models = Array.isArray(view.models) ? view.models.length : 0;
    const templateSelected = !!$("#agentPurgeTemplateSelect").value;
    const enabled = $("#agentPurgeUserEnabled").checked && view.enabled;
    const badge = $("#agentPurgeStatus");
    badge.textContent = !view.enabled ? "站点未开放" : !enabled ? "未启用" : !templateSelected ? "待选择角色" : !models ? "暂无可用模型" : "已选择启用";
    badge.className = "status-pill " + (enabled && models && templateSelected ? "on" : "off");
    $("#agentPurgeSelectionNote").textContent = `${models} 个模型可用于角色替换，无需选择渠道。开启后对所有客户端生效，不依赖 User-Agent；失败重试也只会使用管理员授权的渠道。列表之外的模型仍可正常请求，只是不会进行提示词替换。修改后请保存。`;
    const mode = $("#agentPurgeMode").value;
    $("#agentPurgeModeHint").textContent = mode === "strict"
      ? "严格替换会移除请求中可控的 system/developer 原文，可能影响工具使用说明。独立结构化工具仍保留；客户端或上游另加的内容不受此开关控制。"
      : mode === "replace"
      ? "近似删除 system/developer 中自称客户端身份的行，再加入模板；其余说明保留，无法保证识别全部身份文本。"
      : "保留原有说明，把模板放在 system 提示词之前；Anthropic / Gemini 原有缓存块保持结构。";
  }

  async function saveAgentPurgeSettings() {
    const view = state.agentPurge, button = $("#saveAgentPurgeUser");
    if (!view || !view.enabled) return;
    const payload = {
      enabled: $("#agentPurgeUserEnabled").checked,
      mode: $("#agentPurgeMode").value,
      persona_id: $("#agentPurgeTemplateSelect").value,
      revision: view.revision,
    };
    if (!payload.persona_id) {
      toast("请选择内置模板");
      return;
    }
    button.disabled = true;
    button.setAttribute("aria-busy", "true");
    button.textContent = "正在保存…";
    try {
      const res = await fetch("/api/user/agent-purge", {
        method: "PUT", headers: { "Content-Type": "application/json", "X-APIShare-Request": "user-console" },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "保存提示词设置失败");
      state.agentPurge = data;
      renderAgentPurgeSettings();
      toast("个性化提示词设置已保存");
    } catch (error) { toast(error.message || "网络异常，保存提示词设置失败"); }
    finally {
      button.disabled = !state.agentPurge?.enabled;
      button.setAttribute("aria-busy", "false");
      button.textContent = "保存提示词设置";
    }
  }

  async function redactionAPI(path, method = "GET", body) {
    const res = await fetch("/api/user/" + path, {
      method, cache: "no-store",
      headers: { "Content-Type": "application/json", "X-APIShare-Request": "user-console" },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.error || "请求脱敏操作失败");
    return data;
  }

  function renderUserRedaction(view) {
    state.requestRedaction = view;
    $("#userRequestRedactionEnabled").checked = !!view.enabled;
    $("#userRequestRedactionEnabled").disabled = false;
    $("#saveUserRequestRedaction").disabled = false;
    const badge = $("#userRequestRedactionStatus");
    badge.textContent = view.enabled ? "已开启" : "已关闭";
    badge.className = "status-pill " + (view.enabled ? "on" : "off");
    $("#userRequestRedactionNote").textContent = "已保存 · 个人修订 " + view.revision + "。现有 WebSocket 在设置变化后需重连。音频、Realtime 等接口不检查文本，不能视为全部内容已脱敏。";
    $("#userRequestRedactionError").classList.add("hidden");
  }

  async function loadUserRedaction() {
    try { renderUserRedaction(await redactionAPI("request-processing")); }
    catch (error) {
      state.requestRedaction = null;
      $("#saveUserRequestRedaction").disabled = true;
      $("#userRequestRedactionEnabled").disabled = true;
      const note = $("#userRequestRedactionError");
      note.textContent = error.message; note.classList.remove("hidden");
    }
  }

  async function saveUserRedaction() {
    if (!state.requestRedaction) return;
    const button = $("#saveUserRequestRedaction");
    button.disabled = true;
    try {
      renderUserRedaction(await redactionAPI("request-processing/redaction", "PUT", {
        enabled: $("#userRequestRedactionEnabled").checked,
        revision: state.requestRedaction.revision,
      }));
      toast("个人请求脱敏设置已保存");
    } catch (error) {
      const note = $("#userRequestRedactionError");
      note.textContent = error.message + "；草稿未保存，服务端状态仍为" + (state.requestRedaction.enabled ? "开启" : "关闭") + "。版本冲突时请刷新后比较。";
      note.classList.remove("hidden");
    } finally { button.disabled = false; }
  }

  async function dryRunUserRedaction() {
    const button = $("#userRequestRedactionDryRun"), output = $("#userRequestRedactionResult");
    button.disabled = true;
    try {
      const result = await redactionAPI("request-processing/redaction/dry-run", "POST", {
        format: $("#userRequestRedactionFormat").value,
        body_json: $("#userRequestRedactionSample").value,
      });
      output.textContent = "开启后的入口正文预览。真实调用的拒绝原因可在调用记录中查看。\n" + JSON.stringify(result, null, 2);
    } catch (error) { output.textContent = error.message; }
    finally { button.disabled = false; }
  }

  function bindEvents() {
    $("#saveUserRequestRedaction")?.addEventListener("click", saveUserRedaction);
    $("#userRequestRedactionDryRun")?.addEventListener("click", dryRunUserRedaction);
    $("#userRequestRedactionEnabled")?.addEventListener("change", () => {
      $("#userRequestRedactionNote").textContent = "有未保存修改；点击保存后才会生效。";
    });
    $("#userRequestRedactionSample").value = JSON.stringify({ model: "example-model", messages: [{ role: "user", content: "联系 jane@example.com，电话 13812345678" }] }, null, 2);
    $("#toggleKeyBtn")?.addEventListener("click", () => {
      state.keyVisible = !state.keyVisible;
      renderKeyCard();
    });
    $("#copyKeyBtn")?.addEventListener("click", () => {
      if (state.dash?.key?.key) {
        copyText(state.dash.key.key, "专属 API 密钥已复制");
      }
    });
    $("#copySnippetBtn")?.addEventListener("click", () => {
      const code = $("#snippetCode")?.textContent || "";
      if (code) copyText(code, state.keyVisible ? "已复制含密钥的配置，请妥善保存。" : "已复制示例，使用前请替换密钥。");
    });

    $$("[data-snippet]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.snippetKind = btn.dataset.snippet || "openai";
        savePersonalView();
        $$("[data-snippet]").forEach((b) => b.setAttribute("aria-pressed", b === btn ? "true" : "false"));
        renderSnippet();
      });
    });

    $$("[data-days]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.trendDays = Number(btn.dataset.days) || 7;
        savePersonalView();
        $$("[data-days]").forEach((b) => b.setAttribute("aria-pressed", b === btn ? "true" : "false"));
        renderTrendChart();
      });
    });

    $$("[data-metric]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.trendMetric = btn.dataset.metric || "cost";
        savePersonalView();
        $$("[data-metric]").forEach((b) => b.setAttribute("aria-pressed", b === btn ? "true" : "false"));
        renderTrendChart();
      });
    });

    const rotateDialog = $("#rotateDialog");
    $("#rotateKeyBtn")?.addEventListener("click", () => rotateDialog?.showModal());
    $("#closeRotateDialog")?.addEventListener("click", () => rotateDialog?.close());
    $("#cancelRotateBtn")?.addEventListener("click", () => rotateDialog?.close());
    $("#confirmRotateBtn")?.addEventListener("click", rotateUserKey);

    $("#refreshBtn").addEventListener("click", refreshDashboard);
    $("#retryDashboard").addEventListener("click", refreshDashboard);

    $("#logoutBtn")?.addEventListener("click", logoutUser);
    $("#saveAgentPurgeUser")?.addEventListener("click", saveAgentPurgeSettings);
    $("#agentPurgeTemplateSelect")?.addEventListener("change", renderAgentPurgeTemplatePreview);
    $(".agent-purge-panel")?.addEventListener("change", updateAgentPurgeSelection);

    let searchTimer = 0;
    $("#userLogSearch")?.addEventListener("input", (e) => {
      userLogRequest++;
      window.clearTimeout(searchTimer);
      searchTimer = window.setTimeout(() => {
        state.logQuery = String(e.target.value || "").trim();
        state.logPage = 1;
        loadUserLogs();
      }, 260);
    });
    $("#userLogStatus")?.addEventListener("change", (e) => {
      state.logStatus = String(e.target.value || "");
      state.logPage = 1;
      loadUserLogs();
    });
    $("#userLogRefresh")?.addEventListener("click", () => loadUserLogs());
    $("#userLogPrev")?.addEventListener("click", () => {
      if (state.logPage > 1) {
        state.logPage -= 1;
        loadUserLogs();
      }
    });
    $("#userLogNext")?.addEventListener("click", () => {
      state.logPage += 1;
      loadUserLogs();
    });
  }

  async function refreshDashboard() {
    const button = $("#refreshBtn");
    if (button.disabled) return;
    button.disabled = true;
    try {
      if (await loadDashboard()) await Promise.all([loadUserLogs(), loadAgentPurgeSettings(), loadUserRedaction()]);
    } finally {
      button.disabled = false;
    }
  }
  function savePersonalView() {
    window.APIShareView.write({
      client: state.snippetKind !== "openai" && state.snippetKind,
      days: state.trendDays !== 7 && state.trendDays,
      metric: state.trendMetric !== "cost" && state.trendMetric,
      page: state.logPage > 1 && state.logPage, status: state.logStatus, q: state.logQuery,
    }, "usage");
  }
  function init() {
    const params = window.APIShareView.read(true);
    const controls = [["snippet", "client", "snippetKind"], ["days", "days", "trendDays"], ["metric", "metric", "trendMetric"]];
    for (const [attr, name, key] of controls) {
      const buttons = $$("[data-" + attr + "]");
      const selected = buttons.find(button => button.dataset[attr] === params.get(name));
      if (!selected) continue;
      state[key] = attr === "days" ? Number(selected.dataset[attr]) : selected.dataset[attr];
      buttons.forEach(button => button.setAttribute("aria-pressed", String(button === selected)));
    }
    window.APIShareView.select($("#userLogStatus"), params.get("status"));
    state.logStatus = $("#userLogStatus").value;
    state.logQuery = $("#userLogSearch").value = params.get("q") || "";
    state.logPage = window.APIShareView.page(params.get("page"));
    bindEvents();
    loadBranding();
    refreshDashboard();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init, { once: true });
  } else {
    init();
  }
})();
