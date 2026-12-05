# Login everywhere and a bilingual web UI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every page needs a signed-in user (#78), and the web UI speaks English and Simplified Chinese (#79).

**Architecture:**
- **Login.** The passwordless local administrator (the `X-Benchhub-Local` header plus `auth.IsLocal`) is removed from HTTP.
  - A one-time setup code, printed at start, lets any machine create the first administrator while no administrator can sign in.
  - Sessions are persisted, so restarts and updates keep people signed in.
  - The CLI signs in once with `benchhub login`.
- **Languages.** The web UI looks up its visible strings in a dictionary keyed by the English text. Static HTML is translated by walking the DOM once at load; dynamic strings go through `t()`.

**Tech Stack:** Go, plain JS, golang.org/x/term (already a dependency).

**Spec:** this document's **Design (binding)** section. The owner made these decisions on 2026-12-05:
- force login on every page;
- first administrator from any machine with a one-time setup code printed at start;
- bench CLI uses `benchhub login` once, with the credential remembered;
- the loopback GDB port stays as it is;
- add Chinese and English, and decide everything else without asking.

Everything not mentioned keeps today's behaviour (docs/design.md, docs/mesh.md).

## Design (binding)

### Who is signed in

- **Every HTTP request needs a credential**, except `/`, static files, `POST /api/v1/login`, `GET`/`POST /api/v1/setup`, and the mesh link endpoint, which has its own key authentication. The credential is:
  - `Authorization: Bearer` with a personal token (`bh_…`) or a session (`bhs_…`);
  - or a WebSocket ticket, as today.
- `auth.FromRequest` drops its `X-Benchhub-Local` branch. The header means nothing any more.
- `auth.IsLocal` stays only for the page watcher, which counts the bench browser's page loads for the tray and launcher (`internal/app/page.go`). It grants nothing.
- `auth.LocalAdmin()` stays only for the loopback GDB port (`internal/app/debug.go`), as the owner decided. Rename nothing else.
- The extra 127.0.0.1 web listener (`ports.go` `openWeb`) stays, so `http://localhost:7300/` keeps working when the hub listens on one LAN address.
- MCP and SSH are unchanged: tokens only, as today.

### First administrator: the setup code

- **When setup is needed:** whenever no user can sign in to the page as an administrator, meaning no user with `admin: true`, kind `human` and a password set. This covers new installs, and existing installs whose only administrator was the passwordless bench browser.
- **The code.**
  - While setup is needed, benchhub makes a setup code at start: 12 characters from `ABCDEFGHJKMNPQRSTUVWXYZ23456789` (no 0/O, 1/I/L), shown in 3 groups of 4 (`ABCD-EFGH-JKMN`). Input ignores case, spaces and dashes.
  - A new code is made at every start and whenever setup becomes needed again.
  - The code is printed once to stdout and to the run log ("Setup: open http://<host>:7300/ and enter the setup code ABCD-EFGH-JKMN to create the first administrator").
  - It is written to `setup-code.txt` next to the config file (mode 0600), and that file is deleted when setup completes.
- **The bench machine's own browser.** When the launcher opens the page on first start, the URL is `http://localhost:<port>/#setup=<code>`. A fragment never reaches the server or its logs, so the person at the bench never types the code.
  - The Windows tray menu gets "Show setup code" while setup is needed; it opens `setup-code.txt` or the URL with the fragment.
- **`GET /api/v1/setup`** → `{"needed": bool}`, unauthenticated, never reveals the code.
- **`POST /api/v1/setup`** `{"code","name","password"}`:
  - **Allowed only while setup is needed:** 409 `setup_done` otherwise.
  - **Code check:** the code is compared in constant time. The per-address login throttle applies (`internal/auth/throttle.go`); a wrong code counts as a failed login.
  - **Validation:** name rule as for users; password at least `MinPasswordLength`.
  - **Name taken:** if the name exists and is a human without a password, that user gets the password and `admin: true`. If it exists otherwise, 400.
  - **On success:** creates a human administrator, saves the config, deletes `setup-code.txt`, logs an audit/activity entry "first administrator alice created with the setup code", and returns `{token, actor, admin}` like `/api/v1/login`, so the page is signed in at once.
  - **Concurrency:** exactly one of two concurrent setups wins.
