# Control per Console Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Control is taken per console instead of per board, so an agent can hold a board's shell while a person holds its serial console; operations that affect the whole board need every console.

**Architecture:**
- `internal/target` replaces the single `holder` with one holder per resource: each console, plus the resource `board`.
  - "The whole board" is every resource.
  - `Acquire` and `Release` take a console list, where nil means the whole board.
  - `Session` asks for one console, or the whole board when its console is empty.
- Transports only translate:
  - REST and WebSocket;
  - the Go client and the CLI;
  - MCP;
  - SSH;
  - the web page.

**Tech Stack:** Go 1.2x, coder/websocket, modelcontextprotocol/go-sdk, gliderlabs/ssh, plain HTML/CSS/JS (no build step).

**Spec:** `docs/superpowers/specs/2026-12-05-console-control-design.md`. Read it before any task: it is the authority. Its parent is `docs/superpowers/specs/2026-12-04-users-console-control-mesh-design.md`.

**Issue:** #76. Every `feat` and `fix` subject ends with ` (#76)`.

## Global Constraints

- **Language and commits:**
  - Everything is in English except `README.zh-CN.md`, which changes in the same commit as `README.md`.
  - Commits use Conventional Commits with the scopes from `CLAUDE.md` and the repository's git identity.
- **Code:**
  - Code is `gofmt` and `go vet` clean, and `GOOS=windows go vet ./...` is clean too.
  - Every exported identifier has a doc comment that starts with its name.
- **Checks:**
  - `make check` passes before every commit.
  - Changes to control arbitration need tests for the denial paths, not only the happy path (`CLAUDE.md`, Safety).
  - Tests use `internal/fakedev`.
- **Private information:** none anywhere (no hosts, IPs, MACs, serial numbers or tokens).
- **Web UI:**
  - No build step.
  - No `innerHTML`, `insertAdjacentHTML` or `outerHTML`; only `textContent`.
  - No inline handlers or styles.
  - Headless browser only: never start a headed browser or any GUI program on this host.
- **Resources:**
  - The resource name `board` is reserved: a console named `board` fails to load, with the message `target %q: the console name "board" is reserved`.
  - `board` is held only together with every console. It can never be acquired alone: `consoles: ["board"]` is an unknown console.
- **Atomic acquire:** an acquire of several resources gets all of them or changes nothing.
- **Takeover:**
  - Someone else's resource is taken only by someone with `manage` on that resource.
  - Agents never manage.
  - On-the-fly acquires never take from anyone.
- **Whole board:**
  - It needs `operate` on the board **and** on every console.
  - Losing any console of a whole-board hold loses `board` with it; the other consoles stay.
- **GDB attach** is an on-the-fly whole-board acquire: it is refused while anyone else holds any resource, even for the bench PC's own browser user.
- **Timeline texts, exactly:**
  - `acquired control of shell`
  - `acquired control of the whole board`
  - `took control of uart from agent:x`
  - `released control of shell`
  - `released control of the whole board`
  - `released control after 10m0s without activity`
  - Existing access texts keep their wording, for example `control released: access changed`.
  - Several consoles join with ", " in board order: `acquired control of uart, shell`.
- **Control JSON** (one type everywhere):

  ```json
  {"state": "free|human|agent|partial", "holder": {...}, "since": "...",
   "consoles": [{"name": "uart", "state": "free|human|agent", "holder": {...}, "since": "..."}]}
  ```

  - `state` is `human` or `agent` only when one actor holds the whole board.
  - It is `partial` when anything else is held.
  - `holder` and `since` are omitted unless one actor holds the whole board.

## Review Focus

