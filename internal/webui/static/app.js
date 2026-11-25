// benchhub web UI.
//
// The browser on the bench machine is the administrator and needs no token
// (requests carry X-Benchhub-Local). Others join with a share link that puts
// a token in the URL fragment. Console output streams over a WebSocket as
// binary frames; control changes and timeline events arrive as JSON.
(function () {
  "use strict";

  const TOKEN_KEY = "benchhub.token";
  const $ = (id) => document.getElementById(id);

  // Replies the terminal emulator generates on its own (cursor position,
  // device attributes, ...). They only reach the device while we hold
  // control, and never while history is replayed.
  const REPORT = /^\x1b\[(?:\d+;\d+R|[?>][\d;]*c|\d*n|[IO])$/;

  // Prompt presets for console_exec. They match the prompt at the very end
  // of the output, not at the start of a line: a command whose output has no
  // trailing newline (printf, cat of such a file) leaves the prompt mid-line.
  const PROMPTS = {
    auto: String.raw`(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`,
    linux: String.raw`\S+@[^:\s]+:[^#$]*[#$] $`,
    uboot: String.raw`([\w.-]+ # |=> )$`,
  };
  // Line-anchored presets from earlier versions; editing such a device
  // switches it to the current preset.
  const LEGACY_PROMPTS = {
    [String.raw`(?m)^(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`]: "auto",
    [String.raw`(?m)^\S+@[^:\s]+:[^#$]*[#$] $`]: "linux",
    [String.raw`(?m)^([\w.-]+ # |=> )$`]: "uboot",
  };

  const state = {
    mode: "local", // "local" (bench machine) or "token"
    token: "",
    you: null,
    admin: false,
    targets: [],
    current: null,
    control: { state: "free" },
    ws: null,
    retry: 0,
    closing: false,
    replaying: true,
    editing: null,
    settings: null,
    hostKey: "",
    gen: 0,
    connecting: false,
  };

  // ---- terminal -------------------------------------------------------------

  const term = new Terminal({
    cursorBlink: true,
    scrollback: 10000,
    fontFamily: 'ui-monospace, "Cascadia Mono", "SF Mono", Consolas, "DejaVu Sans Mono", monospace',
    fontSize: 14,
    theme: { background: "#0a0c0f", foreground: "#e7eaf0", cursor: "#5b8cff", selectionBackground: "#2a3a5e" },
  });
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open($("term"));
  window.addEventListener("resize", fitSoon);

  term.onData((data) => {
    if (!state.ws || state.ws.readyState !== WebSocket.OPEN) return;
    if (REPORT.test(data)) {
      if (!state.replaying && holdsControl()) send({ type: "input", data });
      return;
    }
    if (state.you && state.you.role === "viewer") {
      showBanner("You are watching. This link cannot type.");
      return;
    }
    if (heldByOther()) {
      showBanner(`${who(state.control.holder)} has control. Your keys are not sent — use Take control.`);
      return;
    }
    send({ type: "input", data });
  });

  // Tell the user when their keys do not reach the terminal, for example
  // because a Vim-style browser extension took Esc and moved the focus
  // away. Only when they are evidently typing at the terminal: a key is
  // pressed, the terminal does not have the focus, and the mouse is over
  // the terminal or the terminal was the last thing they used. Clicking
  // elsewhere on the page never shows it.
  const termWrap = document.querySelector(".term-wrap");
  let pointerOverTerm = false;
  let typingAtTerm = false;
  termWrap.addEventListener("pointerenter", () => (pointerOverTerm = true));
  termWrap.addEventListener("pointerleave", () => (pointerOverTerm = false));
  term.textarea.addEventListener("focus", () => {
    typingAtTerm = true;
    $("focus-hint").hidden = true;
  });
  document.addEventListener("pointerdown", (e) => {
    if (e.target.closest("#focus-hint")) return;
    $("focus-hint").hidden = true;
    if (!termWrap.contains(e.target)) typingAtTerm = false;
  }, true);
  const IGNORED_KEYS = new Set(["Shift", "Control", "Alt", "Meta", "CapsLock", "Tab", "NumLock", "ScrollLock"]);
  window.addEventListener("keydown", (e) => {
    if (document.activeElement === term.textarea || IGNORED_KEYS.has(e.key)) return;
    if ($("stage").hidden || document.querySelector("dialog[open]")) return;
    if (e.target instanceof Element && e.target.closest("input, select, textarea, button, a, summary, dialog")) return;
    if (pointerOverTerm || typingAtTerm) $("focus-hint").hidden = false;
  }, true);
  $("focus-hint").onclick = () => term.focus();

  // ---- wiring -------------------------------------------------------------

  const action = (msg) => () => {
    send(msg);
    term.focus();
  };
  $("take").onclick = action({ type: "take" });
  $("release").onclick = action({ type: "release" });
  $("break").onclick = action({ type: "break", ms: 250 });
  $("key-esc").onclick = () => typeKey("\x1b");
  $("key-ctrlc").onclick = () => typeKey("\x03");
  $("toggle-activity").onclick = () => {
    const pane = $("activity");
    pane.hidden = !pane.hidden;
    $("toggle-activity").setAttribute("aria-pressed", String(!pane.hidden));
    fitSoon();
  };
  $("toggle-sidebar").onclick = () => $("app").classList.toggle("nav-open");
  $("scrim").onclick = () => $("app").classList.remove("nav-open");
  $("add-device").onclick = () => openDeviceDialog(null);
  $("empty-manual").onclick = () => openDeviceDialog(null);
  $("empty-refresh").onclick = () => renderEmpty();
  $("edit-device").onclick = () => openDeviceDialog(state.current);
  $("open-connect").onclick = openConnect;
  $("open-settings").onclick = openSettings;
  document.querySelectorAll("[data-close]").forEach((b) => (b.onclick = () => b.closest("dialog").close()));
  document.querySelectorAll("[data-copy]").forEach((b) => (b.onclick = () => copy($(b.dataset.copy).textContent, b)));
  document.querySelectorAll("[data-rotate]").forEach((b) => (b.onclick = () => rotate(b.dataset.rotate)));
  $("login-form").addEventListener("submit", onLogin);
  $("device-form").addEventListener("submit", onSaveDevice);
  $("device-delete").onclick = onDeleteDevice;
  $("settings-form").addEventListener("submit", onSaveSettings);
  $("f-port-select").onchange = syncPortInput;
  $("f-port-refresh").onclick = () => loadPorts($("f-port-select").value);
  $("f-baud-select").onchange = () => ($("f-baud").hidden = $("f-baud-select").value !== "custom");
  $("f-prompt-preset").onchange = () => {
    const p = $("f-prompt-preset").value;
    if (PROMPTS[p]) $("f-prompt").value = PROMPTS[p];
    if (p === "none") $("f-prompt").value = "";
    if (p === "custom") {
      $("device-form").querySelector("details").open = true;
      $("f-prompt").focus();
    }
  };
  $("connect-address").onchange = renderConnect;
  document.querySelectorAll('input[name="driver"]').forEach((r) => (r.onchange = () => setDriver(currentDriver())));
  $("f-hostkey-forget").onclick = () => {
    state.hostKey = "";
    $("f-hostkey-row").hidden = true;
  };

  boot();

  // ---- startup & auth -------------------------------------------------------

  // boot picks who we are. A share link (token in the URL) wins; otherwise
  // the bench machine's own browser is the administrator, even if it once
  // stored a token; otherwise a stored token; otherwise ask.
  async function boot() {
    const fromHash = new URLSearchParams(location.hash.slice(1)).get("token");
    if (fromHash) {
      saveToken(fromHash);
      history.replaceState(null, "", location.pathname);
    } else {
      state.mode = "local";
      try {
        return start(await api("GET", "/api/v1/whoami"));
      } catch (err) {
        if (err.status !== 401) return fatal(err);
      }
    }
    const stored = loadToken();
    if (stored) {
      state.mode = "token";
      state.token = stored;
      try {
        return start(await api("GET", "/api/v1/whoami"));
      } catch (err) {
        if (err.status !== 401) return fatal(err);
        saveToken("");
      }
    }
    askToken(stored ? "That link is no longer valid. Ask for a new one." : "");
  }

  function fatal(err) {
    toast("Cannot reach benchhub: " + err.message, "error");
  }

  function askToken(message) {
    $("login-error").hidden = !message;
    $("login-error").textContent = message || "";
    if (!$("login").open) $("login").showModal();
    $("token").focus();
  }

  async function onLogin(e) {
    e.preventDefault();
    let v = $("token").value.trim();
    const m = v.match(/[#&?]token=([^&\s]+)/);
    if (m) v = decodeURIComponent(m[1]);
    if (!v) return;
    state.mode = "token";
    state.token = v;
    try {
      const me = await api("GET", "/api/v1/whoami");
      saveToken(v);
      $("login").close();
      start(me);
    } catch (err) {
      askToken(err.status === 401 ? "That link or token was not accepted." : err.message);
    }
  }

  async function start(me) {
    state.you = me.actor;
    state.admin = !!me.admin;
    document.querySelectorAll(".admin-only").forEach((n) => (n.hidden = !state.admin));
    $("whoami").textContent = state.admin
      ? `This machine · ${me.version}`
      : `Signed in as ${me.actor.name} (${me.actor.role})`;
    await refreshTargets();
    const wanted = decodeURIComponent(location.hash.slice(1));
    select(state.targets.some((t) => t.name === wanted) ? wanted : state.targets[0]?.name);
    setInterval(refreshTargets, 3000);
  }

  // ---- devices --------------------------------------------------------------

  async function refreshTargets() {
    try {
      state.targets = await api("GET", "/api/v1/targets");
    } catch (_) {
      return;
    }
    renderDeviceList();
    if (state.current && !state.targets.some((t) => t.name === state.current)) {
      select(state.targets[0]?.name);
    } else if (!state.current && state.targets.length && $("empty").hidden === false) {
      select(state.targets[0].name);
    } else {
      renderHeader();
    }
  }

  function currentTarget() {
    return state.targets.find((t) => t.name === state.current);
  }

  function renderDeviceList() {
    const list = $("device-list");
    list.replaceChildren();
    if (!state.targets.length) {
      list.appendChild(el("div", "none", state.admin ? "No devices yet." : "No devices have been added."));
      return;
    }
    for (const t of state.targets) {
      const c = t.consoles[0] || {};
      const b = document.createElement("button");
      b.type = "button";
      b.className = "device";
      b.setAttribute("aria-current", String(t.name === state.current));
      const dot = el("span", "dot" + (c.connected ? " ok" : ""));
      dot.title = c.connected ? "Port open" : c.last_error || "Port closed";
      b.append(dot, el("span", "name", t.name), controlBadge(t.control), el("span", "sub", connectionText(c, false)));
      b.onclick = () => {
        select(t.name);
        $("app").classList.remove("nav-open");
      };
      list.appendChild(b);
    }
  }

  // connectionText describes how a console is reached.
  function connectionText(c, long) {
    if (c.driver === "ssh") return "ssh " + c.port;
    return [c.port, c.baud && (long ? c.baud + " baud" : c.baud)].filter(Boolean).join(" · ");
  }

  function controlBadge(ctl) {
    const b = el("span", "badge");
    if (!ctl || ctl.state === "free" || !ctl.holder) {
      b.textContent = "free";
    } else if (isMe(ctl.holder)) {
      b.textContent = "you";
      b.classList.add(ctl.state);
    } else {
      b.textContent = ctl.state === "agent" ? "AI" : shortName(ctl.holder);
      b.classList.add(ctl.state);
    }
    return b;
  }

  function select(name) {
    if (!name) {
      state.current = null;
      disconnect();
      history.replaceState(null, "", location.pathname);
      renderDeviceList();
      renderEmpty();
      return;
    }
    const changed = name !== state.current;
    state.current = name;
    history.replaceState(null, "", "#" + encodeURIComponent(name));
    renderDeviceList();
    renderHeader();
    $("empty").hidden = true;
    $("stage").hidden = false;
    fitSoon();
    if (changed || (!state.ws && !state.connecting)) {
      $("timeline").replaceChildren();
      connect();
    }
    if (!document.querySelector("dialog[open]")) term.focus();
  }

  function renderHeader() {
    const t = currentTarget();
    const has = !!t;
    $("control-cluster").hidden = !has;
    $("key-cluster").hidden = !has;
    $("view-cluster").hidden = !has;
    $("port-state").hidden = !has;
    if (!has) {
      $("device-name").textContent = "benchhub";
      $("device-meta").textContent = "";
      return;
    }
    const c = t.consoles[0] || {};
    $("device-name").textContent = t.name;
    $("device-meta").textContent = connectionText(c, true);
    setPort(c);
    setControl(t.control, true);
  }

  async function renderEmpty() {
    $("stage").hidden = true;
    $("empty").hidden = false;
    $("banner").hidden = true;
    $("focus-hint").hidden = true;
    renderHeader();
    if (!state.admin) {
      $("empty-title").textContent = "No devices yet";
      $("empty-text").textContent = "Devices are added from the browser on the bench machine.";
      $("empty-ports").replaceChildren();
      return;
    }
    $("empty-title").textContent = "Add your first device";
    $("empty-text").textContent = "Pick the serial port your board is connected to.";
    const box = $("empty-ports");
    box.replaceChildren(el("div", "none", "Looking for serial ports…"));
    let ports = [];
    try {
      ports = await api("GET", "/api/v1/ports");
    } catch (_) {}
    box.replaceChildren();
    if (!ports.length) {
      box.appendChild(el("div", "none", "No serial ports found. Plug in your USB-serial adapter and refresh, or add the port by name."));
      return;
    }
    for (const p of ports) {
      const card = document.createElement("button");
      card.type = "button";
      card.className = "port-card";
      card.append(el("span", "pname", p.name), el("span", "pdesc", portDescription(p)), el("span", "padd", "Add"));
      card.onclick = () => openDeviceDialog(null, p.name);
      box.appendChild(card);
    }
  }

  function portDescription(p) {
    const bits = [];
    if (p.product) bits.push(p.product);
    if (p.is_usb && p.vid) bits.push(`${p.vid}:${p.pid}`);
    if (!bits.length) bits.push(p.is_usb ? "USB serial" : "serial port");
    return bits.join(" · ");
  }

  // ---- device dialog --------------------------------------------------------

  async function openDeviceDialog(name, port) {
    state.editing = name;
    $("device-error").hidden = true;
    $("device-dialog-title").textContent = name ? `Device settings · ${name}` : "Add device";
    $("device-save").textContent = name ? "Save" : "Add device";
    $("device-delete").hidden = !name;
    $("device-form").querySelector("details").open = false;
    let cfg = {
      name: suggestName(),
      description: "",
      consoles: [{ name: "uart0", port: port || "", baud: 115200, data_bits: 8, parity: "none", stop_bits: "1", newline: "\\r", prompt: PROMPTS.auto }],
    };
    if (name) {
      try {
        cfg = await api("GET", `/api/v1/admin/targets/${encodeURIComponent(name)}`);
      } catch (err) {
        return toast(err.message, "error");
      }
    }
    const c = cfg.consoles[0];
    $("f-name").value = cfg.name;
    $("f-description").value = cfg.description || "";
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
    $("device-dialog").dataset.console = c.name || (c.driver === "ssh" ? "shell" : "uart0");
    setDriver(c.driver || "serial");
    $("f-address").value = c.address || "";
    $("f-user").value = c.user || (c.driver === "ssh" ? "" : "root");
    $("f-password").value = "";
    $("f-password").placeholder = c.password_set ? "Saved — leave empty to keep it" : "";
    $("f-keyfile").value = c.key_file || "";
    state.hostKey = c.host_key || "";
    $("f-hostkey").textContent = state.hostKey;
    $("f-hostkey-row").hidden = !state.hostKey;
    $("device-dialog").showModal();
    await loadPorts(c.port);
    if (!name) $("f-name").select();
  }

  function currentDriver() {
    return document.querySelector('input[name="driver"]:checked').value;
  }

  // setDriver shows the fields of one connection type.
  function setDriver(d) {
    document.querySelector(`input[name="driver"][value="${d}"]`).checked = true;
    const ssh = d === "ssh";
    $("serial-fields").hidden = ssh;
    $("ssh-fields").hidden = !ssh;
    $("baud-field").hidden = ssh;
    $("serial-advanced").hidden = ssh;
  }

  function suggestName() {
    for (let i = 1; ; i++) {
      const n = `board-${String(i).padStart(2, "0")}`;
      if (!state.targets.some((t) => t.name === n)) return n;
    }
  }

  async function loadPorts(selected) {
    const sel = $("f-port-select");
    let ports = [];
    try {
      ports = await api("GET", "/api/v1/ports");
    } catch (_) {}
    const used = {};
    for (const t of state.targets) for (const c of t.consoles) if (t.name !== state.editing) used[c.port] = t.name;
    sel.replaceChildren();
    for (const p of ports) {
      const label = `${p.name} — ${portDescription(p)}${used[p.name] ? ` (used by ${used[p.name]})` : ""}`;
      sel.appendChild(new Option(label, p.name));
    }
    sel.appendChild(new Option(ports.length ? "Other port…" : "Type the port name…", "__other"));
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
  }

  async function onSaveDevice(e) {
    e.preventDefault();
    const driver = currentDriver();
    const common = {
      name: $("device-dialog").dataset.console || (driver === "ssh" ? "shell" : "uart0"),
      driver,
      newline: $("f-newline").value,
      prompt: $("f-prompt").value.trim(),
    };
    let con;
    if (driver === "ssh") {
      con = {
        ...common,
        address: $("f-address").value.trim(),
        user: $("f-user").value.trim(),
        password: $("f-password").value,
        key_file: $("f-keyfile").value.trim(),
        host_key: state.hostKey,
      };
    } else {
      const sel = $("f-port-select").value;
      con = {
        ...common,
        port: sel === "__other" ? $("f-port").value.trim() : sel,
        baud: $("f-baud-select").value === "custom" ? Number($("f-baud").value) : Number($("f-baud-select").value),
        data_bits: Number($("f-databits").value),
        parity: $("f-parity").value,
        stop_bits: $("f-stopbits").value,
      };
    }
    const body = { name: $("f-name").value.trim(), description: $("f-description").value.trim(), consoles: [con] };
    if (!body.name) return formError("device-error", "Give the device a name.");
    if (driver === "ssh") {
      if (!con.address) return formError("device-error", "Enter the board's address.");
      if (!con.user) return formError("device-error", "Enter the user to log in as.");
      const saved = $("f-password").placeholder !== "";
      if (!con.password && !con.key_file && !saved) return formError("device-error", "Enter a password or a key file.");
    } else {
      if (!con.port) return formError("device-error", "Choose or type a serial port.");
      if (!(con.baud > 0)) return formError("device-error", "Enter a baud rate.");
    }
    try {
      const saved = state.editing
        ? await api("PUT", `/api/v1/admin/targets/${encodeURIComponent(state.editing)}`, body)
        : await api("POST", "/api/v1/admin/targets", body);
      $("device-dialog").close();
      toast(state.editing ? `Saved ${saved.name}` : `Added ${saved.name}`);
      state.current = null;
      await refreshTargets();
      select(saved.name);
    } catch (err) {
      formError("device-error", err.message);
    }
  }

  async function onDeleteDevice() {
    const name = state.editing;
    if (!name || !confirm(`Delete ${name}? Its session logs stay on disk.`)) return;
    try {
      await api("DELETE", `/api/v1/admin/targets/${encodeURIComponent(name)}`);
      $("device-dialog").close();
      toast(`Deleted ${name}`);
      state.current = null;
      await refreshTargets();
      select(state.targets[0]?.name);
    } catch (err) {
      formError("device-error", err.message);
    }
  }

  // ---- connect & settings ---------------------------------------------------

  async function openConnect() {
    try {
      state.settings = await api("GET", "/api/v1/admin/settings");
    } catch (err) {
      return toast(err.message, "error");
    }
    const st = state.settings;
    const sel = $("connect-address");
    sel.replaceChildren();
    for (const a of st.addresses) sel.appendChild(new Option(a.interface ? `${a.base}  (${a.interface})` : a.base, a.base));
    $("connect-local-only").hidden = !st.local_only;
    $("connect-address-field").hidden = st.addresses.length < 2;
    renderConnect();
    $("connect-dialog").showModal();
  }

  function renderConnect() {
    const st = state.settings;
    const a = st.addresses.find((x) => x.base === $("connect-address").value) || st.addresses[0] || {
      base: location.origin,
      mcp_url: location.origin + "/mcp",
      share_url: location.origin + "/",
      viewer_url: location.origin + "/",
    };
    $("mcp-command").textContent =
      `claude mcp add --transport http benchhub ${a.mcp_url} --header "Authorization: Bearer ${st.agent_token}"`;
    $("mcp-json").textContent = JSON.stringify(
      { mcpServers: { benchhub: { type: "http", url: a.mcp_url, headers: { Authorization: "Bearer " + st.agent_token } } } },
      null,
      2,
    );
    $("share-url").textContent = a.share_url;
    $("viewer-url").textContent = a.viewer_url;
    $("ssh-block").hidden = !st.ssh_port;
    if (st.ssh_port) {
      const host = new URL(a.base).hostname;
      const device = state.current || state.targets[0]?.name || "DEVICE";
      $("ssh-command").textContent = `ssh -p ${st.ssh_port} ${device}@${host}`;
      $("ssh-password").textContent = st.share_token;
    }
  }

  async function rotate(role) {
    const what = { agent: "the agent token", human: "the share link", viewer: "the watch-only link" }[role];
    if (!confirm(`Make a new secret for ${what}? Everyone using the old one is disconnected.`)) return;
    try {
      state.settings = await api("POST", `/api/v1/admin/tokens/${role}/rotate`);
      renderConnect();
      toast(`New ${what.replace("the ", "")} created`);
    } catch (err) {
      toast(err.message, "error");
    }
  }

  async function openSettings() {
    let st;
    try {
      st = await api("GET", "/api/v1/admin/settings");
    } catch (err) {
      return toast(err.message, "error");
    }
    const minutes = Math.round(durationSeconds(st.idle_release) / 60);
    const sel = $("s-idle");
    if (![...sel.options].some((o) => o.value === String(minutes))) sel.appendChild(new Option(`${minutes} minutes`, String(minutes)));
    sel.value = String(minutes);
    $("s-listen").textContent = st.listen;
    $("s-config").textContent = st.config_path;
    $("s-version").textContent = st.version;
    $("settings-error").hidden = true;
    $("settings-dialog").showModal();
  }

  async function onSaveSettings(e) {
    e.preventDefault();
    try {
      await api("PATCH", "/api/v1/admin/settings", { idle_release: $("s-idle").value });
      $("settings-dialog").close();
      toast("Settings saved");
    } catch (err) {
      formError("settings-error", err.message);
    }
  }

  function durationSeconds(s) {
    let total = 0;
    for (const [, n, unit] of String(s).matchAll(/([\d.]+)(h|ms|m|s)/g)) {
      total += Number(n) * { h: 3600, m: 60, s: 1, ms: 0.001 }[unit];
    }
    return total;
  }

  // ---- WebSocket ------------------------------------------------------------

  // connect opens the console stream of the current device. Every call
  // supersedes earlier ones: a generation number makes sure only the latest
  // socket ever reaches the terminal, even when calls overlap.
  async function connect() {
    disconnect();
    const gen = state.gen;
    const t = currentTarget();
    if (!t || !t.consoles.length) return;
    state.closing = false;
    state.connecting = true;
    const target = t.name;
    const consoleName = t.consoles[0].name;
    let ticket;
    try {
      ticket = (await api("POST", "/api/v1/ws-ticket")).ticket;
    } catch (_) {
      state.connecting = false;
      if (gen === state.gen) scheduleReconnect();
      return;
    }
    state.connecting = false;
    if (gen !== state.gen || target !== state.current) return;
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${location.host}/ws/targets/${encodeURIComponent(target)}/consoles/${encodeURIComponent(consoleName)}?ticket=${ticket}`);
    ws.binaryType = "arraybuffer";
    state.ws = ws;
    state.replaying = true;
    term.reset();
    ws.onopen = () => (state.retry = 0);
    ws.onmessage = (ev) => {
      if (state.ws !== ws) return;
      if (ev.data instanceof ArrayBuffer) term.write(new Uint8Array(ev.data));
      else handle(JSON.parse(ev.data));
    };
    ws.onclose = () => {
      if (state.ws !== ws) return;
      state.ws = null;
      if (!state.closing) scheduleReconnect();
    };
  }

  function disconnect() {
    state.gen++;
    state.closing = true;
    const ws = state.ws;
    state.ws = null;
    if (ws) ws.close();
  }

  function scheduleReconnect() {
    const gen = state.gen;
    const delay = Math.min(10000, 500 * 2 ** state.retry++);
    setTimeout(() => {
      if (gen === state.gen && !state.ws && state.current) connect();
    }, delay);
  }

  function send(msg) {
    if (state.ws && state.ws.readyState === WebSocket.OPEN) state.ws.send(JSON.stringify(msg));
  }

  function handle(m) {
    switch (m.type) {
      case "hello":
        state.you = m.you;
        setControl(m.control);
        setPort(m.status);
        break;
      case "live":
        term.write("", () => (state.replaying = false));
        break;
      case "status":
        setPort(m.status);
        break;
      case "event":
        addEvent(m.event);
        if (m.control) setControl(m.control);
        break;
      case "error":
        if (m.control) setControl(m.control);
        showBanner(m.error);
        break;
      case "lost":
        addEvent({ time: new Date().toISOString(), kind: "lost", detail: `${m.lost} bytes were overwritten before they could be shown` });
        break;
      case "reload":
        disconnect();
        refreshTargets().then(() => {
          if (state.current) connect();
        });
        break;
    }
  }

  // ---- control & status -----------------------------------------------------

  function isMe(a) {
    return !!a && !!state.you && a.name === state.you.name && a.role === state.you.role;
  }

  function holdsControl() {
    return isMe(state.control.holder);
  }

  function heldByOther() {
    return !!state.control.holder && !holdsControl();
  }

  function who(a) {
    if (!a) return "Nobody";
    if (a.role === "agent") return `AI agent "${a.name}"`;
    return a.name === "local" ? "The person at the bench machine" : a.name;
  }

  function shortName(a) {
    return a.name === "local" ? "Bench PC" : a.name;
  }

  function typeKey(data) {
    term.focus();
    if (state.you && state.you.role === "viewer") return;
    if (heldByOther()) {
      showBanner(`${who(state.control.holder)} has control. Your keys are not sent — use Take control.`);
      return;
    }
    send({ type: "input", data });
  }

  // setControl updates the control pill, buttons and banner. quiet skips
  // re-rendering the device list (used while rendering it).
  function setControl(c, quiet) {
    state.control = c || { state: "free" };
    const pill = $("control");
    pill.className = "pill control";
    const mine = holdsControl();
    if (state.control.state === "free" || !state.control.holder) {
      pill.textContent = "Free";
      pill.title = "Nobody has control. Start typing to take it, or let an AI agent acquire it.";
    } else if (mine) {
      pill.textContent = "You have control";
      pill.classList.add(state.control.state);
      pill.title = "";
    } else {
      pill.textContent = state.control.state === "agent" ? `AI: ${state.control.holder.name}` : `${shortName(state.control.holder)} has control`;
      pill.classList.add(state.control.state);
      pill.title = "";
    }
    const viewer = state.you && state.you.role === "viewer";
    $("take").hidden = viewer || mine;
    $("release").hidden = viewer || !mine;
    $("release").textContent = state.you && state.you.role === "agent" ? "Release" : "Hand to AI";
    for (const id of ["key-esc", "key-ctrlc", "break"]) $(id).disabled = viewer;
    if (heldByOther() && !viewer) {
      showBanner(`${who(state.control.holder)} has control.`);
    } else {
      hideBanner();
    }
    const t = currentTarget();
    if (t && !quiet) {
      t.control = state.control;
      renderDeviceList();
    }
  }

  function setPort(st) {
    if (!st) return;
    const pill = $("port-state");
    pill.className = "pill " + (st.connected ? "ok" : "bad");
    pill.textContent = st.connected ? "Connected" : "Port closed";
    pill.title = st.last_error || "";
  }

  function showBanner(text) {
    $("banner-text").textContent = text;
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

  function addEvent(e) {
    const list = $("timeline");
    const li = document.createElement("li");
    if (e.actor) li.classList.add(e.actor.role);
    const name = e.actor ? (e.actor.role === "agent" ? "AI " + e.actor.name : shortName(e.actor)) : "system";
    const meta = el("div", "meta-line");
    meta.append(el("span", "", new Date(e.time).toLocaleTimeString()), el("span", "who", name), el("span", "", e.kind));
    li.append(meta, el("div", "detail", e.detail));
    list.appendChild(li);
    while (list.children.length > 300) list.firstChild.remove();
    list.scrollTop = list.scrollHeight;
  }

  // ---- helpers --------------------------------------------------------------

  async function api(method, path, body) {
    const headers = {};
    if (state.mode === "token") headers.Authorization = "Bearer " + state.token;
    else headers["X-Benchhub-Local"] = "1";
    if (body !== undefined) headers["Content-Type"] = "application/json";
    const res = await fetch(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
    let data = null;
    if (res.status !== 204) {
      try {
        data = await res.json();
      } catch (_) {}
    }
    if (!res.ok) {
      const err = new Error((data && data.error) || res.statusText);
      err.status = res.status;
      err.code = data && data.code;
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

  function fitSoon() {
    requestAnimationFrame(() => {
      try {
        fit.fit();
      } catch (_) {}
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