- **The CLI path stays:** `benchhub user add NAME -admin` (hub stopped) also completes setup.

### Sessions survive restarts

- Sessions (`bhs_`) are persisted in `sessions.json` next to the config (mode 0600).
  - The file stores only SHA-256 hashes of the secrets, with user, created and last-used times; never the secrets.
  - It is loaded at start, and saved on create and delete, and at most once a minute for last-used updates.
- The TTL stays 7 days from last use.
- Removing a user or changing their password drops their sessions, as today, and the file follows.
- A missing or corrupt file means no sessions: it is logged once and is not fatal.

### The web page

- **Boot:**
  1. A `#token=` fragment wins (as today).
  2. Otherwise a stored session or token from localStorage is used.
  3. Otherwise `GET /api/v1/setup`. If `needed`, show the **setup dialog**; if not, show the sign-in dialog.
- **Setup dialog:** "Create the first administrator", with fields Setup code, Name, Password and Repeat password. The code is pre-filled from `#setup=` (then removed from the address bar with `history.replaceState`).
  - The hint says where the code is: "printed by benchhub when it started, and in setup-code.txt next to its config".
- **Local mode goes away:**
  - `state.mode` "local" and the `X-Benchhub-Local` header;
  - "This machine · version" (the top bar shows the signed-in name and Sign out always);
  - `isYou` and the SSH hint use the real name.
- **A 401 anywhere** returns to the sign-in dialog, as remote pages do today.

### CLI

- **`benchhub login [-url URL] [-name NAME]`** prompts for the name (unless given) and the password, without echo, via `golang.org/x/term`.
  - It calls `/api/v1/login` and stores `{url → token}` in `<os.UserConfigDir()>/benchhub/credentials.json` (mode 0600, directory 0700).
  - It prints "signed in to URL as NAME".
- **`benchhub logout [-url URL]`** removes the stored credential for that URL and tells the hub to end the session (`POST /api/v1/logout` if one exists; otherwise just forget it).
- **The token for a command** comes from, in order: `-token`, `$BENCHHUB_TOKEN`, the stored credential for the URL.
  - No `X-Benchhub-Local`.
  - `unauthorized` errors suggest "run benchhub login (or set BENCHHUB_TOKEN)".
