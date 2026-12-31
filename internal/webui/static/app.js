// benchhub web UI.
//
// Every page signs in: the hub's owner with the password, or anyone with a
// token (the owner's or an agent's), which a link may carry in the URL
// fragment. A hub whose owner has no password yet shows the setup dialog
// first, which takes the setup code benchhub printed. Console output streams over a WebSocket as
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
  const REPORT = /^\x1b(?:\[(?:\??\d+;\d+R|[?>][\d;]*c|\??\d*n|\??[\d;]+\$y|[IO])|\]\d+;[^\x07\x1b]*(?:\x07|\x1b\\)|P[^\x1b]*\x1b\\)$/;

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
    probeCore: {}, // board name → the core its probe panel shows, when not main
    token: "", // the session or personal token every request carries
    you: null,
    self: null, // who whoami says is signed in; you follows each stream's hello
    hub: "", // this hub's name in the mesh; "" when it is in none
    hubId: "", // this hub's ID in the mesh, from whoami
    hubs: [], // the other hubs and whether they answered, from /api/v1/mesh/hubs
    linkDown: null, // {name, hub, board}: the shown board, whose hub's link went down
    owner: false, // the hub's owner is signed in, not an agent
    targets: [],
    crashes: new Map(), // board name → {time of its last crash known here, told: when a toast said so}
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
    // banner is what the banner above the consoles shows: see showBanner.
    banner: "",
    inflight: 0, // requests other than GET still running
    version: "", // the version this page was loaded from
    newVersion: "", // set when benchhub answers as another version
    control: { state: "free" },
    editing: null,
    settings: null,
    share: [], // the hubs of the Sharing tab: [{hub, name, level, reached}]
    shareRevision: "", // the revision of the device's sharing, as loaded
    settingsTab: "general", // the settings page's tab
    mesh: null, // this hub's place in the mesh, as Settings → Mesh loaded it
    meshEdit: null, // the ID of the link the edit form changes, null while it is closed
    meshAt: 0, // when the mesh was last asked for (ms), for the slow poll
    meshBusy: false, // an ask for the mesh is on its way
    meshAdd: null, // a hub being added, so that its button cannot be pressed twice
    meshRequest: null, // the request the accept dialog is about
    meshAddHub: null, // the hub the accept dialog adds, when it is not a request
    agents: [], // this hub's agents, for Settings → AI tools
    ownerInfo: null, // the owner's name and SSH keys as loaded, for Settings → Account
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
  // menu next to them on the whole board. "Release control" releases
  // everything a person holds, so that someone else or an agent can take
  // whichever console they need.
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
    box.replaceChildren(...state.targets.map((tg) => deviceButton(tg, "menuitem")));
    return box.querySelector('[aria-current="true"]');
  });
  // The layout menu offers no more panes than consoles the user may watch.
  popupMenu($("layout-btn"), $("layout-menu"), (box) => {
    box.replaceChildren(...layoutsFor(currentTarget()).map((l) => {
      const b = el("button", "");
      b.type = "button";
      b.setAttribute("role", "menuitemradio");
      b.setAttribute("aria-checked", String(l.id === state.layout));
      b.append(layoutIcon(l.id), t(l.label));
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
  // keyed by the English text. translatePage swaps only the page's own text,
  // as index.html wrote it, and t() translates what app.js writes when it
  // draws. A switch translates in place and draws again, so it keeps unsaved
  // form edits and the open consoles: nothing reloads.

  const LANG_KEY = "benchhub.lang";
  // I18N_ATTRS are the attributes people read or hear.
  const I18N_ATTRS = ["title", "placeholder", "aria-label", "alt"];
  // I18N_SKIP is never translated: code, keys and what was typed, and the
  // contents of an element marked data-i18n-skip.
  const I18N_SKIP = "code, kbd, pre, textarea, script, style";
  // staticText and staticAttrs are the page's own text, found by
  // registerPage before app.js writes anything: text node -> English, and
  // [element, attribute, English]. Only these are ever translated, so a
  // name app.js shows is never mistaken for a key, whatever it says.
  const staticText = new Map();
  const staticAttrs = [];
  let lang = "en";
  // langOverride is the choice made while localStorage is blocked.
  let langOverride = "";
  registerPage();
  applyLanguage();
  popupMenu($("lang-btn"), $("lang-switch"), (box) => box.querySelector('[aria-checked="true"]'));
  // The sign-in and setup dialogs offer the languages too: the top bar's
  // menu is behind them.
  for (const b of document.querySelectorAll("#lang-switch [data-lang], .dialog-lang [data-lang]")) {
    b.onclick = () => chooseLanguage(b.dataset.lang);
  }
  // Auto follows the browser when its languages change.
  window.addEventListener("languagechange", () => {
    if (langChoice() === "auto") switchLanguage();
  });

  // chooseLanguage keeps choice ("auto", "en" or a language I18N has) in
  // this browser and switches the page to it.
  function chooseLanguage(choice) {
    try {
      if (choice === "auto") localStorage.removeItem(LANG_KEY);
      else localStorage.setItem(LANG_KEY, choice);
    } catch (_) {
      // Storage blocked: the choice holds until the page reloads.
      langOverride = choice;
    }
    switchLanguage();
  }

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
  // the page's own text. It runs before boot(), so that the sign-in and
  // setup dialogs open in the right language.
  function applyLanguage() {
    const choice = langChoice();
    lang = resolveLang(choice);
    document.documentElement.lang = lang;
    translatePage();
    for (const b of $("lang-switch").querySelectorAll("[data-lang]")) {
      b.setAttribute("aria-checked", String(b.dataset.lang === choice));
    }
    for (const b of document.querySelectorAll(".dialog-lang [data-lang]")) {
      b.setAttribute("aria-pressed", String(b.dataset.lang === lang));
    }
  }

  // switchLanguage applies a new choice and draws again everything app.js
  // wrote that is shown: the dialogs, the top bar, the device list, the
  // header with its busy states and banner, and the open page. It draws
  // from what the page already has; only Settings asks the server again,
  // for the mesh's activity, and so does a device's open Power tab, for
  // the relays it lists (loadRelays). Forms keep what was typed, and the console
  // panes and their terminals stay as they are. Toasts already shown, log
  // lines and messages from the server keep their language, and so do a
  // form's error line until the form is checked again.
  function switchLanguage() {
    applyLanguage();
    renderDialogMessages();
    if (!state.you) return;
    renderWhoami();
    renderHealth();
    renderTabs();
    renderDeviceList();
    renderHeader();
    if (!$("banner").hidden && typeof state.banner === "function") $("banner-text").textContent = state.banner();
    if (!$("no-devices").hidden) renderNoDevices();
    if ($("send-dialog").open) {
      setSending(!!state.sendAbort);
      sendEstimate();
    }
    if ($("flash-dialog").open) setFlashing(!!state.flashAbort);
    if ($("put-dialog").open) setPutting(!!state.putAbort);
    if ($("get-dialog").open) setGetting(!!state.getAbort);
    if (state.page === "devices" || state.page === "add") {
      if (state.editor) renderDeviceEditor();
      else if (state.page === "devices") renderDeviceRows();
      else renderAddPorts();
    } else if (state.page === "connect") {
      if (state.settings && !$("page-connect").hidden) renderConnect();
    } else if (state.page === "settings") {
      renderSettingsText();
    } else if (state.page === "bluetooth") {
      renderBLECount();
      renderBLEConns();
      if (state.ble.open) renderBLEDetail(state.ble.open);
    }
  }

  // t translates s, an English text, into the page's language and fills in
  // its {placeholders} from vars. A text without a translation stays English.
  function t(s, vars) {
    let out = I18N[lang]?.[s] || s;
    if (vars) out = out.replace(/\{(\w+)\}/g, (m, k) => (Object.hasOwn(vars, k) ? String(vars[k]) : m));
    return out;
  }

  // tServer translates msg, an error the server wrote in English, into the
  // page's language. The server's messages are Go format strings, which
  // I18N_SERVER (server-i18n.js) keys; an error wrapped in another is
  // "outer: inner", and each part is translated. What no template covers
  // stays English, after a line in the page's language on what code, the
  // error's kind, means.
  function tServer(msg, code) {
    const table = I18N_SERVER[lang];
    if (!table || !msg) return msg;
    const out = translateServer(msg, table, 0);
    if (out !== msg) return out;
    const lead = code && table.codes[code];
    return lead ? `${lead}（${msg}）` : msg;
  }

  // serverPatternMax is the longest message matched against the
  // templates. A lazy group backtracks a long way on a long message that
  // almost matches, and error text from another hub is shown here too: a
  // hostile or broken peer must not freeze the page. Real errors are far
  // shorter.
  const serverPatternMax = 2048;

  // translateServer is tServer without the fallback; depth bounds the
  // recursion into wrapped errors.
  function translateServer(msg, table, depth) {
    if (depth > 6) return msg;
    if (Object.hasOwn(table.messages, msg)) return table.messages[msg];
    for (const p of msg.length > serverPatternMax ? [] : serverPatterns(table)) {
      const m = p.re.exec(msg);
      if (!m) continue;
      return p.zh.replace(/\{(\d+)\}/g, (all, i) => {
        const v = m[Number(i)];
        if (v === undefined) return all;
        return p.wrapped[Number(i) - 1] ? translateServer(v, table, depth + 1) : v;
      });
    }
    const i = msg.indexOf(": ");
    if (i > 0) {
      const head = msg.slice(0, i), tail = msg.slice(i + 2);
      const th = translateServer(head, table, depth + 1), tt = translateServer(tail, table, depth + 1);
      if (th !== head || tt !== tail) return th + "：" + tt;
    }
    return msg;
  }

  // serverPatterns turns the templates of table that hold format verbs
  // into regular expressions, the longest first so the most specific wins.
  // %w and %v are errors as often as not, and are translated in turn.
  // The verbs here are the ones serverPatterns knows; serveri18n_test.go
  // rejects a template with any other.
  const serverPatternCache = new Map();
  function serverPatterns(table) {
    let list = serverPatternCache.get(table);
    if (list) return list;
    list = [];
    for (const [en, zh] of Object.entries(table.messages)) {
      if (!/%[-+# 0-9.]*[sqdvwxtc]/.test(en)) continue;
      const wrapped = [];
      let literal = 0;
      const src = en.split(/(%[-+# 0-9.]*[sqdvwxtc]|%%)/).map((part, k) => {
        if (k % 2 === 0) {
          literal += part.length;
          return part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
        }
        if (part === "%%") return "%";
        const verb = part[part.length - 1];
        wrapped.push(verb === "w" || verb === "v");
        if (verb === "q") return '(".*?")';
        if (verb === "d") return "(-?\\d+)";
        if (verb === "x") return part.includes("#") ? "(0x[0-9a-fA-F]+)" : "([0-9a-fA-F]+)";
        if (verb === "c") return "(.)";
        return "(.+?)";
      }).join("");
      // A template that is all verbs would match anything.
      if (literal < 3) continue;
      list.push({ re: new RegExp("^" + src + "$", "s"), zh, wrapped, literal });
    }
    list.sort((a, b) => b.literal - a.literal);
    serverPatternCache.set(table, list);
    return list;
  }

  // tKey marks s as English text that t() translates where it is shown:
  // for tables and constants that are made once, while the language may
  // change later. The Go tests read its literals as keys.
  function tKey(s) {
    return s;
  }

  // staticAttr is attribute a of e as index.html wrote it, in English,
  // even when translatePage has translated it.
  function staticAttr(e, a) {
    const s = staticAttrs.find(([x, y]) => x === e && y === a);
    return s ? s[2] : e.getAttribute(a) || "";
  }

  // sentences joins sentences, as the language does: with a space in
  // English, without one in Chinese.
  function sentences(...parts) {
    return parts.reduce((a, b) => t("{first} {second}", { first: a, second: b }));
  }

  // isKey says whether some language translates s.
  function isKey(s) {
    return Object.values(I18N).some((d) => Object.hasOwn(d, s));
  }

  // shows says whether shown is en or one of its translations: what
  // translatePage put there, not something app.js wrote since.
  function shows(shown, en) {
    return shown === en || Object.values(I18N).some((d) => d[en] === shown);
  }

  // registerPage notes the text nodes and I18N_ATTRS of index.html that are
  // dictionary keys. Runs of white space count as one space, as the keys
  // are written. It runs once, before app.js writes anything.
  function registerPage() {
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT, {
      acceptNode(n) {
        if (n.nodeType === Node.TEXT_NODE) return NodeFilter.FILTER_ACCEPT;
        if (n.matches(I18N_SKIP)) return NodeFilter.FILTER_REJECT;
        for (const a of I18N_ATTRS) {
          const en = n.getAttribute(a);
          if (en && isKey(en)) staticAttrs.push([n, a, en]);
        }
        // A skipped element's own attributes are translated; what it holds is not.
        return n.hasAttribute("data-i18n-skip") ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_SKIP;
      },
    });
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      const en = n.data.replace(/\s+/g, " ").trim();
      if (en && isKey(en)) staticText.set(n, en);
    }
  }

  // translatePage translates the page's own text, as registerPage found it,
  // into the page's language. A node or attribute that app.js has replaced
  // or rewritten since is app.js's to draw, and is dropped.
  function translatePage() {
    for (const [n, en] of staticText) {
      const shown = n.data.replace(/\s+/g, " ").trim();
      if (!n.isConnected || !shows(shown, en)) {
        staticText.delete(n);
        continue;
      }
      const out = t(en);
      if (out !== shown) n.data = n.data.match(/^\s*/)[0] + out + n.data.match(/\s*$/)[0];
    }
    for (let i = staticAttrs.length - 1; i >= 0; i--) {
      const [e, a, en] = staticAttrs[i];
      const shown = e.getAttribute(a) || "";
      if (!shows(shown, en)) {
        staticAttrs.splice(i, 1);
        continue;
      }
      if (t(en) !== shown) e.setAttribute(a, t(en));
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
  // Full screen shows only the consoles. The browser's own bars go too,
  // where it lets a page do that, and Esc then ends full screen instead of
  // reaching the terminal, unless the page may keep the key (only over
  // https or on this machine: holding Esc ends it then). A browser that F11
  // made full screen leaves Esc alone, so that one is not asked again.
  const browserFull = window.matchMedia("(display-mode: fullscreen)");
  let escLeaves = false; // the page's own full screen, which Esc ends
  let escHinted = false;
  async function setFull(on) {
    const body = document.body.classList;
    if (on === body.contains("full")) return;
    body.toggle("full", on);
    fitSoon();
    if (state.page === "console") focusTerm();
    if (!on) {
      escLeaves = false;
      navigator.keyboard?.unlock?.();
      if (document.fullscreenElement) await document.exitFullscreen().catch(() => {});
      return;
    }
    if (browserFull.matches) return;
    try {
      await document.documentElement.requestFullscreen({ navigationUI: "hide" });
      if (!body.contains("full")) return void (await document.exitFullscreen()); // left meanwhile
      escLeaves = true;
      if (navigator.keyboard?.lock) {
        await navigator.keyboard.lock(["Escape"]);
        escLeaves = false;
      }
    } catch (_) {} // the bars of the page are hidden all the same
  }
  $("full-btn").onclick = () => setFull(true);
  $("full-exit").onclick = () => setFull(false);
  // Esc or F11 ended the browser's full screen: the page's bars come back.
  // The browser tells it in two ways, in either order, and only the second
  // one when F11 had started it.
  const fullEnded = () => {
    const hint = escLeaves && !escHinted;
    setFull(false);
    if (!hint) return;
    escHinted = true;
    toast(t("Esc ends full screen. To use Esc in the terminal, press F11 first, then the full-screen button."), "hint");
  };
  document.addEventListener("fullscreenchange", () => {
    if (!document.fullscreenElement) fullEnded();
  });
  browserFull.addEventListener("change", () => {
    if (!browserFull.matches) fullEnded();
  });
  let fullExitTimer = 0;
  const showFullExit = () => {
    if (!document.body.classList.contains("full")) return;
    $("full-exit").classList.add("shown");
    clearTimeout(fullExitTimer);
    fullExitTimer = setTimeout(() => $("full-exit").classList.remove("shown"), 2000);
  };
  document.addEventListener("pointermove", showFullExit, true);
  document.addEventListener("pointerdown", showFullExit, true);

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
  $("show-notes").onclick = showNotes;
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
  $("device-form").addEventListener("submit", onSaveDevice);
  // Any change of a field leaves the editor with something to lose.
  $("device-form").addEventListener("input", markDirty);
  $("device-form").addEventListener("change", markDirty);
  $("device-delete").onclick = onDeleteDevice;
  $("f-share-others").onchange = renderShare;
  $("settings-form").addEventListener("submit", onSaveSettings);
  // A link and an agent are saved by their own buttons, not by Save.
  for (const type of ["input", "change"]) {
    $("settings-form").addEventListener(type, (e) => {
      if (!$("mesh-link-form").contains(e.target) && !$("agents-box").contains(e.target)) markDirty();
    });
  }
  $("agent-add-go").onclick = addAgent;
  $("agent-name").addEventListener("keydown", (e) => {
    // Enter adds the agent rather than saving the settings.
    if (e.key !== "Enter") return;
    e.preventDefault();
    addAgent();
  });
  $("agent-address").onchange = renderAgentToken;
  $("agent-token-done").onclick = hideAgentToken;
  $("s-owner-token-show").onclick = () => ($("s-owner-token-box").hidden ? showOwnerToken(false) : hideOwnerToken());
  $("s-owner-token-new").onclick = newOwnerToken;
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
  for (const tg of $("d-tabs").children) tg.onclick = () => showDeviceTab(tg.dataset.tab);
  for (const tg of $("s-tabs").children) tg.onclick = () => showSettingsTab(tg.dataset.tab);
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
    if (tab) tab.querySelector("b").textContent = $("f-cname").value.trim() || t("(no name)");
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
  $("f-core-add").onclick = () => addCoreRow().querySelector(".core-name").focus();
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
  $("probe-reset").onclick = () => probeAction("reset", {}, t("Reset"));
  $("probe-halt").onclick = () => probeAction("halt", undefined, t("Halted"));
  $("probe-go").onclick = () => probeAction("go", undefined, t("Running"));
  $("probe-erase").onclick = () => {
    const tg = currentTarget();
    if (!tg || !tg.probe) return;
    const core = probeCore(tg);
    if (core !== "main") {
      if (confirm(t("Erase core {core} of {name}? Its firmware will be gone until you flash it again. A read-back protected core is recovered, and recovering the nRF5340's network core erases the application core too.", { core, name: tg.name }))) {
        probeAction("erase", undefined, t("Core {core} erased", { core }), tKey("Erasing…"));
      }
      return;
    }
    // On the nRF5340, erasing the application core erases the network
    // core too.
    const ask = /^nrf5340/i.test(tg.probe.device || "")
      ? t("Erase the whole chip of {name}? The firmware will be gone until you flash it again. On the nRF5340 this erases the network core too.", { name: tg.name })
      : t("Erase the whole chip of {name}? The firmware will be gone until you flash it again.", { name: tg.name });
    if (confirm(ask)) probeAction("erase", undefined, t("Chip erased"), tKey("Erasing…"));
  };
  $("send-file").onclick = () => (sshConsole() ? openPut() : openSend());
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
  $("put-form").addEventListener("submit", onPutFile);
  $("pf-file").onchange = () => {
    const file = $("pf-file").files[0];
    // The path follows the file until it is typed in.
    if (file && (!$("pf-path").value || $("pf-path").dataset.auto)) {
      $("pf-path").value = "/tmp/" + file.name;
      $("pf-path").dataset.auto = "1";
    }
  };
  $("pf-path").oninput = () => delete $("pf-path").dataset.auto;
  $("pf-cancel").onclick = () => {
    if (state.putAbort) state.putAbort.abort();
    else $("put-dialog").close();
  };
  $("put-dialog").addEventListener("cancel", (e) => {
    if (state.putAbort) e.preventDefault();
  });
  $("get-form").addEventListener("submit", onGetFile);
  $("gf-cancel").onclick = () => {
    if (state.getAbort) state.getAbort.abort();
    else $("get-dialog").close();
  };
  $("get-dialog").addEventListener("cancel", (e) => {
    if (state.getAbort) e.preventDefault();
  });
  for (const id of ["login", "setup"]) {
    // Esc would leave an empty page with no way back but a reload: the
    // page has nothing to show before someone signs in. Chrome lets a
    // second Esc close a dialog whatever cancel says, when nothing was
    // clicked or typed in between, so a close that closeAuthDialog did
    // not ask for opens the dialog again.
    $(id).addEventListener("cancel", (e) => e.preventDefault());
    $(id).addEventListener("close", () => {
      if ($(id).dataset.closing) delete $(id).dataset.closing;
      else $(id).showModal();
    });
  }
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
  // A field marked data-suggest has as placeholder what most boards print
  // or want, kept in English as the board prints it. → at the end of the
  // field, while what is typed starts it, fills in the rest, as a shell
  // completes a suggestion; anywhere else → moves the cursor as usual.
  document.querySelectorAll("input[data-suggest]").forEach((f) => {
    f.addEventListener("keydown", (e) => {
      if (e.key !== "ArrowRight" || e.shiftKey || e.ctrlKey || e.altKey || e.metaKey || e.isComposing) return;
      const hint = f.placeholder;
      const v = f.value;
      if (!hint || v === hint || !hint.startsWith(v) || f.selectionStart !== v.length || f.selectionEnd !== v.length) return;
      e.preventDefault();
      f.value = hint;
      f.setSelectionRange(hint.length, hint.length);
      f.dispatchEvent(new Event("input", { bubbles: true }));
    });
  });
  $("f-power").onchange = syncPowerFields;
  $("f-pdriver").onchange = syncPowerFields;
  $("power-cycle").onclick = () => {
    const tg = currentTarget();
    if (tg && confirm(t("Turn {name} off and on again? Whatever runs on it stops at once, like pulling the plug.", { name: tg.name }))) {
      powerAction("cycle", t("Power cycled"), tKey("Cycling…"));
    }
  };
  $("power-off").onclick = () => {
    const tg = currentTarget();
    if (tg && confirm(t("Turn {name} off? It stays off until someone turns it on again.", { name: tg.name }))) {
      powerAction("off", t("Power off"), tKey("Turning off…"));
    }
  };
  $("power-on").onclick = () => powerAction("on", t("Power on"), tKey("Turning on…"));
  $("f-hostkey-forget").onclick = () => {
    markDirty();
    state.hostKey = "";
    $("f-hostkey-row").hidden = true;
  };

  boot();

  // ---- startup & auth -------------------------------------------------------

  // boot picks who we are. A token in the URL wins; otherwise a stored
  // session or token; otherwise the setup dialog if the owner has no
  // password yet, or else the sign-in dialog. A setup code in the URL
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
    askLogin(stored ? () => t("Your sign-in has ended. Sign in again.") : "");
  }

  // SIGNED_OUT says why the sign-in dialog opened over unsaved changes,
  // and why what was asked failed.
  const SIGNED_OUT = tKey("Your sign-in has ended. Sign in again to keep your changes, then try again.");

  function fatal(err) {
    toast(t("Cannot reach benchhub: {error}", { error: err.message }), "error");
  }

  // dialogMessage is what the sign-in and setup dialogs say, as given to
  // askLogin and askSetup: a text, such as the server's error, or a
  // function that gives the page's own text in the current language, so
  // that a language switch can draw it again.
  const dialogMessage = { login: "", setup: "" };

  // renderDialogMessages shows dialogMessage in the sign-in and setup
  // dialogs, and the sign-in dialog's switch between password and token.
  function renderDialogMessages() {
    for (const which of ["login", "setup"]) {
      const m = dialogMessage[which];
      const text = typeof m === "function" ? m() : m || "";
      $(which + "-error").hidden = !text;
      $(which + "-error").textContent = text;
    }
    $("login-mode").textContent = $("login-token").hidden ? t("Use a token instead") : t("Use the password instead");
  }

  // authError is what the sign-in and setup dialogs say for a refused
  // sign-in or setup: the page's own text for the server's codes, so it
  // follows the page's language, else the server's message.
  function authError(err) {
    switch (err.code) {
      case "bad_login":
        return () => t("Wrong password.");
      case "bad_setup_code":
        return () => t("Wrong setup code. It is in the window benchhub started in, in setup-code.txt next to its configuration and, on Windows, behind Show setup code in the tray menu.");
      case "too_many_attempts":
        return () => t("Too many failed attempts. Try again in {n} seconds.", { n: err.retryAfter || 1 });
    }
    return err.message;
  }

  // closeAuthDialog closes the sign-in or setup dialog on purpose, which
  // its close listener then leaves closed.
  function closeAuthDialog(id) {
    $(id).dataset.closing = "1";
    $(id).close();
  }

  function askLogin(message) {
    if ($("setup").open) closeAuthDialog("setup");
    dialogMessage.login = message;
    renderDialogMessages();
    if (!$("login").open) $("login").showModal();
    loginFocus();
  }

  // askSetup opens the dialog that sets the owner's first password, with
  // the setup code filled in when the page came with one.
  function askSetup(code, message) {
    if (code) $("setup-code").value = code;
    dialogMessage.setup = message;
    renderDialogMessages();
    if (!$("setup").open) $("setup").showModal();
    if (!$("setup-code").value) $("setup-code").focus();
    else $("setup-pass").focus();
  }

  // onSetup sets the owner's password with the setup code, which signs
  // the page in as the owner. The server checks everything again.
  async function onSetup(e) {
    e.preventDefault();
    const code = $("setup-code").value.trim();
    const password = $("setup-pass").value;
    if (!code || !password) return askSetup("", () => t("Enter the setup code and a password."));
    if (password.length < MIN_PASSWORD) return askSetup("", () => t("The password needs at least {n} characters.", { n: MIN_PASSWORD }));
    if (password !== $("setup-pass2").value) return askSetup("", () => t("The two passwords are not the same."));
    let credential;
    try {
      credential = (await api("POST", "/api/v1/setup", { code, password })).token;
    } catch (err) {
      if (err.code === "setup_done") {
        // Someone else finished the setup first: sign in instead.
        for (const id of ["setup-code", "setup-pass", "setup-pass2"]) $(id).value = "";
        return askLogin(() => t("This hub's owner has a password already. Sign in with it."));
      }
      return askSetup("", authError(err));
    }
    state.token = credential;
    try {
      const me = await api("GET", "/api/v1/whoami");
      saveToken(credential);
      for (const id of ["setup-code", "setup-pass", "setup-pass2"]) $(id).value = "";
      closeAuthDialog("setup");
      start(me);
    } catch (err) {
      state.token = "";
      askSetup("", err.message);
    }
  }

  // setLoginMode switches the sign-in dialog between the owner's password
  // and a token.
  function setLoginMode(mode) {
    const token = mode === "token";
    $("login-password").hidden = token;
    $("login-token").hidden = !token;
    dialogMessage.login = "";
    renderDialogMessages();
    loginFocus();
  }

  function loginFocus() {
    $(!$("login-token").hidden ? "token" : "login-pass").focus();
  }

  // onLogin signs in with the owner's password, which starts a session,
  // or checks a token. Either is kept under TOKEN_KEY.
  async function onLogin(e) {
    e.preventDefault();
    let credential;
    state.token = "";
    if (!$("login-token").hidden) {
      credential = $("token").value.trim();
      const m = credential.match(/[#&?]token=([^&\s]+)/);
      if (m) credential = decodeURIComponent(m[1]);
      if (!credential) return askLogin(() => t("Enter your token."));
    } else {
      const password = $("login-pass").value;
      if (!password) return askLogin(() => t("Enter your password."));
      try {
        credential = (await api("POST", "/api/v1/login", { password })).token;
      } catch (err) {
        $("login-pass").value = "";
        return askLogin(authError(err));
      }
    }
    state.token = credential;
    try {
      const me = await api("GET", "/api/v1/whoami");
      saveToken(credential);
      $("login-pass").value = "";
      $("token").value = "";
      if (state.you) {
        // Signed in again over a page with unsaved changes. The same
        // owner or agent carries on where they were; another starts afresh.
        if (!sameActor(me.actor, state.self)) {
          state.dirty = false;
          return location.reload();
        }
        closeAuthDialog("login");
        return toast(t("Signed in again. Your changes are still here; save them again."));
      }
      closeAuthDialog("login");
      start(me);
    } catch (err) {
      state.token = "";
      askLogin(err.status === 401 ? () => t("That token was not accepted.") : err.message);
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
    state.hubId = me.hub_id || "";
    state.owner = !!me.owner;
    state.ble.allowed = !!me.ble;
    state.version = me.version;
    document.querySelectorAll(".owner-only").forEach((n) => (n.hidden = !state.owner));
    renderWhoami();
    // Hidden until here so that the sign-in and setup dialogs open over a
    // bar with nothing to sign out of; whoever is signed in can always.
    $("sign-out").hidden = false;
    await refreshTargets();
    if (state.owner) {
      loadUpdate();
      // benchhub checks GitHub once a day; look at what it found now and then.
      setInterval(loadUpdate, 30 * 60 * 1000);
      loadHealth();
      setInterval(loadHealth, 30 * 1000);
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

  // renderWhoami shows who is signed in, in the top bar.
  function renderWhoami() {
    const me = state.self;
    if (!me) return;
    $("whoami").textContent = t("Signed in as {name}", { name: me.name });
    const vars = { name: me.name, version: state.version };
    $("whoami").title = state.owner ? t("{name} (owner of this hub) · {version}", vars) : t("{name} (AI agent) · {version}", vars);
  }

  // sameActor says a and b are the same owner or agent: actors are told
  // apart by kind, ID and the hub they come from, never by name, which
  // may change.
  function sameActor(a, b) {
    return !!a && !!b && a.kind === b.kind && (a.id || "") === (b.id || "") && (a.origin_id || "") === (b.origin_id || "");
  }

  // ---- pages and addresses ----------------------------------------------------
  //
  // Each tab is a page with an address in the URL fragment, #/page/more, so
  // that Back and Forward move between pages and a link opens one.

  // PAGES are the tabs, in their order on the bar.
  const PAGES = ["console", "devices", "add", "connect", "settings", "bluetooth"];

  // mayOpen says whether the page may be shown: the console always,
  // Bluetooth when the bench has it, the rest only to the owner.
  function mayOpen(page) {
    if (page === "console") return true;
    if (page === "bluetooth") return state.ble.supported;
    return PAGES.includes(page) && state.owner;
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
    // A token shown once is gone once Settings is left.
    if (page !== "settings") {
      hideAgentToken();
      hideOwnerToken();
    }
    // The editor of a new device is part of Add device, but sits on the
    // Devices page with the editor of the others.
    showPage(page, page === "add" && parts[1] === "device" ? "devices" : page);
    if (page === "console") {
      const name = safeDecode(parts[1] || "");
      const named = state.targets.some((tg) => tg.name === name) && name;
      select(named || (currentTarget() ? state.current : state.targets[0]?.name));
    } else if (page === "devices") {
      showDevices(parts);
    } else if (page === "add") {
      showAdd(parts);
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
    if (!confirm(t("Discard your changes?"))) return false;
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
    else setFull(false);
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
    if (down && down.name === state.current && !state.targets.some((tg) => tg.name === down.name)) {
      state.targets.push({ ...down.board, linkDown: true });
    }
    if (state.owner) pollMesh();
    if (retry) {
      retry.terminate();
      retry = null;
    }
    if (reloadIfUpdated()) return;
    noteCrashes();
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
    if (!$("agent-token-box").hidden) return false;
    location.reload();
    return true;
  }

  function currentTarget() {
    return state.targets.find((tg) => tg.name === state.current);
  }

  // ---- crashes --------------------------------------------------------------
  //
  // A board's status says when its firmware crashed last. The device list
  // marks the board until this browser has shown its console since.

  const CRASHES_KEY = "benchhub.crashes.seen";

  // seenCrashes are the crashes this browser has shown: board name to the
  // time of the crash.
  function seenCrashes() {
    try {
      const v = JSON.parse(recall(CRASHES_KEY) || "{}");
      return v && typeof v === "object" ? v : {};
    } catch (_) {
      return {};
    }
  }

  // noteCrashes takes the crash of the board whose console is on screen as
  // seen, and tells of one that happened to another board while the page
  // was open: at most once a minute for a board that keeps crashing.
  function noteCrashes() {
    const seen = seenCrashes();
    let changed = false;
    for (const tg of state.targets) {
      const time = tg.last_crash ? tg.last_crash.time : "";
      const before = state.crashes.get(tg.name);
      state.crashes.set(tg.name, { time, told: before ? before.told : 0 });
      if (!time || seen[tg.name] === time) continue;
      if (state.page === "console" && tg.name === state.current && !document.hidden) {
        seen[tg.name] = time;
        changed = true;
      } else if (before && before.time !== time && Date.now() - before.told > 60000) {
        state.crashes.get(tg.name).told = Date.now();
        toast(t("{name} crashed: {text}", { name: tg.name, text: tg.last_crash.text }), "error");
      }
    }
    if (changed) remember(CRASHES_KEY, JSON.stringify(seen));
  }

  // crashMark is a red mark for the first of boards with a crash nobody has
  // seen here, or null.
  function crashMark(boards) {
    const seen = seenCrashes();
    const tg = boards.find((b) => b.last_crash && seen[b.name] !== b.last_crash.time);
    if (!tg) return null;
    const c = tg.last_crash;
    const mark = el("span", "crash-mark", "!");
    mark.title = t("{name} crashed at {time} on {console}: {text}", { name: tg.name, time: new Date(c.time).toLocaleString(), console: c.console, text: c.text });
    mark.setAttribute("role", "img");
    mark.setAttribute("aria-label", mark.title);
    return mark;
  }

  function renderDeviceList() {
    // Without devices the list stays empty: the console page says so. A
    // bench that reaches no other hub lists its devices without heads;
    // under heads, each hub's boards can be folded away.
    const groups = hubGroups();
    if (!groups.some((g) => g.hub)) {
      showNodes($("device-list"), state.targets.map((tg) => deviceItem(tg)));
      return;
    }
    const folded = foldedHubs();
    showNodes($("device-list"), groups.flatMap((g) => folded.has(g.hub) ? [sideGroupHead(g, true)]
      : [sideGroupHead(g, false), ...g.boards.map((tg) => deviceItem(tg))]));
  }

  // foldedHubs are the hubs whose boards the device list folds away, as
  // this browser remembers them: their names, "" for this hub.
  function foldedHubs() {
    try {
      const v = JSON.parse(recall("benchhub.side.collapsed") || "[]");
      return new Set(Array.isArray(v) ? v.filter((h) => typeof h === "string") : []);
    } catch (_) {
      return new Set();
    }
  }

  // sideGroupHead is a group's head in the device list: a button that
  // folds the hub's boards away or shows them again. A folded head says
  // how many boards it holds, and is marked when the open board is one of
  // them.
  function sideGroupHead(g, folded) {
    const head = groupHead(g, "dev-group");
    const holdsCurrent = folded && g.boards.some((tg) => tg.name === state.current);
    const b = el("button", head.className + (folded ? " collapsed" : "") + (holdsCurrent ? " current" : ""));
    b.type = "button";
    b.dataset.hub = g.hub;
    b.setAttribute("aria-expanded", String(!folded));
    const chev = svgIcon("M4 6l4 4 4-4");
    chev.classList.add("fold");
    b.append(chev, ...head.childNodes);
    const crashed = folded && crashMark(g.boards);
    if (crashed) b.append(crashed);
    if (folded && g.boards.length) b.append(el("span", "count", String(g.boards.length)));
    b.title = [head.title, folded ? t("Show this hub's devices") : t("Hide this hub's devices")].filter(Boolean).join("\n");
    b.onclick = () => {
      const set = foldedHubs();
      if (!set.delete(g.hub)) set.add(g.hub);
      remember("benchhub.side.collapsed", set.size ? JSON.stringify([...set]) : null);
      renderDeviceList();
      // The head was drawn anew: keep the keyboard on it.
      [...$("device-list").querySelectorAll("button.dev-group")].find((x) => x.dataset.hub === g.hub)?.focus();
    };
    return b;
  }

  // localTargets are this hub's own boards: the ones it sets up, shares
  // and opens ports for.
  function localTargets() {
    return state.targets.filter((tg) => !tg.hub);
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
    for (const tg of state.targets) {
      const g = of(tg.hub || "");
      g.boards.push(tg);
      if (tg.path) g.path = tg.path;
      if (tg.linkDown) g.down ||= tKey("link down");
    }
    for (const h of state.hubs) {
      if (h.state === "ok") continue;
      const g = of(h.name);
      if (h.path && h.path.length) g.path = h.path;
      g.down = h.state === "conflict" ? tKey("two hubs have this name") : tKey("not answering");
      g.error = h.error || "";
    }
    return groups.filter((g) => g.hub || g.boards.length);
  }

  // groupHead is the head of a group of hubGroups: the hub's name and how
  // many hops away it is, with the path as its title, or why it is greyed.
  function groupHead(g, cls) {
    const head = el("div", cls + (g.down ? " off" : ""));
    if (!g.hub) {
      head.append(el("span", "hub", state.hub || t("This hub")), el("span", "hops", t("this hub")));
      return head;
    }
    const n = g.path.length;
    head.append(el("span", "hub", g.hub), el("span", "hops", g.down ? t(g.down) : n === 1 ? t("1 hop") : t("{n} hops", { n })));
    head.title = g.down ? g.error || `${g.hub}: ${t(g.down)}` : [state.hub, ...g.path].filter(Boolean).join(" → ");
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

  // deviceItem is a device's row in the device list: its button, and
  // beside it, shown on hover, one that copies the device's name, the one
  // agents use (hub/board for a board of another hub). Buttons do not
  // nest, and a click on the copy button must not switch devices.
  function deviceItem(tg) {
    const box = el("div", "device-item");
    const label = t("Copy the name {name}", { name: tg.name });
    const b = el("button", "icon-btn device-copy");
    b.type = "button";
    b.title = label;
    b.setAttribute("aria-label", label);
    const icon = () => svgIcon("M5.5 5.5h7v7h-7zM3.5 10.5v-7h7");
    b.append(icon());
    b.onclick = async () => {
      // writeClipboard must run while the click is handled.
      if (!(await writeClipboard(tg.name))) {
        toast(t("The browser did not let the page copy. The name is {name}.", { name: tg.name }), "error");
        return;
      }
      b.replaceChildren(svgIcon("M3.5 8.5l3 3 6-7"));
      b.title = t("Copied");
      setTimeout(() => {
        b.replaceChildren(icon());
        b.title = label;
      }, 1500);
    };
    box.append(deviceButton(tg), b);
    return box;
  }

  // deviceButton is a device's row in the list and in the header's menu.
  function deviceButton(tg, role) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "device";
    if (role) b.setAttribute("role", role);
    b.setAttribute("aria-current", String(tg.name === state.current));
    const p = tg.probe;
    const real = tg.consoles.filter((x) => x.driver !== "rtt" && mayWatch(x));
    const more = real.length > 1 ? ` +${real.length - 1}` : "";
    const sub = [real[0] && connectionText(real[0], false) + more, p && probeName(p) + " " + p.device].filter(Boolean).join(" · ");
    const name = el("span", "name", tg.name);
    const crashed = crashMark([tg]);
    if (crashed) name.prepend(crashed);
    b.append(deviceDot(tg).dot, name, controlBadge(tg.control, tg.hub || ""), el("span", "sub", sub));
    b.onclick = () => {
      select(tg.name);
      $("app").classList.remove("nav-open");
      focusTerm();
    };
    return b;
  }

  // deviceDot is a device's status: {dot, word}, the dot with the status as
  // its title and the status as a short word for the Devices page. The dot
  // is green when one of the device's consoles is open, or its probe is
  // ready when it has no console.
  function deviceDot(tg) {
    if (tg.linkDown) {
      const dot = el("span", "dot off");
      dot.title = t("The link to {hub} is down", { hub: tg.hub });
      return { dot, word: t("Link down") };
    }
    const c = tg.consoles[0];
    const p = tg.probe;
    const open = tg.consoles.filter((x) => x.connected);
    const ok = c ? open.length > 0 : p && p.state === "ready";
    // While a port is still being opened, the device is on its way, not
    // failing.
    const waiting = c && !open.length && tg.connected && PORT_WAITING.has(c.state);
    const dot = el("span", "dot" + (!tg.connected ? " off" : ok ? " ok" : waiting ? " wait" : ""));
    dot.title = !tg.connected ? t("Disconnected")
      : c ? (open.length ? (open.length === tg.consoles.length ? t("Port open") : t("Open: {names}", { names: open.map((x) => x.name).join(", ") })) : portLabel(c).title || portLabel(c).text)
        : ok ? t("Probe connected") : (p && p.last_error) || t("Probe not connected");
    const word = !tg.connected ? t("Disconnected") : ok ? t("Connected") : waiting ? t("Opening…") : c ? t("Port not open") : t("Probe not connected");
    return { dot, word };
  }

  // renderDeviceRows fills the Devices page: a row per device that leads
  // to its settings.
  function renderDeviceRows() {
    const box = $("devices-rows");
    if (!state.targets.length) {
      showNodes(box, [el("div", "dev-none", t("No devices yet. Add one from the Add device tab."))]);
      return;
    }
    const groups = hubGroups();
    const heads = groups.some((g) => g.hub);
    showNodes(box, groups.flatMap((g) => [...(heads ? [groupHead(g, "dev-group-row")] : []), ...g.boards.map(deviceRow)]));
  }

  // deviceRow is a device's row on the Devices page. A board of another
  // hub leads to a page that says where its settings are.
  function deviceRow(tg) {
    const row = el("a", "dev-row");
    row.href = `#/devices/${encodeURIComponent(tg.name)}/general`;
    const { dot, word } = deviceDot(tg);
    const sub = el("span", "dev-sub");
    sub.append(dot, el("span", "", [word, tg.description].filter(Boolean).join(" · ")));
    const text = el("span", "dev-text");
    text.append(el("span", "dev-name", tg.name), sub);
    const cons = el("span", "dev-cons");
    for (const c of tg.consoles) {
      const chip = el("span", "chip");
      chip.append(el("b", "", c.name), " " + driverWord(c.driver));
      chip.title = connectionText(c, true);
      cons.appendChild(chip);
    }
    if (!tg.consoles.length) cons.appendChild(el("span", "chip", t("no console")));
    const ctl = controlBadge(tg.control, tg.hub || "");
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

  // driverWord names how a console is reached, as the Devices page shows
  // it: the protocol, or a serial port.
  function driverWord(driver) {
    return driver === "serial" ? t("serial") : driver;
  }

  // connectionText describes how a console is reached.
  function connectionText(c, long) {
    if (c.driver === "ssh") return "ssh " + c.port;
    if (c.driver === "rtt") return c.port;
    return [c.port, c.baud && (long ? t("{baud} baud", { baud: c.baud }) : c.baud)].filter(Boolean).join(" · ");
  }

  // controlBadge sums up who holds a device: Free, the holder when one
  // actor holds all that is held, or Shared when several hold parts of it.
  // hub is the board's hub, "" for this hub's own.
  function controlBadge(ctl, hub) {
    const b = el("span", "badge");
    const holders = holdersOf(ctl);
    if (!holders.length) {
      b.textContent = t("Free");
    } else if (holders.length > 1) {
      b.textContent = t("Shared");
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
    noteCrashes();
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
    const tg = currentTarget();
    const has = !!tg;
    $("control-cluster").hidden = !has;
    $("key-cluster").hidden = !has;
    $("view-cluster").hidden = !has;
    $("port-state").hidden = !has;
    $("crumb").hidden = !has;
    $("show-notes").hidden = !has || !tg.has_notes;
    $("device-switch").disabled = state.targets.length < 2;
    if (!has) {
      $("conn").hidden = true;
      $("device-name").textContent = "benchhub";
      $("device-meta").textContent = "";
      return;
    }
    const c = currentConsole(tg) || {};
    // A board of another hub is set up there.
    $("edit-device").hidden = !state.owner || !!tg.hub;
    $("device-name").textContent = tg.name;
    $("device-meta").textContent = connectionText(c, true);
    $("key-cluster").hidden = !tg.consoles.length;
    // Several panes show their ports' states themselves.
    $("port-state").hidden = !tg.consoles.length || !tg.connected || state.panes.length > 1;
    $("break").hidden = c.driver === "rtt";
    // A serial console sends a file to a bootloader; an SSH console copies
    // it to a path on the board.
    $("send-file").hidden = c.driver !== "serial" && c.driver !== "ssh";
    $("send-file").textContent = c.driver === "ssh" ? t("Copy file…") : t("Send file…");
    $("send-file").title = c.driver === "ssh"
      ? t("Copy a file to a path on the board over SSH, beside the shell")
      : t("Send a file to the bootloader over this serial line (Kermit or YMODEM)");
    $("flash-chip").hidden = !c.flasher;
    if (tg.consoles.length) setPort(c);
    renderConnection(tg);
    setControl(tg.control, true);
    renderSubBar(tg);
    renderPanes(tg);
  }

  // currentConsole is the console in the focused pane: the one chosen, or
  // else the first the user may watch.
  function currentConsole(tg) {
    if (!tg) return null;
    return tg.consoles.find((c) => c.name === focusedPane()?.console) || tg.consoles.find(mayWatch) || null;
  }

  // mayWatch says the user may watch console c. The server refuses the
  // stream of any other console, so the page does not open it.
  function mayWatch(c) {
    return !!c && c.your_level !== "none";
  }

  const NOT_WATCHABLE = tKey("You may not watch this console");

  // renderSubBar shows console tabs (when a device has several and one
  // pane shows them: several panes have a picker each), the layout menu, and
  // the debug probe's state and actions.
  function renderSubBar(tg) {
    const tabs = $("console-tabs");
    tabs.replaceChildren();
    tabs.hidden = state.panes.length > 1;
    if (tg.consoles.length > 1 && !tabs.hidden) {
      const cur = currentConsole(tg);
      for (const c of tg.consoles) {
        const b = el("button", "", c.name);
        b.type = "button";
        b.setAttribute("role", "tab");
        b.setAttribute("aria-selected", String(c === cur));
        b.title = connectionText(c, true);
        if (!mayWatch(c)) {
          // aria-disabled rather than disabled, so the title still shows.
          b.setAttribute("aria-disabled", "true");
          b.title = t(NOT_WATCHABLE);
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
    const offered = layoutsFor(tg);
    $("layout-wrap").hidden = offered.length < 2 || narrow.matches;
    $("layout-btn").replaceChildren(layoutIcon(state.layout), el("span", "caret", "▾"));
    const p = tg.probe;
    $("probe-box").hidden = !p;
    $("power-box").hidden = !tg.power;
    $("sub-bar").hidden = !p && !tg.power && tg.consoles.length < 2;
    if (p) renderProbe(tg, p);
    if (tg.power) renderPower(tg, tg.power);
    fitSoon();
  }

  function renderPower(tg, p) {
    $("power-label").title = `${p.where || t("relay")} · ${p.driver === "hid" ? t("USB HID relay") : t("serial relay")}`;
    const pill = $("power-state");
    let text, cls, title = "";
    if (state.powerBusy) {
      text = t(state.powerBusy);
      cls = "busy";
    } else if (p.state === "on") {
      text = t("On");
      cls = "ok";
    } else if (p.state === "off") {
      text = t("Off");
      cls = "bad";
    } else {
      text = t("Unknown");
      cls = "";
      title = t("This relay cannot be read back, and benchhub has not switched it since it started. The board is most likely on.");
    }
    pill.className = "pill " + cls;
    pill.textContent = text;
    pill.title = title;
    $("power-error").hidden = !p.last_error;
    $("power-error").textContent = p.last_error || "";
    $("power-error").title = p.last_error || "";
    $("power-actions").hidden = readOnly(tg);
    const blocked = othersText() || (!tg.connected ? t("Connect the device first") : "");
    for (const id of ["power-cycle", "power-off", "power-on"]) {
      const b = $(id);
      b.disabled = !!blocked || !!state.powerBusy;
      b.dataset.title ??= staticAttr(b, "title");
      b.title = blocked || t(b.dataset.title);
    }
    $("power-on").hidden = p.state === "on";
    $("power-off").hidden = p.state === "off";
    $("power-cycle").hidden = p.state === "off";
    offerBoard($("power-take"), tg);
  }

  // powerAction switches the board's supply. It needs the whole board,
  // which people take on the fly when nobody else holds any part of it.
  async function powerAction(op, done, busy) {
    const tg = currentTarget();
    if (!tg || !tg.power) return;
    state.powerBusy = busy;
    renderPower(tg, tg.power);
    try {
      await api("POST", `/api/v1/targets/${encodeURIComponent(tg.name)}/power/${op}`);
      toast(done);
    } catch (err) {
      toast(err.message, "error");
    } finally {
      state.powerBusy = "";
      await refreshTargets();
    }
  }

  // PROBE_BUSY names what a probe is busy with, as the server reports it.
  const PROBE_BUSY = { flashing: tKey("Flashing…"), erasing: tKey("Erasing…") };

  // probeName is what the probe's software is called.
  function probeName(p) {
    return p.driver === "openocd" ? "OpenOCD" : "J-Link";
  }

  // probeBusyText says what a probe or core is busy with, from the
  // server's words.
  function probeBusyText(busy) {
    let m;
    if ((m = /^(flashing|erasing) \(core (.+)\)$/.exec(busy))) {
      return m[1] === "flashing" ? t("Flashing core {core}…", { core: m[2] }) : t("Erasing core {core}…", { core: m[2] });
    }
    if ((m = /^the J-Link is working on core (.+)$/.exec(busy))) return t("J-Link on {core}", { core: m[1] });
    return PROBE_BUSY[busy] ? t(PROBE_BUSY[busy]) : busy.charAt(0).toUpperCase() + busy.slice(1) + "…";
  }

  // onTurn tells whether a core waits only because another core of its
  // probe has the J-Link: a call on it takes the J-Link back.
  const onTurn = (p) => /^the J-Link is working on core /.test(p.busy || "");

  // probePill is the state pill of a probe or one of its cores; mine
  // tells whether this page's own work (state.probeBusy) is on it.
  function probePill(tg, p, mine) {
    if (mine && state.probeBusy) return { text: t(state.probeBusy), cls: "busy", title: "" };
    if (onTurn(p)) {
      const core = p.busy.replace(/^the J-Link is working on core /, "");
      return { text: probeBusyText(p.busy), cls: "busy", title: t("The J-Link is working on core {core}; using this core takes it back.", { core }) };
    }
    if (p.busy) return { text: probeBusyText(p.busy), cls: "busy", title: "" };
    if (p.debugger) return { text: t("Debugging"), cls: "halted", title: t("{who} has a debugger attached.", { who: p.debugger }) };
    if (!tg.connected || p.state === "disconnected") {
      return { text: t("Disconnected"), cls: "", title: t("Connect the device to use the probe. While disconnected, other programs may use it.") };
    }
    if (p.state === "standby") {
      return { text: t("Standby"), cls: "", title: t("Waits for its turn on the J-Link: using this core takes the J-Link from the main core until this core has been idle for a while.") };
    }
    if (p.state === "ready") {
      return { text: p.run === "halted" ? t("Halted") : p.run === "running" ? t("Running") : t("Connected"), cls: p.run === "halted" ? "halted" : "ok", title: "" };
    }
    if (p.state === "error") return { text: t("Not connected"), cls: "bad", title: p.last_error || "" };
    return { text: t("Connecting…"), cls: "busy", title: "" };
  }

  // probeCore is the core board tg's probe panel shows: the one chosen in
  // its switcher, or main.
  function probeCore(tg) {
    const c = state.probeCore[tg.name];
    return c && (tg.probe?.cores || []).some((x) => x.name === c) ? c : "main";
  }

  // renderProbeCores draws the switcher of a probe that reaches several
  // cores: a tab per core with its state.
  function renderProbeCores(tg, p) {
    const box = $("probe-cores");
    const cores = p.cores || [];
    box.hidden = !cores.length;
    const chosen = probeCore(tg);
    box.replaceChildren(...cores.map((c) => {
      const pill = probePill(tg, c, c.name === chosen);
      const b = el("button", "btn small core-tab");
      b.type = "button";
      b.setAttribute("role", "tab");
      b.setAttribute("aria-selected", String(c.name === chosen));
      b.title = [c.device, pill.title].filter(Boolean).join(" · ");
      b.append(el("span", "", c.name), el("span", "pill " + pill.cls, pill.text));
      b.onclick = () => {
        state.probeCore[tg.name] = c.name;
        renderProbe(tg, tg.probe);
      };
      return b;
    }));
  }

  function renderProbe(tg, probe) {
    renderProbeCores(tg, probe);
    const core = probeCore(tg);
    // The panel shows the chosen core: the probe's own status for the
    // main core, otherwise the core's over the probe's.
    const p = core === "main" ? probe
      : { ...probe, busy: "", debugger: "", last_error: "", gdb_port: 0, ...probe.cores.find((c) => c.name === core) };
    const label = $("probe-label");
    label.replaceChildren(probeName(p) + " ", el("b", "", p.device));
    label.title = [p.interface, p.serial && t("S/N {serial}", { serial: p.serial }), p.software, p.flasher && t("Flashes with {flasher}", { flasher: p.flasher })]
      .filter(Boolean).join(" · ");
    const pill = $("probe-state");
    const { text, cls, title } = probePill(tg, p, true);
    pill.className = "pill " + cls;
    pill.textContent = text;
    pill.title = title;
    // With several cores, their tabs show each one's state.
    pill.hidden = !!probe.cores?.length;
    $("probe-error").hidden = p.state !== "error" || !p.last_error;
    $("probe-error").textContent = p.last_error || "";
    $("probe-error").title = p.last_error || "";
    const viewer = readOnly(tg);
    $("probe-actions").hidden = viewer;
    const blocked = othersText();
    // A core in standby, or waiting while another core has the J-Link,
    // takes the J-Link when used.
    const usable = p.state === "ready" || p.state === "standby" || onTurn(p);
    const ready = usable && !state.probeBusy && (!p.busy || onTurn(p)) && !p.debugger;
    for (const id of ["probe-flash", "probe-reset", "probe-halt", "probe-go", "probe-erase"]) {
      const b = $(id);
      b.disabled = !ready || !!blocked;
      b.dataset.title ??= staticAttr(b, "title");
      b.title = blocked || (!tg.connected ? t("Connect the device first") : p.debugger ? t("A debugger is attached") : !ready ? t("The probe is not ready") : t(b.dataset.title));
    }
    $("probe-halt").hidden = p.run === "halted";
    $("probe-go").hidden = p.run !== "halted";
    offerBoard($("probe-take"), tg);
    $("probe-memory").disabled = !usable || !!p.debugger;
    // A person's own GDB attaches to this port; clicking copies the command.
    const gdb = $("probe-gdb");
    // GDB attaches on the probe's own PC: the port of another hub's board
    // is a port there, and here it may be one of this hub's boards.
    gdb.hidden = !p.gdb_port || viewer || !!tg.hub || !state.owner;
    if (p.gdb_port) {
      gdb.textContent = p.debugger ? t("Debugger attached") : "GDB :" + p.gdb_port;
      gdb.title = p.debugger
        ? t("{who} has a debugger attached. benchhub and agents get the probe back when it disconnects.", { who: p.debugger })
        : sentences(t("Attach your own GDB: target remote localhost:{port} (click to copy).", { port: p.gdb_port }),
          t("From another computer, tunnel through benchhub's SSH server first: {command}.", { command: `ssh -p <ssh port> -N -L ${p.gdb_port}:${core === "main" ? "gdb" : "gdb-" + core}:1 ${tg.name}@<this PC>` }),
          t("Attaching takes the whole board, and is refused while anyone else holds part of it; agents cannot use the probe meanwhile."));
      gdb.onclick = () => copy(`target remote localhost:${p.gdb_port}`, gdb);
    }
  }

  // probePath is the URL of a probe call on board tg: rest after the
  // probe's path, on core, which is the core the panel shows unless the
  // call is the probe's own (an upload): pass "main" then.
  function probePath(tg, rest = "", core = probeCore(tg)) {
    const base = `/api/v1/targets/${encodeURIComponent(tg.name)}/probe`;
    return core === "main" ? base + rest : base + "/cores/" + encodeURIComponent(core) + rest;
  }

  // probeAction runs a probe operation. It needs the whole board, which
  // people take on the fly when nobody else holds any part of it.
  async function probeAction(op, body, done, busy) {
    const tg = currentTarget();
    if (!tg || !tg.probe) return;
    state.probeBusy = busy || tKey("Working…");
    renderProbe(tg, tg.probe);
    try {
      await api("POST", probePath(tg, "/" + op), body);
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
    // An SSH console copies it to a path on the board, whatever else the
    // board has.
    const serialOnly = (tg) => !tg.probe && (currentConsole(tg) || {}).driver === "serial";
    $("stage").addEventListener("dragover", (e) => {
      const tg = currentTarget();
      const ssh = sshConsole();
      if (!tg || !(ssh || tg.probe || serialOnly(tg)) || readOnly(tg) || !e.dataTransfer.types.includes("Files")) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = "copy";
      hint.textContent = ssh
        ? t("Drop the file to copy it to the board over SSH")
        : tg.probe
          ? t("Drop the firmware to flash it (.hex, .elf, .bin or .srec)")
          : t("Drop the file to send it to the bootloader over this console");
      hint.hidden = false;
    });
    hint.addEventListener("dragleave", () => (hint.hidden = true));
    hint.addEventListener("drop", (e) => {
      e.preventDefault();
      hint.hidden = true;
      const file = e.dataTransfer.files[0];
      const tg = currentTarget();
      if (file && sshConsole()) return openPut(e.dataTransfer.files);
      if (file && tg && serialOnly(tg)) return openSend(e.dataTransfer.files);
      if (!file || !tg || !tg.probe) return;
      if (!FIRMWARE.test(file.name)) return toast(t("{file} is not a firmware file (.hex, .elf, .bin or .srec)", { file: file.name }), "error");
      if ($("probe-flash").disabled) return toast($("probe-flash").title, "error");
      const core = probeCore(tg);
      const ask = core === "main" ? t("Flash {file} to {name}?", { file: file.name, name: tg.name })
        : t("Flash {file} to core {core} of {name}? The main core restarts with it.", { file: file.name, core, name: tg.name });
      if (!confirm(ask)) return;
      flashFile(file, true);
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
    const time = secs < 90 ? t("{n} s", { n: secs }) : t("{n} min", { n: Math.round(secs / 60) });
    p.textContent = t("{file}: {bytes} bytes, about {time} at {baud} baud.", { file: file.name, bytes: file.size.toLocaleString(), time, baud: c.baud });
  }

  function setSending(on) {
    for (const id of ["s-file", "s-protocol", "s-command", "s-go"]) $(id).disabled = on;
    $("s-cancel").textContent = on ? t("Stop") : t("Close");
  }

  async function onSendFile(e) {
    e.preventDefault();
    const tg = currentTarget();
    const c = currentConsole(tg);
    const file = $("s-file").files[0];
    if (!tg || !c || !file || state.sendAbort) return;
    $("send-error").hidden = true;
    const abort = (state.sendAbort = new AbortController());
    setSending(true);
    const status = $("s-status");
    status.hidden = false;
    status.textContent = t("Uploading to benchhub…");
    $("s-bar").style.width = "0";
    $("s-progress").hidden = false;
    const base = `/api/v1/targets/${encodeURIComponent(tg.name)}`;
    // The transfer is one long request; the progress comes from the
    // device's status.
    const poll = setInterval(async () => {
      try {
        const now = await api("GET", base);
        const tr = (now.consoles.find((x) => x.name === c.name) || {}).transfer;
        if (!tr || !tr.total) return;
        $("s-bar").style.width = `${(tr.sent * 100) / tr.total}%`;
        status.textContent = t("{sent} of {total} bytes", { sent: tr.sent.toLocaleString(), total: tr.total.toLocaleString() });
      } catch (_) {}
    }, 1000);
    try {
      const up = await api("POST", `${base}/files?name=${encodeURIComponent(file.name)}`, file, abort.signal);
      status.textContent = t("Waiting for the device…");
      const r = await api("POST", `${base}/consoles/${encodeURIComponent(c.name)}/send`,
        { protocol: $("s-protocol").value, file_id: up.id, command: $("s-command").value.trim() }, abort.signal);
      $("s-bar").style.width = "100%";
      status.textContent = t("Sent {bytes} bytes in {seconds} s ({rate} bytes/s).", {
        bytes: r.bytes.toLocaleString(),
        seconds: r.seconds < 10 ? r.seconds.toFixed(1) : Math.round(r.seconds),
        rate: Math.round(r.bytes / Math.max(r.seconds, 0.001)).toLocaleString(),
      });
      toast(t("Sent {file}", { file: file.name }));
    } catch (err) {
      status.hidden = true;
      formError("send-error", err.name === "AbortError" ? t("Stopped. The bootloader was told to give up; press Enter in the terminal to see its prompt.") : err.message);
    } finally {
      clearInterval(poll);
      state.sendAbort = null;
      setSending(false);
      focusTerm();
    }
  }

  // sshConsole is the console shown in the pane clicked last, if it is an
  // SSH console: files are copied over those.
  function sshConsole() {
    const c = currentConsole(currentTarget());
    return c && c.driver === "ssh" ? c : null;
  }

  // openPut shows the dialog that copies a file to a path on the board.
  // files is set when a file was dropped on the terminal.
  function openPut(files) {
    if (state.putAbort) return $("put-dialog").showModal();
    $("put-error").hidden = true;
    $("pf-status").hidden = true;
    $("pf-file").value = "";
    if (files) {
      $("pf-file").files = files;
      $("pf-file").onchange();
    }
    setPutting(false);
    $("put-dialog").showModal();
  }

  function setPutting(on) {
    for (const id of ["pf-file", "pf-path", "pf-exec", "pf-go"]) $(id).disabled = on;
    $("pf-cancel").textContent = on ? t("Stop") : t("Close");
  }

  async function onPutFile(e) {
    e.preventDefault();
    const tg = currentTarget();
    const c = sshConsole();
    const file = $("pf-file").files[0];
    const path = $("pf-path").value.trim();
    if (!tg || !c || !file || !path || state.putAbort) return;
    $("put-error").hidden = true;
    const abort = (state.putAbort = new AbortController());
    setPutting(true);
    const status = $("pf-status");
    status.hidden = false;
    status.textContent = t("Uploading to benchhub…");
    const base = `/api/v1/targets/${encodeURIComponent(tg.name)}`;
    try {
      const up = await api("POST", `${base}/files?name=${encodeURIComponent(file.name)}`, file, abort.signal);
      status.textContent = t("Copying to the board…");
      const r = await api("POST", `${base}/consoles/${encodeURIComponent(c.name)}/put`,
        { file_id: up.id, path, mode: $("pf-exec").checked ? "755" : "" }, abort.signal);
      status.textContent = r.checked === "md5"
        ? t("Copied {bytes} bytes to {path}; the board's copy has the same md5 ({md5}).", { bytes: r.bytes.toLocaleString(), path: r.path, md5: r.md5 })
        : t("Copied {bytes} bytes to {path}; the board has no md5sum, so only the size was checked.", { bytes: r.bytes.toLocaleString(), path: r.path });
      toast(t("Copied {file} to {path}", { file: file.name, path: r.path }));
    } catch (err) {
      status.hidden = true;
      formError("put-error", err.name === "AbortError" ? t("Stopped. The file on the board was left as it was.") : err.message);
    } finally {
      state.putAbort = null;
      setPutting(false);
    }
  }

  // openGet shows the dialog that downloads a file of the board.
  function openGet() {
    if (state.getAbort) return $("get-dialog").showModal();
    $("get-error").hidden = true;
    $("gf-status").hidden = true;
    setGetting(false);
    $("get-dialog").showModal();
    $("gf-path").focus();
  }

  function setGetting(on) {
    for (const id of ["gf-path", "gf-go"]) $(id).disabled = on;
    $("gf-cancel").textContent = on ? t("Stop") : t("Close");
  }

  async function onGetFile(e) {
    e.preventDefault();
    const tg = currentTarget();
    const c = sshConsole();
    const path = $("gf-path").value.trim();
    if (!tg || !c || !path || state.getAbort) return;
    $("get-error").hidden = true;
    const abort = (state.getAbort = new AbortController());
    setGetting(true);
    const status = $("gf-status");
    status.hidden = false;
    status.textContent = t("Reading the file on the board…");
    try {
      const r = await apiFile(`/api/v1/targets/${encodeURIComponent(tg.name)}/consoles/${encodeURIComponent(c.name)}/get`, { path }, abort.signal);
      const name = path.split("/").pop() || "file";
      const url = URL.createObjectURL(r.blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = name;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 60000);
      status.textContent = t("Downloaded {path}: {bytes} bytes, md5 {md5}.", { path, bytes: r.blob.size.toLocaleString(), md5: r.md5 || "?" });
    } catch (err) {
      status.hidden = true;
      formError("get-error", err.name === "AbortError" ? t("Stopped.") : err.message);
    } finally {
      state.getAbort = null;
      setGetting(false);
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
    $("fl-cancel").textContent = on ? t("Stop") : t("Close");
  }

  async function onFlash(e) {
    e.preventDefault();
    const tg = currentTarget();
    const c = currentConsole(tg);
    if (!tg || !c || state.flashAbort) return;
    $("flash-error").hidden = true;
    $("fl-log").hidden = true;
    const rows = [];
    for (const row of $("fl-rows").querySelectorAll(".fl-row")) {
      const file = row.querySelector(".fl-file").files[0];
      const addr = row.querySelector(".fl-addr").value.trim();
      if (!file) continue;
      if (!/^(0x[0-9a-f]+|\d+)$/i.test(addr)) return formError("flash-error", t("Give {file} its flash offset, for example 0x10000.", { file: file.name }));
      rows.push({ file, addr });
    }
    const eraseAll = $("fl-erase").checked;
    if (!rows.length && !eraseAll) return formError("flash-error", t("Choose at least one file."));
    if (eraseAll && !confirm(t("Erase the whole flash of {name} first? Everything stored on the chip is lost.", { name: tg.name }))) return;
    const abort = (state.flashAbort = new AbortController());
    setFlashing(true);
    const status = $("fl-status");
    status.hidden = false;
    const base = `/api/v1/targets/${encodeURIComponent(tg.name)}`;
    try {
      const files = [];
      for (const r of rows) {
        status.textContent = t("Uploading {file} to benchhub…", { file: r.file.name });
        const up = await api("POST", `${base}/files?name=${encodeURIComponent(r.file.name)}`, r.file, abort.signal);
        files.push({ file_id: up.id, address: r.addr });
      }
      status.textContent = t("Running {tool}… the console is closed meanwhile.", { tool: c.flasher });
      const res = await api("POST", `${base}/consoles/${encodeURIComponent(c.name)}/flash`, { files, erase_all: eraseAll }, abort.signal);
      status.textContent = res.reset ? t("Done. The chip was reset; its output is in the terminal.") : t("Done, but the chip was not reset: {why}", { why: res.reset_note });
      showFlashLog(res.log);
      toast(rows.length ? t("Flashed") : t("Flash erased"));
    } catch (err) {
      status.hidden = true;
      showFlashLog(err.partial);
      formError("flash-error", err.name === "AbortError" ? t("Stopped. The chip may hold half an image: flash it again.") : err.message);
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

  // showNotes shows what the board's owner wrote about it. The status only
  // says that there are notes, so they are fetched when asked for.
  async function showNotes() {
    const tg = currentTarget();
    if (!tg) return;
    try {
      const r = await api("GET", `/api/v1/targets/${encodeURIComponent(tg.name)}/notes`);
      $("notes-title").textContent = t("Notes on {name}", { name: tg.name });
      $("notes-text").textContent = r.notes || t("This board has no notes any more.");
      if (!$("notes-dialog").open) $("notes-dialog").showModal();
    } catch (err) {
      toast(err.message, "error");
    }
  }

  function openMemory() {
    $("memory-error").hidden = true;
    $("memory-dialog").showModal();
  }

  async function onReadMemory(e) {
    e.preventDefault();
    const tg = currentTarget();
    if (!tg || !tg.probe) return;
    $("memory-error").hidden = true;
    const q = new URLSearchParams({ address: $("m-address").value.trim(), length: $("m-length").value });
    try {
      const r = await api("GET", probePath(tg, "/memory?" + q));
      $("m-dump").textContent = r.dump;
      $("m-dump").hidden = false;
    } catch (err) {
      formError("memory-error", err.message);
    }
  }

  // flashFile flashes file to the core the probe panel shows. Flashing
  // another core than main restarts main too, so that is confirmed unless
  // confirmed already says so.
  async function flashFile(file, confirmed) {
    const tg = currentTarget();
    if (!tg || !tg.probe) return;
    const core = probeCore(tg);
    if (core !== "main" && !confirmed && !confirm(t("Flash {file} to core {core} of {name}? The main core restarts with it.", { file: file.name, core, name: tg.name }))) return;
    let address;
    if (/\.bin$/i.test(file.name)) {
      address = prompt(t("{file} is a raw binary. Load address:", { file: file.name }), "0x0");
      if (address === null) return;
      address = address.trim();
    }
    state.probeBusy = tKey("Uploading…");
    renderProbe(tg, tg.probe);
    try {
      const up = await api("POST", probePath(tg, "/files?name=" + encodeURIComponent(file.name), "main"), file);
      state.probeBusy = tKey("Flashing…");
      renderProbe(tg, tg.probe);
      await api("POST", probePath(tg, "/flash", core), { file_id: up.id, address });
      toast(t("Flashed {file}", { file: file.name }));
    } catch (err) {
      toast(err.message, "error");
    } finally {
      state.probeBusy = "";
      await refreshTargets();
    }
  }

  // renderConnection shows the Connect / Disconnect button and, for a
  // disconnected device, a notice over the terminal.
  function renderConnection(tg) {
    const viewer = readOnly(tg);
    const refused = connectRefusal(tg);
    const btn = $("conn");
    btn.hidden = viewer;
    btn.disabled = !!state.connBusy || !!refused;
    btn.textContent = state.connBusy ? t(state.connBusy) : (tg.connected ? t("Disconnect") : t("Connect"));
    btn.className = "btn" + (tg.connected ? "" : " primary");
    btn.title = refused || (tg.connected
      ? t("Close this device's ports so another device profile or program can use them")
      : t("Open this device's ports: {ports}", { ports: [...tg.consoles.filter((c) => c.driver !== "rtt").map((c) => connectionText(c, false)), tg.probe && probeName(tg.probe)].filter(Boolean).join(", ") }));
    $("offline-hint").hidden = tg.connected || !tg.consoles.length;
    $("offline-connect").hidden = viewer;
    $("offline-connect").disabled = !!state.connBusy || !!refused;
    $("offline-connect").title = refused;
  }

  // connectRefusal says why the user may not connect or disconnect board
  // tg, which needs operate on the whole board, or is "" when they may. A
  // hub from before operate_board leaves it to the server.
  function connectRefusal(tg) {
    if (tg.operate_board !== false) return "";
    return t("You may only view this device; connecting needs operate on the whole board.");
  }

  // connectDevice opens the current device's ports. When another device
  // profile uses the same serial port or J-Link, it offers to switch.
  async function connectDevice(takeOver) {
    const tg = currentTarget();
    if (!tg) return;
    state.connBusy = tKey("Connecting…");
    renderConnection(tg);
    let retry = false;
    try {
      await api("POST", `/api/v1/targets/${encodeURIComponent(tg.name)}/connect`, takeOver ? { take_over: true } : undefined);
    } catch (err) {
      if (err.code === "in_use" && !takeOver) {
        state.connBusy = "";
        renderConnection(tg);
        // A device the user may not see is not named: "another device".
        retry = confirm(err.message.split(";")[0] + ".\n\n" + (err.device
          ? t("Disconnect {other} and connect {name}?", { other: err.device, name: tg.name })
          : t("Disconnect the other device and connect {name}?", { name: tg.name })));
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
    const tg = currentTarget();
    if (!tg) return;
    state.connBusy = tKey("Disconnecting…");
    renderConnection(tg);
    try {
      await api("POST", `/api/v1/targets/${encodeURIComponent(tg.name)}/disconnect`);
    } catch (err) {
      toast(err.message, "error");
    } finally {
      state.connBusy = "";
      await refreshTargets();
    }
  }

  // renderNoDevices replaces the console with a short message when the bench
  // has no device: the owner is pointed to Add device.
  function renderNoDevices() {
    setFull(false);
    $("stage").hidden = true;
    $("no-devices").hidden = false;
    $("banner").hidden = true;
    $("focus-hint").hidden = true;
    renderHeader();
    $("no-devices-text").textContent = state.owner
      ? t("Add a board from the Add device tab.")
      : t("Ask this hub's owner to add devices.");
    $("no-devices-add").hidden = !state.owner;
  }

  // ---- the Add device page ----------------------------------------------------

  // renderAddPage asks the bench for its serial ports and shows them as
  // cards. Ports seen before stay shown while it asks again.
  async function renderAddPage() {
    if (!state.ports) state.portsError = "";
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
      // Not listed yet, or the listing failed.
      showNodes($("add-ports"), [state.portsError
        ? el("div", "add-none error", t("Could not list the serial ports: {error}. Click Refresh to try again, or add the port by name from an empty device.", { error: state.portsError }))
        : el("div", "add-none", t("Looking for serial ports…"))]);
      return;
    }
    const used = {};
    for (const tg of localTargets()) {
      for (const c of tg.consoles) if (c.driver === "serial") (used[c.port] ||= []).push(tg.name);
    }
    if (!ports.length) {
      showNodes($("add-ports"), [el("div", "add-none", t("No serial ports found. Plug in your USB-serial adapter and refresh, or add the port by name from an empty device."))]);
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
        card.append(tick, el("span", "add-used", t("Used by {names}", { names: used[p.name].join(", ") })));
        card.title = t("A device uses this port already; another can share it.");
      }
      card.onclick = () => newDevice({ port: p.name });
      return card;
    }));
  }

  function portDescription(p) {
    const bits = [];
    if (p.product) bits.push(p.product);
    if (p.is_usb && p.vid) bits.push(`${p.vid}:${p.pid}`);
    if (p.is_usb && p.serial_number) bits.push(t("S/N {serial}", { serial: p.serial_number }));
    if (!bits.length) bits.push(p.is_usb ? t("USB serial") : t("serial port"));
    if (p.failed) bits.push(t("not working, driver error"));
    return bits.join(" · ");
  }

  // ---- device editor --------------------------------------------------------
  //
  // A device's settings are a page under Devices, #/devices/<name>/<tab>.
  // A new device's are under Add device, #/add/device/<tab>, which keeps that
  // tab selected and leaves a device called "new" its own address. The tabs
  // are DEVICE_TABS.

  const DEVICE_TABS = ["general", "consoles", "probe", "power", "sharing"];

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
      ? { name: pick("shell", "shell"), driver: "ssh", user: "root", newline: "\\r", prompt: PROMPTS.auto, isNew: true }
      : { name: pick("uart0", "uart"), driver: "serial", port: port || "", baud: 115200, data_bits: 8, parity: "none", stop_bits: "1",
          newline: "\\r", prompt: PROMPTS.auto, isNew: true };
  }

  // remoteHub is the hub of board name when it is another hub's, else "".
  // Names of this hub's boards have no '/'.
  function remoteHub(name) {
    const tg = state.targets.find((x) => x.name === name);
    if (tg) return tg.hub || "";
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
    $("device-open-console").hidden = !name;
    $("device-open-console").href = "#" + consolePath(name);
    $("device-delete").hidden = !name;
    for (const d of $("device-form").querySelectorAll("details")) d.open = false;
    state.consoles = [];
    // A board of another hub has its settings there: the page only says so
    // and leads to its console.
    const remote = name ? remoteHub(name) : "";
    $("remote-note").hidden = !remote;
    renderDeviceTitle();
    $("d-tabs").hidden = $("d-panels").hidden = !!remote;
    $("device-form").querySelector(".page-foot").hidden = !!remote;
    if (remote) {
      $("device-form").hidden = false;
      return;
    }
    let cfg = { name: suggestName(), description: "", consoles: [newConsole(fresh.driver, fresh.port)] };
    try {
      const [saved, hubs] = await Promise.all([
        name ? api("GET", `/api/v1/admin/targets/${encodeURIComponent(name)}`) : cfg,
        // The hubs this one reaches, for the Sharing tab.
        api("GET", "/api/v1/mesh/hubs").catch(() => []),
      ]);
      if (moot()) return;
      cfg = saved;
      state.hubs = hubs || [];
    } catch (err) {
      if (moot()) return;
      toast(err.message, "error");
      return go("/devices", true);
    }
    state.consoles = cfg.consoles || [];
    // Remember each saved console's name: when it is renamed, the server
    // is told, so its history and saved passwords follow it.
    // An SSH console saved without a password or key file was saved so on
    // purpose: the owner was warned then, and is not asked again.
    for (const c of state.consoles) {
      c.savedAs = c.name;
      c.savedBare = !c.isNew && c.driver === "ssh" && !c.password_set && !c.key_file;
    }
    loadShare(cfg);
    // Sent back with the sharing, so the server can refuse a save that
    // would undo a change of it made since the editor opened.
    state.shareRevision = cfg.share_revision || "";
    state.conIndex = -1;
    $("f-name").value = cfg.name;
    $("f-description").value = cfg.description || "";
    $("f-notes").value = cfg.notes || "";
    $("f-autoconnect").checked = !!cfg.auto_connect;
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
    $("f-cores-rows").replaceChildren();
    for (const c of (p && p.cores) || []) addCoreRow(c);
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

  // renderDeviceTitle writes the device editor's title, Save button and,
  // for another hub's board, where its settings are.
  function renderDeviceTitle() {
    const name = state.editing;
    const remote = name ? remoteHub(name) : "";
    $("device-page-title").textContent = name || t("New device");
    $("device-save").textContent = name ? t("Save") : t("Add device");
    $("remote-note").textContent = remote ? t("This board's settings are on {hub}.", { hub: remote }) : "";
  }

  // renderDeviceEditor draws again, in the page's language, what app.js
  // wrote in the open device editor; the fields keep what was typed.
  function renderDeviceEditor() {
    renderDeviceTitle();
    // While the device loads there is nothing else drawn yet.
    if ($("device-form").hidden) return;
    if (!state.editing || !remoteHub(state.editing)) {
      storeConsole();
      renderConsoleList();
      syncLoginFields();
      syncUsb();
      syncPasswordHints();
      const c = state.consoles[state.conIndex];
      if (state.ports && c && c.driver !== "ssh") fillPorts(c.port);
      if (!$("power-fields").hidden) loadRelays();
      renderShare();
    }
  }

  // ---- the consoles of the device being edited --------------------------------
  //
  // state.consoles holds one settings object per console; the form shows
  // the one at state.conIndex. Switching stores the form into its object
  // first, so nothing typed is lost.

  // showTab selects one tab of a tab bar and shows its page, the element
  // whose id is prefix followed by the tab's name.
  function showTab(bar, prefix, name) {
    for (const tg of $(bar).children) {
      tg.setAttribute("aria-selected", String(tg.dataset.tab === name));
      $(prefix + tg.dataset.tab).hidden = tg.dataset.tab !== name;
    }
  }

  // showDeviceTab shows one tab of the device editor, and puts it in the
  // address in place of the one before: Back leaves the editor rather than
  // going through its tabs.
  function showDeviceTab(name) {
    state.deviceTab = name;
    showTab("d-tabs", "d-", name);
    if (state.editor) setAddress(state.editor + name);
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
      tab.append(el("b", "", c.name || t("(no name)")), el("span", "", c.driver === "ssh" ? "SSH" : t("Serial")));
      tab.title = c.driver === "ssh" ? `${c.user || "?"}@${c.address || "?"}` : [c.port || t("no port yet"), c.baud && t("{baud} baud", { baud: c.baud })].filter(Boolean).join(" · ");
      if (i === 0 && state.consoles.length > 1) {
        const first = el("i", "", "1");
        first.title = t("The first console: agents and the page use it unless another is named");
        tab.prepend(first);
      }
      tab.onclick = () => showConsole(i);
      box.appendChild(tab);
    });
    box.appendChild(el("span", "spacer"));
    for (const [driver, label] of [["serial", t("+ Serial")], ["ssh", "+ SSH"]]) {
      const add = el("button", "sub-add", label);
      add.type = "button";
      add.dataset.add = driver;
      add.title = driver === "ssh" ? t("Add a shell over the network") : t("Add a serial console");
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
    $("f-lpw").dataset.saved = lg && lg.password_set ? "1" : "";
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
    $("f-password").dataset.saved = c.password_set ? "1" : "";
    syncPasswordHints();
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

  // syncPasswordHints says in the password fields of a console with a
  // saved password that leaving them empty keeps it.
  function syncPasswordHints() {
    for (const id of ["f-lpw", "f-password"]) {
      $(id).placeholder = $(id).dataset.saved ? t("Saved — leave empty to keep it") : "";
    }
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
      const saved = !!$("f-lpw").dataset.saved;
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
    // what says what is missing, for one console or for one of several.
    const what = (one, several) => (all.length > 1 ? t(several, { name: c.name || t("(no name)") }) : t(one));
    if (!c.name) return t("Give the console a name, for example uart0.");
    // Point at the later of two consoles with one name: the one just added or renamed.
    if (all.findIndex((x) => x.name === c.name) !== all.indexOf(c)) return t("Two consoles are named {name}. Give each its own name.", { name: c.name });
    if (c.driver === "ssh") {
      if (!c.address) return what(tKey("Enter the board's address."), tKey("Console {name}: enter the board's address."));
      if (!c.user) return what(tKey("Enter the user to log in as."), tKey("Console {name}: enter the user to log in as."));
      return "";
    }
    if (!c.port) return what(tKey("Choose or type a serial port."), tKey("Console {name}: choose or type a serial port."));
    if (!(c.baud > 0)) return what(tKey("Enter a baud rate."), tKey("Console {name}: enter a baud rate."));
    if (all.findIndex((x) => x.driver !== "ssh" && x.port === c.port) !== all.indexOf(c)) return t("Two consoles use {port}. A serial port serves one console.", { port: c.port });
    const l = c.login;
    if (l) {
      if (!l.wake_prompt && !l.user_prompt && !l.password_prompt) {
        return what(tKey('Automatic login: say what the console shows when it asks, for example "login: $".'),
          tKey('Console {name}: automatic login: say what the console shows when it asks, for example "login: $".'));
      }
      if (l.password_prompt && !l.password && !l.password_set && !$("f-lnopw").checked && c === all[state.conIndex]) {
        return what(tKey('Automatic login: enter the password, or tick "No password".'),
          tKey('Console {name}: automatic login: enter the password, or tick "No password".'));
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
    $("flash-summary").textContent = tool ? `${tool}${$("f-fchip").value.trim() ? ", " + $("f-fchip").value.trim() : ""}` : t("off");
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
    const parts = [$("f-luser").value.trim() && t("as {user}", { user: $("f-luser").value.trim() }), $("f-lwake").value.trim() && t("presses Enter first")].filter(Boolean);
    $("login-summary").textContent = !on ? t("off") : parts.length ? t("on: {what}", { what: parts.join(", ") }) : t("on");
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
      ? t("Plugged in: {serials}. Only needed with several relay boards.", { serials: boards.map((b) => b.serial).join(", ") })
      : t("No USB HID relay is plugged in right now. Only needed with several relay boards.");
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

  // addCoreRow adds a row for another core of the probe's chip to the
  // device editor, filled from c (a config.ProbeCore).
  function addCoreRow(c = {}) {
    const field = (label, input, hint) => {
      const l = el("label", "field");
      l.append(el("span", "", label), input);
      if (hint) l.append(el("small", "", hint));
      return l;
    };
    const input = (cls, value, placeholder) => {
      const n = el("input", cls);
      Object.assign(n, { value, placeholder, autocomplete: "off", spellcheck: false });
      return n;
    };
    const name = input("core-name", c.name || "", "net");
    const device = input("core-device", c.device || "", "nRF5340_xxAA_NET");
    device.setAttribute("list", "core-devices");
    const gdb = input("core-gdb", c.gdb_port || "", t("Automatic"));
    Object.assign(gdb, { type: "number", min: -1, max: 65535, inputMode: "numeric" });
    const grid = el("div", "grid2");
    grid.append(field(t("Core name"), name, t("Tools and the API call the core by it.")),
      field(t("Target chip"), device, t("The core's name in J-Link's device list.")));
    const adv = el("details", "advanced");
    adv.append(el("summary", "", t("Advanced")),
      field(t("GDB port for people"), gdb, t("Where your own GDB attaches to this core. -1 turns it off.")));
    const remove = el("button", "btn small", t("Remove core"));
    remove.type = "button";
    const actions = el("div", "core-row-actions");
    actions.append(remove);
    const row = el("div", "core-row");
    remove.onclick = () => row.remove();
    row.append(grid, adv, actions);
    $("f-cores-rows").append(row);
    return row;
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
      if (!state.targets.some((tg) => tg.name === n)) return n;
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
    for (const tg of localTargets()) for (const c of tg.consoles) if (tg.name !== state.editing) used[c.port] = tg.name;
    sel.replaceChildren();
    for (const p of ports) {
      const label = `${p.name} — ${portDescription(p)}` + (used[p.name] ? " " + t("(used by {name})", { name: used[p.name] }) : "");
      sel.appendChild(new Option(label, p.name));
    }
    sel.appendChild(new Option(ports.length ? t("Other port…") : t("Type the port name…"), "__other"));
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
    $("f-usb-text").textContent = t("Find this adapter by its USB serial number ({serial}), even when its port name changes", { serial: u.serial });
    const hint = !u.serial
      ? t("This adapter has no USB serial number, so benchhub finds it by its port name, which can change when you plug it in elsewhere.")
      : u.twins
        ? t("Another port has the same serial number, so the port name still decides between them.")
        : u.away
          ? t("This adapter is not plugged in right now.")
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
      notes: $("f-notes").value,
      auto_connect: $("f-autoconnect").checked,
      // isNew, followUsb, savedAs and savedBare are the form's own notes.
      consoles: state.consoles.map(({ isNew, followUsb, savedAs, savedBare, ...c }) =>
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
      if (!body.probe.target) return deviceError("probe", t("Enter the chip's OpenOCD script, for example target/stm32f4x.cfg."));
      if ($("f-oadapter").value === "custom" && !adapter) return deviceError("probe", t("Enter the adapter's OpenOCD script, or choose one from the list."));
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
        cores: [...$("f-cores-rows").querySelectorAll(".core-row")]
          .map((r) => ({
            name: r.querySelector(".core-name").value.trim(),
            device: r.querySelector(".core-device").value.trim(),
            gdb_port: Number(r.querySelector(".core-gdb").value) || 0,
          }))
          .filter((c) => c.name || c.device),
      };
      if (!body.probe.device) return deviceError("probe", t("Enter the target chip's J-Link name, for example nRF54L10_M33."));
      if (!(speed > 0)) return deviceError("probe", t("Enter the J-Link speed in kHz."));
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
      if (!hid && !body.power.port) return deviceError("power", t("Enter the relay board's serial port."));
    }
    if (!body.name) return formError("device-error", t("Give the device a name."));
    if (!body.consoles.length && !body.probe) return deviceError("consoles", t("Add a console, or turn on the debug probe in its tab."));
    // The sharing is always sent: the server keeps the old one only for
    // an editor that leaves it out, and this one shows it.
    body.agents = $("f-agents").value;
    const share = shareToSave();
    if (share) body.share = share;
    if (state.editing) body.share_revision = state.shareRevision;
    // Only the first save of a console without a password asks.
    for (const c of state.consoles) {
      if (c.driver === "ssh" && !c.password && !c.key_file && !c.password_set && !c.savedBare &&
          !confirm(t("No password or key file is set for {name}. benchhub will log in as {user} without one, which works only if the board allows it.", { name: c.name, user: c.user }) +
            "\n\n" + t("Save anyway?"))) return;
    }
    try {
      const was = state.editing;
      const saved = was
        ? await api("PUT", `/api/v1/admin/targets/${encodeURIComponent(was)}`, body)
        : await api("POST", "/api/v1/admin/targets", body);
      toast(was ? t("Saved {name}", { name: saved.name }) : t("Added {name}. Open its console and click Connect.", { name: saved.name }));
      // The split layout remembered for the device follows its new name.
      if (was && was !== saved.name) {
        const panes = recall(panesKey(was));
        if (panes !== null) remember(panesKey(saved.name), panes);
        remember(panesKey(was), null);
      }
      // Load the device again as saved: a second save needs the new
      // share revision and the consoles' saved names.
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
      if (/^(share|agents)\b/.test(err.message) || err.code === "conflict") showDeviceTab("sharing");
      formError("device-error", err.message);
    }
  }

  async function onDeleteDevice() {
    const name = state.editing;
    if (!name || !confirm(t("Delete {name}? Its session logs stay on disk.", { name }))) return;
    try {
      await api("DELETE", `/api/v1/admin/targets/${encodeURIComponent(name)}`);
      toast(t("Deleted {name}", { name }));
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

  // ---- the device editor's Sharing tab ----------------------------------------
  //
  // What this hub's agents may do on the board, and what other hubs may:
  // a level per hub, told apart by its ID, and one for every other hub. A
  // hub's name is only a label; a shared hub not reached now keeps the
  // name it had when last seen.

  // LEVEL_WORDS name the levels where they are shown.
  const LEVEL_WORDS = { none: tKey("none"), view: tKey("view"), operate: tKey("operate"), manage: tKey("manage") };

  // levelWord names a level, as the page shows it.
  function levelWord(l) {
    return LEVEL_WORDS[l] ? t(LEVEL_WORDS[l]) : l;
  }

  // loadShare fills the Sharing tab from device cfg as GET returned it.
  function loadShare(cfg) {
    $("f-agents").value = cfg.agents || "operate";
    const share = cfg.share || {};
    $("f-share-others").value = share.others || "none";
    state.share = (share.hubs || []).map((h) => ({ hub: h.hub, name: h.name || "", level: h.level }));
    $("f-share").replaceChildren();
    renderShare();
  }

  // readShare takes the levels picked in the rows shown into state.share,
  // which then lists only the hubs with a level of their own. A hub
  // reached now is labelled with the name it has now.
  function readShare() {
    for (const r of $("f-share").children) {
      const h = state.share.find((x) => x.hub === r.dataset.hub);
      if (h) {
        h.level = r.level.value;
        if (r.dataset.name) h.name = r.dataset.name;
      }
      else if (r.level.value) state.share.push({ hub: r.dataset.hub, name: r.dataset.name, level: r.level.value });
    }
    state.share = state.share.filter((h) => h.level);
  }

  // renderShare draws a row per hub: every hub reached now, then the
  // shared hubs not reached. The levels already picked are kept.
  function renderShare() {
    readShare();
    const reached = state.hubs.filter((h) => h.id);
    const rows = reached.map((h) => shareRow(h.id, h.name, state.share.find((x) => x.hub === h.id)?.level || "", true));
    for (const h of state.share) {
      if (!reached.some((x) => x.id === h.hub)) rows.push(shareRow(h.hub, h.name, h.level, false));
    }
    $("f-share").replaceChildren(...rows);
    $("f-share-table").hidden = !rows.length;
    $("f-share-none").hidden = rows.length > 0;
    $("d-sharing-on").hidden = !state.share.some((h) => h.level !== "none") && $("f-share-others").value === "none";
  }

  // shareRow is the row of hub id, called name, at level ("" for the level
  // of all other hubs). reached says the hub answers now; one that does
  // not shows the name it had and says so.
  function shareRow(id, name, level, reached) {
    const tr = el("tr", "share-row");
    tr.dataset.hub = id;
    tr.dataset.name = name;
    const who = el("td", "share-hub");
    who.append(el("span", "mono", name || t("(no name)")), " ", el("small", "mono share-id", groupedID(id).slice(0, 9)));
    if (!reached) who.append(el("small", "share-note", t("Not reached now. Shown under the name it had when last seen.")));
    const sel = document.createElement("select");
    sel.className = "share-level";
    sel.setAttribute("aria-label", t("Level"));
    sel.appendChild(new Option(t("as all other hubs ({level})", { level: levelWord($("f-share-others").value) }), ""));
    for (const l of ["none", "view", "operate", "manage"]) sel.appendChild(new Option(levelWord(l), l));
    sel.value = level;
    sel.onchange = renderShare;
    tr.level = sel;
    const lv = el("td");
    lv.appendChild(sel);
    tr.append(who, lv);
    return tr;
  }

  // shareToSave returns the share to send with the device, or null when it
  // shares nothing.
  function shareToSave() {
    readShare();
    const hubs = state.share.map((h) => (h.name ? { hub: h.hub, name: h.name, level: h.level } : { hub: h.hub, level: h.level }));
    const others = $("f-share-others").value;
    if (!hubs.length && others === "none") return null;
    return others === "none" ? { hubs } : { hubs, others };
  }

  // ---- connect ------------------------------------------------------------------

  // openConnect fills the Connect page: the addresses, where agents
  // connect, and the SSH command.
  async function openConnect() {
    let st;
    try {
      st = await api("GET", "/api/v1/admin/settings");
    } catch (err) {
      return toast(err.message, "error");
    }
    if (state.page !== "connect") return;
    state.settings = st;
    const sel = $("connect-address");
    const picked = sel.value;
    sel.replaceChildren();
    for (const a of st.addresses) sel.appendChild(new Option(a.interface ? `${a.base}  (${a.interface})` : a.base, a.base));
    if (st.addresses.some((a) => a.base === picked)) sel.value = picked;
    $("connect-local-only").hidden = !st.local_only;
    $("connect-address-field").hidden = st.addresses.length < 2;
    renderConnect();
  }

  // pickAddress is the address of st that agents and other computers use:
  // the one base names, else the one this page was opened at, else the
  // first.
  function pickAddress(st, base) {
    const list = st.addresses || [];
    return list.find((x) => x.base === base) || list.find((x) => x.base === location.origin) || list[0] || {
      base: location.origin,
      mcp_url: location.origin + "/mcp",
    };
  }

  function renderConnect() {
    const st = state.settings;
    const a = pickAddress(st, $("connect-address").value);
    $("mcp-url").textContent = a.mcp_url;
    $("page-url").textContent = a.base + "/";
    const sshUp = st.ssh && !st.ssh_error;
    $("ssh-block").hidden = !sshUp;
    $("ssh-off").hidden = sshUp;
    $("ssh-off-text").textContent = st.ssh
      ? t("The SSH server is not running: {error}. Choose another port in Settings, on the Network tab.", { error: st.ssh_error })
      : t("SSH is off. To use PuTTY or ssh, turn it on in Settings, on the Network tab.");
    if (sshUp) {
      const host = new URL(a.base).hostname;
      const device = (currentTarget() && !currentTarget().hub && state.current) || localTargets()[0]?.name || "DEVICE";
      $("ssh-command").textContent = `ssh -p ${st.ssh_port} ${device}@${host}`;
    }
  }

  // ---- Settings → AI tools: the agents ---------------------------------------------
  //
  // Each agent has an ID that never changes, a name and a token. The list
  // never shows tokens: one is shown once, when the agent is added or gets
  // a new one, with the command that connects it. Agents are changed by
  // their own buttons at once, not by Save.

  // agentToken is the token shown in the box, {id, name, token}, or null.
  let agentToken = null;

  // loadAgents fetches the agents and lists them.
  async function loadAgents() {
    try {
      state.agents = (await api("GET", "/api/v1/admin/agents")) || [];
    } catch (err) {
      return formError("agents-error", err.message);
    }
    renderAgents();
  }

  // renderAgents draws a row per agent with its buttons.
  function renderAgents() {
    const list = state.agents;
    $("agents-table").hidden = !list.length;
    $("agents-none").hidden = list.length > 0;
    showNodes($("agents"), list.map(agentRow));
  }

  function agentRow(a) {
    const tr = el("tr");
    const name = el("td", "mono", a.name);
    const actions = el("td", "actions");
    const button = (text, cls, onclick) => {
      const b = el("button", "btn small" + cls, text);
      b.type = "button";
      b.onclick = onclick;
      return b;
    };
    actions.append(
      button(t("Rename"), "", () => editAgentName(tr, a)),
      button(t("New token"), "", () => newAgentToken(a)),
      button(t("Remove"), " danger", () => removeAgent(a)),
    );
    tr.append(name, actions);
    return tr;
  }

  // editAgentName turns agent a's row into a field for its new name.
  function editAgentName(tr, a) {
    const input = document.createElement("input");
    input.value = a.name;
    input.maxLength = 32;
    input.autocomplete = "off";
    input.spellcheck = false;
    input.setAttribute("aria-label", t("New name"));
    const cell = el("td");
    cell.appendChild(input);
    const actions = el("td", "actions");
    const save = el("button", "btn small primary", t("Rename"));
    save.type = "button";
    const cancel = el("button", "btn small", t("Cancel"));
    cancel.type = "button";
    cancel.onclick = renderAgents;
    save.onclick = () => renameAgent(a, input.value.trim());
    input.addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        save.click();
      } else if (e.key === "Escape") {
        e.preventDefault();
        renderAgents();
      }
    });
    actions.append(save, cancel);
    tr.replaceChildren(cell, actions);
    input.select();
  }

  async function renameAgent(a, name) {
    if (!name) return formError("agents-error", t("Enter a name."));
    if (name === a.name) return renderAgents();
    try {
      const out = await api("PATCH", `/api/v1/admin/agents/${encodeURIComponent(a.id)}`, { name });
      state.agents = state.agents.map((x) => (x.id === a.id ? out : x));
      if (agentToken && agentToken.id === a.id) agentToken.name = out.name;
      toast(t("Renamed {old} to {name}", { old: a.name, name: out.name }));
    } catch (err) {
      return formError("agents-error", err.message);
    }
    $("agents-error").hidden = true;
    renderAgents();
    renderAgentToken();
  }

  // addAgent adds an agent with the name typed and shows its token.
  async function addAgent() {
    const name = $("agent-name").value.trim();
    if (!name) return formError("agents-error", t("Enter a name for the agent."));
    const btn = $("agent-add-go");
    btn.disabled = true;
    try {
      const out = await api("POST", "/api/v1/admin/agents", { name });
      state.agents.push({ id: out.id, name: out.name });
      $("agent-name").value = "";
      $("agents-error").hidden = true;
      renderAgents();
      showAgentToken(out, tKey("Added {name}. This is its token: copy it now, it is not shown again."));
    } catch (err) {
      formError("agents-error", err.message);
    } finally {
      btn.disabled = false;
    }
  }

  // newAgentToken gives agent a a new token; the old one stops working,
  // and its connections end, at once.
  async function newAgentToken(a) {
    if (!confirm(t("Make a new token for {name}? Wherever the old one is set up, it stops working at once.", { name: a.name }))) return;
    try {
      const out = await api("POST", `/api/v1/admin/agents/${encodeURIComponent(a.id)}/token`);
      showAgentToken(out, tKey("New token for {name}: copy it now, it is not shown again."));
    } catch (err) {
      formError("agents-error", err.message);
    }
  }

  async function removeAgent(a) {
    if (!confirm(t("Remove {name}? Its token stops working, its connections end and any control it holds is released.", { name: a.name }))) return;
    try {
      await api("DELETE", `/api/v1/admin/agents/${encodeURIComponent(a.id)}`);
    } catch (err) {
      return formError("agents-error", err.message);
    }
    state.agents = state.agents.filter((x) => x.id !== a.id);
    if (agentToken && agentToken.id === a.id) hideAgentToken();
    $("agents-error").hidden = true;
    renderAgents();
    toast(t("Removed {name}", { name: a.name }));
  }

  // showAgentToken shows agent out's token, {id, name, token}, with why
  // (a tKey text with {name}) above it.
  function showAgentToken(out, why) {
    agentToken = { id: out.id, name: out.name, token: out.token, why };
    const sel = $("agent-address");
    const st = state.settings || {};
    const addrs = st.addresses || [];
    sel.replaceChildren(...addrs.map((a) => new Option(a.interface ? `${a.base}  (${a.interface})` : a.base, a.base)));
    sel.value = pickAddress(st, "").base;
    $("agent-address-field").hidden = addrs.length < 2;
    renderAgentToken();
    $("agent-token-box").hidden = false;
    $("agent-token-box").scrollIntoView({ block: "nearest" });
  }

  // renderAgentToken writes the shown token and the commands that use it.
  function renderAgentToken() {
    if (!agentToken) return;
    const a = pickAddress(state.settings || {}, $("agent-address").value);
    const { token, why } = agentToken;
    $("agent-token-text").textContent = t(why, { name: agentToken.name });
    $("agent-token").textContent = token;
    $("mcp-command").textContent = `claude mcp add --transport http benchhub ${a.mcp_url} --header "Authorization: Bearer ${token}"`;
    $("mcp-json").textContent = JSON.stringify(
      { mcpServers: { benchhub: { type: "http", url: a.mcp_url, headers: { Authorization: "Bearer " + token } } } },
      null,
      2,
    );
  }

  // hideAgentToken takes the shown agent's token out of the page, so that
  // it is not left behind in a hidden element.
  function hideAgentToken() {
    agentToken = null;
    $("agent-token-box").hidden = true;
    $("agent-token-text").textContent = "";
    $("agent-token").textContent = "";
    $("mcp-command").textContent = "";
    $("mcp-json").textContent = "";
  }

  // ---- Settings → Account: the owner -------------------------------------------
  //
  // The owner's name and SSH keys, and a new password, are saved by Save
  // with the other settings; the token has buttons of its own.

  // fillOwner shows the owner o, as GET /api/v1/admin/owner returned it.
  function fillOwner(o) {
    state.ownerInfo = o;
    $("s-owner-name").value = o.name || "";
    $("s-owner-keys").value = (o.ssh_keys || []).join("\n");
    $("s-owner-pass").value = "";
    $("s-owner-pass2").value = "";
  }

  // ownerToSave returns the owner's changes to send, {} when there are
  // none, or null after showing why they cannot be saved.
  function ownerToSave() {
    const o = state.ownerInfo;
    if (!o) return {};
    const out = {};
    const name = $("s-owner-name").value.trim();
    if (name !== (o.name || "")) out.name = name;
    const keys = $("s-owner-keys").value.split("\n").map((l) => l.trim()).filter(Boolean);
    if (keys.join("\n") !== (o.ssh_keys || []).join("\n")) out.ssh_keys = keys;
    const pass = $("s-owner-pass").value;
    if (pass || $("s-owner-pass2").value) {
      let problem = "";
      if (pass.length < MIN_PASSWORD) problem = t("The password needs at least {n} characters.", { n: MIN_PASSWORD });
      else if (pass !== $("s-owner-pass2").value) problem = t("The two passwords are not the same.");
      if (problem) {
        settingsError("account", problem);
        return null;
      }
      out.password = pass;
    }
    return out;
  }

  // saveOwner sends the owner's changes. A new password ends every
  // browser session; this page goes on with the one the answer carries.
  async function saveOwner(change) {
    const o = await api("PATCH", "/api/v1/admin/owner", change);
    if (o.session) {
      state.token = o.session;
      saveToken(o.session);
    }
    fillOwner(o);
    if (change.name !== undefined) await refreshWhoami();
  }

  // refreshWhoami asks again who this page is signed in as, after the
  // owner's name, or the hub's name it may follow, changed.
  async function refreshWhoami() {
    try {
      const me = await api("GET", "/api/v1/whoami");
      state.you = me.actor;
      state.self = me.actor;
      state.hubId = me.hub_id || state.hubId;
      renderWhoami();
    } catch (_) {}
  }

  // showOwnerToken shows the owner's token; fresh says it was just made.
  let ownerTokenFresh = false;
  function showOwnerToken(fresh) {
    const o = state.ownerInfo;
    if (!o) return;
    ownerTokenFresh = fresh;
    $("s-owner-token").textContent = o.token;
    $("s-owner-token-text").textContent = fresh ? t("Your new token. The old one has stopped working.") : t("Your token. Keep it to yourself: it does everything you may.");
    $("s-owner-token-box").hidden = false;
    $("s-owner-token-show").textContent = t("Hide");
  }

  function hideOwnerToken() {
    $("s-owner-token-box").hidden = true;
    $("s-owner-token").textContent = "";
    $("s-owner-token-text").textContent = "";
    $("s-owner-token-show").textContent = t("Show");
  }

  async function newOwnerToken() {
    if (!confirm(t("Make a new token for you? Wherever the old one is used, it stops working at once. This page stays signed in."))) return;
    try {
      state.ownerInfo = { ...state.ownerInfo, ...(await api("POST", "/api/v1/admin/owner/token")) };
    } catch (err) {
      return settingsError("account", err.message);
    }
    showOwnerToken(true);
    toast(t("New token made"));
  }

  // ---- settings ----------------------------------------------------------------
  //
  // The settings are a page with tabs, #/settings/<tab>, and an editor:
  // leaving it with unsaved changes asks first. About & updates shows the
  // version and installs a new release; it has nothing to save.

  const SETTINGS_TABS = ["general", "account", "network", "tools", "mesh", "about"];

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
    let st, mesh, owner;
    try {
      // Settings → Mesh says why it is empty rather than the page failing.
      [st, mesh, owner] = await Promise.all([
        api("GET", "/api/v1/admin/settings"),
        api("GET", "/api/v1/admin/mesh").catch((err) => ({ error: err.message })),
        api("GET", "/api/v1/admin/owner"),
      ]);
    } catch (err) {
      if (moot()) return;
      toast(err.message, "error");
      return go("/console", true);
    }
    if (moot()) return;
    state.settings = st;
    fillMesh(mesh);
    fillOwner(owner);
    hideOwnerToken();
    $("agents-error").hidden = true;
    loadAgents();
    fillIdle($("s-idle"), st.idle_release);
    fillIdle($("s-agent-idle"), st.agent_idle_release);
    fillHosts(st);
    $("s-port").value = st.port || "";
    $("s-ssh").checked = !!st.ssh;
    $("s-ssh-port").value = st.ssh_port || "";
    $("s-update-check").checked = !!st.update_check;
    syncSSHFields();
    renderSSHError();
    renderToolGroups(st.mcp_tools || []);
    $("s-listen").textContent = listenText(st);
    $("s-config").textContent = st.config_path;
    $("settings-error").hidden = true;
    $("settings-form").hidden = false;
    showSettingsTab(state.settingsTab);
  }

  // renderSSHError says on the Network tab that the SSH server is not
  // running, as the settings last loaded or saved say.
  function renderSSHError() {
    const st = state.settings || {};
    $("s-ssh-error").textContent = st.ssh && st.ssh_error ? t("The SSH server is not running: {error}", { error: st.ssh_error }) : "";
    $("s-ssh-error").hidden = !$("s-ssh-error").textContent;
  }

  // renderSettingsText draws again, in the page's language, what app.js
  // wrote on the open Settings page. The fields keep what was chosen.
  function renderSettingsText() {
    const st = state.settings;
    if (!st || $("settings-form").hidden) return;
    for (const sel of [$("s-idle"), $("s-agent-idle")]) {
      for (const o of sel.querySelectorAll("option[data-minutes]")) o.text = t("{n} minutes", { n: o.value });
    }
    const host = $("s-host").value;
    fillHosts(st);
    $("s-host").value = host;
    if (!$("s-ssh-error").hidden) renderSSHError();
    syncSSHFields();
    const off = toolsOff();
    renderToolGroups((st.mcp_tools || []).map((g) => ({ ...g, on: !off.includes(g.name) })));
    renderAgents();
    renderAgentToken();
    if (!$("s-owner-token-box").hidden) showOwnerToken(ownerTokenFresh);
    else hideOwnerToken();
    $("s-listen").textContent = listenText(st);
    if (!$("ab-check").disabled) $("ab-check").textContent = t("Check for updates");
    if (state.update) renderUpdate(state.update);
    renderMeshText();
  }

  // fillIdle shows an idle time (a Go duration) in a select of minutes,
  // adding an option for a time the select does not offer.
  function fillIdle(sel, duration) {
    const minutes = Math.round(durationSeconds(duration) / 60);
    if (![...sel.options].some((o) => o.value === String(minutes))) {
      const o = new Option(t("{n} minutes", { n: minutes }), String(minutes));
      o.dataset.minutes = "1";
      sel.appendChild(o);
    }
    sel.value = String(minutes);
  }

  // fillHosts offers the addresses benchhub can listen on: every network,
  // this computer only, or one of its LAN addresses.
  function fillHosts(st) {
    const sel = $("s-host");
    sel.replaceChildren(new Option(t("Every network ({address})", { address: "0.0.0.0" }), "0.0.0.0"),
      new Option(t("This computer only ({address})", { address: "127.0.0.1" }), "127.0.0.1"));
    for (const a of st.lan_addresses || []) {
      sel.appendChild(new Option(a.interface ? t("{ip} only ({interface})", { ip: a.ip, interface: a.interface }) : t("{ip} only", { ip: a.ip }), a.ip));
    }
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
    return local ? st.listen : t("{address} and {local}", { address: st.listen, local: "127.0.0.1:" + st.port });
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
    dot.title = broken ? t("The SSH server is not running") : t("SSH is on");
  }

  const TOOL_GROUPS = {
    line: tKey("Serial line: break, DTR/RTS, baud rate"),
    address: tKey("New address: change a console's SSH address or serial port, forget its SSH host key"),
    transfer: tKey("Send files to a bootloader over the console"),
    files: tKey("Copy files to and from Linux boards over SSH"),
    serial_flash: tKey("Flash over the serial port, and run esptool and espefuse with any arguments"),
    probe: tKey("Debug probe: reset, halt, memory, registers"),
    flash: tKey("Flash through the debug probe: program and erase"),
    power: tKey("Power switch (USB relay)"),
    ble: tKey("Bluetooth LE: scan and connect to any nearby device, read, write, notifications"),
    log: tKey("Session log: read and search it, watch boards for a crash or a line of output"),
  };
  const BASE_TOOLS = 11;
  const DEFAULT_OFF_WHY = {
    flash: tKey("Off unless you turn it on: what these tools write to a chip is not undone by a reset."),
    serial_flash: tKey("Off unless you turn it on: what these tools write to a chip is not undone by a reset, and burnt eFuses never come back."),
    ble: tKey("Off unless you turn it on: agents can reach every device in range, not only your boards."),
  };
  // RISK says what a group that is on by default lets agents do beyond the
  // boards as the owner set them up.
  const RISK = {
    address: tKey("An agent that changes the address and forgets the host key makes benchhub log in there with the saved password or this PC's SSH keys. Turn it off if you do not want that."),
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
      row.append(cb, el("span", "", TOOL_GROUPS[g.name] ? t(TOOL_GROUPS[g.name]) : g.name));
      row.append(el("small", "", g.tools.join(", ")));
      if (g.default_off) row.append(el("small", "why", t(DEFAULT_OFF_WHY[g.name] || DEFAULT_OFF_WHY.flash)));
      if (RISK[g.name]) row.append(el("small", "why", t(RISK[g.name])));
      if (!g.available) row.append(el("small", "why", t("Not offered now: {why}.", { why: g.why })));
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
    $("s-tools-count").textContent = t("Agents are offered {n} of {all} tools. An agent that is already connected sees a change when it reconnects.", { n, all });
    $("s-tools-badge").textContent = `${n}/${all}`;
    $("s-tools-badge").title = t("Agents are offered {n} of {all} tools", { n, all });
  }

  async function onSaveSettings(e) {
    e.preventDefault();
    const meshChange = meshToSave();
    if (meshChange === null) return;
    const ownerChange = ownerToSave();
    if (ownerChange === null) return;
    const before = state.settings || {};
    const port = Number($("s-port").value);
    const sshPort = Number($("s-ssh-port").value);
    const ssh = $("s-ssh").checked;
    if (!Number.isInteger(port) || port < 1 || port > 65535) return settingsError("network", t("Enter a web page port from 1 to 65535."));
    if (ssh && (!Number.isInteger(sshPort) || sshPort < 1 || sshPort > 65535)) return settingsError("network", t("Enter an SSH port from 1 to 65535."));
    if (ssh && sshPort === port) return settingsError("network", t("The SSH port must differ from the web page port."));
    const moving = before.port && port !== before.port;
    if (moving && !confirm(t("Move the web page to port {port}?", { port }) + "\n\n" +
      t("AI agents and people set up with port {port} stop working. Set them up again from the Connect tab.", { port: before.port }))) return;
    const host = $("s-host").value;
    const rehost = before.host && host !== before.host;
    const lose = t("AI agents and people who reach benchhub on another address lose their connection.");
    if (rehost && host !== "0.0.0.0" && !confirm(t("Listen on {address}?", { address: hostLabel(host) }) + "\n\n" +
      (host === "127.0.0.1" ? sentences(lose, t("Other computers cannot reach it any more.")) : lose))) return;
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
    if (Object.keys(ownerChange).length) {
      try {
        await saveOwner(ownerChange);
      } catch (err) {
        state.dirty = true;
        return settingsError("account", err.message);
      }
    }
    if (Object.keys(meshChange).length) {
      try {
        const m = await api("PUT", "/api/v1/admin/mesh", meshChange);
        state.hub = m.name;
        fillMesh(m);
        if (m.notice) toast(m.notice);
        // An owner without a name of their own is called after the hub.
        if (meshChange.name !== undefined) await refreshWhoami();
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
    if (st.ssh && st.ssh_error) return settingsError("network", t("Saved, but the SSH server is not running: {error}", { error: st.ssh_error }));
    $("settings-error").hidden = true;
    $("s-ssh-error").hidden = true;
    toast(t("Settings saved"));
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
    connected: () => [t("Connected"), "ok"],
    connecting: () => [t("Connecting"), "wait"],
    pending: (l) => [t("Waiting for {hub} to accept this hub", { hub: linkName(l) }), "wait"],
    listening: () => [t("Waiting to be dialed"), "wait"],
    unreachable: () => [t("Unreachable"), "bad"],
    refused: () => [t("Refused"), "bad"],
    off: () => [t("Link off"), ""],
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
    state.meshError = m.error || "";
    state.mesh = m.error ? null : m;
    if (!m.error) state.hubId = m.id || "";
    $("s-mesh-name").value = m.name || "";
    $("s-mesh-id").textContent = groupedID(m.id);
    $("s-mesh-id").parentElement.hidden = !m.id;
    $("s-mesh-discovery").checked = !!m.discovery;
    renderMeshNotes();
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

  // renderMeshNotes writes the Mesh tab's error and the note under the
  // discovery switch.
  function renderMeshNotes() {
    $("mesh-error").textContent = state.meshError ? t("The mesh settings could not be loaded: {error}", { error: state.meshError }) : "";
    const host = state.settings?.host || "";
    const lan = !(host === "127.0.0.1" || host === "::1" || host === "localhost" || host.startsWith("127."));
    $("s-mesh-discovery-note").textContent = lan
      ? t("Other hubs on the same network then list this one under Nearby hubs. It only helps to find a hub: nothing links until both sides add each other.")
      : t("This hub listens on this computer only, so nothing is announced. Choose another address on the Network tab to be found.");
  }

  // renderMeshText draws again, in the page's language, what app.js wrote
  // on the Mesh tab and in its open form and dialogs.
  function renderMeshText() {
    renderMeshNotes();
    if (!state.mesh) return;
    renderMesh(state.mesh);
    loadMeshActivity();
    const l = (state.mesh.links || []).find((x) => x.id === state.meshEdit);
    if (l && !$("mesh-link-form").hidden) renderLinkForm(l);
    if ($("mesh-accept-dialog").open) {
      const r = (state.mesh.pending || []).find((x) => x.id === state.meshRequest);
      if (state.meshAddHub) renderConfirmAdd(state.meshAddHub);
      else if (r) renderAcceptRequest(r);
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
        settingsError("mesh", t("A hub always has a name in the mesh: give it one."));
        return null;
      }
      if (!HUB_NAME.test(name)) {
        settingsError("mesh", t("A hub's name has lower-case letters, digits and '-', and starts with a letter or digit."));
        return null;
      }
      if (m.name && (m.links || []).length && !confirm(t("Rename this hub from {old} to {name}?", { old: m.name, name }) + "\n\n" +
        t("Every link closes and comes back by itself; the other hubs learn the new name."))) return null;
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
    state.hubId = m.id || "";
    setMeshDot((m.pending || []).length);
    // Until Settings has been opened, only the dot is wanted.
    if (!state.mesh) return;
    state.mesh = m;
    renderMesh(m);
    if (withActivity) loadMeshActivity();
  }

  // setMeshDot shows a dot on the Settings tab, and on its Mesh tab, while n
  // hubs wait for the owner to add or ignore them.
  function setMeshDot(n) {
    const title = n === 1 ? t("A hub asks to link with this one") : t("{n} hubs ask to link with this one", { n });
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
    $("s-mesh-count").title = links.length ? t("{up} of {n} links connected", { up, n: links.length }) : "";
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
    info.append(el("strong", "", t("{hub} wants to link with this hub", { hub: hubLabel(r.name, r.id) })));
    const meta = el("div", "meta");
    if (r.address) meta.append(el("span", "mono", r.address));
    meta.append(el("span", "mono", "ID " + groupedID(r.id)));
    info.append(meta);
    const buttons = el("div", "buttons");
    const button = (text, cls, onclick) => {
      const b = el("button", "btn small" + cls, text);
      b.type = "button";
      b.onclick = onclick;
      return b;
    };
    const copyID = button(t("Copy ID"), "", () => copy(groupedID(r.id), copyID));
    buttons.append(button(t("Add"), " primary", () => openAcceptRequest(r)), button(t("Ignore"), "", () => ignoreRequest(r)), copyID);
    card.append(info, buttons);
    return card;
  }

  // openAcceptRequest asks for the confirmation of adding request r.
  function openAcceptRequest(r) {
    state.meshRequest = r.id;
    state.meshAddHub = null;
    renderAcceptRequest(r);
    $("mq-warn").hidden = true;
    $("mq-next").hidden = true;
    $("mq-error").hidden = true;
    $("mq-go").disabled = false;
    $("mesh-accept-dialog").showModal();
    $("mq-go").focus();
  }

  // renderAcceptRequest writes the accept dialog's text for request r.
  function renderAcceptRequest(r) {
    $("mq-title").textContent = t("Add {hub}?", { hub: hubLabel(r.name, r.id) });
    $("mq-id").textContent = groupedID(r.id);
    $("mq-address").hidden = !r.address;
    $("mq-address").textContent = r.address ? t("It asked from {address}.", { address: r.address }) : "";
  }

  // onAcceptRequest adds the hub of the request the dialog shows: a link
  // to it, which comes up within a few seconds.
  async function onAcceptRequest(e) {
    e.preventDefault();
    if (state.meshAddHub) return addHub(state.meshAddHub);
    const id = state.meshRequest;
    if (!id) return;
    const r = ((state.mesh && state.mesh.pending) || []).find((x) => x.id === id);
    $("mq-go").disabled = true;
    try {
      await api("POST", `/api/v1/admin/mesh/pending/${encodeURIComponent(id)}/accept`);
    } catch (err) {
      $("mq-go").disabled = false;
      return formError("mq-error", err.message);
    }
    $("mesh-accept-dialog").close();
    toast(t("Added {hub}", { hub: r ? hubLabel(r.name, id) : shortID(id) }));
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
    toast(t("Ignoring {hub}. To link it later, add it by its ID.", { hub: hubLabel(r.name, r.id) }));
    loadMesh();
  }

  // linkRow is a link's row: the hub, where it is dialed, its state with
  // the last error and since when, and its buttons.
  function linkRow(l) {
    const tr = el("tr");
    const hub = el("td", "hub-cell");
    hub.title = "ID " + groupedID(l.id);
    hub.append(el("span", "mono", linkName(l)));
    if (l.version) hub.append(el("small", "", l.version));
    tr.append(hub);
    tr.append(el("td", l.address ? "mono" : "no", l.address || t("dynamic")));
    const [word, cls] = (LINK_STATES[l.state] || (() => [l.state, ""]))(l);
    const st = el("td", "link-state");
    st.append(el("span", "chip " + cls, word));
    // A zero time is "not yet".
    if (l.since && !l.since.startsWith("0001-")) st.append(el("small", "", " " + t("since {time}", { time: new Date(l.since).toLocaleString() })));
    // Only a refusal or a failure is red; waiting is no failure.
    if (l.error) st.append(el("small", l.state === "refused" || l.state === "unreachable" ? "link-error" : "", tServer(l.error)));
    tr.append(st);
    const actions = el("td", "actions");
    const button = (text, cls, onclick) => {
      const b = el("button", "btn small" + cls, text);
      b.type = "button";
      b.onclick = onclick;
      return b;
    };
    actions.append(
      button(t("Edit"), "", () => openLinkForm(l)),
      button(t("Remove"), " danger", () => removeLink(l)),
    );
    tr.append(actions);
    return tr;
  }

  // renderMeshHubs lists the hubs reached, names in conflict first with
  // the claims on them, and notes hubs that run another version.
  function renderMeshHubs(m) {
    const hubs = (m.hubs || []).slice().sort((a, b) => (b.conflict ? 1 : 0) - (a.conflict ? 1 : 0));
    if (!hubs.length) {
      showNodes($("mesh-hubs"), [el("div", "mesh-none", m.name ? t("No other hub is reached.") : t("This hub is in no mesh: give it a name, then add a hub."))]);
    } else {
      showNodes($("mesh-hubs"), hubs.map((h) => {
        const row = el("div", "mesh-hub" + (h.conflict ? " conflict" : ""));
        row.append(el("span", "mono hub", h.name), el("span", "mono path", [m.name, ...(h.path || [])].filter(Boolean).join(" → ")));
        const v = el("span", "version" + (h.version && h.version !== state.version ? " differs" : ""), h.version || "");
        if (h.version && h.version !== state.version) v.title = t("This hub runs {version}", { version: state.version });
        row.append(v);
        if (h.conflict) {
          const claims = el("div", "claims");
          claims.append(el("span", "chip bad", t("Two hubs have this name")));
          for (const c of h.claims || []) {
            claims.append(el("span", "mono", "ID " + groupedID(c.id) + " " + (c.via ? t("via {hub}", { hub: c.via }) : t("(this hub)"))));
          }
          row.append(claims);
        }
        return row;
      }));
    }
    const other = hubs.filter((h) => h.version && h.version !== state.version);
    $("mesh-version-note").hidden = !other.length;
    const vars = { hubs: other.map((h) => h.name).join(", "), version: state.version };
    $("mesh-version-note").textContent = !other.length ? ""
      : other.length === 1
        ? t("{hubs} runs another version of benchhub than this hub ({version}). They work together, but what one of them lacks is refused; update them to one release.", vars)
        : t("{hubs} run another version of benchhub than this hub ({version}). They work together, but what one of them lacks is refused; update them to one release.", vars);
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
    showNodes($("mesh-activity"), items.length ? items : [el("li", "empty-line", t("Nothing yet."))]);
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
        ? t("No other hub was heard on the local network. Add one by its ID below.")
        : t("Discovery is off, so no nearby hubs are listed. Turn on \"Show this hub to other hubs on the local network\" and save, or add a hub by its ID below."))]);
      return;
    }
    showNodes($("mesh-nearby"), nearby.map((h) => {
      const shared = nameShared(m, h.name, h.id);
      const row = el("div", "mesh-nearby-row" + (shared ? " shared" : ""));
      row.append(el("span", "mono hub", hubLabel(h.name, h.id)), el("span", "mono path", h.address), el("span", "mono id", shortID(h.id)));
      const b = el("button", "btn small primary", t("Add"));
      b.type = "button";
      b.onclick = () => openConfirmAdd({ id: h.id, name: h.name, heard: h.address, nearby: true, shared });
      row.append(b);
      if (shared) row.append(el("small", "shared-name", t("Another hub also calls itself {name}: compare its ID before you add it.", { name: h.name })));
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
    if (!id) return formError("ma-error", t("Enter the other hub's ID: 32 hex digits, as its Settings → Mesh shows it."));
    const m = state.mesh || {};
    if (id === m.id) return formError("ma-error", t("That is this hub's own ID."));
    $("ma-error").hidden = true;
    const heard = (m.nearby || []).find((h) => h.id === id);
    openConfirmAdd({
      id, name: heard ? heard.name : "", address: $("ma-address").value.trim(),
      heard: heard ? heard.address : "", nearby: !!heard, shared: heard ? nameShared(m, heard.name, id) : false,
    });
  }

  // openConfirmAdd asks for the confirmation of adding hub h ({id, name,
  // address, heard, nearby, shared}), as for a request: the full ID to
  // compare with that hub's own Settings → Mesh, and the warning. A name
  // or an announcement proves nothing; the ID does.
  function openConfirmAdd(h) {
    state.meshRequest = null;
    state.meshAddHub = h;
    renderConfirmAdd(h);
    $("mq-error").hidden = true;
    $("mq-go").disabled = false;
    $("mesh-accept-dialog").showModal();
    $("mq-go").focus();
  }

  // renderConfirmAdd writes the accept dialog's text for adding hub h.
  function renderConfirmAdd(h) {
    const label = hubLabel(h.name, h.id);
    $("mq-title").textContent = t("Add {hub}?", { hub: label });
    $("mq-id").textContent = groupedID(h.id);
    $("mq-address").hidden = false;
    $("mq-address").textContent = h.address
      ? t("This hub dials it at {address}.", { address: h.address })
      : h.nearby
        ? sentences(h.heard ? t("Heard on the local network at {address}.", { address: h.heard }) : t("Heard on the local network."),
          t("Anyone there can announce any name and ID: only the ID you compare tells who it is."))
        : t("No address: this hub waits for it to dial in.");
    $("mq-warn").hidden = !h.shared;
    $("mq-warn").textContent = h.shared ? t("Another hub also calls itself {name}. Make sure this ID is the one {name} shows in its own Settings → Mesh.", { name: h.name }) : "";
    $("mq-next").hidden = false;
    $("mq-next").textContent = addNext(h, label);
  }

  // addNext says what happens once hub h, called label, is added: a hub
  // this one can find (an address, or heard nearby) sees a request; for
  // any other, this hub waits to be dialed.
  function addNext(h, label) {
    return h.address || h.nearby
      ? t("{hub} will see a request to add this hub; the link comes up once it adds this one.", { hub: label })
      : t("This hub waits for {hub} to add it; give it an address if it is on another network.", { hub: label });
  }

  // addHub links to hub h. A hub heard nearby is added without an
  // address: discovery, and where it last dialed from, find it.
  async function addHub(h) {
    if (state.meshAdd) return;
    state.meshAdd = h.id;
    $("mq-go").disabled = true;
    const body = { id: h.id };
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
    toast(sentences(t("Added {hub}.", { hub: label }), addNext(h, label)));
    loadMesh();
  }

  // openLinkForm opens the form that changes link l.
  function openLinkForm(l) {
    state.meshEdit = l.id;
    renderLinkForm(l);
    $("ml-address").value = l.address || "";
    $("ml-off").checked = !!l.off;
    $("ml-error").hidden = true;
    $("mesh-link-form").hidden = false;
    $("ml-address").focus();
  }

  // renderLinkForm writes the title of the form that changes link l.
  function renderLinkForm(l) {
    $("ml-title").textContent = t("Link to {hub}", { hub: linkName(l) });
    $("ml-id").textContent = "ID " + groupedID(l.id);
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
      off: $("ml-off").checked,
    };
    try {
      await api("PUT", `/api/v1/admin/mesh/links/${encodeURIComponent(id)}`, body);
      toast(t("Saved the link"));
    } catch (err) {
      return formError("ml-error", err.message);
    }
    closeLinkForm();
    loadMesh();
  }

  async function removeLink(l) {
    const name = linkName(l);
    if (!confirm(t("Remove the link to {hub}? Its boards, and those of hubs reached only through it, go from the list.", { hub: name }))) return;
    try {
      await api("DELETE", `/api/v1/admin/mesh/links/${encodeURIComponent(l.id)}`);
      toast(t("Removed the link to {hub}", { hub: name }));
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

  // loadHealth asks what keeps benchhub from working as it should. Only
  // its owner can fix that, so nobody else is told.
  async function loadHealth() {
    if (!state.owner) return;
    try {
      state.health = await api("GET", "/api/v1/admin/health");
    } catch (_) {
      return; // benchhub is restarting; the next look tells.
    }
    renderHealth();
  }

  // LOSES names what is not saved while a folder cannot be written.
  const LOSES = {
    settings: () => t("device settings"),
    logs: () => t("session logs"),
    uploads: () => t("uploaded files"),
  };

  // renderHealth shows the folders benchhub cannot write to, on every page.
  function renderHealth() {
    const folders = (state.health && state.health.folders) || [];
    $("health-bar").replaceChildren(...folders.map((f) => el("p", "", t("benchhub cannot write to {path}, so these are not saved: {what}. Move benchhub to a folder of your own, or allow its account to write to this one. The system says: {error}", {
      path: f.path, error: f.error,
      what: f.loses.map((l) => (LOSES[l] ? LOSES[l]() : l)).join(lang === "zh-CN" ? "、" : ", "),
    }))));
    $("health-bar").hidden = !folders.length;
  }

  // onVersion answers a click on the version in the top bar: the owner
  // goes to About & updates, agents see the version in a small box.
  function onVersion() {
    if (state.owner) return go("/settings/about");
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
    b.textContent = t("Checking…");
    $("ab-error").hidden = true;
    try {
      renderUpdate(await api("POST", "/api/v1/admin/update/check"));
    } catch (err) {
      formError("ab-error", err.message);
    } finally {
      b.disabled = false;
      b.textContent = t("Check for updates");
    }
  }

  async function installUpdate() {
    const u = state.update;
    if (!u || !u.can_install) return;
    const ok = confirm(
      t("Update benchhub to {version}?", { version: u.latest }) + "\n\n" +
        t("benchhub restarts: consoles and agents lose their connection for a few seconds. Devices that are connected now are connected again, and this page reloads by itself."),
    );
    if (!ok) return;
    const b = $("ab-install");
    b.disabled = true;
    b.textContent = t("Downloading…");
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
    toast(t("Updating to {version}. The page reloads when benchhub is back.", { version: u.latest }));
  }

  // renderUpdate shows an update status on About & updates, and the dots on
  // the version and on the tab.
  function renderUpdate(u) {
    state.update = u;
    $("update-dot").hidden = !u.can_install;
    $("s-update-on").hidden = !u.can_install;
    $("ab-latest").textContent = u.latest || "–";
    $("ab-checked").textContent = u.checked ? new Date(u.checked).toLocaleString() : t("Not yet");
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
      msg.append(t("Installing {version}. benchhub restarts in a moment.", { version: u.latest }));
    } else if (u.error) {
      msg.append(t("Could not reach GitHub: {error}", { error: tServer(u.error) }));
    } else if (u.newer && u.can_install) {
      msg.append(t("benchhub {version} is available.", { version: u.latest }) + " ", link(t("What's new")));
    } else if (u.newer || u.why_not) {
      // why_not is the server's, in English.
      const why = u.why_not;
      msg.append((why ? `${why.charAt(0).toUpperCase()}${why.slice(1)}.` : t("This benchhub cannot install it.")) + " ");
      if (u.release_url) msg.append(link(t("Release {version}", { version: u.latest })));
    } else if (u.latest) {
      msg.append(t("This is the latest release."));
    } else {
      msg.append(u.daily ? t("benchhub looks for a new release once a day.") : t("Click Check for updates to look for a new release."));
    }
    const b = $("ab-install");
    b.hidden = !u.can_install;
    b.disabled = false;
    b.textContent = t("Update to {version}", { version: u.latest });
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
    { id: "1", panes: 1, label: tKey("One console") },
    { id: "2-side", panes: 2, label: tKey("Two side by side") },
    { id: "2-stack", panes: 2, label: tKey("Two stacked") },
    { id: "3", panes: 3, label: tKey("Three: one left, two right") },
    { id: "4", panes: 4, label: tKey("Four in a grid") },
  ];

  function layoutOf(id) {
    return LAYOUTS.find((l) => l.id === id) || LAYOUTS[0];
  }

  // layoutsFor lists the layouts offered for device t: none with more panes
  // than consoles the user may watch.
  function layoutsFor(tg) {
    const n = tg ? tg.consoles.filter(mayWatch).length : 0;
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
    remember(panesKey(state.current), JSON.stringify({ layout: state.layout, consoles, split: state.split }));
  }

  // openPanes shows the current device in the layout remembered for it.
  // A remembered console that is gone, or that the user may no longer
  // watch, is left out, and so is a layout with more panes than consoles
  // the user may watch.
  function openPanes() {
    closePanes();
    const tg = currentTarget();
    if (!tg) return;
    let saved = null;
    try {
      saved = JSON.parse(recall(panesKey(tg.name)));
    } catch (_) {}
    if (!saved || typeof saved !== "object") saved = {};
    const offered = layoutsFor(tg);
    let layout = offered.find((l) => l.id === saved.layout);
    if (!layout) {
      const n = Math.min(layoutOf(saved.layout).panes, offered[offered.length - 1].panes);
      layout = offered.find((l) => l.panes === n);
    }
    state.layout = layout.id;
    state.paneConsoles = Array.isArray(saved.consoles) ? saved.consoles.filter((c) => typeof c === "string") : [];
    const split = saved.split && typeof saved.split === "object" ? saved.split : {};
    const share = (f) => (typeof f === "number" && f >= SPLIT_MIN && f <= 1 - SPLIT_MIN ? f : 0.5);
    state.split = { col: share(split.col), row: share(split.row) };
    applySplit();
    state.focus = 0;
    clearTimeline();
    applyLayout();
  }

  // applyLayout makes the panes the layout has, keeping those there are:
  // their streams stay open. A new pane shows the console wanted in it, or
  // else the first one the user may watch that no other pane shows. Below
  // 760 px only the first pane is shown.
  function applyLayout() {
    const tg = currentTarget();
    if (!tg) return;
    const n = narrow.matches ? 1 : layoutOf(state.layout).panes;
    panesBox.dataset.layout = n === 1 ? "1" : state.layout;
    while (state.panes.length > n) state.panes.pop().close();
    const added = [];
    while (state.panes.length < n) {
      const p = makePane();
      const c = freeConsole(tg, p, state.paneConsoles[state.panes.length - 1]);
      p.console = c ? c.name : null;
      added.push(p);
    }
    if (state.focus >= n) state.focus = 0;
    renderHeader();
    // The terminals take their size before the history arrives.
    for (const p of state.panes) p.fitNow();
    for (const p of added) p.connect();
    placeSplits();
  }

  // ---- resizing panes -------------------------------------------------------
  //
  // The lines between panes can be dragged. state.split holds where: col
  // is the left column's share of the width (two side by side, three and
  // four), row the top row's share of the height (two stacked, the right
  // column of three, and four), each remembered with the device's layout.

  const SPLIT_MIN = 0.15; // the least share a pane keeps
  const splitLines = { col: makeSplitLine("col"), row: makeSplitLine("row") };
  new ResizeObserver(() => placeSplits()).observe(panesBox);

  // applySplit lays the panes out as state.split says; their terminals fit
  // themselves to their new size.
  function applySplit() {
    const s = state.split || { col: 0.5, row: 0.5 };
    panesBox.style.setProperty("--col-a", s.col + "fr");
    panesBox.style.setProperty("--col-b", 1 - s.col + "fr");
    panesBox.style.setProperty("--row-a", s.row + "fr");
    panesBox.style.setProperty("--row-b", 1 - s.row + "fr");
    for (const axis of ["col", "row"]) splitLines[axis].setAttribute("aria-valuenow", String(Math.round(s[axis] * 100)));
    placeSplits();
  }

  // setSplit moves line axis to share f of the room, keeping every pane at
  // least 160 px wide, 100 px high and SPLIT_MIN of the room.
  function setSplit(axis, f) {
    const box = panesBox.getBoundingClientRect();
    const cs = getComputedStyle(panesBox);
    // The panes share what the gap between them leaves.
    const room = (axis === "col" ? box.width - (parseFloat(cs.columnGap) || 0) : box.height - (parseFloat(cs.rowGap) || 0));
    const min = Math.min(0.5, Math.max(SPLIT_MIN, (axis === "col" ? 160 : 100) / Math.max(room, 1)));
    state.split = { ...(state.split || { col: 0.5, row: 0.5 }), [axis]: Math.min(1 - min, Math.max(min, f)) };
    applySplit();
  }

  // placeSplits lays each line over the gap it moves, once the panes are
  // laid out, and hides the lines the layout does not have.
  function placeSplits() {
    requestAnimationFrame(() => {
      const layout = panesBox.dataset.layout;
      const has = { col: ["2-side", "3", "4"].includes(layout), row: ["2-stack", "3", "4"].includes(layout) };
      const r = state.panes.map((p) => p.el.getBoundingClientRect());
      const box = panesBox.getBoundingClientRect();
      for (const axis of ["col", "row"]) {
        const line = splitLines[axis];
        line.hidden = !has[axis] || r.length < 2 || !box.width;
        line.title = t("Drag to resize the consoles; double-click to make them equal");
        if (line.hidden) continue;
        // The panes on either side: the first and the second, but for the
        // rows of four, the first and the third, and of three, the right
        // column's two.
        const [a, b] = axis === "col" ? [r[0], r[1]] : layout === "4" ? [r[0], r[2]] : layout === "3" ? [r[1], r[2]] : [r[0], r[1]];
        if (!a || !b) {
          line.hidden = true;
          continue;
        }
        const st = line.style;
        if (axis === "col") {
          st.left = a.right - box.left + "px";
          st.width = Math.max(0, b.left - a.right) + "px";
          st.top = "0px";
          st.height = box.height + "px";
        } else {
          st.top = a.bottom - box.top + "px";
          st.height = Math.max(0, b.top - a.bottom) + "px";
          st.left = (layout === "3" ? a.left : r[0].left) - box.left + "px";
          st.width = (layout === "3" ? a.right : r[r.length - 1].right) - (layout === "3" ? a.left : r[0].left) + "px";
        }
      }
    });
  }

  // makeSplitLine makes the line that moves axis: dragged, with the arrow
  // keys across it, and back to the middle on a double click.
  function makeSplitLine(axis) {
    const line = el("div", "pane-split");
    line.dataset.axis = axis;
    line.hidden = true;
    line.tabIndex = 0;
    line.setAttribute("role", "separator");
    line.setAttribute("aria-orientation", axis === "col" ? "vertical" : "horizontal");
    line.setAttribute("aria-valuemin", "0");
    line.setAttribute("aria-valuemax", "100");
    panesBox.appendChild(line);
    line.addEventListener("pointerdown", (e) => {
      if (e.button !== 0) return;
      e.preventDefault();
      line.setPointerCapture(e.pointerId);
      panesBox.classList.add("resizing-" + axis);
      const move = (ev) => {
        const box = panesBox.getBoundingClientRect();
        const cs = getComputedStyle(panesBox);
        const gap = parseFloat(axis === "col" ? cs.columnGap : cs.rowGap) || 0;
        const at = axis === "col" ? ev.clientX - box.left : ev.clientY - box.top;
        const size = axis === "col" ? box.width : box.height;
        setSplit(axis, (at - gap / 2) / Math.max(1, size - gap));
      };
      // The drag ends once, however it ends: the button goes up, the
      // browser cancels it, or the line is hidden and loses the pointer.
      const ends = ["pointerup", "pointercancel", "lostpointercapture"];
      const done = () => {
        line.removeEventListener("pointermove", move);
        for (const n of ends) line.removeEventListener(n, done);
        panesBox.classList.remove("resizing-" + axis);
        savePanes();
      };
      line.addEventListener("pointermove", move);
      for (const n of ends) line.addEventListener(n, done);
    });
    line.addEventListener("dblclick", () => {
      setSplit(axis, 0.5);
      savePanes();
    });
    line.addEventListener("keydown", (e) => {
      const across = axis === "col" ? { ArrowLeft: -1, ArrowRight: 1 } : { ArrowUp: -1, ArrowDown: 1 };
      const d = across[e.key];
      if (!d) return;
      e.preventDefault();
      setSplit(axis, (state.split || { col: 0.5, row: 0.5 })[axis] + d * 0.05);
      savePanes();
    });
    return line;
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
  function freeConsole(tg, p, name) {
    const shown = new Set(state.panes.filter((x) => x !== p).map((x) => x.console));
    const free = (c) => mayWatch(c) && !shown.has(c.name);
    return tg.consoles.find((c) => c.name === name && free(c)) || tg.consoles.find(free) || null;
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
  function renderPanes(tg) {
    const several = state.panes.length > 1;
    state.panes.forEach((p, i) => {
      p.head.hidden = !several;
      p.el.classList.toggle("focused", several && i === state.focus);
      p.el.setAttribute("aria-label", p.console ? t("Console {name}", { name: p.console }) : t("Console"));
      if (!several) return;
      const shown = new Set(state.panes.filter((x) => x !== p).map((x) => x.console));
      // Rebuilt only when it changes: a rebuild would close an open list.
      const key = JSON.stringify([lang, p.console, tg.consoles.map((c) => [c.name, mayWatch(c), shown.has(c.name)])]);
      if (p.pickKey !== key) {
        p.pickKey = key;
        p.pick.replaceChildren(...tg.consoles.map((c) => {
          const o = el("option", "", c.name);
          o.value = c.name;
          o.disabled = !mayWatch(c) || shown.has(c.name);
          o.title = !mayWatch(c) ? t(NOT_WATCHABLE) : shown.has(c.name) ? t("Shown in another pane") : connectionText(c, true);
          o.selected = c.name === p.console;
          return o;
        }));
      }
      const c = tg.consoles.find((x) => x.name === p.console);
      p.pick.title = c ? connectionText(c, true) : "";
      p.port.hidden = !c || !tg.connected;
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
    p.ctl.title = !h ? t("Nobody has control of {name}. Typing here takes it.", { name })
      : isMe(h) ? t("You have control of {name}", { name }) : t("{who} has control of {name}", { who: who(h), name });
  }

  // ---- terminal settings ---------------------------------------------------
  //
  // How the terminals copy and paste, kept in this browser for every
  // device. The terminal menu in the header changes them.

  const TERM_KEY = "benchhub.term";
  const FONT_SIZES = [11, 12, 13, 14, 15, 16, 18, 20];
  // PASTE_PACES are the speeds of a slow paste, in ms per character and
  // ms more after each line; "off" pastes at full speed.
  const PASTE_PACES = { off: null, fast: { char: 1, line: 20 }, medium: { char: 3, line: 100 }, slow: { char: 10, line: 300 } };
  // A Mac copies and pastes with ⌘C and ⌘V already, and Ctrl+C there is
  // only the interrupt.
  const isMac = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
  const termSettings = (() => {
    const s = { copyOnSelect: false, winKeys: true, confirmPaste: true, slowPaste: "off", fontSize: 13 };
    try {
      const saved = JSON.parse(recall(TERM_KEY));
      if (saved && typeof saved === "object") {
        for (const k of Object.keys(s)) if (typeof saved[k] === typeof s[k]) s[k] = saved[k];
      }
    } catch (_) {}
    if (!FONT_SIZES.includes(s.fontSize)) s.fontSize = 13;
    if (!Object.hasOwn(PASTE_PACES, s.slowPaste)) s.slowPaste = "off";
    return s;
  })();

  // The last but one has only the symbols of shell prompts (see app.css).
  let termFont = 'ui-monospace, "Cascadia Mono", "SF Mono", Consolas, "DejaVu Sans Mono", "benchhub symbols", monospace';
  // It loads when the first symbol is shown, and xterm.js has measured that
  // symbol in another font by then, so the rest of its line is off. A font
  // of another name makes it measure again.
  document.fonts.addEventListener("loadingdone", (e) => {
    if (!e.fontfaces.some((f) => f.family.includes("benchhub symbols"))) return;
    termFont += ", monospace";
    for (const p of state.panes) p.term.options.fontFamily = termFont;
  });

  function saveTermSettings() {
    remember(TERM_KEY, JSON.stringify(termSettings));
  }

  // The menu is a small dialog: its check boxes leave it open, a click
  // elsewhere or Esc closes it.
  function showTermMenu(open) {
    $("term-menu").hidden = !open;
    $("term-btn").setAttribute("aria-expanded", String(open));
    if (!open) return;
    $("t-copy-select").checked = termSettings.copyOnSelect;
    $("t-win-keys").checked = termSettings.winKeys;
    $("t-win-keys-row").hidden = isMac;
    $("t-confirm-paste").checked = termSettings.confirmPaste;
    $("t-slow-paste").value = termSettings.slowPaste;
    $("t-font-size").value = String(termSettings.fontSize);
    const p = focusedPane();
    $("t-search").disabled = $("t-save").disabled = $("t-clear").disabled = !p || !p.console;
    const tg = currentTarget();
    const c = p && tg ? tg.consoles.find((x) => x.name === p.console) : null;
    $("t-get").hidden = !c || c.driver !== "ssh";
    $("t-get").disabled = readOnly(tg);
  }
  $("term-btn").onclick = () => showTermMenu($("term-menu").hidden);
  document.addEventListener("pointerdown", (e) => {
    if (!$("term-menu").hidden && !$("term-btn").parentElement.contains(e.target)) showTermMenu(false);
  });
  $("term-menu").addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    showTermMenu(false);
    $("term-btn").focus();
  });
  $("t-copy-select").onchange = (e) => {
    termSettings.copyOnSelect = e.target.checked;
    saveTermSettings();
  };
  $("t-win-keys").onchange = (e) => {
    termSettings.winKeys = e.target.checked;
    saveTermSettings();
  };
  $("t-confirm-paste").onchange = (e) => {
    termSettings.confirmPaste = e.target.checked;
    saveTermSettings();
  };
  $("t-slow-paste").onchange = (e) => {
    termSettings.slowPaste = Object.hasOwn(PASTE_PACES, e.target.value) ? e.target.value : "off";
    saveTermSettings();
  };
  $("t-font-size").onchange = (e) => {
    termSettings.fontSize = Number(e.target.value);
    saveTermSettings();
    for (const p of state.panes) p.fitNow();
  };
  $("t-search").onclick = () => {
    showTermMenu(false);
    focusedPane()?.openFind();
  };
  $("t-save").onclick = () => {
    showTermMenu(false);
    const p = focusedPane();
    if (!p || !p.console) return;
    saveOutput(p);
    p.term.focus();
  };
  $("t-get").onclick = () => {
    showTermMenu(false);
    openGet();
  };
  $("t-clear").onclick = () => {
    showTermMenu(false);
    const p = focusedPane();
    if (!p) return;
    p.term.clear();
    p.term.focus();
  };

  // saveOutput downloads what pane p's terminal holds as a text file: its
  // last 10000 lines, with lines the terminal wrapped joined again.
  function saveOutput(p) {
    const buf = p.term.buffer.normal;
    const lines = [];
    for (let i = 0; i < buf.length; i++) {
      const line = buf.getLine(i);
      if (!line) continue;
      // Spaces at the end of a line are dropped, except where it goes on
      // in the next row.
      const text = line.translateToString(!buf.getLine(i + 1)?.isWrapped);
      if (line.isWrapped && lines.length) lines[lines.length - 1] += text;
      else lines.push(text);
    }
    while (lines.length && !lines[lines.length - 1]) lines.pop();
    const d = new Date();
    const two = (n) => String(n).padStart(2, "0");
    const stamp = `${d.getFullYear()}${two(d.getMonth() + 1)}${two(d.getDate())}-${two(d.getHours())}${two(d.getMinutes())}${two(d.getSeconds())}`;
    // A board of another hub is hub/board.
    const name = `${state.current}-${p.console}-${stamp}.txt`.replace(/[^\w.-]/g, "_");
    const url = URL.createObjectURL(new Blob([lines.join("\n") + "\n"], { type: "text/plain;charset=utf-8" }));
    const a = el("a");
    a.href = url;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10000);
  }

  // pasteAllowed asks before text of several lines goes to pane p's
  // console, where a shell runs each line as soon as it arrives. A shell
  // that asked for bracketed paste waits for Enter instead, and is not
  // asked about.
  function pasteAllowed(p, text) {
    if (!termSettings.confirmPaste || p.term.modes.bracketedPasteMode) return true;
    const lines = text.replace(/(\r\n|\r|\n)$/, "").split(/\r\n|\r|\n/);
    if (lines.length < 2) return true;
    const shown = lines.slice(0, 3).map((l) => (l.length > 80 ? l.slice(0, 79) + "…" : l));
    if (lines.length > 3) shown.push("…");
    return confirm(
      t("Paste {n} lines into {name}? A shell runs each line as soon as it arrives.", { n: lines.length, name: p.console }) +
        "\n\n" + shown.join("\n") + "\n\n" + t("The terminal menu can turn this question off."),
    );
  }

  // pastePaced sends text to pane p's console a few characters at a time,
  // as fast as pace allows, for a boot loader that loses characters when
  // they come faster than it echoes them. Lines end in CR and a shell that
  // asked for bracketed paste gets it, as from xterm.js. Typing in the
  // pane, another console in it or a click on its note stops the rest.
  function pastePaced(p, text, pace) {
    p.stopPaste?.();
    let data = text.replace(/\r?\n/g, "\r");
    if (p.term.modes.bracketedPasteMode) data = "\x1b[200~" + data + "\x1b[201~";
    const chars = Array.from(data);
    let i = 0;
    let timer = 0;
    let due = performance.now();
    const stop = (stopped) => {
      clearTimeout(timer);
      p.stopPaste = null;
      p.pasting.hidden = true;
      if (stopped) paneNote(p, t("Paste stopped"));
    };
    const tick = () => {
      // A stream that closed takes no more; the note says the paste stopped.
      if (!p.ws || p.ws.readyState !== WebSocket.OPEN) return stop(true);
      const now = performance.now();
      // A tick that comes late (a tab in the background runs timers once a
      // second) does not make up for lost time in one burst.
      due = Math.max(due, now - 10);
      let chunk = "";
      while (i < chars.length && due <= now) {
        const c = chars[i++];
        chunk += c;
        due += pace.char + (c === "\r" ? pace.line : 0);
        if (c === "\r") break;
      }
      if (chunk && !sendInput(p, chunk)) return stop(false);
      if (i >= chars.length) return stop(false);
      p.pasting.textContent = t("Pasting {done}/{total} · click to stop", { done: i, total: chars.length });
      p.pasting.hidden = false;
      timer = setTimeout(tick, Math.max(1, Math.min(10, due - performance.now())));
    };
    p.stopPaste = () => stop(true);
    tick();
  }

  // consoleDriver is the driver of pane p's console: "serial", "ssh" or "rtt".
  function consoleDriver(p) {
    return currentTarget()?.consoles.find((c) => c.name === p.console)?.driver || "";
  }

  // terminalKey says what key event e does in terminal term other than
  // typing: "copy" the selection, "paste" (the browser pastes, and
  // xterm.js sends what it pastes), "search" the output, or "" for a key
  // that goes to the board. Ctrl+Shift+C, V and F are the terminal's own keys;
  // like Windows Terminal, Ctrl+C copies while text is selected and Ctrl+V
  // pastes, unless the menu says otherwise.
  function terminalKey(e, term) {
    if (!e.ctrlKey || e.altKey || e.metaKey) return "";
    // The letter's place on the keyboard for layouts without Latin letters.
    const k = /^[a-z]$/i.test(e.key) ? e.key.toLowerCase() : e.code.startsWith("Key") ? e.code.slice(3).toLowerCase() : "";
    if (e.shiftKey) return k === "c" ? "copy" : k === "v" ? "paste" : k === "f" ? "search" : "";
    if (isMac || !termSettings.winKeys) return "";
    // A selection of blank cells has no text to copy, and one copied on
    // select is on the clipboard already: Ctrl+C interrupts then.
    if (k === "c" && !termSettings.copyOnSelect && term.getSelection()) return "copy";
    return k === "v" ? "paste" : "";
  }

  // copySelection puts the text selected in pane p on the clipboard and
  // says so in the pane. Ctrl+C also clears the selection, so that the
  // next Ctrl+C interrupts.
  async function copySelection(p, clear) {
    const text = p.term.getSelection();
    if (clear) p.term.clearSelection();
    if (!text) return;
    const ok = await writeClipboard(text);
    if (ok) paneNote(p, t("Copied"));
    else toast(t("The browser did not let the page copy. Press Ctrl+Insert, or right-click and choose Copy."), "error");
  }

  // FIND_COLORS mark the matches of a search in the output, the current
  // one brighter; the terminal is dark in both page themes.
  const FIND_COLORS = {
    matchBackground: "#4a3f12",
    matchBorder: "#8a7420",
    matchOverviewRuler: "#c9a227",
    activeMatchBackground: "#a35a07",
    activeMatchColorOverviewRuler: "#f59e0b",
  };

  // makeFind makes pane p's search bar, which finds text in what its
  // terminal holds, and returns it. p.openFind shows it; Enter and
  // Shift+Enter go to the next and the previous match, Esc closes it.
  // p.showMatches, called by the search addon, shows where the current
  // match is among them.
  function makeFind(p) {
    const bar = el("div", "pane-find");
    const input = el("input");
    const count = el("span", "pane-find-count");
    const prev = el("button", "icon-btn", "↑");
    const next = el("button", "icon-btn", "↓");
    const close = el("button", "icon-btn", "×");
    bar.hidden = true;
    input.type = "text";
    input.spellcheck = false;
    input.autocomplete = "off";
    prev.type = next.type = close.type = "button";
    // In the page's language when it opens: the language may change.
    const label = () => {
      input.setAttribute("aria-label", t("Find in the output"));
      input.placeholder = t("Find in the output");
      prev.title = t("Previous match (Shift+Enter)");
      next.title = t("Next match (Enter)");
      close.title = t("Close (Esc)");
    };
    bar.append(input, count, prev, next, close);

    const find = (back, incremental) => {
      const q = input.value;
      if (!q) {
        p.search.clearDecorations();
        count.textContent = "";
        return;
      }
      const opts = { decorations: FIND_COLORS, incremental };
      if (back) p.search.findPrevious(q, opts);
      else p.search.findNext(q, opts);
    };
    const hide = () => {
      bar.hidden = true;
      p.search.clearDecorations();
      p.term.focus();
    };
    p.showMatches = ({ resultIndex, resultCount }) => {
      if (!input.value) return;
      count.textContent = !resultCount ? t("No matches") : resultIndex >= 0 ? `${resultIndex + 1}/${resultCount}` : String(resultCount);
    };
    p.openFind = () => {
      label();
      // A selection of one line is what to look for.
      const sel = p.term.hasSelection() ? p.term.getSelection() : "";
      if (sel && !sel.includes("\n")) input.value = sel;
      bar.hidden = false;
      input.focus();
      input.select();
      if (input.value) find(false, false);
    };
    input.oninput = () => find(false, true);
    input.onkeydown = (e) => {
      // Enter that ends composing Chinese text is not a search.
      if (e.isComposing || e.keyCode === 229) return;
      if (e.key === "Enter") find(e.shiftKey, false);
      else if (e.key === "Escape") hide();
      else return;
      e.preventDefault();
    };
    prev.onclick = () => find(true, false);
    next.onclick = () => find(false, false);
    close.onclick = hide;
    return bar;
  }

  // The smallest font that shows a larger terminal than fits; one that is
  // larger still is scrolled.
  const SMALLEST_FONT = 6;
  const sameSize = (a, b) => !!a && !!b && a.cols === b.cols && a.rows === b.rows;

  // paneNote shows a short note in pane p's bottom right corner.
  function paneNote(p, text, ms = 1200) {
    clearTimeout(p.noteTimer);
    p.note.textContent = text;
    p.note.hidden = false;
    p.noteTimer = setTimeout(() => (p.note.hidden = true), ms);
  }

  // Copying on select: the selection is final once xterm.js has seen the
  // button go up. Its listener is on the document, and this one, on the
  // window, comes after it, still in the user's action, which a copy
  // without the clipboard API needs.
  let selectingIn = null; // the pane where the left button went down
  window.addEventListener("mouseup", (e) => {
    const p = selectingIn;
    selectingIn = null;
    if (!p || p.closed || e.button !== 0 || !termSettings.copyOnSelect || !p.term.hasSelection()) return;
    copySelection(p, false);
  });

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
      note: el("div", "pane-note"), // "Copied", for a moment
      pasting: el("button", "pane-note pane-pasting"), // a slow paste's progress
      stopPaste: null, // stops a slow paste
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
      own: null, // the size of a terminal that fills the pane
      size: null, // the size the console's terminal has, as the hub says
      asked: false, // the hub was told a new size of one that counted
      borrowed: false, // the pane shows the terminal in a size not its own
      lastError: "", // the stream's last refusal, shown if it then closes
      pickKey: "",
    };
    p.pick.setAttribute("aria-label", t("Console in this pane"));
    p.head.append(p.pick, p.port, p.ctl);
    p.note.hidden = true;
    p.pasting.type = "button";
    p.pasting.hidden = true;
    p.pasting.onclick = () => {
      p.stopPaste?.();
      term.focus();
    };
    p.body.append(p.box, p.note, p.pasting, makeFind(p));
    p.el.append(p.head, p.body);
    // Before the overlays, so that the panes are the grid's first cells.
    panesBox.insertBefore(p.el, $("focus-hint"));
    state.panes.push(p);

    const term = (p.term = new Terminal({
      cursorBlink: true,
      scrollback: 10000,
      fontFamily: termFont,
      fontSize: termSettings.fontSize,
      // The search addon marks its matches with decorations.
      allowProposedApi: true,
      // The terminal stays dark in both page themes: serial output's colours
      // are made for a dark background. Keep in step with --term-bg in app.css.
      theme: { background: "#18181c", foreground: "#e7e7ec", cursor: "#a5b4fc", cursorAccent: "#18181c", selectionBackground: "#3a3b5e" },
    }));
    p.fit = new FitAddon.FitAddon();
    term.loadAddon(p.fit);
    p.search = new SearchAddon.SearchAddon();
    term.loadAddon(p.search);
    p.search.onDidChangeResults(p.showMatches);
    term.open(p.box);

    term.onData((data) => {
      if (!p.ws || p.ws.readyState !== WebSocket.OPEN) return;
      if (REPORT.test(data)) {
        // A program asks one terminal. Of several windows of the person at
        // work, only the one whose size counts answers: the program takes
        // further answers for keys, and they end up in the shell.
        const asked = !p.size || sameSize(p.size, p.own) || /^\x1b\[[IO]$/.test(data); // the focus is each window's own
        if (asked && !p.replaying && holdsConsole(p.console)) p.send({ type: "input", data });
        return;
      }
      // Typing stops a slow paste; the key itself still goes.
      p.stopPaste?.();
      sendInput(p, data);
    });
    term.attachCustomKeyEventHandler((e) => {
      if (e.key === "Control") ctrlAtTerm = e.type === "keydown";
      if (browserKey(e)) return false;
      const action = terminalKey(e, term);
      if (action) {
        if (action === "copy") {
          // Ctrl+Shift+C with nothing selected does nothing either: the
          // browser would open its developer tools.
          if (e.type === "keydown") copySelection(p, !e.shiftKey);
          e.preventDefault();
        } else if (action === "search") {
          if (e.type === "keydown") p.openFind();
          e.preventDefault();
        }
        // A paste is left to the browser, which pastes into the terminal.
        return false;
      }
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
      p.tellSize(); // another page may have changed it meanwhile
    });
    p.el.addEventListener("pointerdown", () => focusPane(p));
    p.box.addEventListener("mousedown", (e) => (selectingIn = e.button === 0 ? p : null), true);
    // A paste is looked at before xterm.js sends it: several lines are
    // asked about first, and a serial console may get it slowly. One the
    // user may not type is left to xterm.js, which sends it to be refused
    // with the usual banner.
    p.box.addEventListener("paste", (e) => {
      const text = e.clipboardData?.getData("text/plain");
      if (!text || readOnly(currentTarget()) || othersHold(p.console)) return;
      const pace = PASTE_PACES[termSettings.slowPaste];
      const allowed = pasteAllowed(p, text);
      if (allowed && !(pace && consoleDriver(p) === "serial")) return;
      e.preventDefault();
      e.stopPropagation();
      if (allowed) pastePaced(p, text, pace);
      term.focus();
    }, true);
    p.pick.onchange = () => {
      // Only a console no other pane shows: two streams of one console in
      // one page would only confuse.
      const tg = currentTarget();
      const c = tg && freeConsole(tg, p, p.pick.value);
      if (!c || c.name !== p.pick.value) {
        p.pick.value = p.console;
        return;
      }
      showInPane(p, c.name);
    };

    // Each pane fits its terminal to its own size, which changes with the
    // window, the layout, the banner and the side panels. A program on the
    // whole screen, such as tmux, draws for the size that the console's one
    // terminal has, though, and that is another one while somebody else
    // works on it: then the pane shows that size, in a smaller font when it
    // does not fit. Shown narrower, every status line of tmux would wrap and
    // scroll the screen. Lines of a shell wrap well in the pane's own size.
    p.fitNow = () => {
      // A hidden pane has no size; fitting it would squeeze the terminal.
      if (!p.body.clientWidth || !p.body.clientHeight) return;
      const font = (px) => {
        if (term.options.fontSize !== px) term.options.fontSize = px;
        const d = p.fit.proposeDimensions();
        return d && d.cols && d.rows ? d : null;
      };
      const own = font(termSettings.fontSize);
      if (!own) return;
      if (!sameSize(own, p.own)) {
        // While this pane's size is the one that counts, its new size will.
        if (p.size && sameSize(p.size, p.own)) p.asked = true;
        p.own = own;
        clearTimeout(sizing);
        sizing = setTimeout(p.tellSize, 100);
      }
      const theirs = p.size?.full && !p.asked && !sameSize(p.size, own) ? p.size : null;
      if (theirs) {
        const scale = Math.min(1, own.cols / theirs.cols, own.rows / theirs.rows);
        // The width of a letter does not shrink evenly with the font.
        for (let px = Math.floor(termSettings.fontSize * scale * 2) / 2; ; px -= 0.5) {
          const fits = font(Math.max(px, SMALLEST_FONT));
          if (px <= SMALLEST_FONT || (fits && fits.cols >= theirs.cols && fits.rows >= theirs.rows)) break;
        }
      }
      const { cols, rows } = theirs || own;
      if (term.cols !== cols || term.rows !== rows) term.resize(cols, rows);
      if (!!theirs !== p.borrowed) {
        p.borrowed = !!theirs;
        p.box.classList.toggle("borrowed", p.borrowed);
        if (p.borrowed) paneNote(p, t("Shown in the size of the window at work: {cols} × {rows}", { cols, rows }), 4000);
      }
    };
    const resized = new ResizeObserver(() => requestAnimationFrame(p.fitNow));
    resized.observe(p.body);
    // tellSize gives the device's terminal the size of this one, so that
    // tmux, vi or top fill it. The hub decides whose size counts, and a
    // page nobody looks at does not ask.
    p.tellSize = () => {
      if (p.own && p.live && !p.replaying && !document.hidden) p.send({ type: "size", cols: p.own.cols, rows: p.own.rows });
    };
    let sizing = 0;

    // connect opens the stream of the pane's console. Every call supersedes
    // earlier ones: a generation number makes sure only the latest socket
    // ever reaches the terminal, even when calls overlap.
    p.connect = async () => {
      p.disconnect();
      const gen = p.gen;
      const tg = currentTarget();
      if (!tg || p.closed) return;
      if (!tg.consoles.length) {
        term.reset();
        term.write("\x1b[2m" + t("This device has no console. Use the probe controls above.") + "\x1b[0m\r\n");
        loadEvents(tg.name);
        return;
      }
      // The stream stays on its console: should the user lose it, the pane
      // says so instead of quietly showing another one.
      const con = tg.consoles.find((c) => c.name === p.console) || freeConsole(tg, p);
      if (!mayWatch(con)) {
        // Opening it would be refused; asking again and again would not help.
        term.reset();
        term.write(`\x1b[2m${con ? t(NOT_WATCHABLE) : t("You may not watch any console of this device")}.\x1b[0m\r\n`);
        return;
      }
      p.closing = false;
      p.connecting = true;
      const target = tg.name;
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
      p.size = null;
      p.asked = false;
      p.fitNow();
      term.reset();
      ws.onopen = () => (p.retry = 0);
      ws.onmessage = (ev) => {
        if (p.ws !== ws) return;
        if (ev.data instanceof ArrayBuffer) term.write(new Uint8Array(ev.data));
        else p.handle(JSON.parse(ev.data));
      };
      ws.onclose = (ev) => {
        if (p.ws !== ws) return;
        p.stopPaste?.();
        p.ws = null;
        p.live = false;
        if (p.closing) return;
        if (ev.code === 1008 && ev.reason === "forbidden") {
          // The user may no longer watch this console. That is final:
          // trying again would be refused the same way.
          if (p === focusedPane()) hideBanner();
          term.write(`\r\n\x1b[33m${p.lastError || t(NOT_WATCHABLE)}\x1b[0m\r\n`);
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
      p.stopPaste?.();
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
          term.write("", () => {
            p.replaying = false;
            p.tellSize();
          });
          break;
        case "size": {
          // In step with the output: what came before was made for the size
          // so far, what follows for this one.
          const ws = p.ws;
          term.write("", () => {
            if (p.ws !== ws) return;
            p.size = m.cols ? { cols: m.cols, rows: m.rows, full: !!m.full } : null;
            p.asked = false;
            p.fitNow();
          });
          break;
        }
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
          if (p === focusedPane()) showBanner(tServer(m.error, m.code), m.code === "held" && managesConsole(p.console));
          // When the stream closes right after it, onclose says why in the
          // terminal.
          p.lastError = m.code === "forbidden" ? tServer(m.error, m.code) : "";
          break;
        case "lost": {
          const where = state.panes.length > 1 ? `${p.console}: ` : "";
          addEvent({ time: new Date().toISOString(), kind: "lost", detail: where + t("{n} bytes were overwritten before they could be shown", { n: m.lost }) });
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

  document.addEventListener("visibilitychange", () => {
    for (const p of state.panes) p.tellSize();
  });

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

  // isMe says actor a, as the board's hub reports it, is the one signed
  // in. hub is the board's hub, "" for this hub's own (the shown board's
  // when left out). Another hub knows this hub's owner and agents with
  // this hub's ID as origin, and its own owner and agents with none, just
  // as this hub knows its own: there, an actor without origin is never
  // the user, whatever its kind and ID.
  function isMe(a, hub = currentTarget()?.hub) {
    const self = state.self;
    if (!a || !a.name || !self) return false;
    if (!hub) return sameActor(a, self);
    return !!state.hubId && sameActor(a, { ...self, origin_id: state.hubId });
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
    if (!cons.length && ctl.state !== "free" && !isMe(ctl.holder)) out.push({ holder: ctl.holder || SOMEONE, what: null });
    return out;
  }

  // heldText names what h, an entry of othersHolding, holds: a console, or
  // the board.
  function heldText(h) {
    return h.what === null ? t("the board") : h.what;
  }

  // othersText says who else holds what of the shown device, for the
  // title of a button that needs the whole board; "" when nobody does.
  function othersText() {
    return othersHolding().map((h) => t("{who} has {what}", { who: who(h.holder), what: heldText(h) })).join("; ");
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
      if (c.holder && !out.some((a) => sameActor(a, c.holder))) out.push(c.holder);
    }
    if (cons.some((c) => c.state !== "free" && !c.holder)) out.push(SOMEONE);
    return out;
  }

  // controlText describes who holds what of a device.
  function controlText(ctl, hub = currentTarget()?.hub) {
    const holders = holdersOf(ctl);
    if (!holders.length) return t("Nobody has control");
    if (ctl.state === "human" || ctl.state === "agent") {
      return isMe(holders[0], hub) ? t("You have the whole board") : t("{who} has the whole board", { who: who(holders[0], hub) });
    }
    return (ctl.consoles || []).filter((c) => c.state !== "free")
      .map((c) => (isMe(c.holder, hub) ? t("You have {what}", { what: c.name }) : t("{who} has {what}", { who: who(c.holder || SOMEONE, hub), what: c.name }))).join("; ");
  }

  // holderLabel is the short text of a control pill: Free, You, or the
  // holder.
  function holderLabel(h, hub = currentTarget()?.hub) {
    if (!h) return t("Free");
    if (isMe(h, hub)) return t("You");
    return h.kind === "agent" ? t("AI: {name}", { name: actorName(h, hub) }) : shortName(h, hub);
  }

  // managesConsole says the user may take console name of the shown device
  // from someone else.
  function managesConsole(name) {
    const c = currentTarget()?.consoles.find((x) => x.name === name);
    return !!c && c.your_level === "manage";
  }

  // mayTakeBoard says the user may take the whole of board t from those
  // holding parts of it: they manage the board and every console taken.
  function mayTakeBoard(tg) {
    return !!tg && tg.your_level === "manage" && othersHolding().every((h) => h.what === null || managesConsole(h.what));
  }

  // offerBoard shows button b, next to buttons that need the whole board,
  // when someone else holds part of it and the user may take it.
  function offerBoard(b, tg) {
    const others = othersText();
    b.hidden = !others || readOnly(tg) || !mayTakeBoard(tg);
    b.title = others && t("{others}. Take the whole board from them.", { others });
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
    const tg = currentTarget();
    if (!tg) return;
    const c = scope === "board" ? null : currentConsole(tg);
    try {
      const path = `/api/v1/targets/${encodeURIComponent(tg.name)}/control/${type === "take" ? "acquire" : "release"}`;
      setControl(await api("POST", path, c ? { consoles: [c.name] } : undefined));
      loadEvents(tg.name);
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // takeBoard takes the whole board, after asking when someone else loses
  // part of it.
  function takeBoard() {
    const lost = othersHolding().map((h) => t("{who} loses {what}", { who: who(h.holder), what: heldText(h) }));
    if (lost.length && !confirm(t("Take the whole board? {lost}.", { lost: lost.join("; ") }))) return;
    changeControl("take", "board");
  }

  // othersHold says someone else holds console name (the board, for no
  // name), so that the user's keys for it are not sent.
  function othersHold(name) {
    const h = name ? consoleHolder(name) : othersHolding()[0]?.holder;
    return !!h && !isMe(h);
  }

  // refusedKeys says keys for console name are not sent, because someone
  // else holds it, and says so in the banner.
  function refusedKeys(name) {
    if (!othersHold(name)) return false;
    const h = name ? consoleHolder(name) : othersHolding()[0]?.holder;
    showBanner(() => t("{who} has control of {name}. Your keys are not sent.", { who: who(h), name: name || t("the board") }), managesConsole(name));
    return true;
  }

  // readOnly says the user may only watch board t.
  function readOnly(tg) {
    return !!tg && tg.your_level === "view";
  }

  // who names actor a in a sentence, on a board of hub (another hub's
  // name, "" for this hub's own; the shown board's when left out). Someone
  // of another hub is name@hub. "local" is the person at the board's bench
  // machine on its loopback GDB port, who needs no login there.
  function who(a, hub = currentTarget()?.hub) {
    if (!a) return t("Nobody");
    if (!a.name) return t("Someone");
    if (a.kind === "agent") return t("AI agent \"{name}\"", { name: actorName(a, hub) });
    const bench = benchOf(a, hub);
    if (bench !== null) return bench ? t("The person at {hub}'s bench machine", { hub: bench }) : t("The person at the bench machine");
    return actorName(a, hub);
  }

  function shortName(a, hub = currentTarget()?.hub) {
    if (!a.name) return t("Someone");
    const bench = benchOf(a, hub);
    if (bench !== null) return bench ? t("Bench PC ({hub})", { hub: bench }) : t("Bench PC");
    return actorName(a, hub);
  }

  // benchOf says whose bench machine actor a, the person on a GDB port,
  // is at: "" for this hub's, a hub's name for another's, or null when a
  // is someone else.
  function benchOf(a, hub) {
    return a.id === "local" && !a.origin_id ? hub || "" : null;
  }

  // actorName is a's name, with @hub for an owner or agent of another hub:
  // the hub a comes from, or for one without origin on a board of hub
  // (another hub's name, "" for this hub's own), that hub. An owner who
  // goes by their hub's name is that hub's name alone.
  function actorName(a, hub = "") {
    const origin = a.origin || (a.origin_id ? "" : hub);
    if (!origin) return a.name;
    return a.kind === "human" && a.name === origin ? origin : `${a.name}@${origin}`;
  }

  // browserKey says whether a key belongs to the browser rather than the
  // board: reloading the page (F5 with any modifier, Ctrl+Shift+R, Cmd+R),
  // full screen (F11) and the developer tools (F12). xterm.js would send
  // them to the console as escape sequences instead, and typing takes
  // control of a free board. Ctrl+R alone stays with the console: shells
  // search their history with it.
  function browserKey(e) {
    if (e.key === "F5" || e.key === "F11" || e.key === "F12") return true;
    const r = e.key === "r" || e.key === "R";
    return r && !!(e.metaKey || (e.ctrlKey && e.shiftKey));
  }

  // sendInput sends what the user typed or pasted in pane p to its
  // console, and says whether it did. Typing takes the console when it is
  // free (the server does that); keys for a board the user may only watch,
  // or for a console someone else holds, are not sent, and the banner says
  // why.
  function sendInput(p, data) {
    if (readOnly(currentTarget())) {
      showBanner(() => t("You may only watch this device."));
      return false;
    }
    if (refusedKeys(p.console)) return false;
    p.send({ type: "input", data });
    return true;
  }

  function typeKey(data) {
    focusTerm();
    // A key from the Keys menu (Ctrl-C, Esc) stops a slow paste, as typing does.
    focusedPane()?.stopPaste?.();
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
    const tg = currentTarget();
    const viewer = readOnly(tg);
    const name = currentConsole(tg)?.name || null;
    const h = name ? consoleHolder(name) : holdersOf(state.control)[0] || null;
    const pill = $("control");
    pill.className = "pill control";
    if (h) pill.classList.add(name ? consoleControl(name).state : state.control.state);
    pill.textContent = !h ? t("Free") : isMe(h) ? t("You have control") : h.kind === "agent" ? t("AI: {name}", { name: actorName(h, currentTarget()?.hub) }) : t("{who} has control", { who: shortName(h) });
    pill.title = !h
      ? (name ? t("Nobody has control of {name}. Start typing to take it, or let an AI agent acquire it.", { name }) : t("Nobody has control. Start typing to take it, or let an AI agent acquire it."))
      : t("{control}.", { control: controlText(state.control) });
    const mine = holdsConsole(name);
    const agent = !!state.you && state.you.kind === "agent";
    $("take").hidden = viewer || mine;
    $("take").title = name ? t("Take control of {name}", { name }) : t("Take control of the board");
    // People hand everything they hold to an agent; an agent releases the
    // console it is looking at.
    $("release").hidden = viewer || (agent ? !mine : !holdsAny());
    $("release").textContent = agent ? t("Release") : t("Release control");
    $("release").title = agent ? t("Release {name}", { name: name || t("the board") }) : t("Release everything you hold on this board, so that someone else or an AI agent can take it");
    $("take-board").hidden = holdsBoard();
    $("release-all").hidden = !holdsAny();
    $("control-more-wrap").hidden = viewer || !name || ($("take-board").hidden && $("release-all").hidden);
    for (const id of ["key-esc", "key-ctrlc", "break", "send-file"]) $(id).disabled = viewer;
    // Flashing over a serial port needs the whole board.
    const flash = $("flash-chip");
    const others = othersText();
    flash.disabled = viewer || !!others;
    flash.dataset.title ??= staticAttr(flash, "title");
    flash.title = others || t(flash.dataset.title);
    const down = linkDownText();
    if (down) {
      showBanner(down);
    } else if (h && !isMe(h) && !viewer) {
      showBanner(t("{who} has control of {name}.", { who: who(h), name: name || t("the board") }), managesConsole(name));
    } else {
      hideBanner();
    }
    for (const p of state.panes) paneControl(p);
    if (tg && !quiet) {
      tg.control = state.control;
      renderDeviceList();
    }
    if (tg && tg.probe) renderProbe(tg, tg.probe);
    if (tg && tg.power) renderPower(tg, tg.power);
  }

  // linkDownText says that the link to the shown board's hub is down, while
  // it is; "" otherwise.
  function linkDownText() {
    const d = state.linkDown;
    return d && d.name === state.current ? t("The link to {hub} is down; reconnecting", { hub: d.hub }) : "";
  }

  // portLabel says how a console's port is doing (ConsoleStatus.state):
  // still being opened is not a failure; benchhub calls it failed only when
  // the port has not opened within its timeout.
  const PORT_WAITING = new Set(["connecting", "reconnecting", "paused"]);

  function portLabel(st) {
    const err = tServer(st.last_error || "");
    switch (st.state || (st.connected ? "open" : "failed")) {
      case "open":
        return { cls: "ok", text: t("Connected"), title: "" };
      case "connecting":
        return { cls: "busy", text: t("Connecting…"), title: err && t("Not open yet: {error}. Still trying.", { error: err }) };
      case "reconnecting":
        return { cls: "busy", text: t("Reconnecting…"), title: err ? t("The port was lost: {error}. Opening it again.", { error: err }) : t("The port was lost. Opening it again.") };
      case "paused":
        return { cls: "halted", text: t("Paused"), title: err ? `${err[0].toUpperCase()}${err.slice(1)}.` : t("The port is lent to another program.") };
      case "closed":
        return { cls: "bad", text: t("Port closed"), title: err };
      default:
        return { cls: "bad", text: t("Not connected"), title: err ? t("{error}. benchhub keeps trying.", { error: err }) : t("The port did not open. benchhub keeps trying.") };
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
  // focused pane's console. Text the page words itself comes as a function
  // that gives it in the current language, so that a switch can draw it
  // again; a server's message comes as a string.
  function showBanner(text, take) {
    state.banner = text;
    $("banner-text").textContent = typeof text === "function" ? text() : text;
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

  // addEvent adds event e to list: the shown device's timeline, whose
  // actors its hub reports, unless another list of this hub's own is given.
  function addEvent(e, list = $("timeline")) {
    list.appendChild(eventItem(e, false, list.id === "timeline" ? currentTarget()?.hub || "" : ""));
    while (list.children.length > 300) list.firstChild.remove();
    list.scrollTop = list.scrollHeight;
  }

  // eventItem is event e as an item of a timeline: when, who and what. hub
  // is the hub that reported it, "" for this hub.
  function eventItem(e, long, hub = "") {
    const li = document.createElement("li");
    if (e.actor) li.classList.add(e.actor.kind);
    if (e.kind === "crash") li.classList.add("crash");
    const name = e.actor ? (e.actor.kind === "agent" ? t("AI {name}", { name: actorName(e.actor, hub) }) : shortName(e.actor, hub)) : t("system");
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
      // 404: no Bluetooth on this system; 403: an agent while the
      // Bluetooth tools are off.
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
    $("ble-count").title = t("{n} connected", { n });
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
    if (!state.owner) return;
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

  // ownerName names who connected a Bluetooth device: always this hub's
  // adapter, whatever board is shown.
  function ownerName(a) {
    if (isMe(a, "")) return t("you");
    return a.kind === "agent" ? t("AI {name}", { name: actorName(a) }) : shortName(a, "");
  }

  // ago says how long ago time was: "12 s", "3 min" or "1 h 5 min".
  function ago(time) {
    const s = Math.max(0, Math.round((Date.now() - new Date(time)) / 1000));
    if (s < 60) return t("{n} s", { n: s });
    if (s < 3600) return t("{n} min", { n: Math.floor(s / 60) });
    return t("{h} h {m} min", { h: Math.floor(s / 3600), m: Math.floor((s % 3600) / 60) });
  }

  function renderBLEConns() {
    const box = $("ble-conns");
    const conns = state.ble.conns;
    box.replaceChildren();
    $("ble-conn-count").textContent = conns.length ? t("{n} of {max}", { n: conns.length, max: 4 }) : "";
    if (!conns.length) {
      box.appendChild(el("p", "ble-hint", t("No device is connected. Agents connect with ble_connect; you can connect from a scan.")));
      if (state.ble.open) closeBLEDetail();
      return;
    }
    if (state.ble.open && !conns.some((c) => c.address === state.ble.open)) closeBLEDetail();
    const viewer = !state.ble.allowed;
    for (const c of conns) {
      const row = el("div", "ble-row" + (c.address === state.ble.open ? " picked" : ""));
      const badge = el("span", "badge " + c.owner.kind, ownerName(c.owner));
      badge.title = t("Connected by {who}", { who: who(c.owner, "") });
      const subs = c.subscribed && c.subscribed.length ? " · " + t("notifications from {n}", { n: c.subscribed.length }) : "";
      row.append(
        el("span", "ble-name", c.name || t("(no name)")),
        el("span", "ble-addr", c.address),
        badge,
        el("span", "ble-meta", t("for {since}, used {used} ago", { since: ago(c.since), used: ago(c.last_used) }) + subs),
      );
      const actions = el("span", "ble-actions");
      const details = el("button", "btn small", c.address === state.ble.open ? t("Hide") : t("Details"));
      details.type = "button";
      details.onclick = () => (c.address === state.ble.open ? closeBLEDetail() : openBLEDetail(c.address));
      actions.append(details);
      if (!viewer && (isMe(c.owner, "") || (state.self && state.self.kind === "human"))) {
        const off = el("button", "btn small danger", t("Disconnect"));
        off.type = "button";
        off.onclick = () => disconnectBLE(c);
        actions.append(off);
      }
      row.append(actions);
      box.appendChild(row);
    }
  }

  async function disconnectBLE(c) {
    if (!isMe(c.owner, "") && !confirm(t("Disconnect {device}? {who} connected to it and is told who ended it.", { device: c.name || c.address, who: who(c.owner, "") }))) return;
    try {
      await api("POST", `/api/v1/ble/devices/${encodeURIComponent(c.address)}/disconnect`);
      toast(t("Disconnected"));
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
    note.textContent = t("Listening for {n} seconds…", { n: 5 });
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
          el("span", "ble-name", adv.name || t("(no name)")),
          el("span", "ble-addr", adv.address),
          el("span", "ble-rssi", adv.rssi + " dBm"),
          el("span", "ble-meta", svc ? t("advertises {services}", { services: (adv.services || []).join(", ") }) : ""),
        );
        const actions = el("span", "ble-actions");
        if (!viewer) {
          const b = el("button", "btn small", t("Connect"));
          b.type = "button";
          b.onclick = () => connectBLE(adv.address, b);
          actions.append(b);
        }
        row.append(actions);
        box.appendChild(row);
      }
      note.textContent = found.length
        ? t("{n} found, strongest first. A connected device usually stops advertising.", { n: found.length })
        : name ? t("Nothing whose name contains \"{name}\" is advertising nearby.", { name }) : t("Nothing is advertising nearby.");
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
      toast(t("Connected to {address}", { address }));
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
    $("ble-detail-title").textContent = `${st.name || t("(no name)")} · ${st.address}`;
    const svcBox = $("ble-services");
    // Keep values read a moment ago.
    const shown = {};
    for (const v of svcBox.querySelectorAll("[data-value]")) shown[v.dataset.value] = v.textContent;
    svcBox.replaceChildren();
    for (const svc of st.services || []) {
      const block = el("div", "ble-svc");
      block.append(el("div", "ble-svc-id", t("Service {uuid}", { uuid: svc.uuid })));
      for (const ch of svc.characteristics) {
        const line = el("div", "ble-char");
        const props = ch.properties && ch.properties.length ? ch.properties.join(", ") : t("properties not reported");
        line.append(el("span", "ble-addr", ch.uuid), el("span", "ble-meta", props));
        const key = svc.uuid + "/" + ch.uuid;
        const value = el("span", "ble-value", shown[key] || "");
        value.dataset.value = key;
        if (!ch.properties || !ch.properties.length || ch.properties.includes("read")) {
          const b = el("button", "btn small", t("Read"));
          b.type = "button";
          b.onclick = async () => {
            try {
              const v = await api("GET", `${path}/read?service=${encodeURIComponent(svc.uuid)}&characteristic=${encodeURIComponent(ch.uuid)}`);
              value.textContent = v.text !== undefined ? `"${v.text}" (${v.hex})` : v.hex || t("(empty)");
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
    if (!notes.items.length) list.appendChild(el("li", "ble-hint", t("None yet. Notifications arrive after someone subscribes to a characteristic.")));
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
      // The session ended: signed out elsewhere, the password or token
      // changed, the agent was removed, or the session expired. Loading
      // the page again finds the stored session refused and asks to sign
      // in (or to set up, if the owner has no password any more). An
      // editor with unsaved changes is not lost that way: the sign-in
      // dialog opens over it, and what was asked fails, to be tried again
      // once signed in. Before start (state.you unset), and for a sign-in,
      // a 401 is the answer the caller waits for.
      if (!state.dirty) {
        location.reload();
        return new Promise(() => {});
      }
      if (!$("login").open) askLogin(() => t(SIGNED_OUT));
      const err = new Error(t(SIGNED_OUT));
      err.status = res.status;
      throw err;
    }
    if (!res.ok) {
      const err = new Error(tServer((data && data.error) || res.statusText, data && data.code));
      err.status = res.status;
      err.code = data && data.code;
      err.device = data && data.device;
      err.partial = data && data.partial;
      err.retryAfter = Number(res.headers.get("Retry-After")) || 0;
      if (err.code === "folder_not_writable") loadHealth();
      throw err;
    }
    return data;
  }

  // apiFile is api for a POST whose answer is a file, not JSON.
  async function apiFile(path, body, signal) {
    const headers = { "Content-Type": "application/json" };
    if (state.token) headers.Authorization = "Bearer " + state.token;
    state.inflight++;
    let res;
    try {
      res = await fetch(path, { method: "POST", headers, signal, body: JSON.stringify(body) });
    } finally {
      state.inflight--;
    }
    if (!res.ok) {
      let data = null;
      try {
        data = await res.json();
      } catch (_) {}
      const err = new Error(tServer((data && data.error) || res.statusText, data && data.code));
      err.status = res.status;
      err.code = data && data.code;
      throw err;
    }
    return { blob: await res.blob(), md5: res.headers.get("Benchhub-Md5") };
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
    const tg = el("div", "toast" + (kind ? " " + kind : ""), msg);
    $("toasts").appendChild(tg);
    setTimeout(() => tg.remove(), kind ? 7000 : 3500);
  }

  // writeClipboard puts text on the clipboard and says whether it could.
  // A hub reached over plain http is no secure context, so the page has no
  // clipboard API there: only a copy command works, and only while the
  // user's click or key press is being handled. Call it from the handler,
  // before anything else awaits.
  async function writeClipboard(text) {
    if (navigator.clipboard && window.isSecureContext) {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch (_) {}
    }
    // The copy event the command fires carries the text: no selection,
    // and the focus stays where it is (in a terminal, say).
    let ok = false;
    const onCopy = (e) => {
      e.clipboardData.setData("text/plain", text);
      e.preventDefault();
      e.stopImmediatePropagation();
      ok = true;
    };
    document.addEventListener("copy", onCopy, true);
    try {
      document.execCommand("copy");
    } catch (_) {}
    document.removeEventListener("copy", onCopy, true);
    if (ok) return true;
    // A browser that fires no copy event without a selection copies a
    // hidden text area's.
    const back = document.activeElement;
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
    back?.focus?.();
    return ok;
  }

  async function copy(text, button) {
    const ok = await writeClipboard(text);
    // The button's own text node is changed rather than replaced, so that
    // a static label stays the page's to translate.
    const node = button.childNodes.length === 1 && button.firstChild.nodeType === Node.TEXT_NODE ? button.firstChild : button;
    const old = node.textContent;
    node.textContent = ok ? t("Copied") : t("Select and copy");
    setTimeout(() => (node.textContent = old), 1500);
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
