# Users, per-console control and a mesh of hubs

Status: approved design, 2026-12-04. Phase 1 is designed in detail; phases 2
and 3 fix only the boundaries phase 1 must respect. Breaking changes are
allowed: old configs are not migrated.

## Why

- **One entry point for agents.** Boards hang off colleagues' PCs, one hub
  per PC. An agent should not need one MCP server per colleague: hubs link to
  each other and an agent connected to any hub can use the whole team's
  boards.
- **People and agents with their own identities.** Today the identity is the
  token name and every agent shares the one `agent` token, so the hub cannot
  tell agent A from agent B. Each person and each agent becomes a user with
  its own permissions on each board.
- **Smaller conflicts.** Control covers a whole board today. An agent should
  be able to hold the shell while a person holds the serial console.
- **Running headless.** benchhub should run as a service on a Linux server
  (systemd) and be administered from another machine's browser.

## Decisions

| Question | Decision |
|---|---|
| Do colleagues keep using their own hub? | Yes. Every hub is complete and works alone, and can also join the mesh. |
| Who decides who may use a board? | **The board's owner**: each hub stores who may do what with its own boards. |
| Who may take control from whom? | **By level**: `manage` on a board takes control from anyone; `operate` (person or agent) waits for release. |
| Operations that affect the whole board | Power, flashing, reset, halt, connect and disconnect need **the whole board**. |
| Topology | **A real mesh**: boards propagate over several hops. |
| Order | Users → per-console control → mesh, each designed and merged on its own. |
| Default access of a board without an `access` block | `view` for every signed-in user. |
| Bluetooth (belongs to the PC, not to a board) | A per-user `ble` switch, off by default; hub admins always may. |
| Where grants are edited in the UI | Both: on the device ("who may use this board") and on the user ("which boards this user may use"). Same data. |

## Approaches considered for the mesh

- **A. A central hub dials every node.** Reuses `internal/client`, but needs
  open ports on colleagues' PCs and stable addresses, and the centre decides
  whom it reaches.
- **B. Nodes dial a central hub.** No open ports on colleagues' PCs, and
  owners decide to join. Still one special hub.
- **C. Hubs link to each other, no centre (chosen).** The owner wanted a
  real mesh: every hub eventually sees every board. Costs loop prevention
  and identity across hops, which phase 3 designs.

## Phase 1: users and permissions

### Users replace tokens

```yaml
users:
  - name: alice          # unique across the team: phase 3 identifies people by name
    kind: human          # human | agent
    admin: true          # hub admin: settings, devices, users; manage on every board
    password_hash: ...   # people only, for the browser login (bcrypt)
    token: ...           # personal token for MCP, CLI and SSH; agents have only this
    ssh_keys: [...]      # replaces the global ssh_authorized_keys
    ble: false           # may use this PC's Bluetooth
```

- The browser on the bench machine stays the administrator without a login
  (`auth.IsLocal` keeps all three checks). It is the owner.
- A config that still has `tokens:` fails to load with a message saying what
  to write instead.
- The `viewer` role goes away; `view` becomes a level on a board.
- The name `local` is reserved for the bench machine's browser. Agents cannot
  be admins and cannot be granted `manage`.

### Access per board

```yaml
targets:
  - name: imx-board
    access:
      default: view          # every signed-in user: none | view | operate | manage
      grants:
        - {user: agent-x, level: operate, consoles: [shell]}  # no consoles = whole board
        - {user: bob, level: manage}
```

- `view`: read output, status and logs.
- `operate`: acquire control when it is free and write to the granted
  consoles. A grant limited to some consoles does not allow whole-board
  operations.
- `manage`: everything `operate` allows, plus taking control from anyone.
- Hub admins and the bench machine's browser have `manage` on every board.
  Adding, editing and removing devices and changing settings stays admin-only.
- A missing `access` block means `default: view` with no grants, for old
  boards and for boards added in the UI.
- Grants may name users this hub does not know, for users of other hubs in
  phase 3.
- With `none`, the board is hidden from the user entirely.

### Where the checks live

- The policy lives in `internal/target`: a `Target` holds its `Access`, and
  `Acquire`, `Session` and the write operations check it. Denials are then
  tested at the target layer, and `api` and `mcpserver` keep only translating.
