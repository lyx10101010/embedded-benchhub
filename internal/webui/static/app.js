// benchhub web UI.
//
// Every page signs in: with a user name and password, or with a personal
// token, which a link may carry in the URL fragment. A bench with no
// administrator yet shows the setup dialog first, which takes the setup
// code benchhub printed. Console output streams over a WebSocket as
// binary frames; control changes and timeline events arrive as JSON.
(function () {
  "use strict";

  const TOKEN_KEY = "benchhub.token";
  // MIN_PASSWORD is the shortest password the server takes; it checks too.
  const MIN_PASSWORD = 8;
  const $ = (id) => document.getElementById(id);

  // Replies the terminal emulator generates on its own (cursor position,
  // device attributes, ...). They only reach the device while we hold
  // control, and never while history is replayed.
  const REPORT = /^\x1b\[(?:\d+;\d+R|[?>][\d;]*c|\d*n|[IO])$/;

  // Prompt presets for console_exec. They match the prompt at the very end
  // of the output, not at the start of a line: a command whose output has no
  // trailing newline (printf, cat of such a file) leaves the prompt mid-line.
  const PROMPTS = {
    auto: String.raw`(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+:[^\s#$]*\$ |[\w.-]+ # |=> )$`,
    linux: String.raw`\S+@[^:\s]+:[^#$]*[#$] $`,
    uboot: String.raw`([\w.-]+ # |=> )$`,
    zephyr: String.raw`[\w.-]+:[^\s#$]*\$ $`,
  };
  // Presets from earlier versions; editing such a device switches it to the
  // current preset.
  const LEGACY_PROMPTS = {
    [String.raw`(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`]: "auto", // before Zephyr prompts
    [String.raw`(?m)^(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`]: "auto",
    [String.raw`(?m)^\S+@[^:\s]+:[^#$]*[#$] $`]: "linux",
    [String.raw`(?m)^([\w.-]+ # |=> )$`]: "uboot",
  };

  const state = {
    token: "", // the session or personal token every request carries
    you: null,
    self: null, // the user as whoami named them; you follows each stream's hello
    hub: "", // this hub's name in the mesh; "" when it is in none
    hubs: [], // the other hubs and whether they answered, from /api/v1/mesh/hubs
    linkDown: null, // {name, hub, board}: the shown board, whose hub's link went down
    admin: false,
    targets: [],
    current: null,
    panes: [], // the console panes shown, made by makePane
    eventSeq: 0, // the newest board event (seq) the Activity timeline shows
    focus: 0, // which pane has the focus: typing and the Keys menu act on its console
    layout: "1", // the panes' layout, an id from LAYOUTS
    paneConsoles: [], // the console wanted in each pane of the layout, as remembered
    consoles: [], // the consoles of the device in the editor
    conIndex: -1, // which of them the form shows
    probeBusy: "",
    powerBusy: "",
    sendAbort: null,
    connBusy: "",
    inflight: 0, // requests other than GET still running
    version: "", // the version this page was loaded from
    newVersion: "", // set when benchhub answers as another version
    control: { state: "free" },
    editing: null,
    settings: null,
    users: [], // the users, for administrators
    grants: [], // the grants of the device in the editor
    accessRevision: "", // the revision of those grants, as loaded
    boards: [], // every board's default level and consoles, for a user's Boards table
    userGrants: [], // the grants of the user on the user page
    userGrantsRevision: "", // the revision of those grants, as loaded
    boardsDirty: false, // the user page's Boards table has changes not saved yet
    profileDirty: false, // the user page's profile fields have changes not saved yet
    editingUser: "", // the user on the user page; "" for a new one
    freshToken: null, // {name, token, why}: a token just made, shown once on its user's page
    settingsTab: "general", // the settings page's tab
    mesh: null, // this hub's place in the mesh, as Settings → Mesh loaded it
    meshEdit: null, // the ID of the link the edit form changes, null while it is closed
    meshAt: 0, // when the mesh was last asked for (ms), for the slow poll
    meshBusy: false, // an ask for the mesh is on its way
    meshAdd: null, // a hub being added, so that its button cannot be pressed twice
    meshRequest: null, // the request the accept dialog is about
    meshAddHub: null, // the hub the accept dialog adds, when it is not a request
    agents: [], // agent users, for the Connect page
    hostKey: "",
    page: "", // the page shown, as in PAGES
    address: "", // the address shown, such as "/devices/router-01/general"
    editor: null, // the open editor's address prefix, such as "/devices/router-01/"
    dirty: false, // the open editor has changes not saved yet
    deviceTab: "general", // the device editor's tab
    newDevice: null, // {port, driver}: how a new device's first console starts, set by newDevice()
    view: null, // "ble" while the Bluetooth page is shown
    ble: { supported: false, allowed: false, conns: [], open: "", gen: 0, since: 0, agentsOn: null },
  };

  // ---- terminal -------------------------------------------------------------
  //
  // The terminals are the panes' (see makePane). What follows is shared by
  // all of them.

  // The browser keeps Ctrl+W (delete a word, in a shell) for closing the tab
  // and never shows it to the page. Ctrl+Backspace sends it instead, and
  // closing the tab with Ctrl held while typing in a terminal asks first.
  let ctrlAtTerm = false;
  window.addEventListener("beforeunload", (e) => {
    const typing = ctrlAtTerm && state.panes.some((p) => p.ws && p.ws.readyState === WebSocket.OPEN);
    ctrlAtTerm = false; // the key's release may never arrive
    if (typing) {
      e.preventDefault();
      e.returnValue = "";
    }
  });

  // Tell the user when their keys do not reach the terminal, for example
  // because a Vim-style browser extension took Esc and moved the focus
  // away. Only when they are evidently typing at the terminal: a key is
  // pressed, no terminal has the focus, and the mouse is over the consoles
  // or a terminal was the last thing they used. Clicking elsewhere on the
  // page never shows it.
  const panesBox = $("panes");
  let pointerOverTerm = false;
  let typingAtTerm = false;
  panesBox.addEventListener("pointerenter", () => (pointerOverTerm = true));
  panesBox.addEventListener("pointerleave", () => (pointerOverTerm = false));
  document.addEventListener("pointerdown", (e) => {
    if (e.target.closest("#focus-hint")) return;
    $("focus-hint").hidden = true;
    if (!panesBox.contains(e.target)) typingAtTerm = false;
  }, true);
  const IGNORED_KEYS = new Set(["Shift", "Control", "Alt", "Meta", "CapsLock", "Tab", "NumLock", "ScrollLock"]);
  window.addEventListener("keydown", (e) => {
    if (state.panes.some((p) => document.activeElement === p.term.textarea) || IGNORED_KEYS.has(e.key)) return;
    if (state.page !== "console" || $("stage").hidden || document.querySelector("dialog[open]")) return;
    if (e.target instanceof Element && e.target.closest("input, select, textarea, button, a, summary, dialog")) return;
    if (pointerOverTerm || typingAtTerm) $("focus-hint").hidden = false;
  }, true);
  $("focus-hint").onclick = () => focusTerm();

  // ---- wiring -------------------------------------------------------------

  // action sends msg over the focused pane's stream: the keys act on the
  // console the user is typing at.
  const action = (msg) => () => {
    focusedPane()?.send(msg);
    focusTerm();
  };
  // The header's control buttons act on the focused pane's console; the
  // menu next to them on the whole board. "Hand to AI" releases everything
  // a person holds, so that an agent can take whichever console it needs.
  $("take").onclick = () => changeControl("take", "console");
  $("release").onclick = () => changeControl("release", state.you && state.you.kind === "agent" ? "console" : "board");
  $("banner-take").onclick = () => changeControl("take", "console");
  $("take-board").onclick = takeBoard;
  $("release-all").onclick = () => changeControl("release", "board");
  $("probe-take").onclick = takeBoard;
  $("power-take").onclick = takeBoard;
  popupMenu($("control-more"), $("control-menu"));
  $("break").onclick = action({ type: "break", ms: 250 });
  $("key-esc").onclick = () => typeKey("\x1b");
  $("key-ctrlc").onclick = () => typeKey("\x03");
  $("key-ctrlw").onclick = () => typeKey("\x17");

  // The Keys menu holds what cannot be typed: keys the browser or an
  // extension takes, and the serial break.
  popupMenu($("keys-btn"), $("keys-menu"));
  // The device's name in the header switches devices, which is the only
  // way to do it while the device list is hidden.
  popupMenu($("device-switch"), $("device-menu"), (box) => {
    box.replaceChildren(...state.targets.map((t) => deviceButton(t, "menuitem")));
    return box.querySelector('[aria-current="true"]');
  });
  // The layout menu offers no more panes than consoles the user may watch.
  popupMenu($("layout-btn"), $("layout-menu"), (box) => {
    box.replaceChildren(...layoutsFor(currentTarget()).map((l) => {
      const b = el("button", "");
      b.type = "button";
      b.setAttribute("role", "menuitemradio");
      b.setAttribute("aria-checked", String(l.id === state.layout));
      b.append(layoutIcon(l.id), l.label);
      b.onclick = () => setLayout(l.id);
      return b;
    }));
    return box.querySelector('[aria-checked="true"]');
  });
  // theme.js marks and applies the choice; this only opens the menu.
  popupMenu($("theme-btn"), $("theme-switch"), (box) => box.querySelector('[aria-checked="true"]'));

  // ---- language ---------------------------------------------------------------
  //
  // The page is written in English; I18N (i18n.js) holds the other languages,
  // keyed by the English text. translatePage swaps the page's own text in
  // place and t() translates what app.js writes, so switching the language
  // keeps unsaved form edits and the open consoles: nothing reloads.

  const LANG_KEY = "benchhub.lang";
  // I18N_ATTRS are the attributes people read or hear.
  const I18N_ATTRS = ["title", "placeholder", "aria-label", "alt"];
  // I18N_SKIP is never translated: the contents of an element marked
  // data-i18n-skip (terminals, logs, names of boards and users), and code,
  // keys and what was typed.
  const I18N_SKIP = "code, kbd, pre, textarea, script, style";
  // englishText keeps the English a text node showed before translatePage
  // changed it, so that switching back finds the key again.
  const englishText = new WeakMap();
  // fromTranslation leads from a translation back to its English key, for
  // text that t() wrote. A translation that several keys share is left out.
  const fromTranslation = new Map();
  for (const table of Object.values(I18N)) {
    for (const [en, tr] of Object.entries(table)) {
      fromTranslation.set(tr, fromTranslation.has(tr) && fromTranslation.get(tr) !== en ? null : en);
    }
  }
  let lang = "en";
  // langOverride is the choice made while localStorage is blocked.
  let langOverride = "";
  applyLanguage();
  popupMenu($("lang-btn"), $("lang-switch"), (box) => box.querySelector('[aria-checked="true"]'));
  for (const b of $("lang-switch").querySelectorAll("[data-lang]")) {
    b.onclick = () => {
      try {
        if (b.dataset.lang === "auto") localStorage.removeItem(LANG_KEY);
        else localStorage.setItem(LANG_KEY, b.dataset.lang);
      } catch (_) {
        // Storage blocked: the choice holds until the page reloads.
        langOverride = b.dataset.lang;
      }
      switchLanguage();
    };
  }
  // Auto follows the browser when its languages change.
  window.addEventListener("languagechange", () => {
    if (langChoice() === "auto") switchLanguage();
  });

  // langChoice is the language chosen in this browser: "auto", "en" or a
  // language I18N has.
  function langChoice() {
    let v = langOverride;
    try {
      v = localStorage.getItem(LANG_KEY) || v;
    } catch (_) {}
    return v === "en" || Object.hasOwn(I18N, v) ? v : "auto";
  }

  // resolveLang turns a choice into a language. Auto takes the first of the
  // browser's preferred languages that is Chinese or English, in any variant.
  function resolveLang(choice) {
    if (choice !== "auto") return choice;
    for (const l of navigator.languages?.length ? navigator.languages : [navigator.language || ""]) {
      if (/^zh\b/i.test(l)) return "zh-CN";
      if (/^en\b/i.test(l)) return "en";
    }
    return "en";
  }

  // applyLanguage sets the page's language from the choice and translates
  // the page. It runs before boot(), so that the sign-in and setup dialogs
  // open in the right language.
  function applyLanguage() {
    const choice = langChoice();
    lang = resolveLang(choice);
    document.documentElement.lang = lang;
    translatePage(document.body);
    for (const b of $("lang-switch").querySelectorAll("[data-lang]")) {
      b.setAttribute("aria-checked", String(b.dataset.lang === choice));
    }
  }

  // switchLanguage applies a new choice and draws again what app.js wrote
  // and can draw without losing anything. Forms keep what was typed; text
  // a form or panel wrote itself follows when it is next drawn.
  function switchLanguage() {
    applyLanguage();
    if (!state.you) return;
    refreshTargets();
    if (state.page === "users" && !state.editor) renderUsers();
  }

  // t translates s, an English text, into the page's language and fills in
  // its {placeholders} from vars. A text without a translation stays English.
  function t(s, vars) {
    let out = I18N[lang]?.[s] || s;
    if (vars) out = out.replace(/\{(\w+)\}/g, (m, k) => (Object.hasOwn(vars, k) ? String(vars[k]) : m));
    return out;
  }

  // englishOf finds the English of shown, a text on the page. known is the
  // English remembered for it, which holds while shown is that text or one
  // of its translations; otherwise the text changed since.
  function englishOf(shown, known) {
    if (known !== undefined && known !== null && (shown === known || Object.values(I18N).some((d) => d[known] === shown))) {
      return known;
    }
    return fromTranslation.get(shown) || shown;
  }

  // isKey says whether some language translates s.
  function isKey(s) {
    return Object.values(I18N).some((d) => Object.hasOwn(d, s));
  }

  // translatePage translates the text nodes and the I18N_ATTRS under root
  // into the page's language. The English is kept, on the node (text) or in
  // a data-i18n-<attribute> copy (attributes), so that it can run again
  // after a switch or on nodes added later. Runs of white space count as
  // one space, as the keys are written.
  function translatePage(root) {
    if (root.parentElement?.closest("[data-i18n-skip], " + I18N_SKIP) || root.matches?.(I18N_SKIP)) return;
    if (root.nodeType === Node.ELEMENT_NODE) translateAttrs(root);
    if (root.hasAttribute?.("data-i18n-skip")) return;
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT, {
      acceptNode(n) {
        if (n.nodeType === Node.TEXT_NODE) return NodeFilter.FILTER_ACCEPT;
        if (n.matches(I18N_SKIP)) return NodeFilter.FILTER_REJECT;
        translateAttrs(n);
        // A skipped element's own attributes are translated; what it holds is not.
        return n.hasAttribute("data-i18n-skip") ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_SKIP;
      },
    });
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      const shown = n.data.replace(/\s+/g, " ").trim();
      if (!shown) continue;
      const en = englishOf(shown, englishText.get(n));
      if (!isKey(en)) continue;
      englishText.set(n, en);
      const out = t(en);
      if (out !== shown) n.data = n.data.match(/^\s*/)[0] + out + n.data.match(/\s*$/)[0];
    }
  }

  // translateAttrs translates e's I18N_ATTRS, keeping their English in
  // data-i18n-<attribute>.
  function translateAttrs(e) {
    for (const a of I18N_ATTRS) {
      const shown = e.getAttribute(a);
      if (!shown) continue;
      const en = englishOf(shown, e.getAttribute("data-i18n-" + a));
      if (!isKey(en)) continue;
      e.setAttribute("data-i18n-" + a, en);
      const out = t(en);
      if (out !== shown) e.setAttribute(a, out);
    }
  }

  // popupMenu opens box under button. fill, when given, builds the items
  // each time and may return the one to focus.
  function popupMenu(button, box, fill) {
    const show = (open) => {
      box.hidden = !open;
      button.setAttribute("aria-expanded", String(open));
    };
    const items = () => [...box.querySelectorAll("button:not([hidden])")];
    button.onclick = () => {
      if (!box.hidden) return show(false);
      const first = fill && fill(box);
      show(true);
      (first || items()[0])?.focus();
    };
    box.addEventListener("click", () => show(false));
    box.addEventListener("keydown", (e) => {
      const all = items();
      const i = all.indexOf(document.activeElement);
      if (e.key === "ArrowDown") all[(i + 1) % all.length].focus();
      else if (e.key === "ArrowUp") all[(i - 1 + all.length) % all.length].focus();
      else if (e.key === "Escape") {
        show(false);
        button.focus();
      } else return;
      e.preventDefault();
    });
    document.addEventListener("pointerdown", (e) => {
      if (!button.parentElement.closest(".menu-wrap").contains(e.target)) show(false);
    });
  }

  $("toggle-activity").onclick = () => {
    const pane = $("activity");
    pane.hidden = !pane.hidden;
    $("toggle-activity").setAttribute("aria-pressed", String(!pane.hidden));
    fitSoon();
  };
  // The device list can be hidden and made wider or narrower; both are
  // remembered in this browser. On a narrow screen it is a drawer instead.
  const narrow = window.matchMedia("(max-width: 760px)");
  // A narrow screen shows one console pane; a wider one the layout again.
  narrow.addEventListener("change", () => {
    if (state.panes.length) applyLayout();
  });
  const SIDE_MIN = 160, SIDE_MAX = 520;
  const remember = (key, v) => {
    try {
      if (v === null) localStorage.removeItem(key);
      else localStorage.setItem(key, v);
    } catch (_) {}
  };
  const recall = (key) => {
    try {
      return localStorage.getItem(key);
    } catch (_) {
      return null;
    }
  };
  const hideSidebar = (hide) => {
    $("app").classList.toggle("side-hidden", hide);
    $("toggle-sidebar").setAttribute("aria-pressed", String(!hide));
    fitSoon();
  };
  const sideWidth = (px) => {
    if (px) $("app").style.setProperty("--side-w", Math.min(SIDE_MAX, Math.max(SIDE_MIN, Math.round(px))) + "px");
    else $("app").style.removeProperty("--side-w");
    fitSoon();
  };
  hideSidebar(recall("benchhub.side.hidden") === "1");
  sideWidth(Number(recall("benchhub.side.width")) || 0);
  $("toggle-sidebar").onclick = () => {
    if (narrow.matches) return $("app").classList.toggle("nav-open");
    const hide = !$("app").classList.contains("side-hidden");
    hideSidebar(hide);
    remember("benchhub.side.hidden", hide ? "1" : null);
  };
  const resizer = $("side-resizer");
  resizer.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    resizer.setPointerCapture(e.pointerId);
    $("app").classList.add("resizing");
    const move = (ev) => sideWidth(ev.clientX - $("sidebar").getBoundingClientRect().left);
    const done = () => {
      resizer.removeEventListener("pointermove", move);
      $("app").classList.remove("resizing");
      remember("benchhub.side.width", String($("sidebar").getBoundingClientRect().width));
    };
    resizer.addEventListener("pointermove", move);
    resizer.addEventListener("pointerup", done, { once: true });
    resizer.addEventListener("pointercancel", done, { once: true });
  });
  resizer.addEventListener("dblclick", () => {
    sideWidth(0);
    remember("benchhub.side.width", null);
  });
  $("scrim").onclick = () => $("app").classList.remove("nav-open");
  $("edit-device").onclick = () => go(`/devices/${encodeURIComponent(state.current)}/general`);
  $("add-refresh").onclick = () => {
    state.ports = null;
    renderAddPage();
  };
  $("add-ssh").onclick = () => newDevice({ driver: "ssh" });
  $("add-empty").onclick = () => newDevice({});
  $("open-about").onclick = onVersion;
  $("ble-scan").onclick = scanBLE;
  $("ble-filter").onkeydown = (e) => {
    if (e.key === "Enter") scanBLE();
  };
  $("ble-turn-on").onclick = () => go("/settings/tools");
  $("ab-check").onclick = checkUpdate;
  $("ab-install").onclick = installUpdate;
  document.querySelectorAll("[data-close]").forEach((b) => (b.onclick = () => b.closest("dialog").close()));
  document.querySelectorAll("[data-copy]").forEach((b) => (b.onclick = () => copy($(b.dataset.copy).textContent, b)));
  $("login-form").addEventListener("submit", onLogin);
  $("setup-form").addEventListener("submit", onSetup);
  $("login-mode").onclick = () => setLoginMode($("login-token").hidden ? "token" : "password");
  $("sign-out").onclick = signOut;
  $("connect-agent").onchange = renderConnect;
  $("new-agent-create").onclick = createAgent;
  $("agent-rotate").onclick = rotateAgentToken;
  $("device-form").addEventListener("submit", onSaveDevice);
  // Any change of a field leaves the editor with something to lose.
  $("device-form").addEventListener("input", markDirty);
  $("device-form").addEventListener("change", markDirty);
  $("device-delete").onclick = onDeleteDevice;
  $("f-grant-add").onclick = () => {
    markDirty();
    addGrant();
  };
  $("user-form").addEventListener("submit", onSaveUser);
  // Each part is saved only when changed: the Boards table, so that a
  // save of the profile alone is not refused for grants changed meanwhile
  // from a device; the profile, so that it is not sent again after the
  // server saved it but refused the Boards table.
  for (const type of ["input", "change"]) {
    $("user-form").addEventListener(type, (e) => {
      markDirty();
      if ($("user-boards").contains(e.target)) state.boardsDirty = true;
      else state.profileDirty = true;
    });
  }
  $("user-token-new").onclick = () => newToken(state.editingUser);
  $("user-delete").onclick = () => deleteUser(state.editingUser);
  $("u-kind").onchange = syncUserKind;
  $("u-password-clear").onchange = () => ($("u-password").disabled = $("u-password-clear").checked);
  $("settings-form").addEventListener("submit", onSaveSettings);
  // A link is saved by its own form's buttons, not by Save.
  for (const type of ["input", "change"]) {
    $("settings-form").addEventListener(type, (e) => {
      if (!$("mesh-link-form").contains(e.target)) markDirty();
    });
  }
  $("mesh-link-form").addEventListener("keydown", (e) => {
    // Enter saves the link rather than the settings.
    if (e.key !== "Enter" || e.target.tagName !== "INPUT") return;
    e.preventDefault();
    saveLink();
  });
  $("mesh-link-add").onclick = openAddHub;
  $("ml-save").onclick = saveLink;
  $("ml-cancel").onclick = closeLinkForm;
  $("mesh-add-form").addEventListener("submit", onAddHub);
  $("mesh-accept-form").addEventListener("submit", onAcceptRequest);
  $("settings-cancel").onclick = () => {
    // Back to the settings as saved.
    state.dirty = false;
    openSettings(state.settingsTab);
  };
  $("s-ssh").onchange = syncSSHFields;
  $("f-port-select").onchange = syncPortInput;
  $("f-port").oninput = syncUsb;
  $("f-usb").onchange = () => (state.followUsb = $("f-usb").checked);
  $("f-port-refresh").onclick = async () => {
    const sel = $("f-port-select").value;
    await loadPorts();
    fillPorts(sel === "__other" ? $("f-port").value.trim() : sel);
  };
  for (const t of $("d-tabs").children) t.onclick = () => showDeviceTab(t.dataset.tab);
  for (const t of $("s-tabs").children) t.onclick = () => showSettingsTab(t.dataset.tab);
  $("f-cremove").onclick = () => {
    markDirty();
    removeConsole();
  };
  $("f-cfirst").onclick = () => {
    markDirty();
    makeFirstConsole();
  };
  $("f-cname").oninput = () => {
    // The tab follows the name as it is typed.
    const tab = $("f-consoles").querySelectorAll(".sub-tab")[state.conIndex];
    if (tab) tab.querySelector("b").textContent = $("f-cname").value.trim() || "(no name)";
  };
  $("f-baud-select").onchange = () => ($("f-baud").hidden = $("f-baud-select").value !== "custom");
  $("f-prompt-preset").onchange = () => {
    const p = $("f-prompt-preset").value;
    if (PROMPTS[p]) $("f-prompt").value = PROMPTS[p];
    if (p === "none") $("f-prompt").value = "";
    if (p === "custom") {
      $("f-prompt").focus();
    }
  };
  $("connect-address").onchange = renderConnect;
  document.querySelectorAll('input[name="driver"]').forEach((r) => (r.onchange = () => setDriver(currentDriver())));
  $("f-probe").onchange = syncProbeFields;
  $("f-pkind").onchange = syncProbeFields;
  $("f-otarget").addEventListener("input", syncRTTField);
  $("f-oadapter").onchange = syncProbeFields;
  $("f-jspeed").onchange = () => ($("f-jspeed-custom").hidden = $("f-jspeed").value !== "custom");
  $("probe-flash").onclick = () => $("probe-file").click();
  $("probe-file").onchange = onFlashFile;
  $("probe-memory").onclick = openMemory;
  $("conn").onclick = () => (currentTarget()?.connected ? disconnectDevice() : connectDevice(false));
  $("offline-connect").onclick = () => connectDevice(false);
  $("memory-form").addEventListener("submit", onReadMemory);
  setupDrop();
  $("probe-reset").onclick = () => probeAction("reset", {}, "Reset");
  $("probe-halt").onclick = () => probeAction("halt", undefined, "Halted");
  $("probe-go").onclick = () => probeAction("go", undefined, "Running");
  $("probe-erase").onclick = () => {
    const t = currentTarget();
    if (t && confirm(`Erase the whole chip of ${t.name}? The firmware will be gone until you flash it again.`)) {
      probeAction("erase", undefined, "Chip erased", "Erasing…");
    }
  };
  $("send-file").onclick = () => openSend();
  $("flash-chip").onclick = openFlash;
  $("flash-form").addEventListener("submit", onFlash);
  $("fl-cancel").onclick = () => {
    if (state.flashAbort) state.flashAbort.abort();
    else $("flash-dialog").close();
  };
  $("f-ftool").onchange = syncFlashFields;
  $("f-fchip").oninput = syncFlashFields;
  $("send-form").addEventListener("submit", onSendFile);
  $("s-file").onchange = sendEstimate;
  $("s-protocol").onchange = () => {
    $("s-command").value = $("s-protocol").value === "ymodem" ? "loady" : "loadb";
  };
  $("s-cancel").onclick = () => {
    if (state.sendAbort) state.sendAbort.abort();
    else $("send-dialog").close();
  };
  $("send-dialog").addEventListener("cancel", (e) => {
    // Esc must not hide a transfer that keeps running.
    if (state.sendAbort) e.preventDefault();
  });
  $("f-login").onchange = () => {
    // Ticking the box fills in what most Linux boards print.
    if ($("f-login").checked && !$("f-luserprompt").value && !$("f-lpwprompt").value && !$("f-lwake").value) {
      $("f-luserprompt").value = "login: $";
      $("f-luser").value = "root";
      $("f-lpwprompt").value = "Password: $";
    }
    syncLoginFields();
  };
  $("f-lnopw").onchange = syncLoginFields;
  for (const id of ["f-luser", "f-lwake"]) $(id).oninput = syncLoginFields;
  $("f-power").onchange = syncPowerFields;
  $("f-pdriver").onchange = syncPowerFields;
  $("power-cycle").onclick = () => {
    const t = currentTarget();
    if (t && confirm(`Turn ${t.name} off and on again? Whatever runs on it stops at once, like pulling the plug.`)) {
      powerAction("cycle", "Power cycled", "Cycling…");
    }
  };
  $("power-off").onclick = () => {
    const t = currentTarget();
    if (t && confirm(`Turn ${t.name} off? It stays off until someone turns it on again.`)) {
      powerAction("off", "Power off", "Turning off…");
    }
  };
  $("power-on").onclick = () => powerAction("on", "Power on", "Turning on…");
  $("f-hostkey-forget").onclick = () => {
    markDirty();
    state.hostKey = "";
    $("f-hostkey-row").hidden = true;
  };

  boot();

  // ---- startup & auth -------------------------------------------------------

  // boot picks who we are. A token in the URL wins; otherwise a stored
  // session or token; otherwise the setup dialog if the bench has no
  // administrator yet, or else the sign-in dialog. A setup code in the URL
  // (from the page the launcher opens) is kept for the setup dialog and
  // taken out of the address at once.
  async function boot() {
    const params = new URLSearchParams(location.hash.slice(1));
    const fromHash = params.get("token");
    const setupCode = params.get("setup") || "";
    if (fromHash) saveToken(fromHash);
    if (fromHash || setupCode) history.replaceState(null, "", location.pathname + location.search);
    const stored = loadToken();
    if (stored) {
      state.token = stored;
      try {
        return start(await api("GET", "/api/v1/whoami"));
      } catch (err) {
        if (err.status !== 401) return fatal(err);
        state.token = "";
        saveToken("");
      }
    }
    let needed;
    try {
      needed = (await api("GET", "/api/v1/setup")).needed;
    } catch (err) {
      return fatal(err);
    }
    if (needed) return askSetup(setupCode, "");
    askLogin(stored ? "Your sign-in has ended. Sign in again." : "");
  }

  // SIGNED_OUT says why the sign-in dialog opened over unsaved changes,
  // and why what was asked failed.
  const SIGNED_OUT = "Your sign-in has ended. Sign in again to keep your changes, then try again.";

  function fatal(err) {
    toast("Cannot reach benchhub: " + err.message, "error");
  }

  function askLogin(message) {
    if ($("setup").open) $("setup").close();
    $("login-error").hidden = !message;
    $("login-error").textContent = message || "";
    if (!$("login").open) $("login").showModal();
    loginFocus();
  }

  // askSetup opens the dialog that creates the first administrator, with
  // the setup code filled in when the page came with one.
  function askSetup(code, message) {
    if (code) $("setup-code").value = code;
    $("setup-error").hidden = !message;
    $("setup-error").textContent = message || "";
    if (!$("setup").open) $("setup").showModal();
    if (!$("setup-code").value) $("setup-code").focus();
    else if (!$("setup-name").value) $("setup-name").focus();
    else $("setup-pass").focus();
  }

  // onSetup creates the first administrator with the setup code, which
  // signs the page in as them. The server checks everything again.
  async function onSetup(e) {
    e.preventDefault();
    const code = $("setup-code").value.trim();
    const name = $("setup-name").value.trim();
    const password = $("setup-pass").value;
    if (!code || !name || !password) return askSetup("", "Enter the setup code, a user name and a password.");
    if (password.length < MIN_PASSWORD) return askSetup("", `The password needs at least ${MIN_PASSWORD} characters.`);
    if (password !== $("setup-pass2").value) return askSetup("", "The two passwords are not the same.");
    let credential;
    try {
      credential = (await api("POST", "/api/v1/setup", { code, name, password })).token;
    } catch (err) {
      if (err.code === "setup_done") {
        // Someone else finished the setup first: sign in instead.
        for (const id of ["setup-code", "setup-pass", "setup-pass2"]) $(id).value = "";
        return askLogin("An administrator already exists. Sign in with your user name and password.");
      }
      return askSetup("", err.message);
    }
    state.token = credential;
    try {
      const me = await api("GET", "/api/v1/whoami");
      saveToken(credential);
      for (const id of ["setup-code", "setup-pass", "setup-pass2"]) $(id).value = "";
      $("setup").close();
      start(me);
    } catch (err) {
      state.token = "";
      askSetup("", err.message);
    }
  }

  // setLoginMode switches the sign-in dialog between a user name and
  // password and a personal token.
  function setLoginMode(mode) {
    const token = mode === "token";
    $("login-password").hidden = token;
    $("login-token").hidden = !token;
    $("login-mode").textContent = token ? "Use a user name and password instead" : "Use a token instead";
    $("login-error").hidden = true;
    loginFocus();
  }

  function loginFocus() {
    if (!$("login-token").hidden) $("token").focus();
    else if ($("login-name").value) $("login-pass").focus();
    else $("login-name").focus();
  }

  // onLogin signs in with a name and password, which starts a session, or
  // checks a personal token. Either is kept under TOKEN_KEY.
  async function onLogin(e) {
    e.preventDefault();
    let credential;
    state.token = "";
    if (!$("login-token").hidden) {
      credential = $("token").value.trim();
      const m = credential.match(/[#&?]token=([^&\s]+)/);
      if (m) credential = decodeURIComponent(m[1]);
      if (!credential) return askLogin("Enter your token.");
    } else {
      const name = $("login-name").value.trim();
      const password = $("login-pass").value;
      if (!name || !password) return askLogin("Enter your user name and password.");
      try {
        credential = (await api("POST", "/api/v1/login", { name, password })).token;
      } catch (err) {
        $("login-pass").value = "";
        return askLogin(err.message);
      }
    }
    state.token = credential;
    try {
      const me = await api("GET", "/api/v1/whoami");
      saveToken(credential);
      $("login-pass").value = "";
      $("token").value = "";
      if (state.you) {
        // Signed in again over a page with unsaved changes. The same user
        // carries on where they were; another one starts afresh.
        if (me.actor.name !== state.you.name || me.actor.kind !== state.you.kind) {
          state.dirty = false;
          return location.reload();
        }
        $("login").close();
        return toast("Signed in again. Your changes are still here; save them again.");
      }
      $("login").close();
      start(me);
    } catch (err) {
      state.token = "";
      askLogin(err.status === 401 ? "That token was not accepted." : err.message);
    }
  }

  // signOut ends the session and forgets it, then starts over at the
  // sign-in dialog. A personal token stays valid on the server; this
  // browser only forgets it.
  async function signOut() {
    try {
      await api("POST", "/api/v1/logout");
    } catch (_) {}
    saveToken("");
    location.replace(location.pathname);
  }

  async function start(me) {
    state.you = me.actor;
    state.self = me.actor;
    state.hub = me.hub || "";
    state.admin = !!me.admin;
    state.ble.allowed = !!me.ble;
    state.version = me.version;
    document.querySelectorAll(".admin-only").forEach((n) => (n.hidden = !state.admin));
    $("whoami").textContent = `Signed in as ${me.actor.name}`;
    $("whoami").title = `${me.actor.name} (${me.actor.kind}${state.admin ? ", administrator" : ""}) · ${me.version}`;
    // Hidden until here so that the sign-in and setup dialogs open over a
    // bar with nothing to sign out of; whoever is signed in can always.
    $("sign-out").hidden = false;
    await refreshTargets();
    if (state.admin) {
      loadUpdate();
      // benchhub checks GitHub once a day; look at what it found now and then.
      setInterval(loadUpdate, 30 * 60 * 1000);
    }
    await loadBLE();
    window.addEventListener("hashchange", route);
    route();
    setInterval(refreshTargets, 3000);
    // A tab in the background asks less often; catch up when it is shown.
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) refreshTargets();
    });
    // A reload put off for an open dialog happens when it closes.
    document.addEventListener("close", () => setTimeout(reloadIfUpdated), true);
  }

  // ---- pages and addresses ----------------------------------------------------
  //
  // Each tab is a page with an address in the URL fragment, #/page/more, so
  // that Back and Forward move between pages and a link opens one.

  // PAGES are the tabs, in their order on the bar.
  const PAGES = ["console", "devices", "add", "users", "connect", "settings", "bluetooth"];

  // mayOpen says whether the user may see a page: the console always,
  // Bluetooth when the bench has it and the user may use it, the rest only
  // administrators.
  function mayOpen(page) {
    if (page === "console") return true;
    if (page === "bluetooth") return state.ble.supported;
    return PAGES.includes(page) && state.admin;
  }

  // go opens an address such as "/devices" and shows it. It is a step in
  // the history that Back undoes, or with replace it takes the place of the
  // address shown.
  function go(path, replace) {
    if (replace || location.hash === "#" + path) {
      // Setting the same hash again would not run route().
      setAddress(path);
      route();
    } else {
      location.hash = path;
    }
  }

  // setAddress shows path as the address without a step in the history and
  // without routing: for a change the page has made already. go() and
  // route() write addresses only through it.
  function setAddress(path) {
    state.address = path;
    history.replaceState(null, "", "#" + path);
  }

  // route shows the page the address names. An address from before the
  // tabs (#<device> or #_bluetooth) is rewritten, and one the user may not
  // open, or that names no page, opens the console. Leaving an editor with
  // unsaved changes asks first; Cancel puts the editor's address back.
  function route() {
    const prev = state.address;
    let hash = location.hash;
    if (!hash.startsWith("#/")) {
      const old = hash.slice(1);
      hash = "#" + (safeDecode(old) === BLE_HASH ? "/bluetooth" : old ? "/console/" + old : "/console");
      setAddress(hash.slice(1));
    }
    // The parts stay encoded until used, so that an editor's address
    // prefix compares as written.
    let parts = hash.slice(2).split("/");
    let page = safeDecode(parts[0]);
    if (!mayOpen(page)) {
      page = "console";
      parts = [page];
      setAddress("/console");
    }
    const path = "/" + parts.join("/");
    if (state.editor && !(path + "/").startsWith(state.editor)) {
      if (!leaveOk()) return setAddress(prev);
      state.editor = null;
    }
    state.address = path;
    // A token shown on a user's page or on Connect is gone once the page
    // is left.
    if (!path.startsWith("/users/")) hideToken();
    if (page !== "connect") hideAgentToken();
    // The editor of a new device is part of Add device, but sits on the
    // Devices page with the editor of the others.
    showPage(page, page === "add" && parts[1] === "device" ? "devices" : page);
    if (page === "console") {
      const name = safeDecode(parts[1] || "");
      const named = state.targets.some((t) => t.name === name) && name;
      select(named || (currentTarget() ? state.current : state.targets[0]?.name));
    } else if (page === "devices") {
      showDevices(parts);
    } else if (page === "add") {
      showAdd(parts);
    } else if (page === "users") {
      showUsers(parts);
    } else if (page === "connect") {
      openConnect();
    } else if (page === "settings") {
      showSettings(parts);
    }
  }

  // leaveOk says whether the open editor may be left: when nothing is
  // unsaved, or the user agrees to drop it.
  function leaveOk() {
    if (!state.dirty) return true;
    if (!confirm("Discard your changes?")) return false;
    state.dirty = false;
    return true;
  }

  // markDirty notes that the open editor has unsaved changes.
  function markDirty() {
    state.dirty = true;
  }

  // Closing or reloading the browser tab with unsaved changes asks too;
  // the browser shows its own question.
  window.addEventListener("beforeunload", (e) => {
    if (!state.dirty) return;
    e.preventDefault();
    e.returnValue = "";
  });

  function safeDecode(s) {
    try {
      return decodeURIComponent(s);
    } catch (_) {
      return s;
    }
  }

  // showPage marks the tab of page name and shows the page of section, which
  // is the same unless one page's content is shown under another's tab.
  function showPage(name, section) {
    state.page = name;
    renderTabs();
    for (const p of document.querySelectorAll(".page")) p.hidden = p.id !== "page-" + (section || name);
    $("app").classList.remove("nav-open");
    if (name === "bluetooth") openBLEPage();
    else if (state.view === "ble") closeBLEPage();
    if (name === "console") fitSoon();
  }

  // renderTabs shows the tabs the user may open and marks the current one.
  function renderTabs() {
    for (const tab of $("tabs").querySelectorAll("[data-page]")) {
      tab.hidden = !mayOpen(tab.dataset.page);
      tab.setAttribute("aria-selected", String(tab.dataset.page === state.page));
    }
  }

  // ---- devices --------------------------------------------------------------

  async function refreshTargets() {
    try {
      // A hub that did not answer has no boards in the list; the hubs say
      // why it is missing.
      const [targets, hubs] = await Promise.all([
        api("GET", "/api/v1/targets"),
        state.hub ? api("GET", "/api/v1/mesh/hubs").catch(() => []) : [],
      ]);
      state.targets = targets;
      state.hubs = hubs || [];
    } catch (err) {
      if (err.status === undefined) serverGone();
      return;
    }
    // The board shown stays while the link to its hub is down, so that its
    // panes can say so and connect again once the link is back.
    const down = state.linkDown;
    if (down && down.name === state.current && !state.targets.some((t) => t.name === down.name)) {
      state.targets.push({ ...down.board, linkDown: true });
    }
    if (state.admin) pollMesh();
    if (retry) {
      retry.terminate();
      retry = null;
    }
    if (reloadIfUpdated()) return;
    renderDeviceList();
    if (state.page === "devices" && !state.editor) renderDeviceRows();
    if (state.page === "add" && !state.editor) renderAddPorts();
    if (state.ble.supported && state.view !== "ble") loadBLE();
    const cur = currentTarget();
    if (cur && !cur.consoles.length) loadEvents(cur.name);
    // Another page stays where it is; the console page picks a device when
    // it is shown again.
    const onConsole = state.page === "console";
    if (state.current && !cur) {
      if (onConsole) select(state.targets[0]?.name);
      else {
        state.current = null;
        closePanes();
      }
    } else if (onConsole && !state.current && state.targets.length && $("no-devices").hidden === false) {
      select(state.targets[0].name);
    } else {
      renderHeader();
    }
  }

  // While benchhub does not answer (it is being restarted or replaced by a
  // new version), ask again every second, so that this page is back before
  // the new benchhub decides to open another one. The ticks come from a
  // worker: a browser slows the timers of a page in the background down to
  // one a minute.
  let retry = null;
  function serverGone() {
    if (retry) return;
    try {
      retry = new Worker("tick.js");
      retry.onmessage = refreshTargets;
    } catch (_) {
      retry = null;
    }
  }

  // After an update benchhub answers with another version (api() notes
  // it), and this page's own files are out of date. reloadIfUpdated loads
  // the page again, unless that would lose something: an open dialog or an
  // editor with unsaved changes (a half-edited form), or a request still
  // running. Then a later call does it; refreshTargets calls it every few
  // seconds.
  function reloadIfUpdated() {
    if (!state.newVersion || state.inflight || state.dirty || document.querySelector("dialog[open]")) return false;
    // A token shown once would be lost for good.
    if (!$("users-token").hidden) return false;
    location.reload();
    return true;
  }

  function currentTarget() {
    return state.targets.find((t) => t.name === state.current);
  }

  function renderDeviceList() {
    // Without devices the list stays empty: the console page says so. A
    // bench that reaches no other hub lists its devices without heads.
    const groups = hubGroups();
    showNodes($("device-list"), !groups.some((g) => g.hub) ? state.targets.map((t) => deviceButton(t))
      : groups.flatMap((g) => [groupHead(g, "dev-group"), ...g.boards.map((t) => deviceButton(t))]));
  }

  // localTargets are this hub's own boards: the ones it sets up, grants
  // access to and opens ports for.
  function localTargets() {
    return state.targets.filter((t) => !t.hub);
  }

  // hubGroups sorts the boards by hub: this hub's first, then one group per
  // other hub, as {hub, path, boards, down, error}. A hub that did not
  // answer, or whose name two hubs claim, is a group too, with or without
  // boards: down says why it is greyed. A group of this hub without boards
  // is left out.
  function hubGroups() {
    const groups = [{ hub: "", path: [], boards: [], down: "", error: "" }];
    const of = (hub) => {
      let g = groups.find((x) => x.hub === hub);
      if (!g) groups.push((g = { hub, path: [], boards: [], down: "", error: "" }));
      return g;
    };
    for (const t of state.targets) {
      const g = of(t.hub || "");
      g.boards.push(t);
      if (t.path) g.path = t.path;
      if (t.linkDown) g.down ||= "link down";
    }
    for (const h of state.hubs) {
      if (h.state === "ok") continue;
      const g = of(h.name);
      if (h.path && h.path.length) g.path = h.path;
      g.down = h.state === "conflict" ? "two hubs have this name" : "not answering";
      g.error = h.error || "";
    }
    return groups.filter((g) => g.hub || g.boards.length);
  }

  // groupHead is the head of a group of hubGroups: the hub's name and how
  // many hops away it is, with the path as its title, or why it is greyed.
  function groupHead(g, cls) {
    const head = el("div", cls + (g.down ? " off" : ""));
    if (!g.hub) {
      head.append(el("span", "hub", state.hub || "This hub"), el("span", "hops", "this hub"));
      return head;
    }
    const n = g.path.length;
    head.append(el("span", "hub", g.hub), el("span", "hops", g.down || (n === 1 ? "1 hop" : `${n} hops`)));
    head.title = g.down ? g.error || `${g.hub}: ${g.down}` : [state.hub, ...g.path].filter(Boolean).join(" → ");
    return head;
  }

  // shownKeys holds, for a box that showNodes fills, what it shows.
  const shownKeys = new WeakMap();

  // showNodes puts nodes in box, unless box shows the same already: lists
  // drawn again on every poll would otherwise lose the keyboard focus, and
  // a click whose press and release fall on either side of a redraw. What
  // is shown is the nodes' tags, classes, titles, links and text; handlers
  // compare equal when these do, as they act on what the nodes show.
  function showNodes(box, nodes) {
    const shown = (n) => n.nodeType !== Node.ELEMENT_NODE ? n.textContent
      : [n.nodeName, ...["class", "title", "href", "aria-current"].map((a) => n.getAttribute(a)), [...n.childNodes].map(shown)];
    const key = JSON.stringify(nodes.map(shown));
    if (shownKeys.get(box) === key) return;
    shownKeys.set(box, key);
    box.replaceChildren(...nodes);
  }

  // deviceButton is a device's row in the list and in the header's menu.
  function deviceButton(t, role) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "device";
    if (role) b.setAttribute("role", role);
    b.setAttribute("aria-current", String(t.name === state.current));
    const p = t.probe;
    const real = t.consoles.filter((x) => x.driver !== "rtt" && mayWatch(x));
    const more = real.length > 1 ? ` +${real.length - 1}` : "";
    const sub = [real[0] && connectionText(real[0], false) + more, p && probeName(p) + " " + p.device].filter(Boolean).join(" · ");
    b.append(deviceDot(t).dot, el("span", "name", t.name), controlBadge(t.control, t.hub || ""), el("span", "sub", sub));
    b.onclick = () => {
      select(t.name);
      $("app").classList.remove("nav-open");
      focusTerm();
    };
    return b;
  }

  // deviceDot is a device's status: {dot, word}, the dot with the status as
  // its title and the status as a short word for the Devices page. The dot
  // is green when one of the device's consoles is open, or its probe is
  // ready when it has no console.
  function deviceDot(t) {
    if (t.linkDown) {
      const dot = el("span", "dot off");
      dot.title = `The link to ${t.hub} is down`;
      return { dot, word: "Link down" };
    }
    const c = t.consoles[0];
    const p = t.probe;
    const open = t.consoles.filter((x) => x.connected);
    const ok = c ? open.length > 0 : p && p.state === "ready";
    // While a port is still being opened, the device is on its way, not
    // failing.
    const waiting = c && !open.length && t.connected && PORT_WAITING.has(c.state);
    const dot = el("span", "dot" + (!t.connected ? " off" : ok ? " ok" : waiting ? " wait" : ""));
    dot.title = !t.connected ? "Disconnected"
      : c ? (open.length ? (open.length === t.consoles.length ? "Port open" : `Open: ${open.map((x) => x.name).join(", ")}`) : portLabel(c).title || portLabel(c).text)
        : ok ? "Probe connected" : (p && p.last_error) || "Probe not connected";
    const word = !t.connected ? "Disconnected" : ok ? "Connected" : waiting ? "Opening…" : c ? "Port not open" : "Probe not connected";
    return { dot, word };
  }

  // renderDeviceRows fills the Devices page: a row per device that leads
  // to its settings.
  function renderDeviceRows() {
    const box = $("devices-rows");
    if (!state.targets.length) {
      showNodes(box, [el("div", "dev-none", "No devices yet. Add one from the Add device tab.")]);
      return;
    }
    const groups = hubGroups();
    const heads = groups.some((g) => g.hub);
    showNodes(box, groups.flatMap((g) => [...(heads ? [groupHead(g, "dev-group-row")] : []), ...g.boards.map(deviceRow)]));
  }

  // deviceRow is a device's row on the Devices page. A board of another
  // hub leads to a page that says where its settings are.
  function deviceRow(t) {
    const row = el("a", "dev-row");
    row.href = `#/devices/${encodeURIComponent(t.name)}/general`;
    const { dot, word } = deviceDot(t);
    const sub = el("span", "dev-sub");
    sub.append(dot, el("span", "", [word, t.description].filter(Boolean).join(" · ")));
    const text = el("span", "dev-text");
    text.append(el("span", "dev-name", t.name), sub);
    const cons = el("span", "dev-cons");
    for (const c of t.consoles) {
      const chip = el("span", "chip");
      chip.append(el("b", "", c.name), " " + c.driver);
      chip.title = connectionText(c, true);
      cons.appendChild(chip);
    }
    if (!t.consoles.length) cons.appendChild(el("span", "chip", "no console"));
    const ctl = controlBadge(t.control, t.hub || "");
    const chev = svgIcon("M6 3.5l4.5 4.5L6 12.5");
    chev.classList.add("chev");
    row.append(text, cons, ctl, chev);
    return row;
  }

  // svgIcon draws a 16×16 line icon from an SVG path.
  function svgIcon(d) {
    const NS = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(NS, "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(NS, "path");
    path.setAttribute("d", d);
    svg.appendChild(path);
    return svg;
  }

  // connectionText describes how a console is reached.
  function connectionText(c, long) {
    if (c.driver === "ssh") return "ssh " + c.port;
    if (c.driver === "rtt") return c.port;
    return [c.port, c.baud && (long ? c.baud + " baud" : c.baud)].filter(Boolean).join(" · ");
  }

  // controlBadge sums up who holds a device: Free, the holder when one
  // actor holds all that is held, or Shared when several hold parts of it.
  // hub is the board's hub, "" for this hub's own.
  function controlBadge(ctl, hub) {
    const b = el("span", "badge");
    const holders = holdersOf(ctl);
    if (!holders.length) {
      b.textContent = "Free";
    } else if (holders.length > 1) {
      b.textContent = "Shared";
      b.classList.add("partial");
    } else {
      b.textContent = holderLabel(holders[0], hub);
      b.classList.add(holders[0].kind || "partial");
    }
    b.title = controlText(ctl, hub);
    return b;
  }

  // select shows the device called name on the console page. Its address
  // replaces the current one when the console page is shown already, so
  // that switching devices does not fill the history; from another page it
  // is a step that Back undoes, and route() calls select again.
  function select(name) {
    const path = consolePath(name);
    // The Console tab leads back to this device, and clicking it while the
    // console is shown changes nothing.
    $("tabs").querySelector('[data-page="console"]').href = "#" + path;
    if (state.page !== "console") return go(path);
    setAddress(path);
    if (!name) {
      state.current = null;
      closePanes();
      renderDeviceList();
      renderNoDevices();
      return;
    }
    // Another device's panes close: their streams are of no use now.
    const changed = name !== state.current;
    if (changed) {
      closePanes();
      state.linkDown = null;
    }
    state.current = name;
    renderDeviceList();
    $("no-devices").hidden = true;
    $("stage").hidden = false;
    if (changed || !state.panes.length) {
      openPanes();
    } else {
      // A pane whose stream ended while another page was shown opens it
      // again now.
      for (const p of state.panes) if (!p.ws && !p.connecting) p.connect();
      renderHeader();
    }
    fitSoon();
    if (!document.querySelector("dialog[open]")) focusTerm();
  }

  // consolePath is the address of device name's console.
  function consolePath(name) {
    return "/console" + (name ? "/" + encodeURIComponent(name) : "");
  }

  function renderHeader() {
    const t = currentTarget();
    const has = !!t;
    $("control-cluster").hidden = !has;
    $("key-cluster").hidden = !has;
    $("view-cluster").hidden = !has;
    $("port-state").hidden = !has;
    $("crumb").hidden = !has;
    $("device-switch").disabled = state.targets.length < 2;
    if (!has) {
      $("conn").hidden = true;
      $("device-name").textContent = "benchhub";
      $("device-meta").textContent = "";
      return;
    }
    const c = currentConsole(t) || {};
    // A board of another hub is set up there.
    $("edit-device").hidden = !state.admin || !!t.hub;
    $("device-name").textContent = t.name;
    $("device-meta").textContent = connectionText(c, true);
    $("key-cluster").hidden = !t.consoles.length;
    // Several panes show their ports' states themselves.
    $("port-state").hidden = !t.consoles.length || !t.connected || state.panes.length > 1;
    $("break").hidden = c.driver === "rtt";
    $("send-file").hidden = c.driver !== "serial";
    $("flash-chip").hidden = !c.flasher;
    if (t.consoles.length) setPort(c);
    renderConnection(t);
    setControl(t.control, true);
    renderSubBar(t);
    renderPanes(t);
  }

  // currentConsole is the console in the focused pane: the one chosen, or
  // else the first the user may watch.
  function currentConsole(t) {
    if (!t) return null;
    return t.consoles.find((c) => c.name === focusedPane()?.console) || t.consoles.find(mayWatch) || null;
  }

  // mayWatch says the user may watch console c. The server refuses the
  // stream of any other console, so the page does not open it.
  function mayWatch(c) {
    return !!c && c.your_level !== "none";
  }

  const NOT_WATCHABLE = "You may not watch this console";

  // renderSubBar shows console tabs (when a device has several and one
  // pane shows them: several panes have a picker each), the layout menu, and
  // the debug probe's state and actions.
  function renderSubBar(t) {
    const tabs = $("console-tabs");
    tabs.replaceChildren();
    tabs.hidden = state.panes.length > 1;
    if (t.consoles.length > 1 && !tabs.hidden) {
      const cur = currentConsole(t);
      for (const c of t.consoles) {
        const b = el("button", "", c.name);
        b.type = "button";
        b.setAttribute("role", "tab");
        b.setAttribute("aria-selected", String(c === cur));
        b.title = connectionText(c, true);
        if (!mayWatch(c)) {
          // aria-disabled rather than disabled, so the title still shows.
          b.setAttribute("aria-disabled", "true");
          b.title = NOT_WATCHABLE;
        }
        b.onclick = () => {
          const pane = state.panes[0];
          if (!mayWatch(c) || !pane) return;
          if (c === currentConsole(currentTarget()) && (pane.ws || pane.connecting)) return;
          showInPane(pane, c.name);
        };
        tabs.appendChild(b);
      }
    }
    const offered = layoutsFor(t);
    $("layout-wrap").hidden = offered.length < 2 || narrow.matches;
    $("layout-btn").replaceChildren(layoutIcon(state.layout), el("span", "caret", "▾"));
    const p = t.probe;
    $("probe-box").hidden = !p;
    $("power-box").hidden = !t.power;
    $("sub-bar").hidden = !p && !t.power && t.consoles.length < 2;
    if (p) renderProbe(t, p);
    if (t.power) renderPower(t, t.power);
    fitSoon();
  }

  function renderPower(t, p) {
    $("power-label").title = `${p.where || "relay"} · ${p.driver === "hid" ? "USB HID relay" : "serial relay"}`;
    const pill = $("power-state");
    let text, cls, title = "";
    if (state.powerBusy) {
      text = state.powerBusy;
      cls = "busy";
    } else if (p.state === "on") {
      text = "On";
      cls = "ok";
    } else if (p.state === "off") {
      text = "Off";
      cls = "bad";
    } else {
      text = "Unknown";
      cls = "";
      title = "This relay cannot be read back, and benchhub has not switched it since it started. The board is most likely on.";
    }
    pill.className = "pill " + cls;
    pill.textContent = text;
    pill.title = title;
    $("power-error").hidden = !p.last_error;
    $("power-error").textContent = p.last_error || "";
    $("power-error").title = p.last_error || "";
    $("power-actions").hidden = readOnly(t);
    const blocked = othersText() || (!t.connected ? "Connect the device first" : "");
    for (const id of ["power-cycle", "power-off", "power-on"]) {
      const b = $(id);
      b.disabled = !!blocked || !!state.powerBusy;
      b.dataset.title ??= b.title;
      b.title = blocked || b.dataset.title;
    }
    $("power-on").hidden = p.state === "on";
    $("power-off").hidden = p.state === "off";
    $("power-cycle").hidden = p.state === "off";
    offerBoard($("power-take"), t);
  }

  // powerAction switches the board's supply. It needs the whole board,
  // which people take on the fly when nobody else holds any part of it.
  async function powerAction(op, done, busy) {
    const t = currentTarget();
    if (!t || !t.power) return;
    state.powerBusy = busy;
    renderPower(t, t.power);
    try {
      await api("POST", `/api/v1/targets/${encodeURIComponent(t.name)}/power/${op}`);
      toast(done);
    } catch (err) {
      toast(err.message, "error");
    } finally {
      state.powerBusy = "";
      await refreshTargets();
    }
  }

  // probeName is what the probe's software is called.
  function probeName(p) {
    return p.driver === "openocd" ? "OpenOCD" : "J-Link";
  }

  function renderProbe(t, p) {
    const label = $("probe-label");
    label.replaceChildren(probeName(p) + " ", el("b", "", p.device));
    label.title = [p.interface, p.serial && "S/N " + p.serial, p.software, p.flasher && "Flashes with " + p.flasher]
      .filter(Boolean).join(" · ");
    const pill = $("probe-state");
    let text, cls, title = "";
    if (state.probeBusy || p.busy) {
      text = state.probeBusy || p.busy.charAt(0).toUpperCase() + p.busy.slice(1) + "…";
      cls = "busy";
    } else if (p.debugger) {
      text = "Debugging";
      cls = "halted";
      title = `${p.debugger} has a debugger attached.`;
    } else if (!t.connected || p.state === "disconnected") {
      text = "Disconnected";
      cls = "";
      title = "Connect the device to use the probe. While disconnected, other programs may use it.";
    } else if (p.state === "ready") {
      text = p.run === "halted" ? "Halted" : p.run === "running" ? "Running" : "Connected";
      cls = p.run === "halted" ? "halted" : "ok";
    } else if (p.state === "error") {
      text = "Not connected";
      cls = "bad";
      title = p.last_error || "";
    } else {
      text = "Connecting…";
      cls = "busy";
    }
    pill.className = "pill " + cls;
    pill.textContent = text;
    pill.title = title;
    $("probe-error").hidden = p.state !== "error" || !p.last_error;
    $("probe-error").textContent = p.last_error || "";
    $("probe-error").title = p.last_error || "";
    const viewer = readOnly(t);
    $("probe-actions").hidden = viewer;
    const blocked = othersText();
    const ready = p.state === "ready" && !state.probeBusy && !p.busy && !p.debugger;
    for (const id of ["probe-flash", "probe-reset", "probe-halt", "probe-go", "probe-erase"]) {
      const b = $(id);
      b.disabled = !ready || !!blocked;
      b.dataset.title ??= b.title;
      b.title = blocked || (!t.connected ? "Connect the device first" : p.debugger ? "A debugger is attached" : !ready ? "The probe is not ready" : b.dataset.title);
    }
    $("probe-halt").hidden = p.run === "halted";
    $("probe-go").hidden = p.run !== "halted";
    offerBoard($("probe-take"), t);
    $("probe-memory").disabled = p.state !== "ready" || !!p.debugger;
    // A person's own GDB attaches to this port; clicking copies the command.
    const gdb = $("probe-gdb");
    // GDB attaches on the probe's own PC: the port of another hub's board
    // is a port there, and here it may be one of this hub's boards.
    gdb.hidden = !p.gdb_port || viewer || !!t.hub;
    if (p.gdb_port) {
      gdb.textContent = p.debugger ? "Debugger attached" : `GDB :${p.gdb_port}`;
      gdb.title = p.debugger
        ? `${p.debugger} has a debugger attached. benchhub and agents get the probe back when it disconnects.`
        : `Attach your own GDB: target remote localhost:${p.gdb_port} (click to copy). ` +
          `From another computer, tunnel through benchhub's SSH server first: ssh -p <ssh port> -N -L ${p.gdb_port}:gdb:1 ${t.name}@<this PC>. ` +
          "Attaching takes the whole board, and is refused while anyone else holds part of it; agents cannot use the probe meanwhile.";
      gdb.onclick = () => copy(`target remote localhost:${p.gdb_port}`, gdb);
    }
  }

  function probePath(t) {
    return `/api/v1/targets/${encodeURIComponent(t.name)}/probe`;
  }

  // probeAction runs a probe operation. It needs the whole board, which
  // people take on the fly when nobody else holds any part of it.
  async function probeAction(op, body, done, busy) {
    const t = currentTarget();
    if (!t || !t.probe) return;
    state.probeBusy = busy || "Working…";
    renderProbe(t, t.probe);
    try {
      await api("POST", `${probePath(t)}/${op}`, body);
      toast(done);
    } catch (err) {
      toast(err.message, "error");
    } finally {
      state.probeBusy = "";
      await refreshTargets();
    }
  }

  async function onFlashFile() {
    const input = $("probe-file");
    const file = input.files[0];
    input.value = "";
    if (file) await flashFile(file);
  }

  const FIRMWARE = /\.(hex|ihex|elf|axf|out|bin|srec|s19|s28|s37|mot)$/i;

  // setupDrop lets people drop a firmware file on the terminal to flash it.
  function setupDrop() {
    // A file dropped anywhere else must not replace the page.
    window.addEventListener("dragover", (e) => e.preventDefault());
    window.addEventListener("drop", (e) => e.preventDefault());
    const hint = $("drop-hint");
    // A board with a debug probe is flashed; one with only a serial console
    // gets the file through its bootloader.
    const serialOnly = (t) => !t.probe && (currentConsole(t) || {}).driver === "serial";
    $("stage").addEventListener("dragover", (e) => {
      const t = currentTarget();
      if (!t || !(t.probe || serialOnly(t)) || readOnly(t) || !e.dataTransfer.types.includes("Files")) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = "copy";
      hint.textContent = t.probe
        ? "Drop the firmware to flash it (.hex, .elf, .bin or .srec)"
        : "Drop the file to send it to the bootloader over this console";
      hint.hidden = false;
    });
    hint.addEventListener("dragleave", () => (hint.hidden = true));
    hint.addEventListener("drop", (e) => {
      e.preventDefault();
      hint.hidden = true;
      const file = e.dataTransfer.files[0];
      const t = currentTarget();
      if (file && t && serialOnly(t)) return openSend(e.dataTransfer.files);
      if (!file || !t || !t.probe) return;
      if (!FIRMWARE.test(file.name)) return toast(`${file.name} is not a firmware file (.hex, .elf, .bin or .srec)`, "error");
      if ($("probe-flash").disabled) return toast($("probe-flash").title, "error");
      if (!confirm(`Flash ${file.name} to ${t.name}?`)) return;
      flashFile(file);
    });
  }

  // openSend shows the dialog that sends a file to a bootloader. files is
  // set when a file was dropped on the terminal.
  function openSend(files) {
    if (state.sendAbort) return $("send-dialog").showModal();
    $("send-error").hidden = true;
    $("s-progress").hidden = true;
    $("s-status").hidden = true;
    $("s-file").value = "";
    if (files) $("s-file").files = files;
    setSending(false);
    sendEstimate();
    $("send-dialog").showModal();
  }

  // sendEstimate says how long the chosen file takes at the console's baud
  // rate: ten bits per byte, and a little protocol overhead.
  function sendEstimate() {
    const file = $("s-file").files[0];
    const c = currentConsole(currentTarget()) || {};
    const p = $("s-estimate");
    p.hidden = !file || !c.baud;
    if (p.hidden) return;
    const secs = Math.ceil((file.size * 11.5) / c.baud);
    const time = secs < 90 ? `${secs} s` : `${Math.round(secs / 60)} min`;
    p.textContent = `${file.name}: ${file.size.toLocaleString()} bytes, about ${time} at ${c.baud} baud.`;
  }

  function setSending(on) {
    for (const id of ["s-file", "s-protocol", "s-command", "s-go"]) $(id).disabled = on;
    $("s-cancel").textContent = on ? "Stop" : "Close";
  }

  async function onSendFile(e) {
    e.preventDefault();
    const t = currentTarget();
    const c = currentConsole(t);
    const file = $("s-file").files[0];
    if (!t || !c || !file || state.sendAbort) return;
    $("send-error").hidden = true;
    const abort = (state.sendAbort = new AbortController());
    setSending(true);
    const status = $("s-status");
    status.hidden = false;
    status.textContent = "Uploading to benchhub…";
    $("s-bar").style.width = "0";
    $("s-progress").hidden = false;
    const base = `/api/v1/targets/${encodeURIComponent(t.name)}`;
    // The transfer is one long request; the progress comes from the
    // device's status.
    const poll = setInterval(async () => {
      try {
        const now = await api("GET", base);
        const tr = (now.consoles.find((x) => x.name === c.name) || {}).transfer;
        if (!tr || !tr.total) return;
        $("s-bar").style.width = `${(tr.sent * 100) / tr.total}%`;
        status.textContent = `${tr.sent.toLocaleString()} of ${tr.total.toLocaleString()} bytes`;
      } catch (_) {}
    }, 1000);
    try {
      const up = await api("POST", `${base}/files?name=${encodeURIComponent(file.name)}`, file, abort.signal);
      status.textContent = "Waiting for the device…";
      const r = await api("POST", `${base}/consoles/${encodeURIComponent(c.name)}/send`,
        { protocol: $("s-protocol").value, file_id: up.id, command: $("s-command").value.trim() }, abort.signal);
      $("s-bar").style.width = "100%";
      status.textContent = `Sent ${r.bytes.toLocaleString()} bytes in ${r.seconds < 10 ? r.seconds.toFixed(1) : Math.round(r.seconds)} s (${Math.round(r.bytes / Math.max(r.seconds, 0.001)).toLocaleString()} bytes/s).`;
      toast(`Sent ${file.name}`);
    } catch (err) {
      status.hidden = true;
      formError("send-error", err.name === "AbortError" ? "Stopped. The bootloader was told to give up; press Enter in the terminal to see its prompt." : err.message);
    } finally {
      clearInterval(poll);
      state.sendAbort = null;
      setSending(false);
      focusTerm();
    }
  }

  function openFlash() {
    if (state.flashAbort) return $("flash-dialog").showModal();
    for (const id of ["flash-error", "fl-status", "fl-log"]) $(id).hidden = true;
    setFlashing(false);
    $("flash-dialog").showModal();
  }

  function setFlashing(on) {
    for (const el of $("flash-form").querySelectorAll("input")) el.disabled = on;
    $("fl-go").disabled = on;
    $("fl-cancel").textContent = on ? "Stop" : "Close";
  }

  async function onFlash(e) {
    e.preventDefault();
    const t = currentTarget();
    const c = currentConsole(t);
    if (!t || !c || state.flashAbort) return;
    $("flash-error").hidden = true;
    $("fl-log").hidden = true;
    const rows = [];
    for (const row of $("fl-rows").querySelectorAll(".fl-row")) {
      const file = row.querySelector(".fl-file").files[0];
      const addr = row.querySelector(".fl-addr").value.trim();
      if (!file) continue;
      if (!/^(0x[0-9a-f]+|\d+)$/i.test(addr)) return formError("flash-error", `Give ${file.name} its flash offset, for example 0x10000.`);
      rows.push({ file, addr });
    }
    const eraseAll = $("fl-erase").checked;
    if (!rows.length && !eraseAll) return formError("flash-error", "Choose at least one file.");
    if (eraseAll && !confirm(`Erase the whole flash of ${t.name} first? Everything stored on the chip is lost.`)) return;
    const abort = (state.flashAbort = new AbortController());
    setFlashing(true);
    const status = $("fl-status");
    status.hidden = false;
    const base = `/api/v1/targets/${encodeURIComponent(t.name)}`;
    try {
      const files = [];
      for (const r of rows) {
        status.textContent = `Uploading ${r.file.name} to benchhub…`;
        const up = await api("POST", `${base}/files?name=${encodeURIComponent(r.file.name)}`, r.file, abort.signal);
        files.push({ file_id: up.id, address: r.addr });
      }
      status.textContent = `Running ${c.flasher}… the console is closed meanwhile.`;
      const res = await api("POST", `${base}/consoles/${encodeURIComponent(c.name)}/flash`, { files, erase_all: eraseAll }, abort.signal);
      status.textContent = res.reset ? "Done. The chip was reset; its output is in the terminal." : `Done, but the chip was not reset: ${res.reset_note}`;
      showFlashLog(res.log);
      toast(rows.length ? "Flashed" : "Flash erased");
    } catch (err) {
      status.hidden = true;
      showFlashLog(err.partial);
      formError("flash-error", err.name === "AbortError" ? "Stopped. The chip may hold half an image: flash it again." : err.message);
    } finally {
      state.flashAbort = null;
      setFlashing(false);
      focusTerm();
    }
  }

  function showFlashLog(log) {
    $("fl-log").hidden = !log;
    $("fl-log").textContent = log || "";
    $("fl-log").scrollTop = $("fl-log").scrollHeight;
  }

  function openMemory() {
    $("memory-error").hidden = true;
    $("memory-dialog").showModal();
  }

  async function onReadMemory(e) {
    e.preventDefault();
    const t = currentTarget();
    if (!t || !t.probe) return;
    $("memory-error").hidden = true;
    const q = new URLSearchParams({ address: $("m-address").value.trim(), length: $("m-length").value });
    try {
      const r = await api("GET", `${probePath(t)}/memory?${q}`);
      $("m-dump").textContent = r.dump;
      $("m-dump").hidden = false;
    } catch (err) {
      formError("memory-error", err.message);
    }
  }

  async function flashFile(file) {
    const t = currentTarget();
    if (!t || !t.probe) return;
    let address;
    if (/\.bin$/i.test(file.name)) {
      address = prompt(`${file.name} is a raw binary. Load address:`, "0x0");
      if (address === null) return;
      address = address.trim();
    }
    state.probeBusy = "Uploading…";
    renderProbe(t, t.probe);
    try {
      const up = await api("POST", `${probePath(t)}/files?name=${encodeURIComponent(file.name)}`, file);
      state.probeBusy = "Flashing…";
      renderProbe(t, t.probe);
      await api("POST", `${probePath(t)}/flash`, { file_id: up.id, address });
      toast(`Flashed ${file.name}`);
    } catch (err) {
      toast(err.message, "error");
    } finally {
      state.probeBusy = "";
      await refreshTargets();
    }
  }

  // renderConnection shows the Connect / Disconnect button and, for a
  // disconnected device, a notice over the terminal.
  function renderConnection(t) {
    const viewer = readOnly(t);
    const btn = $("conn");
    btn.hidden = viewer;
    btn.disabled = !!state.connBusy;
    btn.textContent = state.connBusy || (t.connected ? "Disconnect" : "Connect");
    btn.className = "btn" + (t.connected ? "" : " primary");
    btn.title = t.connected
      ? "Close this device's ports so another device profile or program can use them"
      : "Open this device's ports: " + [...t.consoles.filter((c) => c.driver !== "rtt").map((c) => connectionText(c, false)), t.probe && "the J-Link"].filter(Boolean).join(", ");
    $("offline-hint").hidden = t.connected || !t.consoles.length;
    $("offline-connect").hidden = viewer;
    $("offline-connect").disabled = !!state.connBusy;
  }

  // connectDevice opens the current device's ports. When another device
  // profile uses the same serial port or J-Link, it offers to switch.
  async function connectDevice(takeOver) {
    const t = currentTarget();
    if (!t) return;
    state.connBusy = "Connecting…";
    renderConnection(t);
    let retry = false;
    try {
      await api("POST", `/api/v1/targets/${encodeURIComponent(t.name)}/connect`, takeOver ? { take_over: true } : undefined);
    } catch (err) {
      if (err.code === "in_use" && !takeOver) {
        state.connBusy = "";
        renderConnection(t);
        // A device the user may not see is not named: "another device".
        retry = confirm(`${err.message.split(";")[0]}.\n\nDisconnect ${err.device || "the other device"} and connect ${t.name}?`);
      } else {
        toast(err.message, "error");
      }
    } finally {
      state.connBusy = "";
      await refreshTargets();
    }
    if (retry) return connectDevice(true);
    focusTerm();
  }

  async function disconnectDevice() {
    const t = currentTarget();
    if (!t) return;
    state.connBusy = "Disconnecting…";
    renderConnection(t);
    try {
      await api("POST", `/api/v1/targets/${encodeURIComponent(t.name)}/disconnect`);
    } catch (err) {
      toast(err.message, "error");
    } finally {
      state.connBusy = "";
      await refreshTargets();
    }
  }

  // renderNoDevices replaces the console with a short message when the bench
  // has no device: administrators are pointed to Add device.
  function renderNoDevices() {
    $("stage").hidden = true;
    $("no-devices").hidden = false;
    $("banner").hidden = true;
    $("focus-hint").hidden = true;
    renderHeader();
    $("no-devices-text").textContent = state.admin
      ? "Add a board from the Add device tab."
      : "Ask an administrator to add devices.";
    $("no-devices-add").hidden = !state.admin;
  }

  // ---- the Add device page ----------------------------------------------------

  // renderAddPage asks the bench for its serial ports and shows them as
  // cards. Ports seen before stay shown while it asks again.
  async function renderAddPage() {
    if (!state.ports) {
      state.portsError = "";
      showNodes($("add-ports"), [el("div", "add-none", "Looking for serial ports…")]);
    }
    renderAddPorts();
    await loadPorts();
    renderAddPorts();
  }

  // renderAddPorts draws a card per serial port the bench has. A port that a
  // device uses already is dimmed and ticked, and still a card: boards may
  // share a port as separate profiles. When the ports could not be listed,
  // it says so rather than that there are none.
  function renderAddPorts() {
    const ports = state.ports;
    if (!ports) {
      if (state.portsError) {
        showNodes($("add-ports"), [el("div", "add-none error", `Could not list the serial ports: ${state.portsError}. Click Refresh to try again, or add the port by name from an empty device.`)]);
      }
      return;
    }
    const used = {};
    for (const t of localTargets()) {
      for (const c of t.consoles) if (c.driver === "serial") (used[c.port] ||= []).push(t.name);
    }
    if (!ports.length) {
      showNodes($("add-ports"), [el("div", "add-none", "No serial ports found. Plug in your USB-serial adapter and refresh, or add the port by name from an empty device.")]);
      return;
    }
    showNodes($("add-ports"), ports.map((p) => {
      const card = el("button", "add-card" + (used[p.name] ? " used" : ""));
      card.type = "button";
      const icon = el("span", "add-icon");
      icon.appendChild(svgIcon("M5 2.5h6v4H5zM6.5 6.5v3M9.5 6.5v3M4 9.5h8V13H4z"));
      const sub = el("span", "add-sub", portDescription(p));
      card.append(icon, el("span", "add-title mono", p.name), sub);
      if (used[p.name]) {
        const tick = el("span", "add-tick");
        tick.appendChild(svgIcon("M3.5 8.5l3 3 6-7"));
        card.append(tick, el("span", "add-used", "Used by " + used[p.name].join(", ")));
        card.title = "A device uses this port already; another can share it.";
      }
      card.onclick = () => newDevice({ port: p.name });
      return card;
    }));
  }

  function portDescription(p) {
    const bits = [];
    if (p.product) bits.push(p.product);
    if (p.is_usb && p.vid) bits.push(`${p.vid}:${p.pid}`);
    if (p.is_usb && p.serial_number) bits.push(`SN ${p.serial_number}`);
    if (!bits.length) bits.push(p.is_usb ? "USB serial" : "serial port");
    return bits.join(" · ");
  }

  // ---- device editor --------------------------------------------------------
  //
  // A device's settings are a page under Devices, #/devices/<name>/<tab>.
  // A new device's are under Add device, #/add/device/<tab>, which keeps that
  // tab selected and leaves a device called "new" its own address. The tabs
  // are DEVICE_TABS.

  const DEVICE_TABS = ["general", "consoles", "probe", "power", "access"];

  // newDevice opens the editor for a new device. With a port its first
  // console is a serial one on that port, with driver "ssh" an SSH one; with
  // neither the editor opens on General.
  function newDevice({ port, driver }) {
    state.newDevice = { port: port || "", driver: driver || "serial" };
    go(port || driver ? "/add/device/consoles" : "/add/device/general");
  }

  // showDevices shows the device list, or with a device in parts (the
  // address's parts, still encoded) that device's editor on one of its tabs.
  function showDevices(parts) {
    const key = parts[1];
    $("devices-view").hidden = !!key;
    if (!key) {
      $("device-form").hidden = true;
      return renderDeviceRows();
    }
    showEditor(`/devices/${key}/`, safeDecode(key), parts[2]);
  }

  // showAdd shows the Add device cards, or with "device" in parts (the
  // address's parts) the editor of a new device.
  function showAdd(parts) {
    if (parts[1] === "device") {
      $("devices-view").hidden = true;
      return showEditor("/add/device/", null, parts[2]);
    }
    if (parts.length > 1) setAddress("/add");
    renderAddPage();
  }

  // showEditor shows the editor of device name (null for a new one) on tab,
  // whose address starts with prefix. The editor loads a device once and
  // then only switches tabs, so nothing typed is lost.
  function showEditor(prefix, name, tab) {
    state.deviceTab = DEVICE_TABS.includes(tab) ? tab : "general";
    if (state.editor === prefix) {
      // While the device still loads, the form is hidden and shows the
      // tab when it is ready.
      if (!$("device-form").hidden && $("remote-note").hidden) showDeviceTab(state.deviceTab);
      return;
    }
    state.editor = prefix;
    state.dirty = false;
    const fresh = state.newDevice || { port: "", driver: "serial" };
    state.newDevice = null;
    openDevicePage(name, fresh);
  }

  // A fresh console of the given type, with a name no other console of the
  // device has.
  function newConsole(driver, port) {
    const taken = state.consoles.map((c) => c.name).concat("rtt");
    const pick = (base, bare) => {
      if (!taken.includes(base)) return base;
      for (let i = 1; ; i++) if (!taken.includes(bare + i)) return bare + i;
    };
    return driver === "ssh"
      ? { name: pick("shell", "shell"), driver: "ssh", user: "root", newline: "\\r", prompt: PROMPTS.auto, isNew: true, key: newKey() }
      : { name: pick("uart0", "uart"), driver: "serial", port: port || "", baud: 115200, data_bits: 8, parity: "none", stop_bits: "1",
          newline: "\\r", prompt: PROMPTS.auto, isNew: true, key: newKey() };
  }

  // remoteHub is the hub of board name when it is another hub's, else "".
  // Names of this hub's boards have no '/'.
  function remoteHub(name) {
    const t = state.targets.find((x) => x.name === name);
    if (t) return t.hub || "";
    const i = name.indexOf("/");
    return i > 0 ? name.slice(0, i) : "";
  }

  // openDevicePage loads device name's settings into the editor, or a new
  // device's (name null) with its first console as fresh says ({port,
  // driver}), and shows it.
  let editorGen = 0;
  async function openDevicePage(name, fresh) {
    const gen = ++editorGen;
    // A later address, or leaving the editor, makes this load moot.
    const moot = () => gen !== editorGen || !state.editor;
    $("device-form").hidden = true;
    state.editing = name;
    $("device-error").hidden = true;
    $("device-page-title").textContent = name || "New device";
    $("device-open-console").hidden = !name;
    $("device-open-console").href = "#" + consolePath(name);
    $("device-save").textContent = name ? "Save" : "Add device";
    $("device-delete").hidden = !name;
    for (const d of $("device-form").querySelectorAll("details")) d.open = false;
    state.consoles = [];
    // A board of another hub has its settings there: the page only says so
    // and leads to its console.
    const remote = name ? remoteHub(name) : "";
    $("remote-note").hidden = !remote;
    $("remote-note").textContent = remote ? `This board's settings are on ${remote}.` : "";
    $("d-tabs").hidden = $("d-panels").hidden = !!remote;
    $("device-form").querySelector(".page-foot").hidden = !!remote;
    if (remote) {
      $("device-form").hidden = false;
      return;
    }
    let cfg = { name: suggestName(), description: "", consoles: [newConsole(fresh.driver, fresh.port)] };
    try {
      const [saved, users] = await Promise.all([
        name ? api("GET", `/api/v1/admin/targets/${encodeURIComponent(name)}`) : cfg,
        api("GET", "/api/v1/admin/users"),
      ]);
      if (moot()) return;
      cfg = saved;
      state.users = users || [];
    } catch (err) {
      if (moot()) return;
      toast(err.message, "error");
      return go("/devices", true);
    }
    state.consoles = cfg.consoles || [];
    // Remember each saved console's name: when it is renamed, the server
    // is told, so its history and saved passwords follow it. The key
    // stays as it was, so that grants follow a rename too.
    for (const c of state.consoles) {
      c.savedAs = c.name;
      c.key = SAVED + c.name;
    }
    loadAccess(cfg.access);
    // Sent back with the access, so the server can refuse a save that
    // would undo a change of the grants made since the editor opened.
    state.accessRevision = cfg.access_revision || "";
    state.conIndex = -1;
    $("f-name").value = cfg.name;
    $("f-description").value = cfg.description || "";
    const p = cfg.probe;
    $("f-probe").checked = !!p;
    $("f-jdevice").value = p ? p.device : "";
    $("f-jserial").value = (p && p.serial) || "";
    $("f-jif").value = (p && p.interface) || "SWD";
    const speed = String((p && p.speed) || 4000);
    const knownSpeed = [...$("f-jspeed").options].some((o) => o.value === speed);
    $("f-jspeed").value = knownSpeed ? speed : "custom";
    $("f-jspeed-custom").value = knownSpeed ? "" : speed;
    $("f-jspeed-custom").hidden = knownSpeed;
    $("f-jrtt").checked = !p || p.rtt !== false;
    $("f-jrttaddr").value = (p && p.rtt_address) || "";
    $("f-jtools").value = (p && p.tools_dir) || "";
    $("f-jflasher").value = (p && p.flasher) || "";
    $("f-nrfutil").value = (p && p.nrfutil) || "";
    $("f-jgdb").value = (p && p.gdb_port) || "";
    const ocd = !!p && p.driver === "openocd";
    $("f-pkind").value = ocd ? "openocd" : "jlink";
    const adapter = ocd ? p.adapter || "" : "interface/stlink.cfg";
    const listed = [...$("f-oadapter").options].some((o) => o.value === adapter);
    $("f-oadapter").value = listed ? adapter : "custom";
    $("f-oadapter-custom").value = listed ? "" : adapter;
    $("f-otarget").value = ocd ? p.target || "" : "";
    $("f-ospeed").value = (ocd && p.speed) || "";
    $("f-oprogram").value = (ocd && p.openocd) || "";
    $("f-ocommands").value = ocd ? (p.commands || []).join("\n") : "";
    $("f-oreset").checked = ocd && !!p.reset_on_connect;
    syncProbeFields();
    const pw = cfg.power;
    $("f-power").checked = !!pw;
    $("f-pdriver").value = (pw && pw.driver) || "lcus";
    $("f-pport").value = (pw && pw.port) || "";
    $("f-pserial").value = (pw && pw.serial) || "";
    $("f-pchannel").value = String((pw && pw.channel) || 1);
    $("f-pcontact").value = (pw && pw.contact) || "nc";
    const cycle = String((pw && pw.cycle_ms) || 2000);
    if (![...$("f-pcycle").options].some((o) => o.value === cycle)) {
      $("f-pcycle").appendChild(new Option(`${Number(cycle) / 1000} s`, cycle));
    }
    $("f-pcycle").value = cycle;
    await loadPorts();
    if (moot()) return;
    syncPowerFields();
    showConsole(state.consoles.length ? 0 : -1);
    $("device-form").hidden = false;
    showDeviceTab(state.deviceTab);
    if (!name && state.deviceTab === "general") $("f-name").select();
  }

  // ---- the consoles of the device being edited --------------------------------
  //
  // state.consoles holds one settings object per console; the form shows
  // the one at state.conIndex. Switching stores the form into its object
  // first, so nothing typed is lost.

  // showTab selects one tab of a tab bar and shows its page, the element
  // whose id is prefix followed by the tab's name.
  function showTab(bar, prefix, name) {
    for (const t of $(bar).children) {
      t.setAttribute("aria-selected", String(t.dataset.tab === name));
      $(prefix + t.dataset.tab).hidden = t.dataset.tab !== name;
    }
  }

  // showDeviceTab shows one tab of the device editor, and puts it in the
  // address in place of the one before: Back leaves the editor rather than
  // going through its tabs.
  function showDeviceTab(name) {
    state.deviceTab = name;
    showTab("d-tabs", "d-", name);
    if (state.editor) setAddress(state.editor + name);
    // The consoles may have changed since the grants were drawn.
    if (name === "access") {
      storeConsole();
      renderAccess(true);
    }
  }

  // syncDeviceTabs shows on the tabs what the device has: how many consoles,
  // and whether a J-Link and a power relay are turned on.
  function syncDeviceTabs() {
    $("d-count").textContent = state.consoles.length || "";
    $("d-probe-on").hidden = !$("f-probe").checked;
    $("d-power-on").hidden = !$("f-power").checked;
  }

  // deviceError shows a problem on the editor's tab it belongs to.
  function deviceError(tab, msg) {
    showDeviceTab(tab);
    formError("device-error", msg);
  }

  // renderConsoleList draws a tab per console and the two "add" buttons.
  function renderConsoleList() {
    const box = $("f-consoles");
    box.replaceChildren();
    state.consoles.forEach((c, i) => {
      const tab = el("button", "sub-tab");
      tab.type = "button";
      tab.setAttribute("role", "tab");
      tab.setAttribute("aria-selected", String(i === state.conIndex));
      tab.append(el("b", "", c.name || "(no name)"), el("span", "", c.driver === "ssh" ? "SSH" : "Serial"));
      tab.title = c.driver === "ssh" ? `${c.user || "?"}@${c.address || "?"}` : `${c.port || "no port yet"}${c.baud ? " · " + c.baud + " baud" : ""}`;
      if (i === 0 && state.consoles.length > 1) {
        const first = el("i", "", "1");
        first.title = "The first console: agents and the page use it unless another is named";
        tab.prepend(first);
      }
      tab.onclick = () => showConsole(i);
      box.appendChild(tab);
    });
    box.appendChild(el("span", "spacer"));
    for (const [driver, label] of [["serial", "+ Serial"], ["ssh", "+ SSH"]]) {
      const add = el("button", "sub-add", label);
      add.type = "button";
      add.dataset.add = driver;
      add.title = driver === "ssh" ? "Add a shell over the network" : "Add a serial console";
      add.onclick = () => {
        markDirty();
        storeConsole();
        state.consoles.push(newConsole(driver));
        showConsole(state.consoles.length - 1);
        $("f-cname").focus();
      };
      box.appendChild(add);
    }
    $("no-console").hidden = state.consoles.length > 0;
    $("console-editor").hidden = state.consoles.length === 0;
    $("f-cfirst").hidden = state.conIndex < 1;
    syncDeviceTabs();
  }

  // showConsole stores the console in the form and shows console i (-1 for
  // none).
  function showConsole(i) {
    storeConsole();
    state.conIndex = i;
    if (i >= 0) consoleToForm(state.consoles[i]);
    renderConsoleList();
  }

  // storeConsole writes the form back into the console it shows.
  function storeConsole() {
    if (state.conIndex >= 0 && state.conIndex < state.consoles.length) {
      state.consoles[state.conIndex] = formToConsole(state.consoles[state.conIndex]);
    }
  }

  function removeConsole() {
    const i = state.conIndex;
    if (i < 0) return;
    state.consoles.splice(i, 1);
    state.conIndex = -1; // the form no longer belongs to a console
    showConsole(Math.min(i, state.consoles.length - 1));
  }

  function makeFirstConsole() {
    storeConsole();
    const [c] = state.consoles.splice(state.conIndex, 1);
    state.consoles.unshift(c);
    state.conIndex = -1;
    showConsole(0);
  }

  // consoleToForm fills the console editor from a console's settings.
  function consoleToForm(c) {
    $("f-cname").value = c.name || "";
    const baud = String(c.baud || 115200);
    const known = [...$("f-baud-select").options].some((o) => o.value === baud);
    $("f-baud-select").value = known ? baud : "custom";
    $("f-baud").value = known ? "" : baud;
    $("f-baud").hidden = known;
    $("f-databits").value = String(c.data_bits || 8);
    $("f-parity").value = c.parity || "none";
    $("f-stopbits").value = c.stop_bits || "1";
    $("f-newline").value = c.newline || "\\r";
    const legacy = LEGACY_PROMPTS[c.prompt];
    $("f-prompt").value = legacy ? PROMPTS[legacy] : c.prompt || "";
    const preset = legacy || Object.keys(PROMPTS).find((k) => PROMPTS[k] === c.prompt);
    $("f-prompt-preset").value = preset || (c.prompt ? "custom" : "none");
    const lg = c.login;
    $("f-login").checked = !!lg;
    $("f-luserprompt").value = (lg && lg.user_prompt) || "";
    $("f-luser").value = (lg && lg.user) || "";
    $("f-lpwprompt").value = (lg && lg.password_prompt) || "";
    $("f-lwake").value = (lg && lg.wake_prompt) || "";
    $("f-lpw").value = (lg && lg.password) || "";
    $("f-lpw").placeholder = lg && lg.password_set ? "Saved — leave empty to keep it" : "";
    $("f-lnopw").checked = !!lg && !!lg.password_prompt && !lg.password_set && !lg.password;
    const fl = c.flash;
    $("f-ftool").value = (fl && fl.tool) || "";
    $("f-fchip").value = (fl && fl.chip) || "";
    $("f-fbaud").value = (fl && fl.baud) || "";
    $("f-fprogram").value = (fl && fl.program) || "";
    $("flash-box").open = false;
    $("f-address").value = c.address || "";
    $("f-user").value = c.user || "";
    $("f-password").value = c.password || "";
    $("f-password").placeholder = c.password_set ? "Saved — leave empty to keep it" : "";
    $("f-keyfile").value = c.key_file || "";
    state.hostKey = c.host_key || "";
    $("f-hostkey").textContent = state.hostKey;
    $("f-hostkey-row").hidden = !state.hostKey;
    // A new console follows its adapter; a saved one keeps what it had.
    state.usbSerial = c.usb_serial || "";
    state.usbPort = c.port || "";
    state.followUsb = c.isNew && c.followUsb === undefined ? true : c.followUsb !== undefined ? c.followUsb : !!c.usb_serial;
    $("login-box").open = false;
    setDriver(c.driver || "serial");
    fillPorts(c.port);
  }

  // formToConsole returns the settings the console editor shows, on top of
  // what the console had (old), so settings the form does not show survive.
  function formToConsole(old) {
    const driver = currentDriver();
    const c = {
      ...old,
      name: $("f-cname").value.trim(),
      driver,
      newline: $("f-newline").value,
      prompt: $("f-prompt").value.trim(),
    };
    for (const k of ["port", "usb_serial", "baud", "data_bits", "parity", "stop_bits", "login", "address", "user", "password", "key_file", "host_key", "followUsb"]) delete c[k];
    if (driver === "ssh") {
      Object.assign(c, {
        address: $("f-address").value.trim(),
        user: $("f-user").value.trim(),
        password: $("f-password").value,
        key_file: $("f-keyfile").value.trim(),
        host_key: state.hostKey,
      });
      return c;
    }
    const sel = $("f-port-select").value;
    const usb = usbChoice();
    Object.assign(c, {
      port: sel === "__other" ? $("f-port").value.trim() : sel,
      usb_serial: usb && usb.serial && $("f-usb").checked ? usb.serial : "",
      followUsb: state.followUsb,
      baud: $("f-baud-select").value === "custom" ? Number($("f-baud").value) : Number($("f-baud-select").value),
      data_bits: Number($("f-databits").value),
      parity: $("f-parity").value,
      stop_bits: $("f-stopbits").value,
    });
    if ($("f-login").checked) {
      const saved = $("f-lpw").placeholder !== "";
      const none = $("f-lnopw").checked;
      c.login = {
        wake_prompt: $("f-lwake").value.trim(),
        user_prompt: $("f-luserprompt").value,
        user: $("f-luser").value.trim(),
        password_prompt: $("f-lpwprompt").value,
        password: none ? "" : $("f-lpw").value,
        // An untouched password field keeps the saved password.
        password_set: !none && saved && !$("f-lpw").value,
      };
    }
    if ($("f-ftool").value) {
      c.flash = { tool: $("f-ftool").value, chip: $("f-fchip").value.trim(), baud: Number($("f-fbaud").value) || 0, program: $("f-fprogram").value.trim() };
    }
    return c;
  }

  // consoleError says what is missing in a console's settings, or "".
  function consoleError(c, all) {
    const who = all.length > 1 ? `Console ${c.name || "(no name)"}: ` : "";
    if (!c.name) return "Give the console a name, for example uart0.";
    // Point at the later of two consoles with one name: the one just added or renamed.
    if (all.findIndex((x) => x.name === c.name) !== all.indexOf(c)) return `Two consoles are named ${c.name}. Give each its own name.`;
    if (c.driver === "ssh") {
      if (!c.address) return who + "enter the board's address.";
      if (!c.user) return who + "enter the user to log in as.";
      return "";
    }
    if (!c.port) return who + "choose or type a serial port.";
    if (!(c.baud > 0)) return who + "enter a baud rate.";
    if (all.findIndex((x) => x.driver !== "ssh" && x.port === c.port) !== all.indexOf(c)) return `Two consoles use ${c.port}. A serial port serves one console.`;
    const l = c.login;
    if (l) {
      if (!l.wake_prompt && !l.user_prompt && !l.password_prompt) {
        return who + 'automatic login: say what the console shows when it asks, for example "login: $".';
      }
      if (l.password_prompt && !l.password && !l.password_set && !$("f-lnopw").checked && c === all[state.conIndex]) {
        return who + 'automatic login: enter the password, or tick "No password".';
      }
    }
    return "";
  }

  function currentDriver() {
    return document.querySelector('input[name="driver"]:checked').value;
  }

  // setDriver shows the fields of one console type.
  function setDriver(d) {
    document.querySelector(`input[name="driver"][value="${d}"]`).checked = true;
    const ssh = d === "ssh";
    $("serial-fields").hidden = ssh;
    $("ssh-fields").hidden = !ssh;
    $("baud-field").hidden = ssh;
    $("serial-line").hidden = ssh;
    $("login-toggle").hidden = ssh;
    syncLoginFields();
  }

  function syncFlashFields() {
    const tool = $("f-ftool").value;
    for (const el of $("flash-box").querySelectorAll(".ftool-on")) el.hidden = !tool;
    $("flash-summary").textContent = tool ? `${tool}${$("f-fchip").value.trim() ? ", " + $("f-fchip").value.trim() : ""}` : "off";
  }

  function syncLoginFields() {
    const serial = !$("login-toggle").hidden;
    const on = serial && $("f-login").checked;
    $("login-box").hidden = !serial;
    $("flash-box").hidden = !serial;
    syncFlashFields();
    $("login-fields").hidden = !on;
    $("f-lpw").disabled = $("f-lnopw").checked;
    // The folded section says in a line what it does.
    const parts = [$("f-luser").value.trim() && `as ${$("f-luser").value.trim()}`, $("f-lwake").value.trim() && "presses Enter first"].filter(Boolean);
    $("login-summary").textContent = on ? `on${parts.length ? ": " + parts.join(", ") : ""}` : "off";
  }

  function syncPowerFields() {
    const on = $("f-power").checked;
    syncDeviceTabs();
    const hid = $("f-pdriver").value === "hid";
    $("power-fields").hidden = !on;
    $("f-pport-field").hidden = hid;
    $("f-pserial-field").hidden = !hid;
    if (on) loadRelays();
  }

  // loadRelays fills the suggestions for the relay's port and name.
  async function loadRelays() {
    const ports = $("relay-ports");
    ports.replaceChildren();
    for (const p of state.ports || []) {
      const o = document.createElement("option");
      o.value = p.name;
      o.label = portDescription(p);
      ports.appendChild(o);
    }
    let boards = [];
    try {
      boards = await api("GET", "/api/v1/relays");
    } catch (_) {}
    const serials = $("relay-serials");
    serials.replaceChildren();
    for (const b of boards) {
      const o = document.createElement("option");
      o.value = b.serial;
      serials.appendChild(o);
    }
    $("f-pserial-hint").textContent = boards.length
      ? `Plugged in: ${boards.map((b) => b.serial).join(", ")}. Only needed with several relay boards.`
      : "No USB HID relay is plugged in right now. Only needed with several relay boards.";
  }

  function syncProbeFields() {
    const on = $("f-probe").checked;
    const ocd = $("f-pkind").value === "openocd";
    for (const n of $("probe-fields").querySelectorAll(".jl-only")) n.hidden = ocd;
    for (const n of $("probe-fields").querySelectorAll(".ocd-only")) n.hidden = !ocd;
    $("f-oadapter-custom").hidden = $("f-oadapter").value !== "custom";
    syncDeviceTabs();
    $("probe-fields").hidden = !on;
    $("probe-advanced").hidden = !on;
    syncRTTField();
    const first = ocd ? $("f-otarget") : $("f-jdevice");
    if (on && !first.value) first.focus();
  }

  // syncRTTField hides the RTT setting for an ESP32 through OpenOCD, which
  // has none (config.Probe.RTTEnabled).
  function syncRTTField() {
    const esp = $("f-pkind").value === "openocd" && /esp32/i.test($("f-otarget").value);
    $("f-jrtt").closest("label").hidden = esp;
  }

  function suggestName() {
    for (let i = 1; ; i++) {
      const n = `board-${String(i).padStart(2, "0")}`;
      if (!state.targets.some((t) => t.name === n)) return n;
    }
  }

  // loadPorts asks which serial ports the bench has. A failure is not
  // kept as an empty list: state.ports stays unknown (null), so the next
  // look asks again, and state.portsError says why.
  async function loadPorts() {
    try {
      state.ports = (await api("GET", "/api/v1/ports")) || [];
      state.portsError = "";
    } catch (err) {
      state.ports = null;
      state.portsError = err.message;
    }
  }

  // fillPorts offers the ports for the console in the form, with selected
  // chosen.
  function fillPorts(selected) {
    const sel = $("f-port-select");
    const ports = state.ports || [];
    const used = {};
    for (const t of localTargets()) for (const c of t.consoles) if (t.name !== state.editing) used[c.port] = t.name;
    sel.replaceChildren();
    for (const p of ports) {
      const label = `${p.name} — ${portDescription(p)}${used[p.name] ? ` (used by ${used[p.name]})` : ""}`;
      sel.appendChild(new Option(label, p.name));
    }
    sel.appendChild(new Option(ports.length ? "Other port…" : "Type the port name…", "__other"));
    $("f-port").value = "";
    if (selected && ports.some((p) => p.name === selected)) {
      sel.value = selected;
    } else if (selected) {
      sel.value = "__other";
      $("f-port").value = selected;
    } else if (!ports.length) {
      sel.value = "__other";
    }
    syncPortInput();
  }

  function syncPortInput() {
    const other = $("f-port-select").value === "__other";
    $("f-port").hidden = !other;
    syncUsb();
  }

  // usbChoice tells how the chosen port's adapter can be found again: by
  // its USB serial number when it has one. Port names change with the order
  // adapters are plugged in; the serial number does not.
  function usbChoice() {
    const sel = $("f-port-select").value;
    if (sel === "__other") {
      // The adapter a saved device follows may be unplugged right now.
      const same = state.usbSerial && $("f-port").value.trim() === state.usbPort;
      return same ? { serial: state.usbSerial, away: true } : null;
    }
    const p = (state.ports || []).find((x) => x.name === sel);
    if (!p || !p.is_usb) return null;
    if (!p.serial_number) return { serial: "" };
    const twins = state.ports.filter((x) => x.is_usb && x.serial_number === p.serial_number).length > 1;
    return { serial: p.serial_number, twins };
  }

  function syncUsb() {
    const u = usbChoice();
    $("f-usb-field").hidden = !u;
    if (!u) return;
    $("f-usb-row").hidden = !u.serial;
    $("f-usb").checked = state.followUsb;
    $("f-usb-text").textContent = `Find this adapter by its USB serial number (${u.serial}), even when its port name changes`;
    const hint = !u.serial
      ? "This adapter has no USB serial number, so benchhub finds it by its port name, which can change when you plug it in elsewhere."
      : u.twins
        ? "Another port has the same serial number, so the port name still decides between them."
        : u.away
          ? "This adapter is not plugged in right now."
          : "";
    $("f-usb-hint").textContent = hint;
    $("f-usb-hint").hidden = !hint;
  }

  async function onSaveDevice(e) {
    e.preventDefault();
    storeConsole();
    for (const [i, c] of state.consoles.entries()) {
      const problem = consoleError(c, state.consoles);
      if (problem) {
        showConsole(i);
        return deviceError("consoles", problem);
      }
    }
    const body = {
      name: $("f-name").value.trim(),
      description: $("f-description").value.trim(),
      // isNew, followUsb, savedAs and key are the form's own notes.
      consoles: state.consoles.map(({ isNew, followUsb, savedAs, key, ...c }) =>
        savedAs && savedAs !== c.name ? { ...c, renamed_from: savedAs } : c),
    };
    if ($("f-probe").checked && $("f-pkind").value === "openocd") {
      const adapter = $("f-oadapter").value === "custom" ? $("f-oadapter-custom").value.trim() : $("f-oadapter").value;
      body.probe = {
        driver: "openocd",
        adapter,
        target: $("f-otarget").value.trim(),
        serial: $("f-jserial").value.trim(),
        speed: Number($("f-ospeed").value) || 0,
        openocd: $("f-oprogram").value.trim(),
        commands: $("f-ocommands").value.split("\n").map((l) => l.trim()).filter(Boolean),
        reset_on_connect: $("f-oreset").checked,
        rtt: $("f-jrtt").checked,
        rtt_address: $("f-jrttaddr").value.trim(),
        gdb_port: Number($("f-jgdb").value) || 0,
      };
      if (!body.probe.target) return deviceError("probe", "Enter the chip's OpenOCD script, for example target/stm32f4x.cfg.");
      if ($("f-oadapter").value === "custom" && !adapter) return deviceError("probe", "Enter the adapter's OpenOCD script, or choose one from the list.");
    } else if ($("f-probe").checked) {
      const speed = $("f-jspeed").value === "custom" ? Number($("f-jspeed-custom").value) : Number($("f-jspeed").value);
      body.probe = {
        driver: "jlink",
        device: $("f-jdevice").value.trim(),
        interface: $("f-jif").value,
        speed,
        serial: $("f-jserial").value.trim(),
        rtt: $("f-jrtt").checked,
        rtt_address: $("f-jrttaddr").value.trim(),
        tools_dir: $("f-jtools").value.trim(),
        flasher: $("f-jflasher").value,
        nrfutil: $("f-nrfutil").value.trim(),
        gdb_port: Number($("f-jgdb").value) || 0,
      };
      if (!body.probe.device) return deviceError("probe", "Enter the target chip's J-Link name, for example nRF54L10_M33.");
      if (!(speed > 0)) return deviceError("probe", "Enter the J-Link speed in kHz.");
    }
    if ($("f-power").checked) {
      const hid = $("f-pdriver").value === "hid";
      body.power = {
        driver: hid ? "hid" : "lcus",
        port: hid ? "" : $("f-pport").value.trim(),
        serial: hid ? $("f-pserial").value.trim() : "",
        channel: Number($("f-pchannel").value),
        contact: $("f-pcontact").value,
        cycle_ms: Number($("f-pcycle").value),
      };
      if (!hid && !body.power.port) return deviceError("power", "Enter the relay board's serial port.");
    }
    if (!body.name) return formError("device-error", "Give the device a name.");
    if (!body.consoles.length && !body.probe) return deviceError("consoles", "Add a console, or turn on the debug probe in its tab.");
    // Access is always sent: the server keeps the old access only for an
    // editor that leaves it out, and this one shows it.
    body.access = accessToSave();
    if (!body.access) return deviceError("access", "Enter a user name in every grant, or remove the grant.");
    if (state.editing) body.access_revision = state.accessRevision;
    for (const c of body.consoles) {
      if (c.driver === "ssh" && !c.password && !c.key_file && !c.password_set &&
          !confirm(`No password or key file is set for ${c.name}. benchhub will log in as ${c.user} without one, which works only if the board allows it.\n\nSave anyway?`)) return;
    }
    try {
      const was = state.editing;
      const saved = was
        ? await api("PUT", `/api/v1/admin/targets/${encodeURIComponent(was)}`, body)
        : await api("POST", "/api/v1/admin/targets", body);
      toast(was ? `Saved ${saved.name}` : `Added ${saved.name}. Open its console and click Connect.`);
      // The split layout remembered for the device follows its new name.
      if (was && was !== saved.name) {
        const panes = recall(panesKey(was));
        if (panes !== null) remember(panesKey(saved.name), panes);
        remember(panesKey(was), null);
      }
      // Load the device again as saved: a second save needs the new
      // access revision and the consoles' saved names.
      state.dirty = false;
      state.editor = null;
      if (was && was === state.current) {
        // The console opens it afresh, under its new name if it has one.
        state.current = null;
        closePanes();
        $("tabs").querySelector('[data-page="console"]').href = "#" + consolePath(saved.name);
      }
      await refreshTargets();
      go(`/devices/${encodeURIComponent(saved.name)}/${state.deviceTab}`, true);
    } catch (err) {
      if (/^access:/.test(err.message)) showDeviceTab("access");
      formError("device-error", err.message);
    }
  }

  async function onDeleteDevice() {
    const name = state.editing;
    if (!name || !confirm(`Delete ${name}? Its session logs stay on disk.`)) return;
    try {
      await api("DELETE", `/api/v1/admin/targets/${encodeURIComponent(name)}`);
      toast(`Deleted ${name}`);
      state.dirty = false;
      state.editor = null;
      // Drops the device from the console too, if it was shown there.
      await refreshTargets();
      remember(panesKey(name), null);
      go("/devices", true);
    } catch (err) {
      formError("device-error", err.message);
    }
  }

  // ---- who may do what on a board ---------------------------------------------

  // LEVELS are the access levels, lowest first.
  const LEVELS = ["none", "view", "operate", "manage"];

  // grantRow draws one grant as a table row: whom or what it is for, a
  // level and the consoles it is limited to. A user's page shows one per
  // board for the user, the device editor one per user for a board. o holds:
  //   first:        the node of the first cell (the board, or a user field)
  //   level:        the grant's level; "" for no grant
  //   defaultLevel: when set, "default (level)" is offered, meaning no grant
  //   consoles:     the board's consoles as [{key, name}]
  //   picked:       keys of the consoles the grant is limited to
  //   prefix:       what keys add to a saved console's name
  //   agent:        hides manage, which agents never get
  //   remove:       when set, a Remove button deletes the row and calls it
  // The row's read() returns {level, consoles} with console keys, and
  // setAgent(on) hides or shows manage.
  function grantRow(o) {
    const tr = el("tr", "grant-row");
    const who = el("td", "grant-who");
    who.append(o.first);
    const level = document.createElement("select");
    level.className = "grant-level";
    level.setAttribute("aria-label", "Level");
    if (o.defaultLevel) level.appendChild(new Option(`default (${o.defaultLevel})`, ""));
    for (const l of LEVELS) level.appendChild(new Option(l, l));
    level.value = o.level || (o.defaultLevel ? "" : "view");
    const manage = level.querySelector('option[value="manage"]');
    // A manage an agent already has stays visible, so that the server's
    // refusal names what is wrong instead of the page changing it.
    tr.setAgent = (on) => (manage.hidden = on && level.value !== "manage");
    tr.setAgent(!!o.agent);

    const cons = el("td", "grant-consoles");
    const box = el("div", "con-checks");
    box.title = "Tick consoles to limit the grant to them; none ticked means the whole board.";
    const picked = o.picked || [];
    const known = o.consoles.map((c) => c.key);
    // A console the board no longer has stays listed: the server refuses
    // it with a message, rather than the grant silently covering more.
    const prefix = o.prefix || "";
    const all = o.consoles.concat(picked.filter((k) => !known.includes(k)).map((k) => ({ key: k, name: k.slice(prefix.length), gone: true })));
    for (const c of all) {
      const row = el("label", "check" + (c.gone ? " gone" : ""));
      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.value = c.key;
      cb.checked = picked.includes(c.key);
      row.append(cb, el("span", "", c.name));
      if (c.gone) row.title = "This device has no such console";
      box.appendChild(row);
    }
    if (!all.length) box.appendChild(el("span", "none", "no consoles"));
    const syncConsoles = () => {
      for (const cb of box.querySelectorAll("input")) cb.disabled = !level.value;
    };
    level.addEventListener("change", syncConsoles);
    syncConsoles();
    cons.appendChild(box);

    const lv = el("td");
    lv.appendChild(level);
    tr.append(who, lv, cons);
    if (o.remove) {
      const td = el("td", "actions");
      const rm = el("button", "btn small", "Remove");
      rm.type = "button";
      rm.onclick = () => {
        tr.remove();
        o.remove();
      };
      td.appendChild(rm);
      tr.appendChild(td);
    }
    tr.read = () => ({
      level: level.value,
      consoles: level.value ? [...box.querySelectorAll("input:checked")].map((cb) => cb.value) : [],
    });
    return tr;
  }

  // boardConsoles lists the consoles a grant may name: the board's own and,
  // with RTT on, the probe's RTT console. A console without a key is keyed
  // by prefix and its name.
  function boardConsoles(consoles, rtt, prefix = "") {
    const out = consoles.map((c) => ({ key: c.key || prefix + c.name, name: c.name }));
    if (rtt && !out.some((c) => c.name === "rtt")) out.push({ key: prefix + "rtt", name: "rtt" });
    return out;
  }

  // ---- the device editor's Access tab -------------------------------------------
  //
  // Grants name consoles by their key, which a console keeps when it is
  // renamed in the form; saving turns keys back into names. A saved name
  // is keyed SAVED + name, a console added in the form "+" and a number,
  // so the two never meet.

  const SAVED = "=";
  let keySeq = 0;
  function newKey() {
    return "+" + ++keySeq;
  }

  function loadAccess(access) {
    $("f-default").value = (access && access.default) || "view";
    $("d-access-mesh").value = (access && access.mesh) || "none";
    state.grants = ((access && access.grants) || []).map((g) => ({
      user: g.user,
      level: g.level,
      consoles: (g.consoles || []).map((n) => SAVED + n),
    }));
    const list = $("f-users");
    list.replaceChildren(...state.users.map((u) => new Option(u.kind === "agent" ? "agent" : "person", u.name)));
    $("f-grants").replaceChildren();
    renderAccess(false);
  }

  // renderAccess draws the grants. With keep, it first reads back the rows
  // shown, so nothing typed is lost when the consoles changed.
  function renderAccess(keep) {
    if (keep) state.grants = readAccess();
    const cons = deviceConsoles();
    $("f-grants").replaceChildren(...state.grants.map((g) => accessRow(g, cons)));
    syncAccess();
  }

  function deviceConsoles() {
    return boardConsoles(state.consoles, $("f-probe").checked && $("f-jrtt").checked, SAVED);
  }

  // accessRow is a grant row whose first cell picks the user: one of this
  // bench's users, or any name, for a user of another bench.
  function accessRow(g, cons) {
    const who = el("div");
    const input = document.createElement("input");
    input.className = "grant-user";
    input.setAttribute("list", "f-users");
    input.setAttribute("aria-label", "User");
    input.autocomplete = "off";
    input.spellcheck = false;
    input.placeholder = "user name";
    input.value = g.user;
    const note = el("small", "grant-note", "not a user on this bench");
    who.append(input, note);
    const row = grantRow({ first: who, level: g.level, consoles: cons, picked: g.consoles, prefix: SAVED, remove: () => {
      markDirty();
      syncAccess();
    } });
    const sync = () => {
      const name = input.value.trim();
      const u = state.users.find((x) => x.name === name);
      note.hidden = !name || !!u;
      row.setAgent(!!u && u.kind === "agent");
    };
    input.addEventListener("input", sync);
    sync();
    row.user = input;
    return row;
  }

  function addGrant() {
    const row = accessRow({ user: "", level: "operate", consoles: [] }, deviceConsoles());
    $("f-grants").appendChild(row);
    syncAccess();
    row.user.focus();
  }

  function readAccess() {
    return [...$("f-grants").children].map((r) => ({ user: r.user.value.trim(), ...r.read() }));
  }

  // syncAccess shows the number of grants on the tab.
  function syncAccess() {
    const n = $("f-grants").children.length;
    $("d-access-count").textContent = n || "";
    $("f-grants-table").hidden = !n;
    $("f-grants-none").hidden = n > 0;
  }

  // accessToSave returns the access to send with the device, or null when a
  // grant has no user.
  function accessToSave() {
    const names = new Map(state.consoles.map((c) => [c.key, c.name]));
    const grants = [];
    for (const g of readAccess()) {
      if (!g.user) return null;
      const out = { user: g.user, level: g.level };
      // A key no console has is a saved name: a console since removed,
      // or the probe's RTT console.
      if (g.consoles.length) out.consoles = g.consoles.map((k) => names.get(k) ?? k.slice(SAVED.length));
      grants.push(out);
    }
    const out = { default: $("f-default").value, grants };
    // none is what a board without it gets.
    if ($("d-access-mesh").value !== "none") out.mesh = $("d-access-mesh").value;
    return out;
  }

  // ---- users --------------------------------------------------------------------
  //
  // The Users tab lists the users, #/users. Each user has a page,
  // #/users/<name>, and a new one #/users/_new: its profile, its token,
  // what it may do on each board, and Delete. The page is an editor like a
  // device's: leaving it with unsaved changes asks first.

  // NEW_USER is the address part of a new user's page. User names never
  // start with "_", so a user called "new" keeps #/users/new.
  const NEW_USER = "_new";

  // showUsers shows the list, or with a user in parts (the address's parts,
  // still encoded) that user's page.
  function showUsers(parts) {
    const key = parts[1];
    $("users-view").hidden = !!key;
    if (!key) {
      $("user-form").hidden = true;
      hideToken();
      return loadUsers();
    }
    if (parts.length > 2) setAddress(`/users/${key}`);
    const prefix = `/users/${key}/`;
    if (state.editor === prefix) return;
    state.editor = prefix;
    state.dirty = false;
    openUserPage(key === NEW_USER ? null : safeDecode(key));
  }

  // loadUsers fetches the users and lists them.
  async function loadUsers() {
    try {
      state.users = (await api("GET", "/api/v1/admin/users")) || [];
    } catch (err) {
      return toast(err.message, "error");
    }
    if (state.page === "users" && !state.editor) renderUsers();
  }

  // loadBoards fetches each board's default level and consoles, which a
  // user's Boards table shows, from the board's settings.
  function loadBoards() {
    return Promise.all(
      localTargets().map(async (t) => {
        try {
          const cfg = await api("GET", `/api/v1/admin/targets/${encodeURIComponent(t.name)}`);
          const rtt = !!cfg.probe && cfg.probe.rtt !== false;
          return { name: t.name, default: (cfg.access && cfg.access.default) || "view", consoles: boardConsoles(cfg.consoles || [], rtt) };
        } catch (_) {
          return { name: t.name, default: "view", consoles: boardConsoles(t.consoles, false) };
        }
      }),
    );
  }

  function isYou(u) {
    return !!state.you && state.you.name === u.name;
  }

  // renderUsers draws a row per user that leads to the user's page.
  function renderUsers() {
    const box = $("users-rows");
    if (!state.users.length) {
      box.replaceChildren(el("div", "dev-none", "No users yet. Add one for each person and each AI agent."));
      return;
    }
    box.replaceChildren(...state.users.map((u) => {
      const agent = u.kind === "agent";
      const row = el("a", "dev-row user-row");
      row.href = `#/users/${encodeURIComponent(u.name)}`;
      row.dataset.user = u.name;
      const name = el("span", "dev-name", u.name);
      if (isYou(u)) name.appendChild(el("span", "you", " (you)"));
      const text = el("span", "dev-text");
      text.append(name, el("span", "dev-sub", agent ? "Signs in with its token" : u.has_password ? "Signs in with a password or token" : "Signs in with a token"));
      const chips = el("span", "dev-cons");
      chips.appendChild(el("span", "chip " + (agent ? "agent" : "human"), agent ? "agent" : "person"));
      if (u.admin) chips.appendChild(el("span", "chip accent", "admin"));
      if (u.ble) chips.appendChild(el("span", "chip", "Bluetooth"));
      if (u.has_password) chips.appendChild(el("span", "chip", "password set"));
      const chev = svgIcon("M6 3.5l4.5 4.5L6 12.5");
      chev.classList.add("chev");
      row.append(text, chips, chev);
      return row;
    }));
  }

  // openUserPage loads user name's page, or a new user's (name null), and
  // shows it.
  async function openUserPage(name) {
    const gen = ++editorGen;
    const prefix = state.editor;
    // A later address, or leaving the page, makes this load moot.
    const moot = () => gen !== editorGen || state.editor !== prefix;
    $("user-form").hidden = true;
    hideToken();
    let u = null;
    try {
      const path = name && `/api/v1/admin/users/${encodeURIComponent(name)}/grants`;
      const [users, grants, boards] = await Promise.all([
        api("GET", "/api/v1/admin/users"),
        name ? api("GET", path) : { grants: [], revision: "" },
        name ? loadBoards() : [],
      ]);
      if (moot()) return;
      state.users = users || [];
      u = name ? state.users.find((x) => x.name === name) : null;
      if (name && !u) throw new Error(`There is no user called ${name}.`);
      state.userGrants = grants.grants || [];
      state.userGrantsRevision = grants.revision;
      state.boards = boards;
    } catch (err) {
      if (moot()) return;
      toast(err.message, "error");
      return go("/users", true);
    }
    state.editingUser = name || "";
    state.boardsDirty = false;
    state.profileDirty = false;
    $("user-page-title").textContent = name || "New user";
    if (u && isYou(u)) $("user-page-title").appendChild(el("span", "you", " (you)"));
    $("user-page-kind").hidden = !u;
    if (u) {
      $("user-page-kind").textContent = u.kind === "agent" ? "agent" : "person";
      $("user-page-kind").className = "chip " + (u.kind === "agent" ? "agent" : "human");
    }
    $("user-save").textContent = u ? "Save" : "Add user";
    $("u-name-field").hidden = !!u;
    $("u-name").value = "";
    $("u-kind").value = u ? u.kind : "human";
    $("u-kind").disabled = !!u;
    $("u-admin").checked = !!(u && u.admin);
    $("u-ble").checked = !!(u && u.ble);
    $("u-ssh-keys").value = ((u && u.ssh_keys) || []).join("\n");
    showPasswordState(u);
    $("user-error").hidden = true;
    $("user-delete-error").hidden = true;
    syncUserKind();
    // A token is shown once: on the page that follows its making.
    const fresh = state.freshToken;
    state.freshToken = null;
    if (u && fresh && fresh.name === u.name) showToken(u, fresh.token, fresh.why);
    else hideToken();
    $("user-token-section").hidden = !u;
    $("user-boards-section").hidden = !u;
    $("user-delete-section").hidden = !u;
    if (u) $("user-boards").replaceChildren(boardsTable(u));
    $("user-form").hidden = false;
    if (!u) $("u-name").focus();
  }

  // showPasswordState empties the password fields and says whether user u
  // (null for a new one) has a password.
  function showPasswordState(u) {
    $("u-password").value = "";
    $("u-password").disabled = false;
    $("u-password-clear").checked = false;
    $("u-password-clear-row").hidden = !(u && u.has_password);
    $("u-password-hint").textContent = u && u.has_password
      ? "Leave it empty to keep the password."
      : "To sign in with a name and password. Without one, the person signs in with the token.";
  }

  // boardsTable is a user's Boards table: a level and consoles per board.
  function boardsTable(u) {
    const box = el("div", "boards-box");
    box.appendChild(el("p", "hint", "What this user may do on each device. \"default\" is the device's level for users without a grant."));
    if (u.admin) box.appendChild(el("p", "hint", "An administrator may do everything on every board. These grants apply once that changes."));
    // The hubs this one reaches grant their boards themselves.
    const hubs = el("p", "hint boards-hubs");
    hubs.hidden = true;
    fillOtherHubsNote(hubs);
    if (!state.boards.length) {
      box.append(el("p", "hint", "No devices yet."), hubs);
      return box;
    }
    const table = el("table", "grid-table");
    const head = el("tr");
    for (const h of ["Board", "Level", "Consoles"]) head.appendChild(el("th", "", h));
    table.appendChild(el("thead")).appendChild(head);
    const rows = el("tbody");
    for (const b of state.boards) {
      const g = state.userGrants.find((x) => x.target === b.name);
      const row = grantRow({
        first: el("span", "mono", b.name),
        level: g ? g.level : "",
        defaultLevel: b.default,
        consoles: b.consoles,
        picked: (g && g.consoles) || [],
        agent: u.kind === "agent",
      });
      row.dataset.target = b.name;
      rows.appendChild(row);
    }
    table.appendChild(rows);
    box.append(table, hubs);
    return box;
  }

  // fillOtherHubsNote says in p which hubs this one reaches, whose boards
  // are granted on those hubs and not in the table above; p stays hidden
  // when this hub reaches none.
  async function fillOtherHubsNote(p) {
    let m;
    try {
      m = await api("GET", "/api/v1/admin/mesh");
    } catch (_) {
      return;
    }
    // A name two hubs claim is no hub whose boards are listed.
    const names = [...new Set((m.hubs || []).filter((h) => h.name && !h.conflict && h.name !== m.name).map((h) => h.name))].sort();
    if (!names.length || !p.isConnected) return;
    p.textContent = `Boards of other hubs are granted on those hubs: ${names.join(", ")}.`;
    p.hidden = false;
  }

  // saveBoards saves the grants of user name as the Boards table rows show
  // them, and throws when the server refuses.
  async function saveBoards(name, rows) {
    const grants = [];
    for (const r of rows.children) {
      const g = r.read();
      if (!g.level) continue;
      const out = { target: r.dataset.target, level: g.level };
      if (g.consoles.length) out.consoles = g.consoles;
      grants.push(out);
    }
    // The revision loaded makes the server refuse the save if a device
    // changed these grants meanwhile; the error says to reopen.
    const saved = await api("PUT", `/api/v1/admin/users/${encodeURIComponent(name)}/grants`, { grants, revision: state.userGrantsRevision });
    state.userGrants = saved.grants || [];
    state.userGrantsRevision = saved.revision;
  }

  // showToken shows a user's token on their page, to copy and hand to its
  // owner.
  function showToken(u, token, why) {
    $("users-token-text").textContent = `${why} Copy it now and give it to ${u.kind === "agent" ? "whoever sets up the agent" : u.name}:`;
    $("users-token-value").textContent = token;
    $("users-token").hidden = false;
  }

  // hideToken hides the token box and takes the token out of the page, so
  // that it is not left behind in a hidden element.
  function hideToken() {
    $("users-token").hidden = true;
    $("users-token-text").textContent = "";
    $("users-token-value").textContent = "";
  }

  async function newToken(name) {
    $("user-error").hidden = true;
    if (!name || !confirm(`Make a new token for ${name}? Wherever the old one is used, it stops working.`)) return;
    const btn = $("user-token-new");
    btn.disabled = true;
    try {
      const out = await api("POST", `/api/v1/admin/users/${encodeURIComponent(name)}/token`);
      state.users = state.users.map((u) => (u.name === name ? out : u));
      showToken(out, out.token, `New token for ${name}.`);
      toast(`New token for ${name} made`);
    } catch (err) {
      formError("user-error", err.message);
    } finally {
      btn.disabled = false;
    }
  }

  async function deleteUser(name) {
    $("user-delete-error").hidden = true;
    if (!name || !confirm(`Delete ${name}? Their grants go too, and any control they hold is released.`)) return;
    try {
      await api("DELETE", `/api/v1/admin/users/${encodeURIComponent(name)}`);
    } catch (err) {
      return formError("user-delete-error", err.message);
    }
    toast(`Deleted ${name}`);
    state.dirty = false;
    state.editor = null;
    go("/users", true);
  }

  // syncUserKind leaves out what agents cannot have: administration and
  // a password.
  function syncUserKind() {
    const agent = $("u-kind").value === "agent";
    $("u-admin").disabled = agent;
    if (agent) $("u-admin").checked = false;
    $("u-human").hidden = agent;
  }

  // onSaveUser saves the profile and the Boards table, each when it was
  // changed, then loads the user's page again as saved. A new user's page
  // then shows the new token. When the profile is saved but the Boards
  // table is refused (someone changed the user's grants meanwhile), the
  // page stays, with the profile shown as saved and only the Boards table
  // left unsaved.
  async function onSaveUser(e) {
    e.preventDefault();
    const editing = state.editingUser;
    const agent = $("u-kind").value === "agent";
    const body = {
      admin: !agent && $("u-admin").checked,
      ble: $("u-ble").checked,
      ssh_keys: $("u-ssh-keys").value.split("\n").map((l) => l.trim()).filter(Boolean),
    };
    if (!agent) {
      if ($("u-password-clear").checked) body.password = "";
      else if ($("u-password").value) body.password = $("u-password").value;
    }
    if (!editing) {
      body.name = $("u-name").value.trim();
      body.kind = $("u-kind").value;
      if (!body.name) return formError("user-error", "Enter a name.");
    }
    const btn = $("user-save");
    btn.disabled = true;
    $("user-error").hidden = true;
    let saved = null; // the profile as saved by this click
    try {
      if (!editing || state.profileDirty) {
        saved = editing
          ? await api("PATCH", `/api/v1/admin/users/${encodeURIComponent(editing)}`, body)
          : await api("POST", "/api/v1/admin/users", body);
        state.profileDirty = false;
        showPasswordState(saved);
      }
      const name = saved ? saved.name : editing;
      if (editing && state.boardsDirty) await saveBoards(editing, $("user-boards").querySelector("tbody"));
      if (editing) toast(`Saved ${name}`);
      else state.freshToken = { name, token: saved.token, why: `Added ${name}. This is ${agent ? "its" : "their"} token.` };
      state.dirty = false;
      state.editor = null;
      go(`/users/${encodeURIComponent(name)}`, true);
    } catch (err) {
      if (!saved) return formError("user-error", err.message);
      // The profile is saved; what is left unsaved is the Boards table.
      state.users = state.users.map((x) => (x.name === saved.name ? saved : x));
      state.dirty = state.boardsDirty;
      formError("user-error", `Profile saved; Boards not saved: ${err.message}`);
    } finally {
      btn.disabled = false;
    }
  }

  // ---- connect & settings ---------------------------------------------------

  // NEW_AGENT is the agent select's entry for creating one. User names
  // never start with "_", so it is never an agent's.
  const NEW_AGENT = "_new";

  // openConnect fills the Connect page: the addresses, the agents and how
  // to set each up.
  async function openConnect() {
    let st, users;
    try {
      [st, users] = await Promise.all([api("GET", "/api/v1/admin/settings"), api("GET", "/api/v1/admin/users")]);
    } catch (err) {
      return toast(err.message, "error");
    }
    if (state.page !== "connect") return;
    state.settings = st;
    state.agents = (users || []).filter((u) => u.kind === "agent");
    const sel = $("connect-address");
    sel.replaceChildren();
    for (const a of st.addresses) sel.appendChild(new Option(a.interface ? `${a.base}  (${a.interface})` : a.base, a.base));
    $("connect-local-only").hidden = !st.local_only;
    $("connect-address-field").hidden = st.addresses.length < 2;
    // The agent picked stays picked when the page is shown again.
    fillAgents($("connect-agent").value || state.agents[0]?.name || NEW_AGENT);
    renderConnect();
  }

  // fillAgents lists the agent users, then "New agent…", and picks one.
  function fillAgents(pick) {
    const sel = $("connect-agent");
    sel.replaceChildren(...state.agents.map((u) => new Option(u.name, u.name)), new Option("New agent…", NEW_AGENT));
    sel.value = state.agents.some((u) => u.name === pick) ? pick : NEW_AGENT;
  }

  function renderConnect() {
    const st = state.settings;
    const a = st.addresses.find((x) => x.base === $("connect-address").value) || st.addresses[0] || {
      base: location.origin,
      mcp_url: location.origin + "/mcp",
    };
    const agent = state.agents.find((u) => u.name === $("connect-agent").value);
    $("agent-setup").hidden = !agent;
    $("new-agent").hidden = !!agent;
    if (agent) {
      $("mcp-command").textContent =
        `claude mcp add --transport http benchhub ${a.mcp_url} --header "Authorization: Bearer ${agent.token}"`;
      $("mcp-json").textContent = JSON.stringify(
        { mcpServers: { benchhub: { type: "http", url: a.mcp_url, headers: { Authorization: "Bearer " + agent.token } } } },
        null,
        2,
      );
    } else {
      hideAgentToken();
      renderBoardChecks();
    }
    $("page-url").textContent = a.base + "/";
    const sshUp = st.ssh && !st.ssh_error;
    $("ssh-block").hidden = !sshUp;
    $("ssh-off").hidden = sshUp;
    $("ssh-off-text").textContent = st.ssh
      ? `The SSH server is not running: ${st.ssh_error}. Choose another port in Settings, on the Network tab.`
      : "SSH is off. To let people use PuTTY or ssh, turn it on in Settings, on the Network tab.";
    if (sshUp) {
      const host = new URL(a.base).hostname;
      const device = (currentTarget() && !currentTarget().hub && state.current) || localTargets()[0]?.name || "DEVICE";
      $("ssh-command").textContent = `ssh -p ${st.ssh_port} ${state.you.name}+${device}@${host}`;
    }
  }

  // hideAgentToken takes the shown agent's token out of the Connect page,
  // so that it is not left behind in a hidden element; renderConnect puts
  // it back.
  function hideAgentToken() {
    $("mcp-command").textContent = "";
    $("mcp-json").textContent = "";
  }

  // renderBoardChecks offers every board to a new agent, the shown one
  // ticked. A ticked board lets the agent operate it.
  function renderBoardChecks() {
    const box = $("new-agent-boards");
    const ticked = new Set([...box.querySelectorAll("input:checked")].map((cb) => cb.value));
    if (!box.children.length && state.current) ticked.add(state.current);
    box.replaceChildren();
    // Only this hub's boards: a board of another hub is granted there.
    const boards = localTargets();
    if (!boards.length) box.appendChild(el("span", "none", "No devices yet. Add a device first, or give access later."));
    for (const t of boards) {
      const row = el("label", "check");
      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.value = t.name;
      cb.checked = ticked.has(t.name);
      row.append(cb, el("span", "", t.name));
      box.appendChild(row);
    }
    $("new-agent-error").hidden = true;
  }

  // createAgent makes an agent user and lets it operate the ticked boards.
  async function createAgent() {
    const name = $("new-agent-name").value.trim();
    if (!name) return formError("new-agent-error", "Enter a name for the agent.");
    const boards = [...$("new-agent-boards").querySelectorAll("input:checked")].map((cb) => cb.value);
    const btn = $("new-agent-create");
    btn.disabled = true;
    try {
      let agent;
      try {
        agent = await api("POST", "/api/v1/admin/users", { name, kind: "agent" });
      } catch (err) {
        return formError("new-agent-error", err.message);
      }
      state.agents.push(agent);
      try {
        if (boards.length) {
          // A new agent may already have grants, made for its name on another bench.
          const path = `/api/v1/admin/users/${encodeURIComponent(name)}/grants`;
          const { grants, revision } = await api("GET", path);
          const kept = grants.filter((g) => !boards.includes(g.target));
          await api("PUT", path, { grants: [...kept, ...boards.map((target) => ({ target, level: "operate" }))], revision });
        }
      } catch (err) {
        toast(`Agent "${name}" was created, but its boards were not saved: ${err.message}`, "error");
      }
      $("new-agent-name").value = "";
      $("new-agent-boards").replaceChildren();
      fillAgents(agent.name);
      renderConnect();
      toast(`Agent "${name}" created`);
    } finally {
      btn.disabled = false;
    }
  }

  // rotateAgentToken gives the shown agent a new token; the old one stops
  // working at once.
  async function rotateAgentToken() {
    const name = $("connect-agent").value;
    if (!confirm(`Make a new token for agent "${name}"? Wherever the old one is set up, it stops working.`)) return;
    try {
      const agent = await api("POST", `/api/v1/admin/users/${encodeURIComponent(name)}/token`);
      state.agents = state.agents.map((u) => (u.name === name ? agent : u));
      renderConnect();
      toast(`New token for "${name}" created`);
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // ---- settings ----------------------------------------------------------------
  //
  // The settings are a page with tabs, #/settings/<tab>, and an editor:
  // leaving it with unsaved changes asks first. About & updates shows the
  // version and installs a new release; it has nothing to save.

  const SETTINGS_TABS = ["general", "network", "tools", "mesh", "about"];

  // showSettings shows the settings on the tab parts names (the address's
  // parts), loading them when the page is opened.
  function showSettings(parts) {
    const tab = SETTINGS_TABS.includes(parts[1]) ? parts[1] : "general";
    if (parts[1] !== tab || parts.length > 2) setAddress("/settings/" + tab);
    if (state.editor === "/settings/") {
      // While the settings still load, the form shows the tab when ready.
      if (!$("settings-form").hidden) showSettingsTab(tab);
      else state.settingsTab = tab;
      return;
    }
    state.editor = "/settings/";
    state.dirty = false;
    openSettings(tab);
  }

  // openSettings loads the settings into the form and shows it on tab.
  async function openSettings(tab) {
    const gen = ++editorGen;
    const moot = () => gen !== editorGen || state.editor !== "/settings/";
    state.settingsTab = tab;
    $("settings-form").hidden = true;
    let st, mesh;
    try {
      // Settings → Mesh says why it is empty rather than the page failing.
      [st, mesh] = await Promise.all([
        api("GET", "/api/v1/admin/settings"),
        api("GET", "/api/v1/admin/mesh").catch((err) => ({ error: err.message })),
      ]);
    } catch (err) {
      if (moot()) return;
      toast(err.message, "error");
      return go("/console", true);
    }
    if (moot()) return;
    state.settings = st;
    fillMesh(mesh);
    fillIdle($("s-idle"), st.idle_release);
    fillIdle($("s-agent-idle"), st.agent_idle_release);
    fillHosts(st);
    $("s-port").value = st.port || "";
    $("s-ssh").checked = !!st.ssh;
    $("s-ssh-port").value = st.ssh_port || "";
    $("s-update-check").checked = !!st.update_check;
    syncSSHFields();
    $("s-ssh-error").textContent = st.ssh && st.ssh_error ? `The SSH server is not running: ${st.ssh_error}` : "";
    $("s-ssh-error").hidden = !$("s-ssh-error").textContent;
    renderToolGroups(st.mcp_tools || []);
    $("s-listen").textContent = listenText(st);
    $("s-config").textContent = st.config_path;
    $("settings-error").hidden = true;
    $("settings-form").hidden = false;
    showSettingsTab(state.settingsTab);
  }

  // fillIdle shows an idle time (a Go duration) in a select of minutes,
  // adding an option for a time the select does not offer.
  function fillIdle(sel, duration) {
    const minutes = Math.round(durationSeconds(duration) / 60);
    if (![...sel.options].some((o) => o.value === String(minutes))) sel.appendChild(new Option(`${minutes} minutes`, String(minutes)));
    sel.value = String(minutes);
  }

  // fillHosts offers the addresses benchhub can listen on: every network,
  // this computer only, or one of its LAN addresses.
  function fillHosts(st) {
    const sel = $("s-host");
    sel.replaceChildren(new Option("Every network (0.0.0.0)", "0.0.0.0"), new Option("This computer only (127.0.0.1)", "127.0.0.1"));
    for (const a of st.lan_addresses || []) sel.appendChild(new Option(`${a.ip} only${a.interface ? ` (${a.interface})` : ""}`, a.ip));
    if (st.host && ![...sel.options].some((o) => o.value === st.host)) sel.appendChild(new Option(st.host, st.host));
    sel.value = st.host || "0.0.0.0";
  }

  function hostLabel(host) {
    return [...$("s-host").options].find((o) => o.value === host)?.text || host;
  }

  // listenText says where benchhub listens; on one LAN address, also on
  // 127.0.0.1 for this computer's browser.
  function listenText(st) {
    const h = st.host || "";
    const local = !h || h === "0.0.0.0" || h === "::" || h === "localhost" || h.startsWith("127.") || h === "::1";
    return local ? st.listen : `${st.listen} and 127.0.0.1:${st.port}`;
  }

  // showSettingsTab shows one tab of the settings, as SETTINGS_TABS name
  // them, and puts it in the address in place of the one before.
  function showSettingsTab(name) {
    state.settingsTab = name;
    showTab("s-tabs", "s-panel-", name);
    // About saves nothing: it has buttons of its own.
    $("settings-form").querySelector(".page-foot").hidden = name === "about";
    if (state.editor === "/settings/") setAddress("/settings/" + name);
    if (name === "about") showAbout();
  }

  // settingsError shows a problem on the tab it belongs to, or on the tab
  // that is open when tab is empty.
  function settingsError(tab, msg) {
    if (tab) showSettingsTab(tab);
    formError("settings-error", msg);
  }

  // settingsTabFor names the page a refused save belongs to. Besides tool
  // groups and the idle times, which this form always sends valid, the
  // server refuses only ports it cannot listen on, on the Network page; a
  // configuration file it cannot write belongs to no page.
  function settingsTabFor(msg) {
    if (/tool group/i.test(msg)) return "tools";
    if (/idle/i.test(msg)) return "general";
    if (/saving configuration/i.test(msg)) return "";
    return "network";
  }

  // syncSSHFields shows the SSH fields while SSH is ticked, and on the
  // Network tab a dot: green while SSH is on, red while it is on but its
  // server is not running.
  function syncSSHFields() {
    const on = $("s-ssh").checked;
    $("s-ssh-fields").hidden = !on;
    const dot = $("s-ssh-on");
    const broken = on && !!state.settings?.ssh && !!state.settings?.ssh_error;
    dot.hidden = !on;
    dot.classList.toggle("bad", broken);
    dot.title = broken ? "The SSH server is not running" : "SSH is on";
  }

  const TOOL_GROUPS = {
    line: "Serial line: break, DTR/RTS, baud rate",
    transfer: "Send files to a bootloader over the console",
    serial_flash: "Flash over the serial port (esptool)",
    probe: "Debug probe: reset, halt, memory, registers",
    flash: "Flash through the debug probe: program and erase",
    power: "Power switch (USB relay)",
    ble: "Bluetooth LE: scan and connect to any nearby device, read, write, notifications",
    log: "Session log",
  };
  const BASE_TOOLS = 11;
  const DEFAULT_OFF_WHY = {
    flash: "Off unless you turn it on: what these tools write to a chip is not undone by a reset.",
    ble: "Off unless you turn it on: agents can reach every device in range, not only your boards.",
  };

  // renderToolGroups shows one box per group of MCP tools. A group for
  // hardware the bench lacks can still be ticked: it then appears once such
  // a device is added.
  function renderToolGroups(groups) {
    const box = $("s-tools");
    box.replaceChildren();
    for (const g of groups) {
      const row = el("label", "tool-group" + (g.available ? "" : " unavailable"));
      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.checked = g.on;
      cb.dataset.group = g.name;
      if (g.default_off) cb.dataset.defaultOff = "1";
      cb.onchange = () => countTools(groups);
      row.append(cb, el("span", "", TOOL_GROUPS[g.name] || g.name));
      row.append(el("small", "", g.tools.join(", ")));
      if (g.default_off) row.append(el("small", "why", DEFAULT_OFF_WHY[g.name] || DEFAULT_OFF_WHY.flash));
      if (!g.available) row.append(el("small", "why", `Not offered now: ${g.why}.`));
      box.appendChild(row);
    }
    countTools(groups);
  }

  function toolsOff() {
    return [...$("s-tools").querySelectorAll("input")].filter((cb) => !cb.checked).map((cb) => cb.dataset.group);
  }

  // toolsOn lists the checked groups among those that are off by default.
  function toolsOn() {
    return [...$("s-tools").querySelectorAll("input")].filter((cb) => cb.checked && cb.dataset.defaultOff).map((cb) => cb.dataset.group);
  }

  function countTools(groups) {
    const off = toolsOff();
    const n = groups.filter((g) => g.available && !off.includes(g.name)).reduce((sum, g) => sum + g.tools.length, BASE_TOOLS);
    const all = groups.reduce((sum, g) => sum + g.tools.length, BASE_TOOLS);
    $("s-tools-count").textContent = `Agents are offered ${n} of ${all} tools. An agent that is already connected sees a change when it reconnects.`;
    $("s-tools-badge").textContent = `${n}/${all}`;
    $("s-tools-badge").title = `Agents are offered ${n} of ${all} tools`;
  }

  async function onSaveSettings(e) {
    e.preventDefault();
    const meshChange = meshToSave();
    if (meshChange === null) return;
    const before = state.settings || {};
    const port = Number($("s-port").value);
    const sshPort = Number($("s-ssh-port").value);
    const ssh = $("s-ssh").checked;
    if (!Number.isInteger(port) || port < 1 || port > 65535) return settingsError("network", "Enter a web page port from 1 to 65535.");
    if (ssh && (!Number.isInteger(sshPort) || sshPort < 1 || sshPort > 65535)) return settingsError("network", "Enter an SSH port from 1 to 65535.");
    if (ssh && sshPort === port) return settingsError("network", "The SSH port must differ from the web page port.");
    const moving = before.port && port !== before.port;
    if (moving && !confirm(`Move the web page to port ${port}?\n\nAI agents and people set up with port ${before.port} stop working. Set them up again from the Connect tab.`)) return;
    const host = $("s-host").value;
    const rehost = before.host && host !== before.host;
    if (rehost && host !== "0.0.0.0" && !confirm(`Listen on ${hostLabel(host)}?\n\nAI agents and people who reach benchhub on another address lose their connection.${host === "127.0.0.1" ? " Other computers cannot reach it any more." : ""}`)) return;
    const body = {
      idle_release: $("s-idle").value,
      agent_idle_release: $("s-agent-idle").value,
      host,
      port,
      ssh,
      mcp_tools_off: toolsOff(),
      mcp_tools_on: toolsOn(),
      update_check: $("s-update-check").checked,
    };
    if (ssh) body.ssh_port = sshPort;
    let st;
    try {
      st = await api("PATCH", "/api/v1/admin/settings", body);
    } catch (err) {
      return settingsError(settingsTabFor(err.message), err.message);
    }
    state.settings = st;
    state.dirty = false;
    syncSSHFields();
    if (Object.keys(meshChange).length) {
      try {
        const m = await api("PUT", "/api/v1/admin/mesh", meshChange);
        state.hub = m.name;
        fillMesh(m);
        if (m.notice) toast(m.notice);
      } catch (err) {
        state.dirty = true;
        return settingsError("mesh", err.message);
      }
    }
    if (moving) {
      // The old port closes; continue on the new one.
      location.replace(`${location.protocol}//${location.hostname}:${st.port}/${location.hash}`);
      return;
    }
    if (st.ssh && st.ssh_error) return settingsError("network", `Saved, but the SSH server is not running: ${st.ssh_error}`);
    $("settings-error").hidden = true;
    $("s-ssh-error").hidden = true;
    toast("Settings saved");
    if (state.view === "ble") loadBLEAgents();
  }

  // ---- Settings → Mesh ----------------------------------------------------------
  //
  // This hub's name, discovery switch and holder grace are settings like the
  // others, saved by Save. A request to link and each linked hub have
  // buttons of their own. Hubs are told apart by their ID, the hash of
  // their key; a name is only what the hub calls itself.

  // HUB_NAME is what a hub may be called.
  const HUB_NAME = /^[a-z0-9][a-z0-9-]{0,31}$/;

  // LINK_STATES words a link's state, with the chip's class. A pending link
  // is not a failure: the other hub has not answered yet.
  const LINK_STATES = {
    connected: () => ["Connected", "ok"],
    connecting: () => ["Connecting", "wait"],
    pending: (l) => [`Waiting for ${linkName(l)} to accept this hub`, "wait"],
    listening: () => ["Waiting to be dialed", "wait"],
    unreachable: () => ["Unreachable", "bad"],
    refused: () => ["Refused", "bad"],
    off: () => ["Off", ""],
  };

  // MESH_SLOW_POLL is how often the mesh is asked for while the Settings
  // page is not open, so that the tab's dot still shows a request.
  const MESH_SLOW_POLL = 30 * 1000;

  // HUB_ID is a hub ID as a person writes it: 32 hex digits, which may be
  // grouped with dashes or spaces.
  const HUB_ID = /^[0-9a-f]{32}$/;

  // hubIDOf returns the hub ID in s, or "" when s is none.
  function hubIDOf(s) {
    const id = s.replace(/[\s-]/g, "").toLowerCase();
    return HUB_ID.test(id) ? id : "";
  }

  // groupedID writes a hub ID in groups of four digits.
  function groupedID(id) {
    return (id || "").replace(/(.{4})(?=.)/g, "$1-");
  }

  // shortID is the start of a hub ID, to name a hub that has not said its
  // name yet.
  function shortID(id) {
    return (id || "").slice(0, 8);
  }

  // hubLabel names a hub by what it called itself, or by its short ID.
  function hubLabel(name, id) {
    return name || shortID(id);
  }

  // linkName names a link's hub: the name it presented, or the start of
  // its ID before first contact.
  function linkName(l) {
    return hubLabel(l.name, l.id);
  }

  // fillMesh shows m, from GET or PUT /api/v1/admin/mesh, on the Mesh tab,
  // its name, discovery switch and holder grace in the fields; or m.error,
  // when it could not be loaded.
  function fillMesh(m) {
    $("mesh-error").hidden = !m.error;
    $("mesh-error").textContent = m.error ? `The mesh settings could not be loaded: ${m.error}` : "";
    state.mesh = m.error ? null : m;
    $("s-mesh-name").value = m.name || "";
    $("s-mesh-id").textContent = groupedID(m.id);
    $("s-mesh-id").parentElement.hidden = !m.id;
    $("s-mesh-discovery").checked = !!m.discovery;
    const host = state.settings?.host || "";
    const lan = !(host === "127.0.0.1" || host === "::1" || host === "localhost" || host.startsWith("127."));
    $("s-mesh-discovery-note").textContent = lan
      ? "Other hubs on the same network then list this one under Nearby hubs. It only helps to find a hub: nothing links until both sides add each other."
      : "This hub listens on this computer only, so nothing is announced. Choose another address on the Network tab to be found.";
    const grace = m.holder_grace || "2m";
    const sel = $("s-mesh-grace");
    if (![...sel.options].some((o) => o.value === grace)) sel.appendChild(new Option(grace, grace));
    sel.value = grace;
    closeLinkForm();
    if (state.mesh) {
      renderMesh(m);
      loadMeshActivity();
    } else {
      setMeshDot(0);
    }
  }

  // meshToSave returns the change of this hub's name, discovery switch and
  // holder grace to save, {} for none, or null when it is refused or not
  // confirmed.
  function meshToSave() {
    const m = state.mesh;
    if (!m) return {};
    const out = {};
    const name = $("s-mesh-name").value.trim();
    if (name !== m.name) {
      if (!name) {
        settingsError("mesh", "A hub always has a name in the mesh: give it one.");
        return null;
      }
      if (!HUB_NAME.test(name)) {
        settingsError("mesh", "A hub's name has lower-case letters, digits and '-', and starts with a letter or digit.");
        return null;
      }
      if (m.name && (m.links || []).length && !confirm(`Rename this hub from ${m.name} to ${name}?\n\nEvery link closes and comes back by itself; the other hubs learn the new name.`)) return null;
      out.name = name;
    }
    if ($("s-mesh-grace").value !== m.holder_grace) out.holder_grace = $("s-mesh-grace").value;
    if ($("s-mesh-discovery").checked !== !!m.discovery) out.discovery = $("s-mesh-discovery").checked;
    return out;
  }

  // pollMesh asks for the mesh now and then, from the page's poll: every
  // few seconds while the Settings page is open, slowly otherwise, so that
  // a request to link shows as a dot on the Settings tab.
  function pollMesh() {
    const here = state.page === "settings" && !$("settings-form").hidden;
    if (state.meshBusy || (!here && Date.now() - state.meshAt < MESH_SLOW_POLL)) return;
    state.meshBusy = true;
    loadMesh(here && state.settingsTab === "mesh").finally(() => (state.meshBusy = false));
  }

  // loadMesh shows the links', requests' and hubs' state now, leaving the
  // fields as they are, and the activity too when withActivity is set.
  async function loadMesh(withActivity = true) {
    let m;
    try {
      m = await api("GET", "/api/v1/admin/mesh");
    } catch (_) {
      return;
    }
    state.meshAt = Date.now();
    setMeshDot((m.pending || []).length);
    // Until Settings has been opened, only the dot is wanted.
    if (!state.mesh) return;
    state.mesh = m;
    renderMesh(m);
    if (withActivity) loadMeshActivity();
  }

  // setMeshDot shows a dot on the Settings tab, and on its Mesh tab, while n
  // hubs wait for an administrator to add or ignore them.
  function setMeshDot(n) {
    const title = n === 1 ? "A hub asks to link with this one" : `${n} hubs ask to link with this one`;
    for (const id of ["settings-dot", "s-mesh-dot"]) {
      $(id).hidden = !n;
      $(id).title = n ? title : "";
    }
  }

  // renderMesh shows the requests, the links and the hubs reached.
  function renderMesh(m) {
    const links = m.links || [];
    $("mesh-links-table").hidden = !links.length;
    $("mesh-links-none").hidden = links.length > 0;
    showNodes($("mesh-links"), links.map(linkRow));
    const up = links.filter((l) => l.state === "connected").length;
    $("s-mesh-count").textContent = links.length ? `${up}/${links.length}` : "";
    $("s-mesh-count").title = links.length ? `${up} of ${links.length} links connected` : "";
    const pending = m.pending || [];
    setMeshDot(pending.length);
    showNodes($("mesh-requests"), pending.map(requestCard));
    renderMeshHubs(m);
    if ($("mesh-add-dialog").open) renderNearby();
  }

  // requestCard is the card of a hub that asked to link with this one: who
  // it is, where it came from, and Add and Ignore.
  function requestCard(r) {
    const card = el("div", "mesh-request");
    const info = el("div", "info");
    info.append(el("strong", "", `${hubLabel(r.name, r.id)} wants to link with this hub`));
    const meta = el("div", "meta");
    if (r.address) meta.append(el("span", "mono", r.address));
    meta.append(el("span", "mono", `ID ${groupedID(r.id)}`));
    info.append(meta);
    const buttons = el("div", "buttons");
    const button = (text, cls, onclick) => {
      const b = el("button", "btn small" + cls, text);
      b.type = "button";
      b.onclick = onclick;
      return b;
    };
    const copyID = button("Copy ID", "", () => copy(groupedID(r.id), copyID));
    buttons.append(button("Add", " primary", () => openAcceptRequest(r)), button("Ignore", "", () => ignoreRequest(r)), copyID);
    card.append(info, buttons);
    return card;
  }

  // openAcceptRequest asks for the confirmation of adding request r.
  function openAcceptRequest(r) {
    state.meshRequest = r.id;
    state.meshAddHub = null;
    $("mq-title").textContent = `Add ${hubLabel(r.name, r.id)}?`;
    $("mq-id").textContent = groupedID(r.id);
    $("mq-address").hidden = !r.address;
    $("mq-address").textContent = r.address ? `It asked from ${r.address}.` : "";
    $("mq-warn").hidden = true;
    $("mq-next").hidden = true;
    $("mq-users").value = "";
    $("mq-error").hidden = true;
    $("mq-go").disabled = false;
    $("mesh-accept-dialog").showModal();
    $("mq-users").focus();
  }

  // onAcceptRequest adds the hub of the request the dialog shows: a link
  // to it, which comes up within a few seconds.
  async function onAcceptRequest(e) {
    e.preventDefault();
    const users = $("mq-users").value.split(",").map((u) => u.trim()).filter(Boolean);
    if (state.meshAddHub) return addHub(state.meshAddHub, users);
    const id = state.meshRequest;
    if (!id) return;
    const r = ((state.mesh && state.mesh.pending) || []).find((x) => x.id === id);
    $("mq-go").disabled = true;
    try {
      await api("POST", `/api/v1/admin/mesh/pending/${encodeURIComponent(id)}/accept`, { users });
    } catch (err) {
      $("mq-go").disabled = false;
      return formError("mq-error", err.message);
    }
    $("mesh-accept-dialog").close();
    toast(`Added ${r ? hubLabel(r.name, id) : shortID(id)}`);
    loadMesh();
  }

  // ignoreRequest drops a request and refuses the hub from now on; adding
  // it by its ID undoes that.
  async function ignoreRequest(r) {
    try {
      await api("POST", `/api/v1/admin/mesh/pending/${encodeURIComponent(r.id)}/ignore`);
    } catch (err) {
      return toast(err.message, "error");
    }
    toast(`Ignoring ${hubLabel(r.name, r.id)}. To link it later, add it by its ID.`);
    loadMesh();
  }

  // linkRow is a link's row: the hub, where it is dialed, its state with
  // the last error and since when, the users it may speak for, and its
  // buttons.
  function linkRow(l) {
    const tr = el("tr");
    const hub = el("td", "hub-cell");
    hub.title = `ID ${groupedID(l.id)}`;
    hub.append(el("span", "mono", linkName(l)));
    if (l.version) hub.append(el("small", "", l.version));
    tr.append(hub);
    tr.append(el("td", l.address ? "mono" : "no", l.address || "dynamic"));
    const [word, cls] = (LINK_STATES[l.state] || (() => [l.state, ""]))(l);
    const st = el("td", "link-state");
    st.append(el("span", "chip " + cls, word));
    // A zero time is "not yet".
    if (l.since && !l.since.startsWith("0001-")) st.append(el("small", "", ` since ${new Date(l.since).toLocaleString()}`));
    // Only a refusal or a failure is red; waiting is no failure.
    if (l.error) st.append(el("small", l.state === "refused" || l.state === "unreachable" ? "link-error" : "", l.error));
    tr.append(st);
    const users = l.users || [];
    tr.append(el("td", users.length ? "" : "no", users.length ? users.join(", ") : "everyone"));
    const actions = el("td", "actions");
    const button = (text, cls, onclick) => {
      const b = el("button", "btn small" + cls, text);
      b.type = "button";
      b.onclick = onclick;
      return b;
    };
    actions.append(
      button("Edit", "", () => openLinkForm(l)),
      button("Remove", " danger", () => removeLink(l)),
    );
    tr.append(actions);
    return tr;
  }

  // renderMeshHubs lists the hubs reached, names in conflict first with
  // the claims on them, and notes hubs that run another version.
  function renderMeshHubs(m) {
    const hubs = (m.hubs || []).slice().sort((a, b) => (b.conflict ? 1 : 0) - (a.conflict ? 1 : 0));
    if (!hubs.length) {
      showNodes($("mesh-hubs"), [el("div", "mesh-none", m.name ? "No other hub is reached." : "This hub is in no mesh: give it a name, then add a hub.")]);
    } else {
      showNodes($("mesh-hubs"), hubs.map((h) => {
        const row = el("div", "mesh-hub" + (h.conflict ? " conflict" : ""));
        row.append(el("span", "mono hub", h.name), el("span", "mono path", [m.name, ...(h.path || [])].filter(Boolean).join(" → ")));
        const v = el("span", "version" + (h.version && h.version !== state.version ? " differs" : ""), h.version || "");
        if (h.version && h.version !== state.version) v.title = `This hub runs ${state.version}`;
        row.append(v);
        if (h.conflict) {
          const claims = el("div", "claims");
          claims.append(el("span", "chip bad", "Two hubs have this name"));
          for (const c of h.claims || []) claims.append(el("span", "mono", `ID ${groupedID(c.id)} ${c.via ? "via " + c.via : "(this hub)"}`));
          row.append(claims);
        }
        return row;
      }));
    }
    const other = hubs.filter((h) => h.version && h.version !== state.version);
    $("mesh-version-note").hidden = !other.length;
    $("mesh-version-note").textContent = other.length
      ? `${other.map((h) => h.name).join(", ")} ${other.length === 1 ? "runs" : "run"} another version of benchhub than this hub (${state.version}). They work together, but what one of them lacks is refused; update them to one release.`
      : "";
  }

  // loadMeshActivity shows the mesh activity log, newest first.
  async function loadMeshActivity() {
    let evs;
    try {
      evs = (await api("GET", "/api/v1/admin/mesh/activity")) || [];
    } catch (_) {
      return;
    }
    const items = evs.slice(-100).reverse().map((e) => eventItem(e, true));
    showNodes($("mesh-activity"), items.length ? items : [el("li", "empty-line", "Nothing yet.")]);
  }

  // openAddHub opens the dialog that adds a hub: one heard on the local
  // network, or any hub by its ID.
  function openAddHub() {
    $("ma-id").value = "";
    $("ma-address").value = "";
    $("ma-error").hidden = true;
    $("ma-go").disabled = false;
    state.meshAdd = null;
    renderNearby();
    $("mesh-add-dialog").showModal();
    $("ma-id").focus();
  }

  // renderNearby lists the hubs heard on the local network that are not
  // linked yet; Add on one asks for the same confirmation as a request.
  // Anyone on the LAN can announce any name, so a name that another hub,
  // heard or linked, also presents is marked.
  function renderNearby() {
    const m = state.mesh || {};
    const nearby = (m.nearby || []).filter((h) => !h.linked && h.id !== m.id);
    if (!nearby.length) {
      showNodes($("mesh-nearby"), [el("div", "mesh-none", m.discovery
        ? "No other hub was heard on the local network. Add one by its ID below."
        : "Discovery is off, so no nearby hubs are listed. Turn on \"Show this hub to other hubs on the local network\" and save, or add a hub by its ID below.")]);
      return;
    }
    showNodes($("mesh-nearby"), nearby.map((h) => {
      const shared = nameShared(m, h.name, h.id);
      const row = el("div", "mesh-nearby-row" + (shared ? " shared" : ""));
      row.append(el("span", "mono hub", hubLabel(h.name, h.id)), el("span", "mono path", h.address), el("span", "mono id", shortID(h.id)));
      const b = el("button", "btn small primary", "Add");
      b.type = "button";
      b.onclick = () => openConfirmAdd({ id: h.id, name: h.name, heard: h.address, nearby: true, shared });
      row.append(b);
      if (shared) row.append(el("small", "shared-name", `Another hub also calls itself ${h.name}: compare its ID before you add it.`));
      return row;
    }));
  }

  // nameShared tells whether a hub other than id presents name: one heard
  // on the local network, a linked hub, or this hub.
  function nameShared(m, name, id) {
    if (!name) return false;
    const others = [...(m.nearby || []), ...(m.links || []), { id: m.id, name: m.name }];
    return others.some((o) => o.id !== id && o.name === name);
  }

  // onAddHub asks for the confirmation of adding the hub whose ID, and
  // address if any, the dialog holds.
  function onAddHub(e) {
    e.preventDefault();
    const id = hubIDOf($("ma-id").value);
    if (!id) return formError("ma-error", "Enter the other hub's ID: 32 hex digits, as its Settings → Mesh shows it.");
    const m = state.mesh || {};
    if (id === m.id) return formError("ma-error", "That is this hub's own ID.");
    $("ma-error").hidden = true;
    const heard = (m.nearby || []).find((h) => h.id === id);
    openConfirmAdd({
      id, name: heard ? heard.name : "", address: $("ma-address").value.trim(),
      heard: heard ? heard.address : "", nearby: !!heard, shared: heard ? nameShared(m, heard.name, id) : false,
    });
  }

  // openConfirmAdd asks for the confirmation of adding hub h ({id, name,
  // address, heard, nearby, shared}), as for a request: the full ID to
  // compare with that hub's own Settings → Mesh, the users it may speak
  // for here, and the warning. A name or an announcement proves nothing;
  // the ID does.
  function openConfirmAdd(h) {
    state.meshRequest = null;
    state.meshAddHub = h;
    const label = hubLabel(h.name, h.id);
    $("mq-title").textContent = `Add ${label}?`;
    $("mq-id").textContent = groupedID(h.id);
    $("mq-address").hidden = false;
    $("mq-address").textContent = h.address
      ? `This hub dials it at ${h.address}.`
      : h.nearby
        ? `Heard on the local network${h.heard ? ` at ${h.heard}` : ""}. Anyone there can announce any name and ID: only the ID you compare tells who it is.`
        : "No address: this hub waits for it to dial in.";
    $("mq-warn").hidden = !h.shared;
    $("mq-warn").textContent = h.shared ? `Another hub also calls itself ${h.name}. Make sure this ID is the one ${h.name} shows in its own Settings → Mesh.` : "";
    $("mq-next").hidden = false;
    $("mq-next").textContent = addNext(h, label);
    $("mq-users").value = "";
    $("mq-error").hidden = true;
    $("mq-go").disabled = false;
    $("mesh-accept-dialog").showModal();
    $("mq-users").focus();
  }

  // addNext says what happens once hub h, called label, is added: a hub
  // this one can find (an address, or heard nearby) sees a request; for
  // any other, this hub waits to be dialed.
  function addNext(h, label) {
    return h.address || h.nearby
      ? `${label} will see a request to add this hub; the link comes up once it adds this one.`
      : `This hub waits for ${label} to add it; give it an address if it is on another network.`;
  }

  // addHub links to hub h, with the users it may speak for here. A hub
  // heard nearby is added without an address: discovery, and where it
  // last dialed from, find it.
  async function addHub(h, users) {
    if (state.meshAdd) return;
    state.meshAdd = h.id;
    $("mq-go").disabled = true;
    const body = { id: h.id, users };
    if (h.address) body.address = h.address;
    try {
      await api("POST", "/api/v1/admin/mesh/links", body);
    } catch (err) {
      state.meshAdd = null;
      $("mq-go").disabled = false;
      return formError("mq-error", err.message);
    }
    state.meshAdd = null;
    state.meshAddHub = null;
    $("mesh-accept-dialog").close();
    $("mesh-add-dialog").close();
    const label = hubLabel(h.name, h.id);
    toast(`Added ${label}. ${addNext(h, label)}`);
    loadMesh();
  }

  // openLinkForm opens the form that changes link l.
  function openLinkForm(l) {
    state.meshEdit = l.id;
    $("ml-title").textContent = `Link to ${linkName(l)}`;
    $("ml-id").textContent = `ID ${groupedID(l.id)}`;
    $("ml-address").value = l.address || "";
    $("ml-users").value = (l.users || []).join(", ");
    $("ml-off").checked = !!l.off;
    $("ml-error").hidden = true;
    $("mesh-link-form").hidden = false;
    $("ml-address").focus();
  }

  function closeLinkForm() {
    state.meshEdit = null;
    $("mesh-link-form").hidden = true;
  }

  // saveLink saves the link the form changes.
  async function saveLink() {
    const id = state.meshEdit;
    if (!id) return;
    const body = {
      address: $("ml-address").value.trim(),
      users: $("ml-users").value.split(",").map((u) => u.trim()).filter(Boolean),
      off: $("ml-off").checked,
    };
    try {
      await api("PUT", `/api/v1/admin/mesh/links/${encodeURIComponent(id)}`, body);
      toast("Saved the link");
    } catch (err) {
      return formError("ml-error", err.message);
    }
    closeLinkForm();
    loadMesh();
  }

  async function removeLink(l) {
    const name = linkName(l);
    if (!confirm(`Remove the link to ${name}? Its boards, and those of hubs reached only through it, go from the list.`)) return;
    try {
      await api("DELETE", `/api/v1/admin/mesh/links/${encodeURIComponent(l.id)}`);
      toast(`Removed the link to ${name}`);
    } catch (err) {
      return toast(err.message, "error");
    }
    if (state.meshEdit === l.id) closeLinkForm();
    loadMesh();
  }

  // ---- version and updates ---------------------------------------------------

  // loadUpdate fetches what benchhub's last look at GitHub found and shows
  // a dot next to the version when a newer release can be installed.
  async function loadUpdate() {
    try {
      renderUpdate(await api("GET", "/api/v1/admin/update"));
    } catch (_) {
      // An older benchhub without the updater, or one that is restarting.
    }
  }

  // onVersion answers a click on the version in the top bar: administrators
  // go to About & updates, others see the version in a small box.
  function onVersion() {
    if (state.admin) return go("/settings/about");
    const pop = $("version-pop");
    const open = pop.hidden;
    $("vp-version").textContent = state.version || "";
    pop.hidden = !open;
    $("open-about").setAttribute("aria-expanded", String(open));
  }
  document.addEventListener("pointerdown", (e) => {
    if (!$("version-pop").hidden && !$("open-about").parentElement.contains(e.target)) onVersion();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !$("version-pop").hidden) onVersion();
  });

  // showAbout fills About & updates with this version and what benchhub's
  // last look for a new release found.
  function showAbout() {
    $("ab-version").textContent = state.version || "";
    $("ab-error").hidden = true;
    loadUpdate();
  }

  async function checkUpdate() {
    const b = $("ab-check");
    b.disabled = true;
    b.textContent = "Checking…";
    $("ab-error").hidden = true;
    try {
      renderUpdate(await api("POST", "/api/v1/admin/update/check"));
    } catch (err) {
      formError("ab-error", err.message);
    } finally {
      b.disabled = false;
      b.textContent = "Check for updates";
    }
  }

  async function installUpdate() {
    const u = state.update;
    if (!u || !u.can_install) return;
    const ok = confirm(
      `Update benchhub to ${u.latest}?\n\n` +
        "benchhub restarts: consoles and agents lose their connection for a few seconds. " +
        "Devices that are connected now are connected again, and this page reloads by itself.",
    );
    if (!ok) return;
    const b = $("ab-install");
    b.disabled = true;
    b.textContent = "Downloading…";
    $("ab-error").hidden = true;
    try {
      renderUpdate(await api("POST", "/api/v1/admin/update/install"));
    } catch (err) {
      formError("ab-error", err.message);
      b.disabled = false;
      renderUpdate(state.update);
      return;
    }
    // The page reloads once the new version answers, which waits for an
    // editor with unsaved changes.
    toast(`Updating to ${u.latest}. The page reloads when benchhub is back.`);
  }

  // renderUpdate shows an update status on About & updates, and the dots on
  // the version and on the tab.
  function renderUpdate(u) {
    state.update = u;
    $("update-dot").hidden = !u.can_install;
    $("s-update-on").hidden = !u.can_install;
    $("ab-latest").textContent = u.latest || "–";
    $("ab-checked").textContent = u.checked ? new Date(u.checked).toLocaleString() : "Not yet";
    const msg = $("ab-message");
    msg.replaceChildren();
    const link = (text) => {
      const a = el("a", "", text);
      a.href = u.release_url;
      a.target = "_blank";
      a.rel = "noopener";
      return a;
    };
    if (u.installing) {
      msg.append(`Installing ${u.latest}. benchhub restarts in a moment.`);
    } else if (u.error) {
      msg.append(`Could not reach GitHub: ${u.error}`);
    } else if (u.newer && u.can_install) {
      msg.append(`benchhub ${u.latest} is available. `, link("What's new"));
    } else if (u.newer || u.why_not) {
      const why = u.why_not || "This benchhub cannot install it";
      msg.append(`${why.charAt(0).toUpperCase()}${why.slice(1)}. `);
      if (u.release_url) msg.append(link(`Release ${u.latest}`));
    } else if (u.latest) {
      msg.append("This is the latest release.");
    } else {
      msg.append(u.daily ? "benchhub looks for a new release once a day." : "Click Check for updates to look for a new release.");
    }
    const b = $("ab-install");
    b.hidden = !u.can_install;
    b.disabled = false;
    b.textContent = `Update to ${u.latest}`;
  }

  function durationSeconds(s) {
    let total = 0;
    for (const [, n, unit] of String(s).matchAll(/([\d.]+)(h|ms|m|s)/g)) {
      total += Number(n) * { h: 3600, m: 60, s: 1, ms: 0.001 }[unit];
    }
    return total;
  }

  // ---- console panes --------------------------------------------------------
  //
  // The console page shows one to four panes, each the terminal of one
  // console of the current device with a WebSocket stream of its own. The
  // focused pane is the one typing, the Keys menu, Send file and dropped
  // files act on. Every stream also carries the board's timeline and
  // control changes. Any live pane feeds the Activity timeline, so that it
  // goes on while another pane's stream is down, and an event already shown
  // (by its seq) is left out: each stream sends a board's events in order,
  // and a new stream first replays the recent ones.

  // LAYOUTS are the ways to arrange the panes, in the layout menu's order.
  const LAYOUTS = [
    { id: "1", panes: 1, label: "One console" },
    { id: "2-side", panes: 2, label: "Two side by side" },
    { id: "2-stack", panes: 2, label: "Two stacked" },
    { id: "3", panes: 3, label: "Three: one left, two right" },
    { id: "4", panes: 4, label: "Four in a grid" },
  ];

  function layoutOf(id) {
    return LAYOUTS.find((l) => l.id === id) || LAYOUTS[0];
  }

  // layoutsFor lists the layouts offered for device t: none with more panes
  // than consoles the user may watch.
  function layoutsFor(t) {
    const n = t ? t.consoles.filter(mayWatch).length : 0;
    return LAYOUTS.filter((l) => l.panes <= Math.max(1, n));
  }

  // layoutIcon draws a small picture of layout id: a box per pane.
  function layoutIcon(id) {
    const icon = el("span", "lay-icon");
    icon.dataset.layout = id;
    for (let i = 0; i < layoutOf(id).panes; i++) icon.appendChild(el("i", ""));
    return icon;
  }

  // panesKey is where this browser remembers the layout and the panes'
  // consoles of device name.
  function panesKey(name) {
    return "benchhub.panes." + name;
  }

  function savePanes() {
    if (!state.current) return;
    const consoles = state.paneConsoles.slice(0, layoutOf(state.layout).panes);
    state.panes.forEach((p, i) => (consoles[i] = p.console));
    remember(panesKey(state.current), JSON.stringify({ layout: state.layout, consoles }));
  }

  // openPanes shows the current device in the layout remembered for it.
  // A remembered console that is gone, or that the user may no longer
  // watch, is left out, and so is a layout with more panes than consoles
  // the user may watch.
  function openPanes() {
    closePanes();
    const t = currentTarget();
    if (!t) return;
    let saved = null;
    try {
      saved = JSON.parse(recall(panesKey(t.name)));
    } catch (_) {}
    if (!saved || typeof saved !== "object") saved = {};
    const offered = layoutsFor(t);
    let layout = offered.find((l) => l.id === saved.layout);
    if (!layout) {
      const n = Math.min(layoutOf(saved.layout).panes, offered[offered.length - 1].panes);
      layout = offered.find((l) => l.panes === n);
    }
    state.layout = layout.id;
    state.paneConsoles = Array.isArray(saved.consoles) ? saved.consoles.filter((c) => typeof c === "string") : [];
    state.focus = 0;
    clearTimeline();
    applyLayout();
  }

  // applyLayout makes the panes the layout has, keeping those there are:
  // their streams stay open. A new pane shows the console wanted in it, or
  // else the first one the user may watch that no other pane shows. Below
  // 760 px only the first pane is shown.
  function applyLayout() {
    const t = currentTarget();
    if (!t) return;
    const n = narrow.matches ? 1 : layoutOf(state.layout).panes;
    panesBox.dataset.layout = n === 1 ? "1" : state.layout;
    while (state.panes.length > n) state.panes.pop().close();
    const added = [];
    while (state.panes.length < n) {
      const p = makePane();
      const c = freeConsole(t, p, state.paneConsoles[state.panes.length - 1]);
      p.console = c ? c.name : null;
      added.push(p);
    }
    if (state.focus >= n) state.focus = 0;
    renderHeader();
    // The terminals take their size before the history arrives.
    for (const p of state.panes) p.fitNow();
    for (const p of added) p.connect();
  }

  // setLayout switches the current device to layout id.
  function setLayout(id) {
    state.paneConsoles = state.panes.map((p) => p.console);
    state.layout = id;
    applyLayout();
    savePanes();
    focusTerm();
  }

  // freeConsole is the console of t that pane p should show: the one called
  // name, if the user may watch it and no other pane shows it, or else the
  // first such console.
  function freeConsole(t, p, name) {
    const shown = new Set(state.panes.filter((x) => x !== p).map((x) => x.console));
    const free = (c) => mayWatch(c) && !shown.has(c.name);
    return t.consoles.find((c) => c.name === name && free(c)) || t.consoles.find(free) || null;
  }

  // showInPane switches pane p to the console called name.
  function showInPane(p, name) {
    p.console = name;
    state.paneConsoles[state.panes.indexOf(p)] = name;
    savePanes();
    renderHeader();
    p.connect();
    p.term.focus();
  }

  // closePanes ends every pane's stream and removes the panes.
  function closePanes() {
    for (const p of state.panes.splice(0)) p.close();
    state.focus = 0;
  }

  function focusedPane() {
    return state.panes[state.focus] || state.panes[0] || null;
  }

  function focusTerm() {
    focusedPane()?.term.focus();
  }

  // focusPane makes p the pane that typing and the Keys menu act on.
  function focusPane(p) {
    const i = state.panes.indexOf(p);
    if (i < 0 || i === state.focus) return;
    state.focus = i;
    // The banner showed the other pane's refusal; the header its console.
    renderHeader();
  }

  // renderPanes updates each pane's header: with several panes, a console
  // picker (a console another pane shows cannot be picked) and the port's
  // state, and an outline on the focused one.
  function renderPanes(t) {
    const several = state.panes.length > 1;
    state.panes.forEach((p, i) => {
      p.head.hidden = !several;
      p.el.classList.toggle("focused", several && i === state.focus);
      p.el.setAttribute("aria-label", p.console ? `Console ${p.console}` : "Console");
      if (!several) return;
      const shown = new Set(state.panes.filter((x) => x !== p).map((x) => x.console));
      // Rebuilt only when it changes: a rebuild would close an open list.
      const key = JSON.stringify([p.console, t.consoles.map((c) => [c.name, mayWatch(c), shown.has(c.name)])]);
      if (p.pickKey !== key) {
        p.pickKey = key;
        p.pick.replaceChildren(...t.consoles.map((c) => {
          const o = el("option", "", c.name);
          o.value = c.name;
          o.disabled = !mayWatch(c) || shown.has(c.name);
          o.title = !mayWatch(c) ? NOT_WATCHABLE : shown.has(c.name) ? "Shown in another pane" : connectionText(c, true);
          o.selected = c.name === p.console;
          return o;
        }));
      }
      const c = t.consoles.find((x) => x.name === p.console);
      p.pick.title = c ? connectionText(c, true) : "";
      p.port.hidden = !c || !t.connected;
      if (c) p.setPort(c);
      paneControl(p);
    });
  }

  // paneControl shows in pane p's header who holds its console.
  function paneControl(p) {
    const name = p.console;
    const h = name ? consoleHolder(name) : null;
    p.ctl.hidden = !name;
    p.ctl.className = "pill pane-control" + (h ? " " + consoleControl(name).state : "");
    p.ctl.textContent = holderLabel(h);
    p.ctl.title = !h ? `Nobody has control of ${name}. Typing here takes it.`
      : isMe(h) ? `You have control of ${name}` : `${who(h)} has control of ${name}`;
  }

  // makePane adds a pane to the console page: a terminal with its own
  // stream, which connect() opens for the console p.console.
  function makePane() {
    const p = {
      el: el("section", "pane"),
      head: el("div", "pane-head"),
      pick: el("select", "pane-pick"),
      port: el("span", "pill"),
      ctl: el("span", "pill pane-control"), // who holds the pane's console
      body: el("div", "pane-body"),
      box: el("div", "pane-term"),
      term: null,
      fit: null,
      console: null, // the console shown; null = the first one free
      ws: null,
      live: false, // the stream said hello and is open
      connecting: false,
      closing: false,
      closed: false,
      retry: 0,
      gen: 0,
      replaying: true,
      lastError: "", // the stream's last refusal, shown if it then closes
      pickKey: "",
    };
    p.pick.setAttribute("aria-label", "Console in this pane");
    // Console names and what the board prints are never translated.
    for (const n of [p.pick, p.body]) n.setAttribute("data-i18n-skip", "");
    p.head.append(p.pick, p.port, p.ctl);
    p.body.appendChild(p.box);
    p.el.append(p.head, p.body);
    // Before the overlays, so that the panes are the grid's first cells.
    panesBox.insertBefore(p.el, $("focus-hint"));
    state.panes.push(p);

    const term = (p.term = new Terminal({
      cursorBlink: true,
      scrollback: 10000,
      fontFamily: 'ui-monospace, "Cascadia Mono", "SF Mono", Consolas, "DejaVu Sans Mono", monospace',
      fontSize: 13,
      // The terminal stays dark in both page themes: serial output's colours
      // are made for a dark background. Keep in step with --term-bg in app.css.
      theme: { background: "#18181c", foreground: "#e7e7ec", cursor: "#a5b4fc", cursorAccent: "#18181c", selectionBackground: "#3a3b5e" },
    }));
    p.fit = new FitAddon.FitAddon();
    term.loadAddon(p.fit);
    term.open(p.box);

    term.onData((data) => {
      if (!p.ws || p.ws.readyState !== WebSocket.OPEN) return;
      if (REPORT.test(data)) {
        if (!p.replaying && holdsConsole(p.console)) p.send({ type: "input", data });
        return;
      }
      if (readOnly(currentTarget())) {
        showBanner("You may only watch this device.");
        return;
      }
      // Typing takes this pane's console when it is free (the server does
      // that); keys for a console someone else holds are not sent.
      if (refusedKeys(p.console)) return;
      p.send({ type: "input", data });
    });
    term.attachCustomKeyEventHandler((e) => {
      if (e.key === "Control") ctrlAtTerm = e.type === "keydown";
      if (e.key === "Backspace" && e.ctrlKey && !e.altKey && !e.metaKey && !e.shiftKey) {
        if (e.type === "keydown") typeKey("\x17");
        e.preventDefault();
        return false;
      }
      return true;
    });
    term.textarea.addEventListener("blur", () => (ctrlAtTerm = false));
    term.textarea.addEventListener("focus", () => {
      typingAtTerm = true;
      $("focus-hint").hidden = true;
      focusPane(p);
    });
    p.el.addEventListener("pointerdown", () => focusPane(p));
    p.pick.onchange = () => {
      // Only a console no other pane shows: two streams of one console in
      // one page would only confuse.
      const t = currentTarget();
      const c = t && freeConsole(t, p, p.pick.value);
      if (!c || c.name !== p.pick.value) {
        p.pick.value = p.console;
        return;
      }
      showInPane(p, c.name);
    };

    // Each pane fits its terminal to its own size, which changes with the
    // window, the layout, the banner and the side panels.
    p.fitNow = () => {
      // A hidden pane has no size; fitting it would squeeze the terminal.
      if (!p.body.clientWidth || !p.body.clientHeight) return;
      try {
        p.fit.fit();
      } catch (_) {}
    };
    const resized = new ResizeObserver(() => requestAnimationFrame(p.fitNow));
    resized.observe(p.body);

    // connect opens the stream of the pane's console. Every call supersedes
    // earlier ones: a generation number makes sure only the latest socket
    // ever reaches the terminal, even when calls overlap.
    p.connect = async () => {
      p.disconnect();
      const gen = p.gen;
      const t = currentTarget();
      if (!t || p.closed) return;
      if (!t.consoles.length) {
        term.reset();
        term.write("\x1b[2mThis device has no console. Use the probe controls above.\x1b[0m\r\n");
        loadEvents(t.name);
        return;
      }
      // The stream stays on its console: should the user lose it, the pane
      // says so instead of quietly showing another one.
      const con = t.consoles.find((c) => c.name === p.console) || freeConsole(t, p);
      if (!mayWatch(con)) {
        // Opening it would be refused; asking again and again would not help.
        term.reset();
        term.write(`\x1b[2m${con ? NOT_WATCHABLE : "You may not watch any console of this device"}.\x1b[0m\r\n`);
        return;
      }
      p.closing = false;
      p.connecting = true;
      const target = t.name;
      const consoleName = (p.console = con.name);
      let ticket;
      try {
        ticket = (await api("POST", "/api/v1/ws-ticket")).ticket;
      } catch (_) {
        p.connecting = false;
        if (gen === p.gen) p.scheduleReconnect();
        return;
      }
      p.connecting = false;
      if (gen !== p.gen || target !== state.current) return;
      const proto = location.protocol === "https:" ? "wss:" : "ws:";
      const ws = new WebSocket(`${proto}//${location.host}/ws/targets/${encodeURIComponent(target)}/consoles/${encodeURIComponent(consoleName)}?ticket=${ticket}`);
      ws.binaryType = "arraybuffer";
      p.ws = ws;
      p.replaying = true;
      term.reset();
      ws.onopen = () => (p.retry = 0);
      ws.onmessage = (ev) => {
        if (p.ws !== ws) return;
        if (ev.data instanceof ArrayBuffer) term.write(new Uint8Array(ev.data));
        else p.handle(JSON.parse(ev.data));
      };
      ws.onclose = (ev) => {
        if (p.ws !== ws) return;
        p.ws = null;
        p.live = false;
        if (p.closing) return;
        if (ev.code === 1008 && ev.reason === "forbidden") {
          // The user may no longer watch this console. That is final:
          // trying again would be refused the same way.
          if (p === focusedPane()) hideBanner();
          term.write(`\r\n\x1b[33m${p.lastError || NOT_WATCHABLE}\x1b[0m\r\n`);
          p.lastError = "";
          refreshTargets();
          return;
        }
        // The link to the board's hub went down (the edge says "link to
        // <hub> lost"): the pane says so until a stream is back.
        if (ev.reason && ev.reason.startsWith("link to ")) {
          const board = state.targets.find((x) => x.name === target);
          if (board) {
            state.linkDown = { name: target, hub: ev.reason.slice("link to ".length).replace(/ lost$/, ""), board };
            if (target === state.current) showBanner(linkDownText());
          }
        }
        // A stream refused before it opened says nothing about why. The
        // device list, asked again first, tells the next attempt whether the
        // console may still be watched.
        refreshTargets().then(p.scheduleReconnect); // also notices at once when benchhub itself is gone
      };
    };

    p.disconnect = () => {
      p.gen++;
      p.closing = true;
      p.live = false;
      const ws = p.ws;
      p.ws = null;
      if (ws) ws.close();
    };

    // scheduleReconnect tries again later, waiting longer each time. While
    // another page is shown the pane waits instead: showing the console
    // page opens its stream again.
    p.scheduleReconnect = () => {
      const gen = p.gen;
      const delay = Math.min(10000, 500 * 2 ** p.retry++);
      setTimeout(() => {
        if (gen === p.gen && !p.ws && !p.closed && state.current && state.page === "console") p.connect();
      }, delay);
    };

    p.send = (msg) => {
      if (p.ws && p.ws.readyState === WebSocket.OPEN) p.ws.send(JSON.stringify(msg));
    };

    p.handle = (m) => {
      switch (m.type) {
        case "hello":
          // A refusal remembered from an earlier stream is not this one's.
          p.lastError = "";
          state.you = m.you;
          if (state.linkDown && state.linkDown.name === state.current) state.linkDown = null;
          // With no other stream open the timeline may have missed events
          // (or benchhub restarted and counts them afresh): this stream's
          // replay fills it again.
          if (!state.panes.some((x) => x !== p && x.live)) clearTimeline();
          p.live = true;
          setControl(m.control);
          p.setPort(m.status);
          break;
        case "live":
          term.write("", () => (p.replaying = false));
          break;
        case "status":
          p.setPort(m.status);
          break;
        case "event":
          // Another pane's stream brought it already.
          if (!timelineEvent(m.event)) break;
          if (m.control) setControl(m.control);
          if (m.event.kind === "connection") refreshTargets();
          break;
        case "error":
          if (m.control) setControl(m.control);
          // Keys refused because someone holds this console: a manager
          // keeps the Take control button.
          if (p === focusedPane()) showBanner(m.error, m.code === "held" && managesConsole(p.console));
          // When the stream closes right after it, onclose says why in the
          // terminal.
          p.lastError = m.code === "forbidden" ? m.error : "";
          break;
        case "lost": {
          const where = state.panes.length > 1 ? `${p.console}: ` : "";
          addEvent({ time: new Date().toISOString(), kind: "lost", detail: `${where}${m.lost} bytes were overwritten before they could be shown` });
          break;
        }
        case "reload":
          reloadPanes();
          break;
      }
    };

    // setPort shows the state of the pane's port in its header, and in the
    // device bar while the pane has the focus.
    p.setPort = (st) => {
      if (!st || currentTarget()?.connected === false) return;
      const l = portLabel(st);
      p.port.className = "pill " + l.cls;
      p.port.textContent = l.text;
      p.port.title = l.title;
      if (p === focusedPane()) setPort(st);
    };

    p.close = () => {
      p.closed = true;
      p.disconnect();
      resized.disconnect();
      term.dispose();
      p.el.remove();
    };
    return p;
  }

  // reloadPanes opens the panes afresh after the device was changed or
  // removed: its consoles may have changed.
  function reloadPanes() {
    const name = state.current;
    for (const p of state.panes) p.disconnect();
    refreshTargets().then(() => {
      // A device that is gone was replaced by another one already.
      if (state.current && state.current === name) openPanes();
    });
  }

  // loadEvents shows a device's timeline from the REST API; devices without
  // a console have no stream to deliver events.
  async function loadEvents(name) {
    let events = [];
    try {
      events = await api("GET", `/api/v1/targets/${encodeURIComponent(name)}/events`);
    } catch (_) {
      return;
    }
    if (name !== state.current) return;
    clearTimeline();
    for (const e of events || []) timelineEvent(e);
  }

  // clearTimeline empties the Activity timeline for events to come.
  function clearTimeline() {
    $("timeline").replaceChildren();
    state.eventSeq = 0;
  }

  // timelineEvent adds board event e to the timeline unless it shows it
  // already, and says whether it did.
  function timelineEvent(e) {
    if (e.seq) {
      if (e.seq <= state.eventSeq) return false;
      state.eventSeq = e.seq;
    }
    addEvent(e);
    return true;
  }

  // ---- control & status -----------------------------------------------------
  //
  // Control is held per console; the whole board is every console together
  // with the probe and the power switch. state.control is the shown
  // device's Control as the server sends it: a summary (state, and holder
  // when one actor holds the whole board) and an entry per console.

  // SOMEONE stands for a holder the user may not see: the server leaves out
  // who holds a console the user may not watch.
  const SOMEONE = { kind: "", name: "" };

  // isMe says actor a is the user. A board of another hub knows the user
  // with this hub as origin.
  function isMe(a) {
    if (!a || !a.name) return false;
    const self = state.self;
    if (self && state.hub && a.origin === state.hub && a.name === self.name) return true;
    const same = (x) => !!x && a.name === x.name && a.kind === x.kind;
    return same(state.you) || (same(self) && !a.origin);
  }

  // consoleControl is console name's entry in the shown device's Control.
  function consoleControl(name) {
    return (state.control.consoles || []).find((c) => c.name === name) || null;
  }

  // consoleHolder is who holds console name of the shown device, SOMEONE
  // when the user may not see who, or null when it is free.
  function consoleHolder(name) {
    const c = consoleControl(name);
    return !c || c.state === "free" ? null : c.holder || SOMEONE;
  }

  // holdsConsole says the user holds console name. A device without a
  // console has only the whole board to hold.
  function holdsConsole(name) {
    return name ? isMe(consoleHolder(name)) : holdsBoard();
  }

  // holdsBoard says the user holds the whole board.
  function holdsBoard() {
    return isMe(state.control.holder);
  }

  // holdsAny says the user holds part of the shown device, or all of it.
  function holdsAny() {
    return holdsBoard() || (state.control.consoles || []).some((c) => isMe(c.holder));
  }

  // othersHolding lists what others hold of the shown device, in board
  // order: {holder, what} per console, or the board itself when it has
  // none.
  function othersHolding() {
    const ctl = state.control;
    const cons = ctl.consoles || [];
    const out = cons.filter((c) => c.state !== "free" && !isMe(c.holder)).map((c) => ({ holder: c.holder || SOMEONE, what: c.name }));
    if (!cons.length && ctl.state !== "free" && !isMe(ctl.holder)) out.push({ holder: ctl.holder || SOMEONE, what: "the board" });
    return out;
  }

  // othersText says who else holds what of the shown device, for the
  // title of a button that needs the whole board; "" when nobody does.
  function othersText() {
    return othersHolding().map((h) => `${who(h.holder)} has ${h.what}`).join("; ");
  }

  // holdersOf lists the actors holding a device, each once. A holder the
  // user may not see counts as one more, unless one actor holds the whole
  // board.
  function holdersOf(ctl) {
    if (!ctl || ctl.state === "free") return [];
    const whole = ctl.state === "human" || ctl.state === "agent";
    const cons = ctl.consoles || [];
    const known = ctl.holder || cons.find((c) => c.holder)?.holder;
    if (whole) return [known || SOMEONE];
    const out = [];
    for (const c of cons) {
      if (c.holder && !out.some((a) => a.name === c.holder.name && a.kind === c.holder.kind)) out.push(c.holder);
    }
    if (cons.some((c) => c.state !== "free" && !c.holder)) out.push(SOMEONE);
    return out;
  }

  // controlText describes who holds what of a device.
  function controlText(ctl, hub = currentTarget()?.hub) {
    const holders = holdersOf(ctl);
    if (!holders.length) return "Nobody has control";
    if (ctl.state === "human" || ctl.state === "agent") return `${isMe(holders[0]) ? "You have" : who(holders[0], hub) + " has"} the whole board`;
    return (ctl.consoles || []).filter((c) => c.state !== "free")
      .map((c) => `${isMe(c.holder) ? "You have" : who(c.holder || SOMEONE, hub) + " has"} ${c.name}`).join("; ");
  }

  // holderLabel is the short text of a control pill: Free, You, or the
  // holder.
  function holderLabel(h, hub = currentTarget()?.hub) {
    if (!h) return "Free";
    if (isMe(h)) return "You";
    return h.kind === "agent" ? `AI: ${actorName(h)}` : shortName(h, hub);
  }

  // managesConsole says the user may take console name of the shown device
  // from someone else.
  function managesConsole(name) {
    const c = currentTarget()?.consoles.find((x) => x.name === name);
    return !!c && c.your_level === "manage";
  }

  // mayTakeBoard says the user may take the whole of board t from those
  // holding parts of it: they manage the board and every console taken.
  function mayTakeBoard(t) {
    return !!t && t.your_level === "manage" && othersHolding().every((h) => h.what === "the board" || managesConsole(h.what));
  }

  // offerBoard shows button b, next to buttons that need the whole board,
  // when someone else holds part of it and the user may take it.
  function offerBoard(b, t) {
    const others = othersText();
    b.hidden = !others || readOnly(t) || !mayTakeBoard(t);
    b.title = others && `${others}. Take the whole board from them.`;
  }

  // changeControl takes or releases the focused pane's console (scope
  // "console") or the whole board ("board"). It goes over the focused
  // pane's stream, or for the whole board any live one; without one (a
  // device without a console, or the streams are down) over the REST API.
  async function changeControl(type, scope) {
    const f = focusedPane();
    const p = f && f.live ? f : scope === "board" ? state.panes.find((x) => x.live) : null;
    if (p) {
      p.send(scope === "board" ? { type, scope: "board" } : { type });
      return focusTerm();
    }
    const t = currentTarget();
    if (!t) return;
    const c = scope === "board" ? null : currentConsole(t);
    try {
      const path = `/api/v1/targets/${encodeURIComponent(t.name)}/control/${type === "take" ? "acquire" : "release"}`;
      setControl(await api("POST", path, c ? { consoles: [c.name] } : undefined));
      loadEvents(t.name);
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // takeBoard takes the whole board, after asking when someone else loses
  // part of it.
  function takeBoard() {
    const lost = othersHolding().map((h) => `${who(h.holder)} loses ${h.what}`);
    if (lost.length && !confirm(`Take the whole board? ${lost.join("; ")}.`)) return;
    changeControl("take", "board");
  }

  // refusedKeys says keys for console name are not sent, because someone
  // else holds it, and says so in the banner.
  function refusedKeys(name) {
    const h = name ? consoleHolder(name) : othersHolding()[0]?.holder;
    if (!h || isMe(h)) return false;
    showBanner(`${who(h)} has control of ${name || "the board"}. Your keys are not sent.`, managesConsole(name));
    return true;
  }

  // readOnly says the user may only watch board t. The server decides each
  // console on its own: a user who may type on only some consoles of a board
  // gets operate here, and the server refuses the others with its reason.
  function readOnly(t) {
    return !!t && t.your_level === "view";
  }

  // who names actor a in a sentence, on a board of hub (another hub's
  // name, "" for this hub's own; the shown board's when left out). A user
  // of another hub is name@hub. "local" is the person at the board's bench
  // machine on its loopback GDB port, who needs no login there.
  function who(a, hub = currentTarget()?.hub) {
    if (!a) return "Nobody";
    if (!a.name) return "Someone";
    if (a.kind === "agent") return `AI agent "${actorName(a)}"`;
    const bench = benchOf(a, hub);
    if (bench !== null) return bench ? `The person at ${bench}'s bench machine` : "The person at the bench machine";
    return actorName(a);
  }

  function shortName(a, hub = currentTarget()?.hub) {
    if (!a.name) return "Someone";
    const bench = benchOf(a, hub);
    if (bench !== null) return bench ? `Bench PC (${bench})` : "Bench PC";
    return actorName(a);
  }

  // benchOf says whose bench machine actor a, the person on a GDB port,
  // is at: "" for this hub's, a hub's name for another's, or null when a
  // is someone else.
  function benchOf(a, hub) {
    return a.name === "local" && !a.origin ? hub || "" : null;
  }

  // actorName is a's name, with @hub for a user of another hub.
  function actorName(a) {
    return a.origin ? `${a.name}@${a.origin}` : a.name;
  }

  function typeKey(data) {
    focusTerm();
    if (readOnly(currentTarget())) return;
    const p = focusedPane();
    if (!p || refusedKeys(p.console)) return;
    p.send({ type: "input", data });
  }

  // setControl updates the control pills, buttons and banner. The header
  // shows the focused pane's console. quiet skips re-rendering the device
  // list (used while rendering it).
  function setControl(c, quiet) {
    state.control = c || { state: "free" };
    const t = currentTarget();
    const viewer = readOnly(t);
    const name = currentConsole(t)?.name || null;
    const h = name ? consoleHolder(name) : holdersOf(state.control)[0] || null;
    const pill = $("control");
    pill.className = "pill control";
    if (h) pill.classList.add(name ? consoleControl(name).state : state.control.state);
    pill.textContent = !h ? "Free" : isMe(h) ? "You have control" : h.kind === "agent" ? `AI: ${actorName(h)}` : `${shortName(h)} has control`;
    pill.title = !h ? `Nobody has control${name ? " of " + name : ""}. Start typing to take it, or let an AI agent acquire it.`
      : `${controlText(state.control)}.`;
    const mine = holdsConsole(name);
    const agent = !!state.you && state.you.kind === "agent";
    $("take").hidden = viewer || mine;
    $("take").title = name ? `Take control of ${name}` : "Take control of the board";
    // People hand everything they hold to an agent; an agent releases the
    // console it is looking at.
    $("release").hidden = viewer || (agent ? !mine : !holdsAny());
    $("release").textContent = agent ? "Release" : "Hand to AI";
    $("release").title = agent ? `Release ${name || "the board"}` : "Release everything you hold on this board, so that an AI agent can take it";
    $("take-board").hidden = holdsBoard();
    $("release-all").hidden = !holdsAny();
    $("control-more-wrap").hidden = viewer || !name || ($("take-board").hidden && $("release-all").hidden);
    for (const id of ["key-esc", "key-ctrlc", "break", "send-file"]) $(id).disabled = viewer;
    // Flashing over a serial port needs the whole board.
    const flash = $("flash-chip");
    const others = othersText();
    flash.disabled = viewer || !!others;
    flash.dataset.title ??= flash.title;
    flash.title = others || flash.dataset.title;
    const down = linkDownText();
    if (down) {
      showBanner(down);
    } else if (h && !isMe(h) && !viewer) {
      showBanner(`${who(h)} has control of ${name || "the board"}.`, managesConsole(name));
    } else {
      hideBanner();
    }
    for (const p of state.panes) paneControl(p);
    if (t && !quiet) {
      t.control = state.control;
      renderDeviceList();
    }
    if (t && t.probe) renderProbe(t, t.probe);
    if (t && t.power) renderPower(t, t.power);
  }

  // linkDownText says that the link to the shown board's hub is down, while
  // it is; "" otherwise.
  function linkDownText() {
    const d = state.linkDown;
    return d && d.name === state.current ? `The link to ${d.hub} is down; reconnecting` : "";
  }

  // portLabel says how a console's port is doing (ConsoleStatus.state):
  // still being opened is not a failure; benchhub calls it failed only when
  // the port has not opened within its timeout.
  const PORT_WAITING = new Set(["connecting", "reconnecting", "paused"]);

  function portLabel(st) {
    const err = st.last_error || "";
    switch (st.state || (st.connected ? "open" : "failed")) {
      case "open":
        return { cls: "ok", text: "Connected", title: "" };
      case "connecting":
        return { cls: "busy", text: "Connecting…", title: err && `Not open yet: ${err}. Still trying.` };
      case "reconnecting":
        return { cls: "busy", text: "Reconnecting…", title: err ? `The port was lost: ${err}. Opening it again.` : "The port was lost. Opening it again." };
      case "paused":
        return { cls: "halted", text: "Paused", title: err ? `${err[0].toUpperCase()}${err.slice(1)}.` : "The port is lent to another program." };
      case "closed":
        return { cls: "bad", text: "Port closed", title: err };
      default:
        return { cls: "bad", text: "Not connected", title: (err || "The port did not open") + ". benchhub keeps trying." };
    }
  }

  function setPort(st) {
    if (!st || currentTarget()?.connected === false) return;
    const pill = $("port-state");
    const l = portLabel(st);
    pill.className = "pill " + l.cls;
    pill.textContent = l.text;
    pill.title = l.title;
  }

  // showBanner shows text above the consoles; take offers to take the
  // focused pane's console.
  function showBanner(text, take) {
    $("banner-text").textContent = text;
    $("banner-take").hidden = !take;
    if ($("banner").hidden) {
      $("banner").hidden = false;
      fitSoon();
    }
  }

  function hideBanner() {
    if (!$("banner").hidden) {
      $("banner").hidden = true;
      fitSoon();
    }
  }

  function addEvent(e, list = $("timeline")) {
    list.appendChild(eventItem(e));
    while (list.children.length > 300) list.firstChild.remove();
    list.scrollTop = list.scrollHeight;
  }

  // eventItem is event e as an item of a timeline: when, who and what.
  function eventItem(e, long) {
    const li = document.createElement("li");
    if (e.actor) li.classList.add(e.actor.kind);
    const name = e.actor ? (e.actor.kind === "agent" ? "AI " + actorName(e.actor) : shortName(e.actor)) : "system";
    const meta = el("div", "meta-line");
    const time = new Date(e.time);
    meta.append(el("span", "", long ? time.toLocaleString() : time.toLocaleTimeString()), el("span", "who", name), el("span", "", e.kind));
    li.append(meta, el("div", "detail", e.detail));
    return li;
  }

  // ---- Bluetooth ------------------------------------------------------------
  //
  // The bench PC's Bluetooth LE adapter is a tool of the whole bench: any
  // device in range can be connected to, by people here and by agents. A
  // connection belongs to whoever opened it; this page shows them all, and
  // what was done with them.

  // BLE_HASH was the page's address before the pages had tabs. Device names
  // start with a letter or a digit, so it is never one of theirs.
  const BLE_HASH = "_bluetooth";

  // loadBLE learns whether the bench has Bluetooth and counts the open
  // connections for its tab.
  async function loadBLE() {
    let conns;
    try {
      conns = await api("GET", "/api/v1/ble/connections");
    } catch (err) {
      // 404: no Bluetooth on this system; 403: a user without the
      // Bluetooth permission.
      if (err.status !== undefined) {
        state.ble.supported = false;
        renderTabs();
        // No history step: Back would lead to the page that is gone.
        if (state.page === "bluetooth") go("/console", true);
      }
      return;
    }
    state.ble.supported = true;
    renderTabs();
    state.ble.conns = conns || [];
    renderBLECount();
  }

  function renderBLECount() {
    const n = state.ble.conns.length;
    $("ble-count").hidden = !n;
    $("ble-count").textContent = n;
    $("ble-count").title = `${n} connected`;
  }

  // openBLEPage starts following the Bluetooth page's connections and
  // activity while it is shown. The console keeps its stream meanwhile.
  function openBLEPage() {
    if (state.view === "ble") return;
    state.view = "ble";
    const gen = ++state.ble.gen;
    $("ble-events").replaceChildren();
    state.ble.since = 0;
    renderBLECount();
    $("ble-scan").hidden = !state.ble.allowed;
    refreshBLE();
    loadBLEAgents();
    followBLEEvents(gen);
    // Connections change without events too (notifications, idle use).
    const tick = setInterval(() => {
      if (state.view !== "ble" || gen !== state.ble.gen) return clearInterval(tick);
      if (!document.hidden) refreshBLE();
    }, 3000);
  }

  function closeBLEPage() {
    state.view = null;
    state.ble.gen++;
    state.ble.open = "";
  }

  // loadBLEAgents tells the owner when agents may not use Bluetooth.
  async function loadBLEAgents() {
    if (!state.admin) return;
    try {
      const st = await api("GET", "/api/v1/admin/settings");
      const g = (st.mcp_tools || []).find((x) => x.name === "ble");
      $("ble-off").hidden = !g || g.on;
    } catch (_) {}
  }

  // followBLEEvents shows the activity log and waits for what comes next.
  async function followBLEEvents(gen) {
    while (state.view === "ble" && gen === state.ble.gen) {
      let events;
      try {
        events = await api("GET", `/api/v1/ble/events?since=${state.ble.since}&timeout_ms=25000`);
      } catch (_) {
        await new Promise((r) => setTimeout(r, 2000));
        continue;
      }
      if (state.view !== "ble" || gen !== state.ble.gen) return;
      for (const e of events) {
        state.ble.since = Math.max(state.ble.since, e.seq);
        addEvent(e, $("ble-events"));
      }
      if (events.length) refreshBLE();
    }
  }

  async function refreshBLE() {
    await loadBLE();
    if (state.view !== "ble") return;
    renderBLEConns();
    if (state.ble.open) renderBLEDetail(state.ble.open);
  }

  function ownerName(a) {
    if (isMe(a)) return "you";
    return a.kind === "agent" ? "AI " + a.name : shortName(a);
  }

  function ago(t) {
    const s = Math.max(0, Math.round((Date.now() - new Date(t)) / 1000));
    if (s < 60) return `${s} s`;
    if (s < 3600) return `${Math.floor(s / 60)} min`;
    return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`;
  }

  function renderBLEConns() {
    const box = $("ble-conns");
    const conns = state.ble.conns;
    box.replaceChildren();
    $("ble-conn-count").textContent = conns.length ? `${conns.length} of 4` : "";
    if (!conns.length) {
      box.appendChild(el("p", "ble-hint", "No device is connected. Agents connect with ble_connect; you can connect from a scan."));
      if (state.ble.open) closeBLEDetail();
      return;
    }
    if (state.ble.open && !conns.some((c) => c.address === state.ble.open)) closeBLEDetail();
    const viewer = !state.ble.allowed;
    for (const c of conns) {
      const row = el("div", "ble-row" + (c.address === state.ble.open ? " picked" : ""));
      const badge = el("span", "badge " + c.owner.kind, ownerName(c.owner));
      badge.title = `Connected by ${who(c.owner)}`;
      const subs = c.subscribed && c.subscribed.length ? ` · notifications from ${c.subscribed.length}` : "";
      row.append(
        el("span", "ble-name", c.name || "(no name)"),
        el("span", "ble-addr", c.address),
        badge,
        el("span", "ble-meta", `for ${ago(c.since)}, used ${ago(c.last_used)} ago${subs}`),
      );
      const actions = el("span", "ble-actions");
      const details = el("button", "btn small", c.address === state.ble.open ? "Hide" : "Details");
      details.type = "button";
      details.onclick = () => (c.address === state.ble.open ? closeBLEDetail() : openBLEDetail(c.address));
      actions.append(details);
      if (!viewer && (isMe(c.owner) || (state.you && state.you.kind === "human"))) {
        const off = el("button", "btn small danger", "Disconnect");
        off.type = "button";
        off.onclick = () => disconnectBLE(c);
        actions.append(off);
      }
      row.append(actions);
      box.appendChild(row);
    }
  }

  async function disconnectBLE(c) {
    if (!isMe(c.owner) && !confirm(`Disconnect ${c.name || c.address}? ${who(c.owner)} connected to it and is told who ended it.`)) return;
    try {
      await api("POST", `/api/v1/ble/devices/${encodeURIComponent(c.address)}/disconnect`);
      toast("Disconnected");
    } catch (err) {
      toast(err.message, "error");
    }
    refreshBLE();
  }

  // scanBLE lists what advertises near the bench.
  async function scanBLE() {
    const btn = $("ble-scan");
    const note = $("ble-scan-note");
    const box = $("ble-found");
    btn.disabled = true;
    note.textContent = "Listening for 5 seconds…";
    const q = new URLSearchParams({ seconds: "5" });
    const name = $("ble-filter").value.trim();
    if (name) q.set("name", name);
    try {
      const found = await api("GET", "/api/v1/ble/scan?" + q);
      box.replaceChildren();
      const viewer = !state.ble.allowed;
      for (const adv of found) {
        const row = el("div", "ble-row");
        const svc = (adv.services || []).length;
        row.append(
          el("span", "ble-name", adv.name || "(no name)"),
          el("span", "ble-addr", adv.address),
          el("span", "ble-rssi", `${adv.rssi} dBm`),
          el("span", "ble-meta", svc ? `advertises ${(adv.services || []).join(", ")}` : ""),
        );
        const actions = el("span", "ble-actions");
        if (!viewer) {
          const b = el("button", "btn small", "Connect");
          b.type = "button";
          b.onclick = () => connectBLE(adv.address, b);
          actions.append(b);
        }
        row.append(actions);
        box.appendChild(row);
      }
      note.textContent = found.length
        ? `${found.length} found, strongest first. A connected device usually stops advertising.`
        : name ? `Nothing whose name contains "${name}" is advertising nearby.` : "Nothing is advertising nearby.";
    } catch (err) {
      note.textContent = err.message;
    } finally {
      btn.disabled = false;
    }
  }

  async function connectBLE(address, btn) {
    btn.disabled = true;
    try {
      await api("POST", "/api/v1/ble/connect", { address });
      toast(`Connected to ${address}`);
      state.ble.open = address;
    } catch (err) {
      toast(err.message, "error");
    } finally {
      btn.disabled = false;
    }
    refreshBLE();
  }

  function openBLEDetail(address) {
    state.ble.open = address;
    renderBLEConns();
    renderBLEDetail(address);
  }

  function closeBLEDetail() {
    state.ble.open = "";
    $("ble-detail").hidden = true;
    for (const r of $("ble-conns").children) r.classList.remove("picked");
  }

  // renderBLEDetail shows a connection's services, with a Read button for
  // what can be read, and its latest notifications.
  async function renderBLEDetail(address) {
    let st, notes;
    const path = `/api/v1/ble/devices/${encodeURIComponent(address)}`;
    try {
      st = await api("GET", path);
      notes = await api("GET", `${path}/notifications?since=${Math.max(0, st.next - 20)}`);
    } catch (err) {
      return;
    }
    if (state.ble.open !== address) return;
    $("ble-detail").hidden = false;
    $("ble-detail-title").textContent = `${st.name || "(no name)"} · ${st.address}`;
    const svcBox = $("ble-services");
    // Keep values read a moment ago.
    const shown = {};
    for (const v of svcBox.querySelectorAll("[data-value]")) shown[v.dataset.value] = v.textContent;
    svcBox.replaceChildren();
    for (const svc of st.services || []) {
      const block = el("div", "ble-svc");
      block.append(el("div", "ble-svc-id", "Service " + svc.uuid));
      for (const ch of svc.characteristics) {
        const line = el("div", "ble-char");
        const props = ch.properties && ch.properties.length ? ch.properties.join(", ") : "properties not reported";
        line.append(el("span", "ble-addr", ch.uuid), el("span", "ble-meta", props));
        const key = svc.uuid + "/" + ch.uuid;
        const value = el("span", "ble-value", shown[key] || "");
        value.dataset.value = key;
        if (!ch.properties || !ch.properties.length || ch.properties.includes("read")) {
          const b = el("button", "btn small", "Read");
          b.type = "button";
          b.onclick = async () => {
            try {
              const v = await api("GET", `${path}/read?service=${encodeURIComponent(svc.uuid)}&characteristic=${encodeURIComponent(ch.uuid)}`);
              value.textContent = v.text !== undefined ? `"${v.text}" (${v.hex})` : v.hex || "(empty)";
            } catch (err) {
              value.textContent = err.message;
            }
          };
          line.append(b);
        }
        line.append(value);
        block.append(line);
      }
      svcBox.appendChild(block);
    }
    const list = $("ble-notes");
    list.replaceChildren();
    if (!notes.items.length) list.appendChild(el("li", "ble-hint", "None yet. Notifications arrive after someone subscribes to a characteristic."));
    for (const n of notes.items.slice().reverse()) {
      const li = el("li");
      li.append(el("span", "ble-meta", new Date(n.time).toLocaleTimeString()), el("span", "ble-addr", n.characteristic), el("span", "ble-value", n.text !== undefined ? `"${n.text}"` : n.hex));
      list.appendChild(li);
    }
  }

  // ---- helpers --------------------------------------------------------------

  async function api(method, path, body, signal) {
    const headers = {};
    if (state.token) headers.Authorization = "Bearer " + state.token;
    const raw = body instanceof Blob;
    if (body !== undefined) headers["Content-Type"] = raw ? "application/octet-stream" : "application/json";
    if (method !== "GET") state.inflight++;
    let res;
    try {
      res = await fetch(path, { method, headers, signal, body: body === undefined || raw ? body : JSON.stringify(body) });
    } finally {
      if (method !== "GET") state.inflight--;
    }
    const version = res.headers.get("X-Benchhub-Version");
    if (version && state.version && version !== state.version) state.newVersion = version;
    let data = null;
    if (res.status !== 204) {
      try {
        data = await res.json();
      } catch (_) {}
    }
    if (res.status === 401 && state.you && path !== "/api/v1/login" && path !== "/api/v1/setup") {
      // The session ended: signed out elsewhere, the user was removed, or
      // benchhub restarted (sessions live in memory). Loading the page
      // again finds the stored session refused and asks to sign in (or to
      // set up, if the bench has no administrator any more). An
      // editor with unsaved changes is not lost that way: the sign-in
      // dialog opens over it, and what was asked fails, to be tried again
      // once signed in. Before start (state.you unset), and for a sign-in,
      // a 401 is the answer the caller waits for.
      if (!state.dirty) {
        location.reload();
        return new Promise(() => {});
      }
      if (!$("login").open) askLogin(SIGNED_OUT);
      const err = new Error(SIGNED_OUT);
      err.status = res.status;
      throw err;
    }
    if (!res.ok) {
      const err = new Error((data && data.error) || res.statusText);
      err.status = res.status;
      err.code = data && data.code;
      err.device = data && data.device;
      err.partial = data && data.partial;
      throw err;
    }
    return data;
  }

  function el(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  }

  function formError(id, msg) {
    $(id).textContent = msg;
    $(id).hidden = false;
  }

  function toast(msg, kind) {
    const t = el("div", "toast" + (kind ? " " + kind : ""), msg);
    $("toasts").appendChild(t);
    setTimeout(() => t.remove(), kind === "error" ? 7000 : 3500);
  }

  async function copy(text, button) {
    let ok = false;
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
        ok = true;
      }
    } catch (_) {}
    if (!ok) {
      const ta = document.createElement("textarea");
      ta.value = text;
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      try {
        ok = document.execCommand("copy");
      } catch (_) {}
      ta.remove();
    }
    const old = button.textContent;
    button.textContent = ok ? "Copied" : "Select and copy";
    setTimeout(() => (button.textContent = old), 1500);
  }

  // fitSoon fits every pane's terminal to its pane once the page is laid
  // out again.
  function fitSoon() {
    requestAnimationFrame(() => {
      for (const p of state.panes) p.fitNow();
    });
  }

  function loadToken() {
    try {
      return localStorage.getItem(TOKEN_KEY) || "";
    } catch (_) {
      return "";
    }
  }

  function saveToken(v) {
    try {
      if (v) localStorage.setItem(TOKEN_KEY, v);
      else localStorage.removeItem(TOKEN_KEY);
    } catch (_) {}
  }
})();
