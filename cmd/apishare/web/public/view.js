// Only explicit view controls belong in links. Never serialize a form or its inputs.
window.APIShareView = (() => {
  function read(fragment = false) {
    return new URLSearchParams(fragment ? location.hash.split("?")[1] : location.search);
  }
  function write(values, route = "") {
    const url = new URL(location.href);
    const params = route ? new URLSearchParams() : url.searchParams;
    for (const [key, value] of Object.entries(values)) {
      // A pasted token in a search box must not become part of a shared link.
      if (value == null || value === "" || value === false || /(?:sk-|apim-|bearer\s+)[a-z0-9_-]{6,}/i.test(String(value))) params.delete(key);
      else params.set(key, String(value));
    }
    if (route) {
      if (!params.size && !url.hash) return;
      url.hash = route + (params.size ? "?" + params : "");
    }
    if (url.href !== location.href) history.replaceState(history.state, "", url);
  }
  function page(value) {
    const n = Number(value);
    return Number.isSafeInteger(n) && n > 0 && n <= 1000000 ? n : 1;
  }
  function select(field, value) {
    const options = Array.from(field.options);
    field.value = (options.find(option => option.value === value) ||
      options.find(option => option.defaultSelected) || options[0]).value;
  }

  // Extend the native action's hit area without adding a second keyboard stop.
  function rows(container, rowSelector, actionSelector) {
    container.addEventListener("click", event => {
      if (event.defaultPrevented || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
      const control = event.target.closest("button,a,input,select,textarea,label,summary,details,[tabindex],[contenteditable]");
      if (control && container.contains(control)) return;
      const row = event.target.closest(rowSelector);
      if (!row || !container.contains(row)) return;
      const selection = window.getSelection();
      if (selection && !selection.isCollapsed && row.contains(selection.anchorNode)) return;
      const action = row.querySelector(actionSelector);
      if (!action || action.disabled) return;
      action.focus({preventScroll: true});
      action.click();
    });
  }
  return {read, write, page, select, rows};
})();
