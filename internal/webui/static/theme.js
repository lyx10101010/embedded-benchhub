// theme.js runs in <head>, before the first paint, so the page never flashes
// in the wrong theme. "auto" follows the system; "light" and "dark" are kept
// in this browser only.
(function () {
  "use strict";
  const KEY = "benchhub.theme";
  const root = document.documentElement;

  function stored() {
    try {
      const v = localStorage.getItem(KEY);
      return v === "light" || v === "dark" ? v : "auto";
    } catch {
      return "auto";
    }
  }

  function apply(mode) {
    if (mode === "auto") delete root.dataset.theme;
    else root.dataset.theme = mode;
  }

  apply(stored());

  document.addEventListener("DOMContentLoaded", () => {
    const group = document.getElementById("theme-switch");
    if (!group) return;
    const buttons = group.querySelectorAll("button[data-theme-mode]");
    const mark = (mode) => buttons.forEach((b) => b.setAttribute("aria-checked", String(b.dataset.themeMode === mode)));
    mark(stored());
    buttons.forEach((b) => {
      b.onclick = () => {
        const mode = b.dataset.themeMode;
        try {
          if (mode === "auto") localStorage.removeItem(KEY);
          else localStorage.setItem(KEY, mode);
        } catch {
          // Storage blocked: the choice still holds until the page reloads.
        }
        apply(mode);
        mark(mode);
      };
    });
  });
})();