1. **A person with `operate` types into `uart` while an agent holds `shell`** (or presses Power). The agent keeps `shell`, and its running `console_exec` is not cancelled. Task 1, `TestOperateUserCannotDisturbOtherConsole`.
2. **An administrator presses Power, or attaches GDB, while an agent holds one console.** It is refused with a `HeldError` naming the console, not taken by force. Only an explicit `Acquire(a, nil)` takes it. Task 1, `TestOnTheFlyNeverTakes`.
3. **A browser pane sends a terminal report (cursor position reply) on a console the user does not hold, while the user holds another console.** The bytes are dropped and nothing is acquired. Task 2, `TestTerminalReportNeedsThatConsole`.
4. **An agent holding two consoles is idle on one while an exec runs on the other.** Nothing is released, because an operation in flight is activity. Task 1, `TestIdleReleaseIsPerActor`.
5. **A board with only a probe and no consoles.** `Acquire(a, nil)` holds `board`, power and probe work, and the summary shows the holder. Task 1, `TestBoardWithoutConsoles`.

---

### Task 1: Per-resource holders in `internal/target`

**Files:**
- Modify:
  - `internal/target/target.go` (Control, holder, Acquire, Release, Session, ReleaseIdle, touch, Close, Status, StatusFor);
  - `internal/target/access.go` (SetAccess, RefreshHolder, releaseHolder);
  - `internal/target/connect.go` (mayConnect, Yield);
  - `internal/target/probe.go` (AttachDebugger);
  - `internal/target/ops.go`, `power.go`, `flash.go` and `transfer.go` only where the `Session` call or error text changes.
- Modify: `internal/config/config.go`, where console names are validated (next to the RTT check at about line 636).
- Mechanical call-site updates so the tree builds, with today's whole-board behaviour kept until Tasks 2 and 3 change it:
  - `internal/api/api.go` and `internal/api/ws.go`;
  - `internal/mcpserver/mcpserver.go`;
  - `internal/sshserver/sshserver.go`;
  - `internal/app/app.go` and `internal/app/users.go`.
- Test:
  - `internal/target/control_test.go` (new);
  - update `internal/target/target_test.go`, `access_test.go` and `flashbusy_test.go` where they assert the old shape;
  - `internal/config/config_test.go`.

**Interfaces:**
- Produces (exact):

  ```go
  // ResourceBoard names the board's own operations as a resource.
  const ResourceBoard = "board"

  type Control struct {
      State    string           `json:"state"` // free, human, agent, partial
      Holder   *Actor           `json:"holder,omitempty"`
      Since    time.Time        `json:"since,omitzero"`
      Consoles []ConsoleControl `json:"consoles,omitempty"`
  }
  type ConsoleControl struct {
      Name   string    `json:"name"`
      State  string    `json:"state"` // free, human, agent
      Holder *Actor    `json:"holder,omitempty"`
      Since  time.Time `json:"since,omitzero"`
  }
  type HeldError struct {
      Resource string // a console name, or "board" on a board without consoles
      Holder   Actor
      Since    time.Time
  }
  func (t *Target) Acquire(a Actor, consoles []string) (Control, error) // nil = whole board
  func (t *Target) Release(a Actor, consoles []string) Control          // nil = all a holds
  func (t *Target) Holds(a Actor, console string) bool                  // "" = whole board
  func (t *Target) ControlFor(a Actor) Control
  ```

  - `Session(parent, a, console, autoAcquire)` keeps its signature. An empty `console` means the whole board.
  - `ControlFor` drops the holder of consoles `a` may not view (the state stays). `StatusFor` uses it.
- `HeldError.Error()` is `"<resource> is controlled by <kind:name> since <RFC3339>"`.
- `ErrNotHolder` becomes `errors.New("you do not hold control")`. `Session` wraps it:
  - for a console: `you do not hold control of console "shell": call acquire_control with consoles ["shell"] (or for the whole board)`;
  - for the whole board: `this needs the whole board: call acquire_control without consoles`.
- Consumes: nothing new.

