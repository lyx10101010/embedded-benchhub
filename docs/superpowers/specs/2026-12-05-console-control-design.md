# Control per console

Status: approved, 2026-12-05. Phase 2 of
[users, per-console control and a mesh of hubs](2026-12-04-users-console-control-mesh-design.md),
which fixed this phase's boundaries. Breaking changes are allowed: the API
and MCP shapes below replace today's.

## Why

Control covers a whole board today. An AI agent working in the board's Linux
shell and a person watching U-Boot on the serial console get in each other's
way: whoever takes control locks the other out of every console. An agent
should be able to hold the shell while a person holds the serial console,
and only operations that affect the whole board (power, flashing, the probe)
should need everything.

## Goals

- Control is taken per console. Two users can each hold a different console
  of one board at the same time.
- Operations that affect the whole board need the whole board: every console
  plus the board's own operations.
- The rules of phase 1 stay: who may acquire and who may take control from
  whom is decided by the access level, now per console where the grant names
  consoles.
- The browser, SSH, the CLI and MCP all show and take control per console.

## Non-goals

- No queue or "wait for release": a refused acquire fails as today.
- No change to reading: reading never needs control.
- Nothing about the mesh (phase 3).

## Anti-goals

- An agent must never lose a console it holds because a person with only
  `operate` typed into another console, or pressed a power button.
- A person must not be able to cut the power under an agent's running
  command without that being a deliberate takeover by someone who manages
  the board.

## Approaches considered

- **A. One holder per resource; the board's own operations are one more
  resource (chosen).** Resources are the board's consoles plus `board`, which
  stands for power, the probe, flashing over serial, connect, disconnect and
  GDB attach. "The whole board" is all of them. Acquiring a set is atomic.
  Each resource has its own context, so taking one console cancels only the
  calls on that console.
- **B. A board holder plus optional console holders on top.** Matches today's
  code more closely, but every check needs two cases ("held as board" or
  "held as console") and splitting a whole-board hold is awkward.
- **C. Read/write locks** (console writers share the board, whole-board
  operations take it exclusively). Expresses "power needs everyone gone", but
  not who holds which console, which is what people need to see.

## Design

### Resources and holders

- A board has one resource per console, named after the console, and the
  resource `board`. `board` cannot be a console name: a config with a
  console named `board` fails to load.
- Each resource has at most one holder: actor, since, last activity,
  operations in flight, and a context that is cancelled when the holder
  loses it.
- **Holding the whole board** means holding every resource. The timeline
  says "the whole board" for it.
- `board` is only ever held together with every console. It cannot be
  acquired alone (`consoles: ["board"]` is refused as an unknown console),
  and whoever loses any console of a whole-board hold loses `board` with it
  and keeps the other consoles. So a refused whole-board acquire always
  names a console, and nobody is left holding `board` without being able to
  use it. (Builder's call: this keeps approach A to "all or one at a time".)

### Acquire

`Acquire(a, consoles)`. Leaving out `consoles` means the whole board.

- **Access:**
  - for named consoles, `operate` on each of them;
  - for the whole board, `operate` on the board **and** on every console. A
    grant limited to some consoles does not give it. Nor does default
    `operate` with a grant that lowers one console to `view`: power or
    flashing would cut that console's users off, so whoever may not operate
    a console may not take the whole board. (My call: today such a user can
    take whole-board control; the cost is that they no longer can.)
- **Atomic:** either a gets every resource asked for, or nothing changes.
- **Free resources** go to anyone allowed.
- **A resource held by someone else** is taken only by someone with `manage`
  on that resource. Their calls on that resource fail with `ErrRevoked`. The
  other consoles they hold stay theirs; `board` goes with any console taken
  (see above). Taking the whole board from several holders needs `manage`
  on every resource they hold.
  - The board `manage` level covers every resource. A grant that gives
    `manage` on some consoles covers those consoles only.
  - Agents still never manage.
- **Otherwise** a `HeldError` names the first resource refused and its
  holder, for example: "shell is controlled by agent:x since …".
- **Resources a already holds** count as acquired and their activity time is
  refreshed.

### Release

- `Release(a, consoles)`. Leaving out `consoles` releases everything a holds
  on the board.
- Releasing one console of a whole-board hold also gives up `board`. a keeps
  the other consoles.

### Sessions: what each operation needs

- **Console operations need that console:**
  - write and exec;
  - expect_send;
  - break;
  - send file;
  - set lines (DTR/RTS);
  - console config.
- **Whole-board operations need the whole board:**
  - power;
  - every probe write: flash, erase, reset, halt, go, writing memory and
    registers, monitor;
  - `serial_flash`;
  - GDB attach.
- **On the fly:** people (browser, SSH, CLI attach) acquire on the fly when
  what the operation needs is free:
  - typing takes only that console;
  - power, probe and flash buttons take the whole board when every resource
    is free or theirs.
  
  On the fly never takes from anyone.
- **GDB attach** follows the on-the-fly rule (decided by the owner): it
  takes the whole board only when every resource is free or the user's own.
  Otherwise it is refused with the holder of the first console it would
  need, also for the bench PC's own browser user. To debug anyway, someone
  who manages the board first takes the whole board on purpose ("Take the
  whole board" in the page, behind a confirmation, or Ctrl-] then `w` over
  SSH), then attaches. Today a manager's attach takes control by force.
- **Agents** acquire explicitly, as today.
- **Context:** a session's context ends when the holder loses any resource
  the operation needs.

### Connect, disconnect, yield

These keep today's rules, with "someone else holds control" read as "someone
else holds any resource of the board":
- agents need the whole board;
- people may act while nothing on the board is held by anyone else.

### Idle release and changed rights

- **Idle release is per actor and board.** When an actor has been idle past
  the limit for their kind, everything they hold on the board is released
  together. An operation in flight on any of those resources counts as
  activity. Touching any resource refreshes all of the actor's resources.
- **SetAccess and RefreshHolder** check each resource on its own. A holder
  loses the resources they may no longer operate and keeps the rest. Losing
  any console of a whole-board hold also loses `board`.

### Status and the timeline

`Status`:
- `control` summarises the board:
  - `{state: "free"}` when nothing is held;
  - `{state: "human"|"agent", holder, since}` when one actor holds the
    whole board;
  - `{state: "partial"}` when some resources are held but nobody holds the
    whole board.
- - The summary and the per-console controls are one type, `Control`:
  `{state, holder?, since?, consoles: [{name, state, holder?, since?}]}`.
  `Status.control` is that type, and acquire, release, the MCP control tools
  and the WebSocket all return it, so the Go client, the CLI, MCP and the
  page read one shape. (My call.)

Timeline events name what changed:
- "acquired control of shell";
- "acquired control of the whole board";
- "took control of uart from agent:x";
- "released control of shell";
- "released control after 10m without activity".

### MCP

- `acquire_control(target, consoles?)` and `release_control(target,
  consoles?)`: leaving out `consoles` means the whole board.
- `list_targets` and `status` show each console's holder and the board
  summary.
- **Error texts say what to acquire:**
  - for console tools: "call acquire_control with consoles ["shell"] (or for
    the whole board)";
  - for probe, power and `serial_flash`: "these need the whole board: call
    acquire_control without consoles".
