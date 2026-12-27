/* Each save endpoint owns its own draft, even when the user switches tabs. */
const settingsGroups = {
  prompts: { root: "settingsPrompts", sections: ["settingsPrompts"], save: "saveAgentPurgePolicy", label: "提示词授权" },
  redaction: { root: "settingsRedaction", sections: ["settingsRedaction"], save: "saveRequestRedaction", label: "请求脱敏" },
  search: { root: "webSearchSettingsForm", sections: ["webSearchSettingsForm"], save: "saveWebSearch", label: "网页搜索" },
  general: { root: "settingsForm", sections: ["settingsAuth", "settingsQuota", "settingsAppearance", "settingsScheduling", "settingsRetention"], save: "saveGeneral", label: "通用设置" },
};
const settingsBaseline = new Map();
const dirtySettings = new Set();

function settingsSnapshot(id) {
  if (id === "settingsPrompts") {
    // Keep hidden pairs in the comparison when the search box filters the list.
    return JSON.stringify([$("agentPurgeAdminEnabled").checked, agentPurgePolicyState?.pairs?.map((pair) => !!pair.enabled)]);
  }
  if (id === "settingsQuota") {
    return JSON.stringify([$("setXAuthQps").value, $("setXAuthConc").value, $("xauthDefaultModels").value,
      $("xauthDefaultModelInput").value, keyQuotaPayload("xauthDefault")]);
  }
  const fields = [...$(id).querySelectorAll("input, select, textarea")].filter((field) =>
    !field.readOnly && field.type !== "file" && !field.closest(".request-redaction-test, #settingsQuota"));
  return JSON.stringify(fields.map((field) => {
    if (field.type === "password") return !!field.value;
    return field.type === "checkbox" ? field.checked : field.value;
  }));
}

function jumpToSetting(id) {
  const target = $(id);
  if (target.tagName !== "BUTTON") target.tabIndex = -1;
  target.focus({preventScroll: true});
  target.scrollIntoView({block: target.tagName === "BUTTON" ? "center" : "start", behavior: motionBehavior()});
}

function renderSettingsDrafts() {
  const bar = $("settingsDrafts");
  bar.classList.toggle("hidden", !dirtySettings.size);
  bar.textContent = dirtySettings.size ? "有未保存修改" : "";
  for (const group of Object.values(settingsGroups)) {
    if (!group.sections.some((id) => dirtySettings.has(id))) continue;
    const button = document.createElement("button");
    button.type = "button";
    button.className = "text-btn";
    button.textContent = group.label + " · 去保存";
    button.onclick = () => jumpToSetting(group.save);
    bar.append(button);
  }
}

function updateSettingsDraft(group, saved = false) {
  for (const id of settingsGroups[group].sections) {
    if (!saved && !settingsBaseline.has(id)) continue;
    const current = settingsSnapshot(id);
    if (saved) settingsBaseline.set(id, current);
    const changed = settingsBaseline.get(id) !== current;
    if (changed) dirtySettings.add(id);
    else dirtySettings.delete(id);
    const link = document.querySelector('[data-jump="' + id + '"]');
    link.classList.toggle("has-changes", changed);
    link.querySelector("small").hidden = !changed;
    $(id).classList.toggle("has-changes", changed);
  }
  if (group === "redaction" && requestRedactionState) {
    $("requestRedactionStatus").textContent = dirtySettings.has("settingsRedaction")
      ? "有未保存修改。试运行使用草稿，保存成功后才生效。"
      : "已加载全局策略，仅作用于普通 API Key。个人设置独立。";
  }
  renderSettingsDrafts();
}

function initSettingsDirectory() {
  document.querySelectorAll("#settingsDirectory [data-jump]").forEach((button) => {
    const marker = document.createElement("small");
    marker.textContent = "未保存";
    marker.hidden = true;
    button.append(marker);
    button.onclick = () => jumpToSetting(button.dataset.jump);
  });
  for (const [name, group] of Object.entries(settingsGroups)) {
    const root = $(group.root);
    const check = (event) => {
      if (!event.target.closest(".request-redaction-test")) updateSettingsDraft(name);
    };
    root.addEventListener("input", check);
    root.addEventListener("change", check);
  }
}

async function loadSettings(discard = false) {
  const loaders = { prompts: loadAgentPurgePolicy, redaction: loadRequestRedactionPolicy, search: loadWebSearchSettings, general: loadGeneralSettings };
  await Promise.all(Object.entries(loaders).map(async ([name, load]) => {
    const group = settingsGroups[name], root = $(group.root);
    if (root.inert || (!discard && group.sections.some((id) => dirtySettings.has(id)))) return;
    root.inert = true;
    try { await load(); } finally { root.inert = false; }
  }));
}
