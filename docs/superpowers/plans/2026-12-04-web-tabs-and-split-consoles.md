# Web UI: tabbed pages and split consoles — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Replace the web UI's sidebar-plus-dialogs layout with a top tab bar and full pages (Console, Devices, Add device, Users, Connect, Settings, Bluetooth) in the visual style of yetone/magpie, and let the console area show up to four consoles at once.

**Issue:** #75. **Branch:** `web-tabs` (worktree `.claude/worktrees/web-tabs`), local only, never push.

**Approved design (user, 2026-12-04):** layout option A: fixed function tabs at the top; the Console page keeps the device list on the left; each device's settings are a full page with sub-tabs; adding a device is its own tab and the "+" button goes away; the console area splits into 1, 2, 3 or 4 panes.

## Global Constraints

- Files: `internal/webui/static/index.html`, `app.js`, `app.css`, `theme.js`, and `internal/webui/webui_test.go`. No Go server changes, no new endpoints. If one seems needed, stop and report it.
- Plain HTML, CSS and JavaScript, no build step, no new libraries. xterm.js and its fit addon are the only vendored scripts.
- The CSP allows `script-src 'self'` only: no inline scripts or inline event handlers.
- Never use `innerHTML`, `insertAdjacentHTML` or `outerHTML` (a test enforces it). Build DOM with `createElement` and `textContent`.
- UI text is English. Everything in the repository is English except `README.zh-CN.md`, which must stay in sync with `README.md`.
- `TestScriptFindsItsElements` requires every `$("id")` in `app.js` to exist in `index.html`. Keep existing element ids where the element survives, so existing handlers keep working.
- Keep light and dark themes: CSS custom properties on `:root`, dark via `prefers-color-scheme` unless `data-theme="light"`, forced dark via `data-theme="dark"`; `theme.js` stays in `<head>` before `app.css`. The terminal stays dark in both themes.
- Style direction (magpie): page `#f2f2f4`, card `#ffffff`, hairline `#e5e5ea`, text `#1d1d1f`, muted `#8e8e93`; card radius 14px; segmented-control radius 10px with the active tab a white pill with a soft shadow; system font stack (`-apple-system, "Segoe UI", system-ui, sans-serif`); uppercase letter-spaced small section labels; pill chips; grey-filled selects; hairline-separated rows inside cards; card grids for "add" choices. Dark theme: equivalent dark greys (page about `#1c1c1e`, card `#2c2c2e`, hairline `#3a3a3c`). Accent stays indigo for primary buttons and agent highlights.
- Who sees what is unchanged: admin-only things (today's `.admin-only`, decided by local mode or `whoami.admin`) stay admin-only. Non-admins see only the Console tab, plus Bluetooth when `whoami.ble` and the adapter allow it.
- Routes (hash, with a `hashchange` listener, so Back/Forward work): `#/console/<device>`, `#/devices`, `#/devices/<device>/<general|consoles|probe|power|access>`, `#/devices/new/<tab>` (new device), `#/add`, `#/users`, `#/users/<name>`, `#/users/new`, `#/connect`, `#/settings/<general|network|tools|about>`, `#/bluetooth`. An old-style `#<device>` hash opens that device's console. `#token=…` handling at boot is unchanged. Names in the hash are `encodeURIComponent`-ed.
- Leaving an editor page (device, user, settings) with unsaved changes asks `Discard your changes?` (`confirm`), and Cancel keeps the user on the page. `reloadIfUpdated` also waits while an editor is dirty, as it waits for an open dialog today.
- Dialogs that stay dialogs: `login`, `memory-dialog`, `send-dialog`, `flash-dialog`, and confirmations. Every other dialog becomes a page.
- Tests in `webui_test.go` that cut a block out by `<dialog id="X">` are moved to the page that now holds those elements (`<section id="page-X">` or the page's sub-panel). The checks themselves (field ids, no legacy strings, no innerHTML, etc.) keep their meaning.
- Each task ends with `make check` green and one commit `feat(web): … (#75)` (docs task: `docs: … (#75)`), Conventional Commits, lower-case imperative subject, the repository's git identity. Stage files by name.
- Verification of behaviour is headless only (this host must never start a GUI program or headed browser): Playwright with headless chromium from `/tmp/claude-1002/s/760359173232/scratchpad/pw` (node_modules already installed there), against `go run ./cmd/fakedev` and a `dist/benchhub` started on a spare loopback port with a config in a scratch directory. Stop every process you start. Put scripts, configs and screenshots in the session scratchpad `/tmp/claude-1002/s/538495018155/scratchpad/`, and look at every screenshot you take.
- To see the page as a remote (non-local) user, create users with `benchhub user add` against the scratch config before starting, and drive the page through the bench's LAN address or with a non-loopback `Host`, as `.superpowers/sdd/2026-12-04-users-and-permissions/` reports in the main checkout describe (`task-6-report.md`, `task-7-report.md`), or sign in with a token: local mode is the bench machine's browser and is always admin.

### Task 1: Top bar, tab bar, router and page scaffold

**Files:** `internal/webui/static/index.html`, `app.js`, `app.css`, `internal/webui/webui_test.go`

- Replace the sidebar's brand and foot (`.brand`, `.side-foot`: Connect, Settings, About/whoami/update dot, Sign out, theme switch) with a top bar across the whole page:
  - left: logo and "benchhub";
  - centre: `<nav id="tabs" role="tablist">` with tabs Console, Devices, Add device, Users, Connect, Settings, Bluetooth (each `role="tab"`, `data-page="console|devices|add|users|connect|settings|bluetooth"`, an `<a href="#/…">` or a button that routes);
  - right: the version button (today's `#open-about` content: `#whoami`, `#update-dot`; it now routes to `#/settings/about` for admins and opens the About information for others as today), a theme menu with Auto/Light/Dark (reuse `#theme-switch` behaviour), and `#sign-out` (remote only, as today).
- One `<section class="page" id="page-<name>">` per tab. In this task:
  - `page-console` holds today's console view: the device list sidebar (`#sidebar` with `#device-list`, the resizer, the drawer behaviour on small screens) and `main.workspace` unchanged inside it. Keep `#add-device` for now (Task 3 removes it).
  - `page-bluetooth` holds today's `#ble-page` content; the sidebar's "Bench → Bluetooth" entry goes away and the tab replaces it (same visibility rule as today's `#bench-tools`).
  - `page-devices`, `page-add`, `page-users`, `page-connect`, `page-settings` are placeholders that, for now, show a short intro line and a button that opens today's dialog (device dialog for a new device on `add`, users dialog, connect dialog, settings dialog). Tasks 2–4 replace them.
- Router in `app.js`: `route()` parses `location.hash`, `go(path)` sets it, a `hashchange` listener calls `route()`, `showPage(name)` shows one page, marks its tab `aria-selected`, and hides admin-only tabs for non-admins. `select(name)` writes `#/console/<name>` with `history.replaceState` when only the device changed and `location.hash` when the page changed. Boot keeps `#token=` handling and maps an old `#<device>` or `#_bluetooth` hash to the new routes. Unknown routes go to the console.
- Restyle with the Global Constraints' tokens: page background, top bar, segmented tab bar, cards. Keep the existing component classes working; this task changes tokens and adds the new components, later tasks restyle the pages they build.
- Tests: update `webui_test.go` for moved elements; add `TestTopTabsHavePages` (every `data-page` tab has a `page-<name>` section and every page has a tab).
- Headless check: every tab opens by click and by URL; Back/Forward move between tabs; a remote non-admin sees only Console; the console works as before (output streams, typing works); screenshots light and dark.

### Task 2: Devices list and the device editor page

**Files:** `index.html`, `app.js`, `app.css`, `webui_test.go`

- `page-devices` shows a card of rows, one per device (from `GET /api/v1/targets`): status dot, name, description, a consoles summary (names and drivers), the control holder chip, and a chevron. A row routes to `#/devices/<name>/general`. Header line: "Devices on this bench." and, for admins, a link "Add device" to `#/add`.
- The device editor is a full page (`#/devices/<name>/<tab>` and `#/devices/new/<tab>`), built from today's `device-dialog` content moved out of the dialog: title (device name, or "New device"), an "Open console" link for existing devices, sub-tabs General · Consoles · Debug probe · Power · Access (General holds name and description; the other panels are today's `#d-consoles`, `#d-probe`, `#d-power`, `#d-access` as they are), and a sticky footer with `#device-error`, `#device-delete`, `#device-save`. Keep the field ids.
- `openDeviceDialog(name, port)` becomes the page loader (same requests: admin target config, users, ports, relays; same access revision handling). `onSaveDevice` saves as today, then routes to the saved device's page (a rename routes to the new name). `onDeleteDevice` routes to `#/devices`. The pencil (`#edit-device`) routes to `#/devices/<name>/general`.
- Unsaved changes: the editor is dirty after any input change; leaving it asks to discard (Global Constraints).
- Remove `<dialog id="device-dialog">`. Move the `TestUsersAndGrants` device-access checks to the new page section.
- Headless check: open a device from the list, switch sub-tabs, edit and save, rename and see the route follow, delete; the unsaved-changes prompt (Cancel keeps the page, OK leaves); the Access tab still shows and saves grants with the revision; screenshots light and dark.

### Task 3: Add device tab

**Files:** `index.html`, `app.js`, `app.css`, `webui_test.go`

- `page-add`: a card grid in the magpie "Add a provider" style.
  - **Found on this PC:** one card per serial port from `GET /api/v1/ports` (name, description/USB info as today's empty page and port select show it). Ports already used by a device are dimmed with a tick and the device name, and still clickable (sharing a port between profiles is allowed).
  - **Other:** "SSH console" (a new device whose first console uses the SSH driver) and "Empty device" (as the "+" button opens today).
  - A "Refresh" button reloads the ports.
  - A card routes to `#/devices/new/consoles` (or `general` for "Empty device") with the editor pre-filled as `openDeviceDialog(null, port)` does today.
- Remove the sidebar's `#add-device` "+" button and the `section#empty` "Add your first device" page. With no devices, the Console page shows a short message; admins get a link to `#/add`. Non-admins keep today's wording.
- Update docs-facing ids in tests (`TestScriptFindsItsElements` covers removed ids). Add a test that `id="add-device"` and `id="empty-ports"` no longer exist.
- Headless check: with fakedev's pseudo-terminal listed or typed manually, add a device from a card, save, and see it in the Console list; screenshots light and dark.

### Task 4: Users, Connect and Settings pages

**Files:** `index.html`, `app.js`, `app.css`, `webui_test.go`

- **Users** (`#/users`): intro line, an "Add user" button (routes to `#/users/new`), and a card of rows: name, a kind chip (person/agent), chips for admin, Bluetooth and "password set", and a chevron. A row routes to `#/users/<name>`.
- **User page** (`#/users/<name>`, `#/users/new`): sections Profile (today's `user-dialog` fields: `u-name` (only for new users), `u-kind`, `u-admin`, `u-ble`, `u-password`, `u-password-clear`, `u-ssh-keys`, `user-error`, `user-save`), Token (show the token once after creating or rotating, with Copy; "New token"), Boards (today's per-user grants table, full width, saved with `PUT …/users/{name}/grants` carrying the revision, conflict message shown), and Delete (with confirmation; an admin cannot delete themselves remotely, the server answers 403 and the page shows it). Reuse `grantRow`, `boardsRow`, `saveBoards`, `onSaveUser`, `newToken`, `deleteUser`.
- **Connect** (`#/connect`): today's `connect-dialog` content as a page, same ids (`connect-agent`, `#new-agent`, `#agent-setup`, `mcp-command`, `mcp-json`, `agent-rotate`, `page-url`, `ssh-command`, …).
- **Settings** (`#/settings/<tab>`): sub-tabs General · Network · AI tools · About & updates. The first three are today's settings panels with their ids; "About & updates" takes the About dialog's content (`ab-version`, `ab-latest`, `ab-checked`, `ab-message`, `ab-check`, `ab-install`). Save and Cancel sit in a sticky footer; the "Users…" button goes away. A port change still redirects as today. Non-admins who click the version still see the version (keep a small read-only view for them).
- Remove `users-dialog`, `user-dialog`, `connect-dialog`, `settings-dialog` and `about-dialog`. Update `TestSettingsTabs`, `TestUsersAndGrants`, `TestSignInWithUsers` to the pages.
- Headless check: add an agent user, give it operate on a board in Boards, see the grant on the device's Access tab and back; rotate a token; settings save; About shows the version; Connect shows the MCP command for a picked agent; screenshots light and dark.

### Task 5: Split consoles

**Files:** `app.js`, `index.html`, `app.css`, `webui_test.go`

- Move the single terminal and stream state (`term`, `fit`, `state.ws`, `state.console`, `state.connecting`, `state.retry`, `state.lastError`, `state.gen`, `state.replaying`) into a `Pane` (constructor or factory) with its own element, xterm instance, fit addon, WebSocket, console name, retry and generation, and methods to connect, disconnect, send and handle messages. All existing stream behaviour (ticket per stream, replay then live, reconnect with backoff, forbidden close is final, `reload` message) moves into it unchanged.
- Layouts: **1**, **2 side by side**, **2 stacked**, **3** (one left, two stacked right), **4** (2×2), chosen from a layout menu in the console sub-bar. Only layouts with at most as many panes as consoles the user may watch are offered. Below 760 px only one pane is shown.
- Each pane has a slim header: a console picker (consoles shown in another pane are disabled in it), its port state, and the pane is outlined in the accent colour when focused. With one pane, the existing `#console-tabs` behave as today; with several, `#console-tabs` are hidden and the pane pickers replace them.
- Clicking a pane focuses it. Typing, the Keys menu (Esc, Ctrl-C, Ctrl-W, Break), Send file and drag-and-drop act on the focused pane's console. The banner shows refusals for the focused pane.
- Only the first pane feeds the Activity timeline and control state (`hello.control`, `event`, `error.control`), so events are not shown twice. Status updates (`status`) update their own pane.
- Each pane fits its terminal on resize (ResizeObserver on the pane element).
- Layout and pane consoles are saved per device in `localStorage` (`benchhub.panes.<device>`), restored on select, and dropped silently when a remembered console no longer exists or may not be watched.
- Tests: `webui_test.go` checks the layout list and that only one `new Terminal(` call site exists (inside the pane code).
- Headless check on a fakedev board with two consoles (`go run ./cmd/fakedev -ssh` gives a serial pseudo-terminal and an SSH login on localhost; a second `fakedev` instance gives more serial consoles for the 3- and 4-pane layouts): two panes side by side, output in both, typing reaches only the focused pane's device, layout survives a reload, Activity shows each event once, 4-pane layout offered only with 4 consoles; screenshots light and dark.

### Task 6: Documentation and screenshot

**Files:** `README.md`, `README.zh-CN.md`, `docs/images/web-ui.png`, `docs/windows-setup.md`, `docs/ble.md`, `docs/power.md`, `docs/debugging.md`, `docs/esp32.md`, `docs/mcp-tools.md`, `docs/linux-service.md`

- Replace UI directions: "Settings → Users" → the **Users** tab; "Connect AI & people" in the sidebar → the **Connect** tab; the "+" button and "Add your first device" → the **Add device** tab; the pencil → the device's page under **Devices**; "the version at the bottom left" → the version at the top right / **Settings → About & updates**; Bluetooth under Bench in the sidebar → the **Bluetooth** tab. Mention split consoles where the README describes the console view.
- Keep `README.md` and `README.zh-CN.md` in sync in the same commit.
- New `docs/images/web-ui.png`: headless screenshot of the Console page in the light theme from fakedev, two panes side by side, the Activity panel open, at about 2720×1640 like the current one. No private information (fake device names only).
- Run `grep -rn "sidebar\|Settings → Users\|Connect AI & people\|Add your first device\|bottom left\|pencil" README.md README.zh-CN.md docs/*.md` afterwards; remaining hits must be correct for the new layout.