- [ ] **Step 1: Write the failing tests** in `internal/target/control_test.go`. Use a two-console board, `uart` and `shell`, built like the existing tests in `target_test.go`. Grants:
  - `alice`: human, operate on the board;
  - `boss`: human, Admin;
  - `x`: agent, operate on the board;
  - `carol`: human, manage on `[uart]` only;
  - `dave`: human, default operate plus a grant of `view` on `[shell]`.

  | Test | Asserts |
  |---|---|
  | `TestTwoUsersTwoConsoles` | `x` acquires `[shell]`, then `alice` acquires `[uart]`: both succeed. `Control.State == "partial"`. Each console's holder is right. |
  | `TestWholeBoardRefusedWhileConsoleHeld` | With `x` on `[shell]`, `alice.Acquire(nil)` fails. `errors.As(err, &held)` gives `held.Resource == "shell"`. Nothing changed: `alice` holds nothing. |
  | `TestAtomicAcquire` | With `x` on `[shell]`, `alice.Acquire([uart, shell])` fails and `alice` does not hold `uart`. |
  | `TestManageTakesOneConsole` | `x` holds the whole board. `boss.Acquire([uart])` succeeds. `x` still holds `shell` but not `uart`, and `Holds(x, "")` is false. A `Session` of `x` on `uart`, opened before, ends with cause `ErrRevoked`. One on `shell` is still live. The event text is `took control of uart from agent:x`. |
  | `TestConsoleManageCannotTakeBoard` | With `x` on `[shell]`, `carol.Acquire([uart])` succeeds. `carol.Acquire(nil)` fails with `ErrForbidden`, because carol cannot operate `shell`. |
  | `TestAgentNeverTakes` | With `alice` on `[uart]`, an agent with an Admin flag set gets a `HeldError` from `Acquire([uart])`. |
  | `TestWholeBoardNeedsEveryConsole` | `dave.Acquire(nil)` fails with `ErrForbidden`. `dave.Acquire([uart])` succeeds. |
  | `TestReleaseOneOfWholeBoard` | `x.Acquire(nil)`, then `x.Release([uart])`: `x` keeps `shell`, `Holds(x, "")` is false, and the event is `released control of uart`. `Release(x, nil)` releases everything with `released control of shell`. |
  | `TestOperateUserCannotDisturbOtherConsole` | `x` holds `[shell]` and has a `Session` open on it. `alice` writes to `uart` with `AutoAcquire`: it succeeds and she holds `uart`. `alice`'s `PowerSet` gets a `HeldError` naming `shell`. `x`'s session context is not done. |
  | `TestOnTheFlyNeverTakes` | `x` holds `[shell]`. Each of these returns a `HeldError` with `Resource == "shell"`, and `x` keeps `shell`: `boss`'s `PowerSet`; `boss`'s `Session(ctx, boss, "", true)`; `boss`'s `AttachDebugger` on a board with a fake probe (reuse the probe fake from `target_test.go`). |
  | `TestIdleReleaseIsPerActor` | `x` holds `[uart, shell]`, with a `Session` open on `shell` and `uart` idle past the limit: `ReleaseIdle(0, time.Millisecond)` returns false. After the session ends and the limit passes, it returns true and `x` holds nothing. The event text is `released control after 1ms without activity` (the duration printed with `Round(time.Second)` as today; assert with `strings.Contains(.., "without activity")`). |
  | `TestSetAccessDropsOnlyLostConsoles` | `alice` holds the whole board. `SetAccess` lowers her to view on `[shell]` only. She keeps `uart` and loses `shell` and `board`. |
  | `TestBoardWithoutConsoles` | A target with no consoles: `alice.Acquire(nil)` gives `State == "human"` with `Holder.Name == "alice"`. `Holds(alice, "")` is true. |
  | `TestConsoleNamedBoardIsUnknown` | `alice.Acquire([]string{"board"})` returns an error wrapping `ErrUnknown`. |
  | `TestEventNamesConsolesInBoardOrder` | `alice.Acquire([shell, uart])` records `acquired control of the whole board` when those are all the consoles. On a three-console board, `[shell, uart]` records `acquired control of uart, shell`. |
  | `TestConnectNeedsNothingHeldByOthers` | With `x` on `[shell]`, `alice.Connect` gets a `HeldError`. With nothing held, `alice.Connect` works. `x.Connect` with only `[shell]` held gets an error wrapping `ErrNotHolder`. |
  | `TestControlForHidesUnviewableHolders` | A user with `none` on `[shell]` sees `shell`'s state but `Holder == nil`. |

  In `internal/config/config_test.go`, add the case "console named board" with the message `the console name "board" is reserved`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/target/ ./internal/config/`

  Expected: build errors (new signatures) or FAILs.

- [ ] **Step 3: Implement the resource model** in `internal/target`.
  - The board has one `*holder` per resource. A resource map keyed by name, with `board` included, is fine.
  - `holder` keeps its fields, but per resource: actor, admin, since, lastActive, sessions, ctx, cancel.
  - A whole-board `Session` merges the contexts of every resource. It ends when any one of them is cancelled.
  - `touch(a)` refreshes `lastActive` on every resource `a` holds.
  - `ReleaseIdle` judges per actor: the latest `lastActive` and the sum of `sessions` over that actor's resources. It releases all of them together.
  - `Acquire`:
    1. Check access: `operate` on each named console, or for nil `operate` on the board and on every console.
    2. Under the mutex, decide every resource. It is free, the caller's own, or held by someone else and takeable only with `manage` on that resource (`t.Level(a, name)`; `board` uses `t.Level(a, "")`).
    3. Commit only if all can be taken.
    4. Taking a console from a whole-board holder also takes their `board`.
    5. Cancel the revoked holders' contexts with `ErrRevoked` after unlocking.
    6. Record one event per acquire, using the texts in Global Constraints.
  - `Session` with `autoAcquire` acquires only resources that are free or the caller's own (an internal acquire with "no takeover"). It never takes.
  - `mayConnect` and `Yield`: "someone else holds any resource" means `HeldError`. An agent needs `Holds(a, "")`.
  - `AttachDebugger` replaces `t.Acquire(a)` with an on-the-fly whole-board acquire (no takeover), then `Session(ctx, a, "", false)`.
  - Call sites:
    - `internal/api`, `internal/mcpserver` and `internal/sshserver` call `Acquire(actor, nil)` and `Release(actor, nil)` for now.
    - The terminal-report checks in `ws.go:250` and `sshserver.go:492` use `t.Holds(actor, console)`.
    - `internal/app/users.go` calls `Release(gone, nil)`.
  - Update existing tests that assert `Control.Holder` on a console-level hold, or `HeldError.Holder` only.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/target/ ./internal/config/ && make check`

  Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add internal/target internal/config internal/api internal/mcpserver internal/sshserver internal/app
  git commit -m "feat(hub): hold control per console, with the whole board as every console (#76)"
  ```

### Task 2: REST, WebSocket, Go client and CLI

**Files:**
- Modify:
  - `internal/api/api.go` (acquire and release handlers, `ErrorBody` gets `Resource`);
  - `internal/api/ws.go` (`wsMessage.Scope`, take and release by scope, `control` = `t.ControlFor(viewer)`);
  - `internal/client/client.go` (Control, ConsoleControl, Acquire, Release, and `Session.Take` and `Session.Release` by scope);
  - `cmd/benchhub/cli.go` (take and release with consoles, the attach menu `t`/`w`/`r`, `controlText`).
- Test:
  - `internal/api/api_test.go` and `internal/api/ws_test.go` (or the existing test files that cover these handlers);
  - `internal/client/client_test.go`;
  - `cmd/benchhub/cli_test.go`.

**Interfaces:**
- Consumes: Task 1 (`Acquire(a, consoles)`, `Release(a, consoles)`, `Holds`, `ControlFor`, `HeldError.Resource`, `Control`, `ConsoleControl`).
- Produces:
  - `POST /api/v1/targets/{t}/control/acquire` and `…/release` with an optional body `{"consoles": ["shell"]}`.
    - A missing body, an empty body or an empty list means the whole board.
    - An unknown console gives 404 `not_found`.
    - The answer is `target.Control`.
  - `ErrorBody` gains `Resource string \`json:"resource,omitempty"\``, set for `held`.
  - The WebSocket accepts `{"type":"take","scope":"console"|"board"}` and `{"type":"release","scope":"console"|"board"}`.
    - The scope defaults to `console`, meaning this stream's console.
    - `release` with `board` releases everything the user holds on the board.
  - `hello`, control `event`s and `held` errors carry `control` as the full `target.Control` from `ControlFor(viewer)`.
  - In the client package:

    ```go
    func (c *Client) Acquire(ctx context.Context, target string, consoles ...string) (Control, error)
    func (c *Client) Release(ctx context.Context, target string, consoles ...string) (Control, error)
    func (s *Session) Take(ctx context.Context, wholeBoard bool) error
    func (s *Session) Release(ctx context.Context, wholeBoard bool) error
    ```

    `client.Control` gains `Since time.Time` and `Consoles []ConsoleControl`, mirroring the target types.
  - CLI:
    - `benchhub take <device> [console…]` and `benchhub release <device> [console…]`.
    - `controlText(c)` gives `free`, `<kind> <name>` for a whole-board holder, and for partial the held consoles as `console=<kind> <name>` joined by `, ` in board order, for example `shell=agent x`.
    - The attach menu: `t` takes this console, `w` takes the whole board, `r` releases everything (`Release(ctx, true)`).
    - The attach notice: `Ctrl+] then q quits, t takes this console, w the whole board, r releases, b sends a break`.