- The instructions text explains per-console control in two lines. An agent
  that only uses one console is told to acquire just that console.

### REST and WebSocket

- `POST /api/v1/targets/{t}/control/acquire` and `…/release` take an
  optional JSON body `{"consoles": ["shell"]}`. An empty or missing body
  means the whole board.
- The answer is the new `Control` (summary plus `consoles`).
- **Console stream messages:**
  - `hello` and control `event`s carry `control`, the new `Control` of the
    board; the page picks its pane's console out of `consoles`;
  - `take` and `release` take an optional `scope`: `"console"` (the
    default, this stream's console) or `"board"`. A `release` with scope
    `board` releases everything the user holds on the board.
- The Go client (`internal/client`) and the CLI follow:
  - `benchhub take <device> [console…]` and `benchhub release <device>
    [console…]`;
  - the list shows per-console holders.

### SSH and CLI attach

- An attach takes only its console, on the fly, when it is free.
- Menu (Ctrl-]):
  - `t` takes this console;
  - `w` takes the whole board;
  - `r` releases everything this user holds on the board.
- Notices name the console: "agent:x has control of shell; your keys are
  not sent. Ctrl-] then t takes control".

### Web UI (option A, chosen by the owner)

- **Each pane's header** shows the holder of its console: free, "You", or
  the holder's name, styled as today's control pill.
- **Typing in a pane** takes only that pane's console when it is free.
  - When another user holds it, the pane shows the banner in place of
    sending keys.
  - Someone who manages that console sees "Take control" in the banner.
- **The header's control button acts on the focused pane's console:**
  - "Take control" and "Release";
  - its menu adds "Take the whole board" and "Release everything".
- **"Hand to AI"** keeps its meaning: release everything I hold.
- **Power, probe and flash buttons:**
  - **The whole board is free or mine:** they take it on the fly.
  - **Someone else holds part of it:** the button is disabled, with a
    tooltip naming who holds what, for example "agent:x has shell".
  - **The user manages the board:** they also get "Take the whole board"
    behind a confirmation that names who loses what.
- **The device list badge** shows the summary: free; the holder's name
  when one actor holds everything that is held (the whole board or only
  some consoles); "Shared" when two or more actors hold resources.
- **Activity** shows the new event texts.

### Audit

Logs record the user per write as today. Control events carry the
resources in their text.

## Testing

- **Target layer** (`internal/target`), denial paths first:
  - two users on two consoles;
  - whole-board acquire refused while a console is held;
  - manage takes one console and the others stay;
  - a console-level manage grant cannot take `board`;
  - an agent never takes from anyone;
  - atomic failure leaves nothing changed;
  - releasing one console of a whole-board hold;
  - idle release frees all of an actor's resources at once;
  - a session's context ends when its console is taken;
  - power refused while another user holds a console;
  - SetAccess removes only the resources no longer allowed.
- **API and WebSocket:**
  - acquire and release bodies;
  - the scope of `take` and `release`;
  - per-console control in `hello` and events.
- **MCP:**
  - `acquire_control` with and without consoles;
  - the error texts;
  - an agent holding the shell while a person types on uart, end to end
    with fakedev.
- **SSH:**
  - an attach takes only its console;
  - the `w` menu key.
- **Web:**
  - static checks as before;
  - a headless run with two panes held by two users.

## Left to the plan

- Exact Go signatures, and whether resources are stored as a map or an
  indexed slice.
- How the page lays out the pane-header pill and the split take button.
- Doc wording in `docs/design.md`, `docs/mcp-tools.md` and both READMEs.