- `target.Actor` becomes `{Kind, Name}`. `auth.Principal` keeps `Admin`.
- `Acquire` decides by level, no longer by human or agent.
- Idle release covers agents too: 10 minutes for agents by default, and
  people keep `idle_release`.

### Signing in

- The browser sends `POST /api/v1/login {name, password}` and gets back a
  session token. Sessions are kept in memory for 7 days, extended on
  activity, and lost on restart. The page stores the token in localStorage
  and sends it as a Bearer token, like today's token mode.
- Share links and watch-only links go away.
- Admin users have Settings from any machine, so a headless server no longer
  needs an SSH tunnel.
- On a LAN this is plain HTTP, so passwords travel in clear text. Phase 1
  adds no TLS; the docs say so and point to an SSH tunnel or a reverse proxy.
- **SSH:**
  - The login name is `user+device`, for example
    `ssh -p 7322 alice+imx-board@host`, and the password is the user's
    password or token. GDB's direct-tcpip forwarding parses the same form.
  - A bare device name still works when the password is a token, because the
    token identifies the user.
  - Public keys are matched to the user who owns them.
- **CLI:** `BENCHHUB_TOKEN` is the user's personal token.

### Bootstrapping

- `benchhub user add|list|passwd|token|rm` edits the config file. It creates
  the first admin on a server that has no browser.
- It refuses to run while a hub is serving that config (the listen address
  answers). Otherwise the running hub would overwrite the change on its next
  save. The message says to stop the service or use Settings.

### Web UI

- Settings gets a Users page: add and remove users, set kind and admin, reset
  passwords, show and rotate tokens.
- Grants can be edited from both sides: an Access section in the device
  dialog, and a "boards" table per user. A per-user admin endpoint
  (`GET/PUT /api/v1/admin/users/{name}/grants`) rewrites the grants on each
  target's access.
- "Connect AI & people" picks or creates an agent user, lets you tick the
  boards it may use, then shows that user's `claude mcp add …` command.

### MCP, audit and docs

- MCP tool arguments do not change. Holders show as user names.
  `list_targets` adds the caller's level on each board.
- Audit logs record the user's name and kind.
- `docs/linux-service.md` covers:
  - the systemd user unit;
  - lingering;
  - the `dialout` group;
  - bootstrapping with `benchhub user add`;
  - signing in from another machine.
- README and README.zh-CN get a short section on it.

## Phase 2: control per console (boundaries only)

Designed in [2026-12-05-console-control-design.md](2026-12-05-console-control-design.md); what follows are the boundaries it started from.

- The resources you acquire are consoles. The whole board means every
  console, plus exclusive use of whole-board operations.
- These need the whole board:
  - probe writes: flash, erase, reset, halt, go, writing memory and
    registers, monitor;
  - power;
  - `serial_flash`;
  - connect and disconnect;
  - GDB attach.
- Reading needs no control. An RTT console is an ordinary console.
- MCP: `acquire_control(target, consoles?)` and
  `release_control(target, consoles?)`, where leaving out `consoles` means
  the whole board. `list_targets` shows each console's holder.
- Web and SSH show and take control per console. An SSH attach takes only its
  console.
- The single holder becomes one holder per console, and `Session` asks for
  resources. Phase 1 grants already name consoles.

## Phase 3: mesh (direction only; designed separately before building)

Designed in [2026-12-05-hub-mesh-design.md](2026-12-05-hub-mesh-design.md); what follows is the direction it started from.

- **Links.** An owner links two hubs with the other's address and a shared
  secret. Either side may dial. The link is then symmetric: one WebSocket
  with multiplexed streams.
- **Routing.**
  - Boards are addressed `hub/board`.
  - Each hub announces its own boards and the boards it has learned, with the
    path of hubs they came through. The path vector prevents loops, as BGP's
    AS path does. The shortest path wins.
- **Who decides.** Requests are forwarded hop by hop, and the hub the
  hardware is plugged into arbitrates and authorises with the phase 1 and 2
  rules.
- **Identity.**
  - Each hop forwards "this is user X". A hub trusts only its direct
    neighbours.
  - The owner may limit per link which users a neighbour may speak for
    (default: all).
- **Open questions:**
  - whether hop-by-hop trust is enough, or users need signed credentials;
  - what happens when two hubs have the same name;
  - backpressure for console streams on slow links;
  - what happens to remote control when a link drops.