- [ ] **Step 1: Write the failing tests.**
  - `TestAcquireConsolesBody`: POST with `{"consoles":["shell"]}` gives 200, with `consoles[1].holder.name` being the caller and `state == "partial"`. POST with no body takes the whole board. `{"consoles":["nope"]}` gives 404 `not_found`.
  - `TestHeldErrorNamesResource`: a 409 body has `code == "held"` and `resource == "shell"`.
  - `TestWSTakeScopes`: on a stream of `uart`, `{"type":"take"}` makes the user hold `uart` only. `{"type":"take","scope":"board"}` holds everything. `{"type":"release","scope":"board"}` frees everything.
  - `TestTerminalReportNeedsThatConsole`: the user holds `shell` and streams `uart`. An input of `"\x1b[12;40R"` on the `uart` stream acquires nothing, and nothing is written to `uart`. Check the fakedev output or the TX hook.
  - `TestClientAcquireConsoles`: `cl.Acquire(ctx, "dev", "shell")` sends the body and decodes `Consoles`.
  - `TestControlTextPartial`: the `controlText` table: free, whole, and partial with two holders.
  - The CLI `take dev shell` exits 0 and prints `dev: control: shell=human <name>`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/api/ ./internal/client/ ./cmd/benchhub/`

  Expected: FAIL.

- [ ] **Step 3: Implement.**
  - The handlers decode the optional body with `json.NewDecoder(r.Body)`. An `io.EOF` means no body.
  - `wsReader` switches on `m.Scope`.
  - `Classify` sets `body.Resource = held.Resource`.
  - The client's `Session.Take` and `Session.Release` send the WebSocket messages with the scope.

- [ ] **Step 4: Run**

  Run: `go test -race ./internal/api/ ./internal/client/ ./cmd/benchhub/ && make check`

  Expected: PASS.

- [ ] **Step 5: Commit** with the subject `feat(api): acquire and release control per console over REST, WebSocket and the CLI (#76)`.

### Task 3: MCP and SSH

**Files:**
- Modify:
  - `internal/mcpserver/mcpserver.go` (acquire and release inputs, tool descriptions, instructions text);
  - `internal/sshserver/sshserver.go` (menu `t`/`w`/`r`, notices).
- Test:
  - `internal/mcpserver/mcpserver_test.go`;
  - `internal/sshserver/sshserver_test.go`;
  - `internal/app` e2e (`internal/app/app_test.go` or a new `internal/app/console_control_test.go`).

**Interfaces:**
- Consumes: Task 1, and Task 2's WebSocket scopes (for the e2e, through `internal/client`).
- Produces:
  - `acquire_control` and `release_control` take `{"target"?: string, "consoles"?: []string}`. The `consoles` jsonschema text is `consoles to acquire, for example ["shell"]; leave out for the whole board (power, probe, serial_flash, connect need it)`.
  - The answers are `control acquired\n` (or `control state now\n`) followed by the JSON of `target.ControlFor(a)`.
  - The instructions text replaces step 3 with: `3. Before any tool that writes to a board, call acquire_control. Pass consoles: ["shell"] to take only the consoles you use, so a human can keep working on the others; leave consoles out for power, the probe, serial_flash, connect and disconnect, which need the whole board. You only get what nobody else holds.`
  - The `list_targets` description says `who controls each console`.
  - SSH menu:
    - `t` takes this console: `Acquire(actor, []string{console})`;
    - `w` takes the whole board: `Acquire(actor, nil)`;
    - `r` releases everything: `Release(actor, nil)`.
  - SSH notices:
    - the menu line `Ctrl-] then t takes this console, w the whole board, r releases, b sends a break, q quits`;
    - a refused write: `<kind:name> has control of <resource>; your keys are not sent. Ctrl-] then t takes control`;
    - the header comment at line 10 describes the same menu.

- [ ] **Step 1: Write the failing tests.**
  - `TestAcquireControlConsoles`: the agent calls `acquire_control {consoles:["shell"]}`, and the result JSON has `shell` held by it and `uart` free. `console_exec` on `shell` works. `console_write` on `uart` fails, with an error text containing `call acquire_control with consoles ["uart"]`.
  - `TestProbeNeedsWholeBoardText`: with only `[shell]` held, `power` (or `probe_halt` on a fake probe board) fails with a text containing `this needs the whole board: call acquire_control without consoles`.
  - `TestInstructionsMentionConsoles`: the instructions contain `consoles: ["shell"]`.
  - `TestSSHMenuTakesConsoleOrBoard`: an SSH attach to `uart`, then `Ctrl-]`, `t`: the user holds `uart` only. Then `Ctrl-]`, `w`: they hold the whole board. Then `Ctrl-]`, `r`: free.
  - `TestAgentShellPersonUart` (e2e with fakedev, two consoles):
    - the agent acquires `[shell]` over MCP and starts `console_exec` of `sleep 2; echo done` (or the fakedev equivalent);
    - meanwhile a person's WebSocket on `uart` sends input;
    - the input reaches `uart`, the exec returns `done` (not revoked), and the person holds `uart`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/mcpserver/ ./internal/sshserver/ ./internal/app/`

  Expected: FAIL.

- [ ] **Step 3: Implement.** Write a new `controlIn` struct for acquire and release; leave `statusIn` unchanged for the other tools. Hints come from Task 1's wrapped `ErrNotHolder` texts, so the MCP layer does not invent its own.

- [ ] **Step 4: Run**

  Run: `go test -race ./internal/mcpserver/ ./internal/sshserver/ ./internal/app/ && make check`

  Expected: PASS.

- [ ] **Step 5: Commit** with the subject `feat(mcp): let agents acquire single consoles, and ssh take a console or the whole board (#76)`.

### Task 4: Web page: control per pane

**Files:**
- Modify:
  - `internal/webui/static/app.js` (control state, pane heads, take and release, power, probe and flash buttons, list badges);
  - `internal/webui/static/index.html` (the take button's menu);
  - `internal/webui/static/app.css`.
- Test: `internal/webui/webui_test.go`, plus a headless Playwright run (as in the web-tabs plan) in the scratchpad.

**Interfaces:**
- Consumes:
  - Task 2's WebSocket `control` (the full Control) and the `take`/`release` scopes;
  - REST acquire and release with `{"consoles": [...]}`;
  - `ErrorBody.resource`.
- Produces: none for later tasks.

Behaviour (from the spec, Web UI):
- **State:**
  - `state.control` becomes the full Control of the shown device.
  - A helper `consoleHolder(name)` returns that console's holder or null.
  - A helper `holdsConsole(name)` and a helper `holdsBoard()` (the summary holder is me) are used everywhere `holdsControl()` and `heldByOther()` are today.
- **Pane heads:** each pane head shows a small pill for its console: `Free`, `You`, or the holder's short name (`AI: x` for agents). It uses today's pill classes.
- **Typing in a pane** auto-takes that console (the server does it).
  - When another user holds the console, the pane's banner says `<who> has control of <console>. Your keys are not sent.`
  - Users who manage that console also get a `Take control` button in the banner.
- **Header controls** act on the focused pane's console:
  - `#take` is "Take control" and `#release` is "Release" (the label "Hand to AI" stays for people).
  - A menu next to them, `#control-menu`, holds `Take the whole board` (`take` with scope `board`) and `Release everything` (`release` with scope `board`).
- **Power, probe and flash buttons:**
  - Enabled when the summary is free, or the board is held by me.
  - Disabled when someone else holds any console. The tooltip lists `<who> has <console>` for each, joined by `; `.
  - For a user who manages the board, the disabled state offers `Take the whole board` behind `confirm("Take the whole board? <who> loses <console>…")`.
- **Device list and Devices rows badge:**
  - `Free`.
  - The holder's name when one actor holds everything that is held. That covers a whole-board holder, and also one actor holding some consoles.
  - `Shared` when two or more actors hold resources.
- **Activity** shows the new event texts unchanged.

- [ ] **Step 1: Write the failing static tests** in `webui_test.go`:
  - `TestControlPerPane`:
    - `app.js` contains `function consoleHolder(`, `function holdsConsole(`, `function holdsBoard(`, `scope: "board"`, and the strings `Take the whole board`, `Release everything` and `Shared`;
    - `index.html` has `id="control-menu"`;
    - `heldByOther()` and `holdsControl()` are gone (`strings.Contains` is false for both definitions).
  - The existing `TestScriptFindsItsElements` still passes.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/webui/`

  Expected: FAIL.

- [ ] **Step 3: Implement** the behaviour above.

- [ ] **Step 4: Verify.**
  - Run `go test ./internal/webui/ && make check`; expected PASS.
  - Then run headless, against fakedev with a two-console board and benchhub on a scratch port:
    1. Open the page as the local admin with two panes.
    2. An agent token acquires `[shell]` over REST.
    3. The `shell` pane pill shows `AI: <name>`, the `uart` pane shows `Free`, and typing in `uart` works and makes it `You`.
    4. The Power button is disabled with a tooltip naming the agent and `shell`, and the device list badge says `Shared`.
    5. `Take the whole board` with the confirm accepted makes all pills `You`.
  - Take light and dark screenshots and look at them. Stop every process you started.

- [ ] **Step 5: Commit** with the subject `feat(web): show and take control per console pane (#76)`.

### Task 5: Docs

**Files:**
- Modify:
  - `README.md` and `README.zh-CN.md` together;
  - `docs/design.md` (control section);
  - `docs/mcp-tools.md` (acquire and release);
  - `docs/debugging.md` (GDB attach is refused while anyone holds part of the board; take the whole board first);
  - `docs/power.md`, `docs/esp32.md`, `docs/file-transfer.md` and `docs/windows-setup.md` wherever they say "take control" or "has control" about the whole board.
- Modify: the parent spec's phase 2 heading `docs/superpowers/specs/2026-12-04-users-console-control-mesh-design.md`, which gets one line pointing to the phase 2 spec.

**Interfaces:** Consumes Tasks 1–4 as built. Read the code, not only the plan, for the exact names.

- [ ] **Step 1: Find every place that describes control.**

  Run: `grep -rn -i "take control\|has control\|acquire_control\|release_control\|hand to ai\|Ctrl-\]\|Ctrl+\]" README.md README.zh-CN.md docs --include=*.md | grep -v superpowers/plans`

  Expected: a list of lines to review.

- [ ] **Step 2: Update each one** to per-console control. Use the exact UI labels, menu keys and MCP arguments from Tasks 2–4. The two READMEs stay line-for-line equivalent.

- [ ] **Step 3: Verify.**
  - Run `make check`.
  - Run `diff <(grep -c '' README.md) <(grep -c '' README.zh-CN.md)`, or compare the section headings, to confirm the two READMEs have the same structure.

- [ ] **Step 4: Commit** with the subject `docs: describe control per console (#76)`.