- **The URL resolves as today:** `-url`, `$BENCHHUB_URL`, `http://localhost:7300`. Credentials are keyed by the normalized URL (scheme://host:port).

### Mesh

- **The `local@<hub>` concept is removed:**
  - `Transport` no longer maps `local`, and no HTTP principal is `local` any more;
  - `auth.Remote` refuses `local@…`;
  - link `users` refuse `local@…`, with a config error "local@<hub> is gone: users sign in by name now";
  - the web UI's bench-PC special cases go.
- Everything else in the mesh is unchanged.

### Languages (web UI only)

- **Languages:** English (`en`) and Simplified Chinese (`zh-CN`).
- **Choice:**
  - The default follows `navigator.languages`: any `zh*` gives `zh-CN`, anything else `en`.
  - A language menu in the top bar next to the theme switch offers **Auto · English · 中文**, stored in localStorage (`benchhub.lang`).
  - Switching re-renders without reloading if that is simple; otherwise it reloads the page.
  - `<html lang>` follows the choice.
- **Dictionary:**
  - `internal/webui/static/i18n.js` holds `const I18N = {"zh-CN": {"English text": "中文", …}}`. English needs no table.
  - Keys are the exact English strings. Placeholders use `{name}` and are filled by `t(s, vars)`.
  - Plurals: separate keys where English differs ("1 hop" / "{n} hops").
- **Static HTML:** at load and on language change, `translatePage(root)` walks text nodes and the `title`, `placeholder`, `aria-label` and `alt` attributes under `document.body`, and replaces any whose trimmed text is a dictionary key. The original English is kept on the node or element, so switching back works.
  - Elements marked `data-i18n-skip` are left alone: terminals, user content, device names, log lines.
- **Dynamic strings:** every user-visible string literal in app.js that becomes text (`textContent`, `title`, `placeholder`, toasts, confirms, dialog texts, chip labels, state names) goes through `t()`.
  - Names, IDs, paths, console output, numbers and server-provided error messages are not translated.
  - Server errors stay English, but the page's own prefixes ("Could not save: ") are translated.
- **Terms in Chinese:** use the glossary below consistently; keep product terms as they are (benchhub, MCP, SSH, GDB, J-Link, OpenOCD, hub IDs, `hub/board`).

| English | 中文 |
|---|---|
| Console | 控制台 |
| Devices | 设备 |
| Add device | 添加设备 |
| Users | 用户 |
| Connect | 连接 |
| Settings | 设置 |
| Bluetooth | 蓝牙 |
| Take control / Release | 接管控制 / 释放 |
| Hand to AI | 交给 AI |
| whole board | 整块板 |
| board | 板子 |
| hub | hub |
| Sign in / Sign out | 登录 / 退出登录 |
| setup code | 设置码 |
| administrator | 管理员 |
| agent | AI 代理 |
| person | 人 |
| grant | 授权 |
| view / operate / manage | 查看 / 操作 / 管理 |
| link (mesh) | 连接 |
| pending | 等待对方接受 |
| Activity | 活动 |
| Save / Cancel / Delete | 保存 / 取消 / 删除 |

- **Tests (Go, `internal/webui/webui_test.go`):**
  - every `t("…")` literal in app.js has a zh-CN entry;
  - every zh-CN key is used, either in app.js or as visible text or translatable attribute text in index.html;
  - no visible English text node in index.html outside `data-i18n-skip` lacks an entry. Use a simple tokenizer or `golang.org/x/net/html` if it is already in go.sum; otherwise a regex over text between tags.
  - placeholders match between key and translation.
- **Not translated:** CLI, MCP, API messages, logs, docs. A short `docs/` note says how to add a language.
- **README.zh-CN.md** mentions that the page can be switched to Chinese.

## Global Constraints

- **Language of the repository:** code, comments, identifiers, commit messages and docs stay English. Chinese appears only in `internal/webui/static/i18n.js` (the translation table) and `README.zh-CN.md`, and in tests that check them.
- **Commits:** Conventional Commits. `feat`/`fix` subjects end with ` (#78)` for login tasks and ` (#79)` for language tasks. Commit as the repository's git identity. Never push, tag or touch remotes.
- **Checks:** `make check` is green after every task; `GOOS=windows go vet ./...` is clean.
- **Authentication changes need denial-path tests**, for example:
  - no credential → 401 on every API route;
  - the old `X-Benchhub-Local` header from loopback → 401;
  - setup with a wrong code, after setup is done, or under a throttle;
  - two concurrent setups;
  - a non-admin cannot reach admin routes.
- **Never written to logs, JSON or errors:** the setup code (except the one start-up print, the run log line and `setup-code.txt`), passwords, tokens and session secrets.
- **Web UI rules:** no build step; no `innerHTML`/`insertAdjacentHTML`/`outerHTML`; `textContent` only; every `$("id")` exists.
- **No GUI on this host:** headless browser checks only (Playwright at `/tmp/claude-1002/s/760359173232/scratchpad/pw`). Manual runs listen on 127.0.0.1 ports, never on 0.0.0.0.
- **No private information** in code, tests or docs.

## Review Focus

- **An existing install whose only administrator was the passwordless bench browser.** After the update, the page offers setup with the printed code, rather than locking everyone out. Owner: Task 1 (`TestSetupNeededWithoutPasswordAdmin`).
- **The CLI on the bench machine after an update and restart** still works without a new login, because sessions are persisted. Owner: Task 1 (`TestSessionsSurviveRestart`), Task 2.
- **The page opened by the launcher on first start** goes straight to the setup dialog with the code filled in. Owner: Task 3.
- **A Chinese browser:** the page is fully in Chinese on first load, including dialogs and toasts, and terminals and device names are untouched. Owner: Tasks 6–7.
- **Switching language** keeps unsaved form edits and the open console sessions. Owner: Task 6 (re-render instead of reload, or warn when dirty).

---

### Task 1: Setup code, setup API, persisted sessions (additive)

**Files:**
- `internal/auth/` (new `setup.go`, `sessions` persistence in `session.go`);
- `internal/api/api.go` (routes);
- `internal/app/` (setup wiring, `setup-code.txt`, print/log, "setup needed" rule);
- `cmd/benchhub/main.go` (print, launcher URL fragment);
- `cmd/benchhub/tray_windows.go` ("Show setup code").

**Interfaces:**
- `func NewSetupCode() string`;
- `func NormalizeSetupCode(s string) string`;
- `(*Auth).SetupNeeded() bool`, or an app method;
- `GET`/`POST /api/v1/setup` as in Design;
- session store load/save: `auth.Options.SessionsFile string`, or an equivalent.

The local header still works in this task. Nothing is removed yet.

- [ ] Failing tests:
  - `TestSetupNeededWhenNoUsers`
  - `TestSetupNeededWithoutPasswordAdmin`
  - `TestSetupNotNeededWithPasswordAdmin`
  - `TestSetupWrongCodeRefusedAndThrottled`
  - `TestSetupCreatesAdminAndSignsIn`
  - `TestSetupAfterDone409`
  - `TestSetupConcurrentOneWins`
  - `TestSetupCodeNotInResponsesOrLogs`
  - `TestSetupCodeFileRemovedAfterSetup`
  - `TestSessionsSurviveRestart`: a hash only in the file, mode 0600
  - `TestSessionsDroppedOnPasswordChange`
  - `TestCorruptSessionsFileIsNotFatal`
  - `TestLauncherURLCarriesSetupCode`
- [ ] Implement.
- [ ] Run `make check`.
- [ ] Commit `feat(api): create the first administrator with a setup code (#78)`.

### Task 2: `benchhub login` / `logout` and stored credentials (additive)

**Files:** `internal/client/` (credential lookup), `cmd/benchhub/` (`login.go`, `cli.go`, usage text).

- Token order: `-token`, `$BENCHHUB_TOKEN`, stored credential.
- The client still falls back to the local header in this task when no credential exists; Task 4 removes that.
- `POST /api/v1/logout` ends the caller's session; add it if it is missing (`internal/api`).

- [ ] Failing tests:
  - `TestLoginStoresCredential`: mode 0600, keyed by normalized URL, the password never stored.
  - `TestLoginWrongPassword`
  - `TestLogoutForgets`
  - `TestTokenOrder`
  - `TestCredentialFileNotReadableByOthers`: skipped on Windows.
- [ ] Implement.
- [ ] Run `make check`.
- [ ] Commit `feat(cli): sign the command line in once with benchhub login (#78)`.

### Task 3: Web page setup and sign-in first

**Files:** `internal/webui/static/{index.html,app.js,app.css}`, `internal/webui/webui_test.go`.

- Add the setup dialog and the boot order from Design: token fragment → stored credential → setup or sign-in.
- Remove the page's local mode: the header, "This machine", the hidden Sign out, and the local special cases in `isYou` and the SSH hint.
- The launcher's `#setup=` fragment is consumed and removed from the address.

- [ ] Tests:
  - webui source tests: no `X-Benchhub-Local` in app.js; the setup dialog ids exist; Sign out is not hidden for local.
- [ ] Headless check against a fresh hub on 127.0.0.1:
  - setup with the code from `#setup=`, then signed in, then reload stays signed in;
  - wrong code;
  - sign out, then sign in.
  - Screenshots to `/tmp/claude-1002/s/538495018155/scratchpad/login/shots`.
- [ ] Run `make check`.
- [ ] Commit `feat(web): sign in or set up the first administrator before anything else (#78)`.

### Task 4: Remove the passwordless local administrator

**Files:**
- `internal/auth/auth.go` (`FromRequest`, comments), `internal/client/client.go` (no header);
- `internal/app` (page watcher kept, debug GDB kept);
- `internal/mesh/forward.go`, `internal/auth/remote.go`, `internal/config/mesh.go` (`local@` gone);
- web UI mesh special cases;
- **all tests that used the local header**: `bench.local()`, `emptyBench.call(…, "")`, direct header uses, `LocalAdmin()` in non-GDB tests (about 15 files and 100 sites; see `/tmp/claude-1002/s/538495018155/scratchpad/login/local-trust-map.md`).
  - Migrate them by giving the e2e harness a human admin with a password and a signed-in session or token. `bench.admin()` replaces `bench.local()`.

- [ ] Failing denial tests first:
  - `TestLocalHeaderGrantsNothing`: loopback plus header plus loopback Host gives 401.
  - `TestEveryAPIRouteNeedsCredential`: walks the route table.
  - `TestRemoteRefusesLocatHub`
  - `TestLinkUsersRefuseLocalAt`
  - `TestGDBPortStillLocal`
- [ ] Implement and migrate.
- [ ] Run `make check`, `go test -race -count=2 ./internal/app/`, and `GOOS=windows go vet ./...`.
- [ ] Commit `feat(hub): require a signed-in user for every request (#78)`. Add a separate `test(app): sign the e2e benches in as an administrator (#78)` first if that keeps diffs reviewable.

### Task 5: Docs for login

- **Files:** `README.md` and `README.zh-CN.md` together, `docs/design.md` (security table, the local-administrator section), `docs/linux-service.md` (first administrator), `docs/mesh.md` (`local@` gone), `docs/debugging.md` (GDB port note), `docs/windows-setup.md`, `CLAUDE.md` (the IsLocal line under Code style becomes: the bench machine has no special rights except the loopback GDB port; keep the page watcher's loopback check), and `main.go` usage text if not done already.
- [ ] Write; grep for "needs no login", "local administrator", "X-Benchhub-Local", "local@" and fix every hit that describes the old behaviour.
- [ ] Commit `docs: describe signing in, the setup code and benchhub login (#78)`.

### Task 6: Language framework, switch and static HTML

**Files:** new `internal/webui/static/i18n.js` (loaded before app.js; served like the other static files), `index.html` (script tag, language menu, `data-i18n-skip` marks), `app.js` (`t()`, `translatePage`, the choice, re-render), `app.css`, `webui_test.go`.

- The zh-CN table covers all visible static text in `index.html` in this task.
- The Go tests from Design are in place:
  - for app.js, they check only the literals that already use `t()`;
  - for index.html, they check full coverage.

- [ ] Tests first; implement.
- [ ] Headless check:
  - a `zh-CN` browser locale renders Chinese;
  - the switch to English and back keeps a dirty form and the console pane;
  - screenshots.
- [ ] Run `make check`.
- [ ] Commit `feat(web): switch the page between English and Chinese (#79)`.

### Task 7: Translate the dynamic strings

**Files:** `app.js` (wrap every user-visible literal in `t()`), `i18n.js` (entries), `webui_test.go`.

- Add a coverage test: string literals passed to `textContent =`, `toast(`, `confirm`-style helpers, `title =`, `placeholder =` and chip/state label tables are either `t(...)` calls or on an allowlist of non-translatable strings (ids, CSS classes, URLs).

- [ ] Implement.
- [ ] Headless check in zh-CN of every top tab, the device editor tabs, the user page, Connect, Settings (all sub-tabs incl. Mesh with a pending request), the sign-in and setup dialogs, a toast and a confirmation. Screenshots, looked at.
- [ ] Run `make check`.
- [ ] Commit `feat(web): translate the page's messages into Chinese (#79)`.
- [ ] Docs:
  - `docs/` note on adding a language (in `docs/design.md`'s web section);
  - README.md and README.zh-CN.md mention the language switch.
  - Commit `docs: mention the page's language switch (#79)`.
