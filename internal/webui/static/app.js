// benchhub browser terminal.
//
// Flow: read the token (localStorage), list targets over REST, get a
// single-use WebSocket ticket, then stream the selected console. Console
// output arrives as binary frames; control changes, timeline events and
// errors arrive as JSON text frames.
(function () {
  "use strict";

  const TOKEN_KEY = "benchhub.token";
  const $ = (id) => document.getElementById(id);

  const state = {
    token: loadToken(),
    targets: [],
    target: null,
    console: null,
    you: null,
    control: { state: "free" },
    ws: null,
    retry: 0,
    closing: false,
    replaying: true,
  };

  const term = new Terminal({
    cursorBlink: true,
    convertEol: false,
    scrollback: 10000,
    fontFamily: 'ui-monospace, "Cascadia Mono", Consolas, "DejaVu Sans Mono", monospace',
    fontSize: 14,
    theme: { background: "#0b0d10" },
  });
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open($("term"));
  fitSoon();
  window.addEventListener("resize", fitSoon);

  // Replies the terminal emulator generates by itself (cursor position,
  // device attributes, ...). They must only reach the device when we already
  // hold control, and never while history is being replayed.
  const REPORT = /^\x1b\[(?:\d+;\d+R|[?>][\d;]*c|\d*n|[IO])$/;

  term.onData((data) => {
    if (!state.ws || state.ws.readyState !== WebSocket.OPEN) return;
    if (REPORT.test(data)) {
      if (!state.replaying && holdsControl()) send({ type: "input", data });
      return;
    }
    if (state.you && state.you.role === "viewer") {
      showBanner("This token is read-only.", false);
      return;
    }
    if (heldByOther()) {
      // Typing never takes control by accident; taking over is a deliberate click.
      showBanner(`${who(state.control.holder)} has control. Keystrokes are not sent.`, true);
      return;
    }
    send({ type: "input", data });
  });

  // Buttons hand the keyboard back to the terminal, so typing goes on
  // reaching the device after a click.
  const action = (msg) => () => {
    send(msg);
    term.focus();
  };
  $("take").onclick = action({ type: "take" });
  $("banner-take").onclick = action({ type: "take" });
  $("release").onclick = action({ type: "release" });
  $("break").onclick = action({ type: "break", ms: 250 });
  // Keyboard extensions such as Vimium take Esc (and move focus away) before
  // the terminal sees it; these buttons send the keys regardless.
  $("key-esc").onclick = () => typeKey("\x1b");
  $("key-ctrlc").onclick = () => typeKey("\x03");

  // Tell the user when keystrokes stop reaching the terminal, instead of
  // letting the console look frozen.
  term.textarea.addEventListener("focus", () => {
    $("focus-hint").hidden = true;
  });
  term.textarea.addEventListener("blur", () => {
    setTimeout(() => {
      const lost = document.hasFocus() && document.activeElement !== term.textarea && !$("login").open;
      $("focus-hint").hidden = !lost;
    }, 50);
  });
  $("focus-hint").onclick = () => term.focus();
  $("toggle-timeline").onclick = () => {
    const pane = $("timeline-pane");
    pane.hidden = !pane.hidden;
    $("toggle-timeline").setAttribute("aria-pressed", String(!pane.hidden));
    fitSoon();
  };
  $("logout").onclick = () => {
    saveToken("");
    state.token = "";
    disconnect();
    askToken();
  };
  $("target").onchange = (e) => selectTarget(e.target.value);
  $("login-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const tok = $("token").value.trim();
    if (!tok) return;
    state.token = tok;
    start(true);
  });

  if (state.token) start(false);
  else askToken();

  // ---- startup ------------------------------------------------------------

  async function start(fromLogin) {
    try {
      const me = await api("GET", "/api/v1/whoami");
      state.you = me.actor;
      state.targets = await api("GET", "/api/v1/targets");
    } catch (err) {
      if (err.status === 401) {
        saveToken("");
        askToken(fromLogin ? "That token was not accepted." : "");
        return;
      }
      askToken("Cannot reach benchhub: " + err.message);
      return;
    }
    saveToken(state.token);
    if ($("login").open) $("login").close();
    $("you").textContent = `signed in as ${state.you.name} (${state.you.role})`;
    renderTargets();
    const [t, c] = decodeURIComponent(location.hash.slice(1)).split("/");
    selectTarget(state.targets.some((x) => x.name === t) ? t : state.targets[0]?.name, c);
  }

  function askToken(message) {
    $("login-error").hidden = !message;
    $("login-error").textContent = message || "";
    $("token").value = "";
    if (!$("login").open) $("login").showModal();
    $("token").focus();
  }

  function renderTargets() {
    const sel = $("target");
    sel.replaceChildren(...state.targets.map((t) => new Option(t.name, t.name)));
  }

  function selectTarget(name, consoleName) {
    const t = state.targets.find((x) => x.name === name);
    if (!t) return;
    state.target = t.name;
    $("target").value = t.name;
    const tabs = $("consoles");
    tabs.replaceChildren();
    for (const c of t.consoles) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "tab";
      b.role = "tab";
      b.textContent = c.name;
      b.onclick = () => selectConsole(c.name);
      tabs.appendChild(b);
    }
    const pick = t.consoles.some((c) => c.name === consoleName) ? consoleName : t.consoles[0]?.name;
    $("timeline").replaceChildren();
    selectConsole(pick);
  }

  function selectConsole(name) {
    state.console = name;
    for (const b of $("consoles").children) b.setAttribute("aria-selected", String(b.textContent === name));
    history.replaceState(null, "", "#" + encodeURIComponent(state.target + "/" + name));
    connect();
  }

  // ---- WebSocket ----------------------------------------------------------

  async function connect() {
    disconnect();
    state.closing = false;
    let ticket;
    try {
      ticket = (await api("POST", "/api/v1/ws-ticket")).ticket;
    } catch (err) {
      setConn("cannot get ticket: " + err.message);
      return scheduleReconnect();
    }
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const url = `${proto}//${location.host}/ws/targets/${encodeURIComponent(state.target)}/consoles/${encodeURIComponent(state.console)}?ticket=${ticket}`;
    const ws = new WebSocket(url);
    ws.binaryType = "arraybuffer";
    state.ws = ws;
    state.replaying = true;
    term.reset();
    setConn("connecting…");
    ws.onopen = () => {
      state.retry = 0;
      setConn("connected");
    };
    ws.onmessage = (ev) => {
      if (ev.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(ev.data));
        return;
      }
      handle(JSON.parse(ev.data));
    };
    ws.onclose = () => {
      if (state.ws === ws) state.ws = null;
      setConn("disconnected");
      if (!state.closing) scheduleReconnect();
    };
  }

  function disconnect() {
    state.closing = true;
    if (state.ws) state.ws.close();
    state.ws = null;
  }

  function scheduleReconnect() {
    const delay = Math.min(10000, 500 * 2 ** state.retry++);
    setTimeout(() => {
      if (!state.ws && state.token) connect();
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
        // History is done. Writes are processed in order, so this callback
        // runs after the replayed output has been parsed.
        term.write("", () => {
          state.replaying = false;
        });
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
        showBanner(m.error, m.code === "held");
        break;
      case "lost":
        addEvent({ time: new Date().toISOString(), kind: "lost", detail: `${m.lost} bytes overwritten before display` });
        break;
    }
  }

  // ---- UI state -----------------------------------------------------------

  function holdsControl() {
    const h = state.control.holder;
    return !!h && !!state.you && h.name === state.you.name && h.role === state.you.role;
  }

  // typeKey sends a key from a toolbar button as if it had been typed.
  function typeKey(data) {
    term.focus();
    if (heldByOther()) {
      showBanner(`${who(state.control.holder)} has control. Keystrokes are not sent.`, true);
      return;
    }
    send({ type: "input", data });
  }

  function heldByOther() {
    const h = state.control.holder;
    return !!h && !(state.you && h.name === state.you.name && h.role === state.you.role);
  }

  function who(a) {
    if (!a) return "nobody";
    return a.role === "agent" ? `AI agent "${a.name}"` : `${a.name}`;
  }

  function setControl(c) {
    state.control = c || { state: "free" };
    const chip = $("control");
    chip.className = "chip control";
    const mine = state.control.holder && !heldByOther();
    if (state.control.state === "free") {
      chip.textContent = "Free";
    } else if (mine) {
      chip.textContent = "You have control";
      chip.classList.add(state.control.state);
    } else {
      chip.textContent = state.control.state === "agent" ? `AI: ${state.control.holder.name}` : `${state.control.holder.name} has control`;
      chip.classList.add(state.control.state);
    }
    const viewer = state.you && state.you.role === "viewer";
    $("take").disabled = viewer || mine;
    $("release").disabled = viewer || !mine;
    $("release").textContent = state.you && state.you.role === "agent" ? "Release" : "Hand to AI";
    $("break").disabled = viewer;
    $("key-esc").disabled = viewer;
    $("key-ctrlc").disabled = viewer;
    if (heldByOther()) {
      showBanner(`${who(state.control.holder)} has control.`, state.you && state.you.role === "human");
    } else {
      hideBanner();
    }
  }

  function setPort(st) {
    const chip = $("port");
    if (!st) return;
    chip.className = "chip " + (st.connected ? "ok" : "bad");
    chip.textContent = st.connected ? "port open" : "port closed";
    chip.title = st.last_error || "";
  }

  function setConn(text) {
    $("conn").textContent = text;
  }

  function showBanner(text, offerTake) {
    $("banner-text").textContent = text;
    $("banner-take").hidden = !offerTake || (state.you && state.you.role === "viewer");
    $("banner").hidden = false;
  }

  function hideBanner() {
    $("banner").hidden = true;
  }

  function addEvent(e) {
    const li = document.createElement("li");
    if (e.actor) li.classList.add(e.actor.role);
    const meta = document.createElement("div");
    meta.className = "meta";
    const t = document.createElement("span");
    t.textContent = new Date(e.time).toLocaleTimeString();
    const w = document.createElement("span");
    w.className = "who";
    w.textContent = e.actor ? (e.actor.role === "agent" ? "AI " + e.actor.name : e.actor.name) : "system";
    const k = document.createElement("span");
    k.textContent = e.kind + (e.console ? " · " + e.console : "");
    meta.append(t, w, k);
    const d = document.createElement("div");
    d.className = "detail";
    d.textContent = e.detail;
    li.append(meta, d);
    const list = $("timeline");
    list.appendChild(li);
    while (list.children.length > 300) list.firstChild.remove();
    list.scrollTop = list.scrollHeight;
  }

  // ---- helpers ------------------------------------------------------------

  async function api(method, path) {
    const res = await fetch(path, { method, headers: { Authorization: "Bearer " + state.token } });
    if (!res.ok) {
      let msg = res.statusText;
      try {
        msg = (await res.json()).error || msg;
      } catch (_) {}
      const err = new Error(msg);
      err.status = res.status;
      throw err;
    }
    return res.json();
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
