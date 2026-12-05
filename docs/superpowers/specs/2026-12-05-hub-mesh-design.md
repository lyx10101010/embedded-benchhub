# A mesh of hubs

Status: approved for building, 2026-12-05. Phase 3 of
[users, per-console control and a mesh of hubs](2026-12-04-users-console-control-mesh-design.md),
whose "Phase 3: mesh" section fixed the direction. It builds on phase 2
([control per console](2026-12-05-console-control-design.md)). The owner was
away and delegated the open decisions; each has a one-line reason here, and
"Decisions to confirm with the owner" at the end lists the ones to show them
first. Breaking changes are allowed.

File and line references are to the `console-control` branch at `72b8f86`.

## Why

- Boards hang off colleagues' PCs, one hub per PC. Today an agent needs one
  MCP server per colleague, and a person needs one browser tab per bench.
- An agent connected to **any one hub** should be able to use every board in
  the team that the board's owner lets it use. A person in the browser of
  one hub should see and use the boards of other hubs the same way.
- Each hub must keep working alone: the mesh is something a hub joins, not
  something it depends on.

## Goals

- An owner links their hub to a colleague's with the other hub's address and
  a shared secret. Either side may dial. Links form a mesh with no centre;
  a board is reachable over any number of hops.
- Boards of other hubs are addressed `hub/board` everywhere: REST, the
  WebSocket, MCP tool arguments, the Go client and the CLI, and the page.
  This hub's own boards keep their bare names.
- The hub a board is plugged into stays the only arbiter: it decides who may
  see and do what (phase 1 levels, phase 2 per console), holds control, and
  writes the session log. Other hubs only carry requests.
- What agents and people use most works across the mesh in phase 3: listing
  and status, reading and live console streams, writes, exec, expect and
  expect_send, control per console, connect and disconnect, the probe,
  power, flashing over serial, file transfer to a bootloader, the timeline
  and the session log.
- Losing a link never leaves a board blocked for long, and never takes a
  board from a remote holder because of a short network blip.

## Non-goals

- **No signed user credentials** (see the decision below). Identity is
  forwarded hop by hop.
- **Not forwarded in phase 3:**
  - Bluetooth LE (the adapter belongs to its PC, and its permission is a
    per-hub switch);
  - a person's own debugger (GDB attach, `internal/app/debug.go` and the SSH
    `direct-tcpip` channel);
  - SSH console logins to another hub's board (`ssh alice+lab-b/imx@...`);
  - administration of another hub: devices, users, grants, settings,
    updates, serial port and relay listings.

  People who need these on another hub's board sign in to that hub directly,
  as today.
- No central directory, no discovery: a hub learns of others only through
  links an owner made.
- No transit policy: every hub in the mesh relays requests for others. (A
  "do not relay" switch is easy to add later.)
- No mesh-wide user directory. User names are unique across the team by
  convention (parent spec); hubs do not synchronise users.

## Anti-goals

- **Linking two hubs must not silently expose every board of either hub to
  the whole team.** A board's `default` level is for its own hub's users.
- **A neighbour must never get administrator rights on a hub**, and no
  mesh request ever reaches the admin API, login, tickets or updates.
- **A user must never land on the wrong board** because two hubs share a
  name or because a remote board and a local board share a name.
- **The mesh must never weaken `auth.IsLocal`**: a request carried by the
  mesh is never the bench PC's browser.
- **A slow link must never stall a console, another user's stream, or the
  hub's memory.**

## Decisions on the open questions

| Question | Decision | Reason |
|---|---|---|
| Hop-by-hop trust or signed credentials? | **Hop-by-hop**, with per-link user limits, administrator rights never crossing a link, and remote users at their own `access.mesh` level. | Signed credentials need a key per user registered at every owning hub, a PKI the "address and a secret" model was meant to avoid; the per-link limit bounds what a bad neighbour can claim. |
| Two hubs with the same name? | Every hub has a random **hub ID** next to its name. A link to a hub with this hub's own name is refused. When two IDs claim one name anywhere in the mesh, **that name becomes unreachable** everywhere it is seen, with code `mesh_conflict`, until one is renamed. | Picking one silently could send a user's keystrokes to the wrong board. |
| Backpressure for console streams on slow links? | **No buffering anywhere but the owning hub's ring.** Each mesh stream has its own flow-control window (yamux, 256 KiB); a slow reader pushes back to the owner's per-reader ring cursor, and a reader that falls a ring behind is told how much it `lost`, as locally. | The ring with independent cursors (design.md, "Reading") already is the backpressure mechanism; any other buffer would grow or drop silently. |
| Remote control when a link drops? | Calls in flight end (`mesh_unreachable` at the caller's hub; the owner's request context is cancelled). **Control stays** with the remote holder for `mesh.holder_grace` (2 minutes) after the owning hub can no longer reach the holder's hub, then is released with a timeline entry; idle release still applies. | A Wi-Fi blip should not cost an agent the board in the middle of a task, and a hub that is gone should not block a board for the full 10-minute idle time. |

## Approaches considered

How a board of another hub plugs into code that today only knows
`*target.Target`:

- **A. A remote target that implements the board's operations by RPC.**
  Extract an interface from `*target.Target` (about 45 methods: `Acquire`,
  `Exec`, `ProbeFlash`, ...), make `target.Registry` hold it, and add a
  `mesh.RemoteTarget` that sends one typed message per operation over the
  link.
  - For: typed; the caller's hub could rewrite names and errors at will.
  - Against: the transports reach past the operations into the console's
    ring (`api.mustConsoleEnd`, `internal/api/api.go:687`;
    `c.Ring().Bounds()` in `console_write`, `internal/mcpserver/mcpserver.go:519`;
    the whole WebSocket loop, `internal/api/ws.go:56`), so the interface
    grows a ring proxy too. It is a third protocol next to REST and MCP that
    every new operation must be added to, and it puts a stand-in for remote
    boards into `target`, which today models real hardware only.
- **B. The REST and WebSocket API is the wire protocol (chosen).** A
  request for `lab-b/imx` is passed, as an HTTP request, hop by hop to
  `lab-b`, which serves it with its ordinary handlers for the forwarded
  user. MCP tool calls for a remote board are passed on as MCP calls to the
  owning hub's MCP handler.
  - For: `target` does not change apart from two small additions; the owning
    hub runs exactly the code path a local caller runs, so every access and
    control rule (and every denial test) applies unchanged; every REST
    route, the WebSocket and every MCP tool, including future ones, is
    forwarded without per-operation code; the page and the Go client
    already escape target names (`internal/webui/static/app.js:147`,
    `internal/client/client.go:205`), and Go's `ServeMux` hands
    `lab-b%2Fimx` to `{target}` as `lab-b/imx` (checked with go1.25).
  - Against: replies are the owner's, so names inside them must be
    qualified by the owner (below); the REST API becomes a contract between
    hub versions; listing needs a fan-out to every hub; an extra HTTP
    framing per call.
- **C. Mirror remote boards into the local registry.** Build a local
  `*target.Target` whose consoles are `stream.Port`s fed over the link, and
  proxies for the probe and power.
  - For: every local feature "just works".
  - Against: two arbiters for one board (the mirror would grant control
    locally), contradicting "the hub the hardware is plugged into
    arbitrates"; duplicate rings; probe, power and flashing still need RPC.
    Rejected.

Within B, MCP calls could also be translated to REST by the caller's hub
(each MCP tool reimplemented over `internal/client`). Forwarding the MCP
call itself needs one interception point instead of 40 tool bodies, and
keeps the owner's tool texts, error codes and agent tool switches.

## Design

### Names and addresses

- **Hub name:** `^[a-z0-9][a-z0-9-]{0,31}$`. It cannot contain `/`, `@` or
  `.`, so it never looks like a user name (`internal/config/users.go:80`)
  or a board path.
- **Hub ID:** 16 random bytes in hex, generated on the first start with a
  `mesh` section and written to the config. It is not a secret and never
  edited; a reinstall gets a new one.
- **Board address:** `hub/board`. Board names already exclude `/`
  (`internal/config/config.go:543`). A hub accepts its own name as a prefix
  (`lab-a/imx` on `lab-a` is `imx`), so a name copied from any hub's list
  works on any hub.
- **Bare names are local only.** A target argument without `/` never leaves
  the hub, and the "only one board, name optional" rule
  (`internal/target/target.go:369`) counts local boards only. Every remote
  board is listed with its hub prefix, so a remote `imx` and a local `imx`
  cannot be confused.

### Configuration

```yaml
mesh:
  name: lab-a                 # required for any link; no links without it
  id: 3f9c0e...               # generated, never edited
  holder_grace: 2m            # remote control kept after the holder's hub becomes unreachable
  links:
    - hub: lab-b              # the name the other hub must present
      address: 192.0.2.20:7300  # optional: without it this side only accepts
      secret: q0S...          # 32 random bytes, base64url (43 chars); generated, never typed
      users: [alice, claude]  # users lab-b may speak for here; omitted means all
      off: false              # keeps the link configured but down
```

- `config.Mesh` and `config.Link` join `config.Config`
  (`internal/config/config.go:41`). Validation: name pattern, unique `hub`
  per link, a link may not name this hub, the secret decodes to at least 32
  bytes (a typed password is refused, because the handshake proof could be
  brute-forced offline from a recorded handshake if the secret were weak),
  `address` is `host:port`, at most 32 links.
- `targets[].access` gains `mesh`: the level of users who arrive over the
  mesh and have no grant on this board. It defaults to `none`.
  ```yaml
  access:
    default: view     # this hub's own signed-in users
    mesh: view        # users of other hubs; default none
    grants:
      - {user: bob, level: operate}   # bob, wherever he signs in
  ```
  `target.Access` (`internal/target/access.go:71`) gets `Mesh Level`.
- The secret, like every secret in `benchhub.yaml`, is never sent to the
  page (only `secret_set: true`), never logged and never in an error.

### Packages

```
                   browser / agent / CLI
                           │ HTTP (as today)
 ┌─────────────────────────▼───────────────────────────┐
 │ hub lab-a   internal/api ── internal/mcpserver      │
 │               │  Remote (interface, defined in api) │
 │               ▼                                     │
 │            internal/mesh: Node                      │
 │              links ── route table ── transport      │
 └──────────────│──────────────────────────────────────┘
                │ one WebSocket per link: TLS 1.3 + PSK proof, yamux streams,
                │ each stream one HTTP/1.1 exchange (or a WebSocket)
 ┌──────────────▼──────────────────────────────────────┐
 │ hub lab-b   internal/mesh: Node (inbound)           │
 │               │ claim checked, principal in context │
 │               ▼                                     │
 │            api.Server.MeshHandler() → target        │
 └─────────────────────────────────────────────────────┘
```

| Package | Change |
|---|---|
| `internal/mesh` (new) | Links (dial, accept, handshake, yamux session, keepalive), the path-vector route table, the outbound transport and the inbound dispatcher with transit. Knows HTTP only as bytes on streams plus a few headers; imports `auth` (to build a `Principal`) and `config`; not `target`, `api` or `mcpserver`. |
| `internal/api` | `Remote` interface; forwarding of `/api/v1/targets/{hub/board}/…` and `/ws/targets/{hub/board}/…` with `httputil.ReverseProxy`; the list fan-out; `MeshHandler()`, an allow-listed mux for requests arriving over the mesh; `/api/v1/mesh/hubs`; admin endpoints for the mesh. |
| `internal/mcpserver` | A receiving middleware that passes `tools/call` for `hub/board` on to the owning hub; `list_targets` merges remote boards; an option to take the caller from the request context (mesh only); a hub prefix for names in texts when serving the mesh. |
| `internal/auth` | `Principal` for remote users (`Remote`), and `Current` keeps them. |
| `internal/target` | `Actor.Origin`; `Level` uses `Access.Mesh` for remote actors; `ReleaseWhere`. Nothing about links or HTTP. |
| `internal/config` | `Mesh`, `Link`, `Access.Mesh`. |
| `internal/app` | Builds the `mesh.Node`, wires it into `api.Server` and `mcpserver.Options`, runs it from `Start`, adds the holder-grace loop and the mesh admin operations. |
| `cmd/benchhub` | `benchhub mesh name`, `benchhub link add|list|rm|secret`. |
| `internal/webui/static` | Boards grouped by hub, remote board pages, Settings → Mesh. |

New dependency: `github.com/hashicorp/yamux` (stream multiplexing with
per-stream flow control and keepalive). Everything else is the standard
library and `github.com/coder/websocket`, which the project already uses.

### The link

**Transport stack**, from the bottom:

1. TCP to the other hub's HTTP port: no new port to open or configure.
2. `GET /mesh/v1/link` upgraded to a WebSocket (`coder/websocket`), binary
   messages, wrapped as a `net.Conn` with `websocket.NetConn`. Passes HTTP
   proxies and needs nothing beyond what the hub already serves.
3. **TLS 1.3 inside the WebSocket**, with a throwaway self-signed Ed25519
   certificate generated at start, and no certificate checks. Peers are
   authenticated by the PSK proof in step 4, which is bound to this TLS
   session; TLS gives confidentiality, integrity, replay protection and
   forward secrecy with only `crypto/tls`.
4. **Mutual proof of the shared secret, bound to the TLS session.** Each
   side computes `ekm = ExportKeyingMaterial("benchhub mesh v1", nil, 32)`
   and sends
   `HMAC-SHA256(secret, role ‖ dialer name ‖ dialer ID ‖ acceptor name ‖ acceptor ID ‖ ekm)`
   with `role` "dialer" or "acceptor". Each checks the other's with
   `hmac.Equal`. A man in the middle has a different TLS session (a
   different `ekm`) on each side and cannot compute either proof without the
   secret; the role and both names stop a proof being reflected or reused
   on another link.
5. `yamux` session over the TLS connection: symmetric, either side opens
   streams. Keepalive every 15 s, the link is dead after 30 s of silence.
6. Streams: stream 1 (opened by the dialer) is the **control stream**:
   newline-delimited JSON (hello, routes, withdrawals). Every other stream
   carries **one HTTP/1.1 exchange**, which may upgrade to a WebSocket for a
   console stream.

**Handshake order.**
- The dialer sends `Benchhub-Mesh-Hub: <its name>` with the upgrade
  request. The acceptor looks for a link with that `hub`; if there is none,
  or it is `off`, it answers exactly as for a bad proof (close after the
  throttle delay), so a scan learns nothing.
- After the proofs, both send `hello` on the control stream:
  `{"type":"hello","hub":"lab-a","id":"…","proto":1,"version":"v0.5.0"}`.
  A different `proto` closes the link with a reason both sides show;
  different `version`s only show a notice.
- Failed handshakes count per remote address with the login throttle
  (`internal/auth/throttle.go`), and are written to the mesh activity log
  with the address and the claimed name, never the proof.

**Either side may dial.** A side with `address` dials, retrying with
backoff from 1 s doubling to 60 s with ±20% jitter. When both dial and two
links come up, the one dialed by the hub with the lower ID is kept and the
other closed with reason `duplicate`.

**Go shape** (names indicative):

```go
package mesh

// Node is this hub's place in the mesh: its links, its routes, and the
// transport that carries requests to other hubs.
type Node struct { /* config, links by hub, table, inbound handler, log */ }

func New(cfg Config, inbound http.Handler, log *slog.Logger) (*Node, error)
func (n *Node) Run(ctx context.Context)            // dial loops, route timers
func (n *Node) Accept(w http.ResponseWriter, r *http.Request) // GET /mesh/v1/link
func (n *Node) SetConfig(cfg Config)                // links added, changed, removed
func (n *Node) Self() string
func (n *Node) Hubs() []Hub                         // reachable hubs and conflicts
func (n *Node) Reachable(hub string) bool
func (n *Node) Transport(p auth.Principal, hub string) (http.RoundTripper, error)
func (n *Node) Links() []LinkStatus                 // for Settings → Mesh

// Hub is a hub this one can reach.
type Hub struct {
	Name    string   `json:"name"`
	ID      string   `json:"id"`
	Path    []string `json:"path"`    // hubs a request passes, ending with Name
	Groups  []string `json:"groups"`  // MCP tool groups it offers agents
	Version string   `json:"version"`
	Conflict bool    `json:"conflict,omitempty"` // two IDs claim Name
}
```

`link.go` (session, dial, accept), `handshake.go`, `routes.go` (pure
table, no I/O), `forward.go` (outbound transport, inbound dispatcher,
transit), `claim.go` (identity headers), `activity.go` (the `_mesh` log).

### Routing

Hubs announce **hubs, not boards**. A route says "hub X is reachable
through me, by this path". Which boards of X a user may see is answered by
X itself, per user (see Listing). Announcing board names would show every
board's name to the whole mesh, including boards whose owner gave remote
users `none`, against phase 1's "its existence is not revealed". (This
narrows the parent spec's "announces its own boards"; see `questions.md`.)

- **Route:** `{hub, id, path, groups, version, epoch}`. `path` lists the
  hubs from the announcer to the origin (BGP's AS path); the announcer puts
  itself first. `groups` is the origin's MCP tool groups for agents
  (`internal/app/mcptools.go:51`). `epoch` is the origin's start time, so a
  restart is visible.
- **Origin:** each hub announces itself with `path: [self]`.
- **Accepting:** a route is dropped when its path contains this hub's name
  or ID (the loop check), when the path is longer than 16, or when the
  neighbour has sent more than 256 routes.
- **Table:** per neighbour, the last routes it sent (`Adj-RIB-In`). The
  best route per hub name is the shortest path; ties go to the neighbour
  whose name sorts first, so every hub decides alike.
- **Announcing:** a hub sends its best route for each hub to every
  neighbour except the one it came from, with itself prepended. Changes are
  batched every 200 ms; a full table is sent when a link comes up and every
  5 minutes.
- **Withdrawal:** `{"type":"withdraw","hubs":[...]}` when a hub has no
  route left for them, and implicitly for everything learned from a link
  that went down. With a path vector there is no counting to infinity; a
  withdrawn hub is unreachable at once and reachable again as soon as an
  alternative arrives.
- **Forwarding is hop by hop:** each hub picks its own next hop for the
  destination; the path is not source-routed. During convergence a request
  could loop; the `Benchhub-Mesh-Via` header (below) catches that.

### Same-name hubs

- A link whose peer presents this hub's name is refused at the handshake.
- The table keys routes by name but keeps the ID. When routes for one name
  carry different IDs (from one neighbour or several), the name is marked
  **in conflict**: requests for it fail with `mesh_conflict` (409), naming
  both IDs and the neighbours they came from; Settings → Mesh and the
  activity log show it. A route for this hub's own name with another ID is
  shown the same way; the hub keeps serving its own boards.
- The conflict ends when one of the routes is withdrawn (a rename, a link
  removed). Conflicting routes are still passed on, so every hub sees the
  conflict rather than only those next to it.

### Requests across the mesh

Three roles: the **edge** (the hub the user is signed in to), **transit**
hubs, and the **owner** (the hub with the hardware).

**Headers between hubs.** Set by the edge, checked at every hop, and
removed from every request that arrives on the ordinary HTTP port (so a
browser or agent cannot send them through):

| Header | Meaning |
|---|---|
| `Benchhub-Mesh-To` | destination hub name |
| `Benchhub-Mesh-User` | the user's name |
| `Benchhub-Mesh-Kind` | `human` or `agent` |
| `Benchhub-Mesh-Origin` | the edge hub's name |
| `Benchhub-Mesh-Via` | hubs passed so far, comma-separated |

**Edge.**
- `api.Server` gets a field `Remote Remote`, nil when the hub has no mesh:
  ```go
  // Remote reaches the boards of other hubs. internal/mesh implements it.
  type Remote interface {
  	Self() string
  	Hubs() []mesh.Hub   // or an api-local mirror type, to keep api free of mesh
  	Transport(p auth.Principal, hub string) (http.RoundTripper, error)
  }
  ```
  (`api` must not import `mesh`; the plan picks whether `Hub` lives in
  `api` or in a tiny shared package.)
- Inside the auth middleware (`internal/api/api.go:93`), a wrapper looks at
  `/api/v1/targets/{target}/…`: when `{target}` has a hub prefix other than
  `Self()`, the request is forwarded instead of routed to the local mux.
  The path is rewritten to the bare board name, the mesh headers are set,
  and `httputil.ReverseProxy` sends it with `Remote.Transport(p, hub)`.
  `/api/v1/admin/…` is never forwarded: an admin path with a hub prefix
  finds no device and answers `404`.
- The WebSocket (`internal/api/ws.go:56`) redeems its ticket as today, then
  forwards the same way; `ReverseProxy` carries the upgrade. The edge keeps
  watching `s.Auth.Changed()` as the local loop does
  (`internal/api/ws.go:187`) and closes the proxied stream when its user is
  removed or loses the right to use the mesh.
- The edge's own safeguards still apply to its users: the
  `agentMayUse` check (`internal/api/api.go:311`) runs before forwarding
  for flash, erase and serial flash routes, so an owner who keeps their
  agents from flashing keeps them from flashing anywhere.
- **Edge identity:** the user's name and kind. The bench PC's browser
  (`auth.LocalName`, `internal/auth/auth.go:38`) is forwarded as
  `local@<edge>`, which no configured user can be called (`@` is outside
  the user-name pattern), so another hub never mistakes it for its own
  bench browser. `benchhub` (`SystemName`) is never forwarded. The admin
  flag is never forwarded.

**Transit.**
- Each link has an inbound `http.Server` whose listener yields the link's
  streams. `ConnContext` records which link a stream came from. A stream's
  `RemoteAddr` is a `mesh.Addr` with network `mesh`, so `auth.IsLocal`
  (`internal/auth/auth.go:251`) fails on it even if some code path asked.
- The dispatcher checks the claim (below), then: `Via` must not contain
  this hub (else `508`, code `mesh_loop`) and must be shorter than 16; if
  `To` is another hub, it appends itself to `Via` and proxies the stream to
  its next hop, unchanged otherwise. No transit hub looks at paths or
  bodies.

**Owner.**
- When `To` is this hub, the dispatcher builds the principal
  (`auth.Remote`, below), puts it in the context with `auth.WithPrincipal`
  (`internal/auth/auth.go:287`), and calls `api.Server.MeshHandler()`.
- `MeshHandler` is a separate mux with an allow list: the target routes of
  `internal/api/api.go:69–88` (status, control, connect, disconnect,
  events, log, console operations, probe, power, uploads, send, serial
  flash), the console WebSocket, `GET /api/v1/targets`, and `/mcp`. It
  never runs `auth.Middleware`, ticket redemption or `FromRequest`; login,
  tickets, admin, settings, update, ports, relays and Bluetooth are not on
  it.
- Handlers are the same functions the public mux uses, so every access and
  control check happens in `target` exactly as for a local user.
- Replies name boards as `lab-b/imx`: `MeshHandler` sets the hub prefix on
  every `Status` it returns, and the mesh MCP server does the same in its
  texts (`mcpserver.Options.Hub`). An agent that copies a name from a reply
  then reaches the same board again, never a local namesake.

### Identity and per-link limits

- **Claims.** A request over a link says who it is for (`User`, `Kind`,
  `Origin`). A hub believes it only from a direct neighbour, and only for
  users that link's `users` list allows (all when omitted). Otherwise:
  `403 forbidden`, "lab-c does not let lab-b speak for alice here", and an
  activity log entry. Transit hubs check too, so each owner's limit holds
  on the whole path behind it.
- **`auth.Remote(name, kind, origin)`** builds the principal:
  - refuses `local`, `benchhub` and names that are neither a valid user
    name nor `local@<hub>`;
  - if this hub has a user of that name, takes the **kind from its own
    user list**, not from the claim, so a neighbour cannot pass an agent off
    as a person and give it `manage`;
  - never sets `Admin` or `BLE`;
  - sets `Actor.Origin = origin`.
- `auth.Principal` (`internal/auth/auth.go:61`) carries it through
  `target.Actor`, which gets `Origin string` (`json:"origin,omitempty"`).
  `Actor.Same` (`internal/target/target.go:37`) does not compare it: names
  are unique across the team, so alice is one holder wherever she signs in.
  `String()` shows `human:alice@lab-a` when `Origin` is set.
- **`Auth.Current`** (`internal/auth/auth.go:119`), which open streams call
  on every message (`internal/api/ws.go:65`, `:187`, `:243`), keeps a
  remote principal (re-applying `Remote` against the current users)
  instead of answering "user removed". A change to a link's `users` closes
  that link's open streams; they reconnect under the new limit.

### Access at the owning hub

- `target.Level` (`internal/target/access.go:136`): for an actor with
  `Origin` set, a user without a grant gets `Access.Mesh` instead of
  `Access.Default`. Grants by name apply to remote users as to local ones.
  Agents are still capped at `operate`.
- Everything else is unchanged: phase 2's per-console acquire, take-over by
  `manage`, on-the-fly acquire for people, whole-board operations,
  `forbidden`, and hidden boards reading as `not_found`.
- The agent tool switches of the owner apply: forwarded REST hits the
  owner's `agentMayUse`; forwarded MCP calls hit the owner's MCP server,
  built from the owner's groups. So a board's owner who keeps flashing off
  for agents keeps it off for every hub's agents.

### What each operation does across the mesh

| Operation | Phase 3 | How |
|---|---|---|
| list, status | yes | fan-out (Listing), `GET …/targets/{t}` forwarded |
| console read, expect | yes | REST forwarded; `wait_ms` and `timeout_ms` (≤ 120 s) travel with the request; cancelling at the edge resets the stream and cancels the owner's request context |
| live console stream | yes | WebSocket forwarded; control messages (`take`, `release` with `scope`) arrive at the owner's `wsReader` |
| write, exec, expect_send, break, lines, baud | yes | REST forwarded; the owner arbitrates and runs `expect_send` inside itself, so short autoboot windows still work across hops |
| acquire, release per console | yes | REST and WebSocket forwarded; the holder is `alice@lab-a` in the owner's timeline |
| connect, disconnect | yes | forwarded; `take_over` as locally |
| probe (status, halt, go, reset, memory, registers, monitor, log) | yes | forwarded |
| probe flash, erase | yes | the upload (`POST …/probe/files`, at most `uploads.MaxSize`, 64 MiB) is forwarded and stored at the owner, so the returned `file_id` is the owner's; MCP's inline `content_base64` travels in the forwarded call |
| power | yes | forwarded; `power_cycle` with `expect`/`send` runs at the owner |
| serial_flash, console_send_file | yes | as probe flash |
| events, session log, get_log | yes | forwarded; the owner's log is the record |
| GDB attach | no | sign in to the owner's SSH server |
| SSH console login | no | sign in to the owner's SSH server |
| Bluetooth LE | no | the adapter belongs to its PC |
| admin, settings, users, ports, relays, update | no | each owner administers their own hub |

### Listing remote boards

- `GET /api/v1/targets` on the edge returns this hub's boards as today,
  then, for each reachable hub, its boards for this user: the edge sends
  `GET /api/v1/targets` with `To: <hub>` to every reachable hub
  concurrently, with a 3 s timeout. The owner has already prefixed the
  names (see Owner above); the edge adds `hub` and `path`.
- The page polls the list every 3 s (`internal/webui/static/app.js:592`),
  so the edge caches each hub's answer per user for 2 s and coalesces
  concurrent requests (`singleflight`).
- The reply stays an array; each entry is an `api.Board`:
  ```go
  // Board is a board as listed: a target's status, and for a board of
  // another hub, which hub and how it is reached.
  type Board struct {
  	target.Status
  	Hub  string   `json:"hub,omitempty"`  // empty for this hub's own boards
  	Path []string `json:"path,omitempty"`
  }
  ```
- Hubs that did not answer, or are in conflict, are not boards: they are in
  `GET /api/v1/mesh/hubs` (every signed-in user: name, path, state,
  conflict; no IDs for non-admins), which the page and `list_targets`
  show next to the list.

### Live console streams and backpressure

- A browser on `lab-a` watching `lab-c/imx` through `lab-b` has one
  WebSocket to `lab-a`, which `lab-a` proxies over one yamux stream to
  `lab-b`, which proxies over one yamux stream to `lab-c`, where the
  ordinary loop (`internal/api/ws.go:56`) reads the ring.
- Every hop copies with a fixed 32 KiB buffer; yamux gives each stream a
  256 KiB window. When the browser reads slowly, each hop's write blocks,
  the windows fill back to `lab-c`, and `lab-c`'s loop stops reading the
  ring at that reader's cursor. Nothing else waits: the console keeps
  running, other readers keep their own cursors, other streams on the same
  links keep their own windows.
- If the stall lasts past the owner's 10 s write timeout
  (`internal/api/ws.go:161`), the stream closes and the page reconnects with
  64 KiB of history, as for a local stall. If the reader falls more than a
  ring behind, it gets `lost`, as locally.
- Limits per link: at most 256 open streams (yamux backlog; more fail with
  `mesh_busy`), and the WebSocket's read limit stays 64 KiB per message.
- What phase 3 does not do: fairness between users on one slow link beyond
  what TCP and yamux give, or compression.

### MCP

- **Addressing.** Every tool's `target` argument is documented as "board
  name, or hub/board for a board of another hub". Bare names are local.
- **Forwarding.** A receiving middleware is added after `keepWaiting`
  (`internal/mcpserver/mcpserver.go:230`, `progress.go:21`), so the edge
  keeps sending progress to the agent while it waits. For `tools/call` whose
  raw arguments (`mcp.CallToolParamsRaw.Arguments`) have a `target` with
  another hub's prefix, it:
  1. refuses tools of the `ble` group (`bad_request`: "Bluetooth is that of
     the hub you are connected to");
  2. refuses tools of a group that is off on the edge, or not in the
     destination's announced `groups` (`tool_off`, naming the hub);
  3. rewrites `target` to the bare board name, and POSTs one JSON-RPC
     `tools/call` to `/mcp` with `To: <hub>` through `Remote.Transport`.
     The owner's mesh MCP handler is stateless (each request is a temporary
     session in go-sdk 1.8, so no `initialize` round trip) and answers with
     `JSONResponse`;
  4. returns the owner's `CallToolResult` as it came: texts, `[code]` error
     prefixes and partial output are the owner's.
  Unreachable hubs give `[mesh_unreachable]`.
- **Owner side.** `mcpserver.Options` gains `Hub string` (qualify board
  names in texts) and `FromContext bool` (take the principal from
  `auth.From(ctx)` instead of the bearer token, `principalFrom`,
  `internal/mcpserver/mcpserver.go:267`). `app` builds a second
  `mcpserver.Handler` with both for `MeshHandler`; the public one is
  unchanged.
- **Tool groups at the edge** (`internal/app/mcptools.go:51`): offered =
  (groups for local hardware ∪ groups announced by reachable hubs) ∩ groups
  the edge's owner leaves on. A bench with no probe now offers the probe
  tools when a linked hub has one.
- **`list_targets`** merges local and remote boards like the REST list, and
  ends with the hubs that did not answer. `status` for `hub/board` is
  forwarded.
- **Instructions** gain:
  > Boards of other hubs are named hub/board. Use the name exactly as
  > list_targets shows it. Their owners decide what you may do there; the
  > rules are the same. If a call fails with "mesh_unreachable", the link
  > to that hub is down: wait and retry, do not look for the board
  > elsewhere.

### Failure handling

- **No route, conflict, link down:** the edge answers at once:
  `502 mesh_unreachable` or `409 mesh_conflict`, naming the hub.
- **Link drops with calls in flight:** yamux resets the streams. The edge
  answers the caller `mesh_unreachable` (the HTTP proxy's error handler maps
  a broken stream to it); a proxied WebSocket closes with reason "link to
  lab-b lost", and the page shows it on the pane and reconnects with
  backoff. At the owner, the request context ends, so `exec`, `expect` and
  waits stop; a probe flash or erase runs to completion, as when a person
  takes control (design.md, "Debug probes"). A serial flash (esptool) runs
  under the request's context, so it is stopped and the chip may be left
  half-written; it has to be flashed again.
- **Remote holders keep control.** The owner keeps a holder whose hub it
  can no longer reach for `mesh.holder_grace` (2 min). Then `app` calls
  `t.ReleaseWhere(func(a Actor) bool { return a.Origin == hub },
  "control released: lab-a unreachable for 2m")` on every target: a new
  generic method next to `ReleaseIdle` (`internal/target/control.go:442`)
  that drops what matching actors hold, cancels their contexts and records
  the reason. `target` learns nothing about links.
- **Reconnection:** backoff as above; a link that comes up sends its full
  table; requests use it as soon as routes are installed.
- **Timeouts:** opening a stream to the next hop: 5 s, then
  `mesh_unreachable`. No other timeout is added: the forwarded request
  carries its own wait, and the edge's proxy waits as long as the caller
  does (an upload or a flash may take minutes).
- **Version skew:** `proto` mismatch refuses the link. Within one `proto`,
  the REST and MCP shapes are the contract; a route that the owner does not
  know comes back as its own `404`. Settings → Mesh shows each hub's
  version.

### Audit

- **The owner's session log is the record.** Forwarded writes are logged
  with the actor as today; the actor now carries `origin`, so the log says
  `alice@lab-a`.
- Edge and transit hubs log no operations: one authoritative log per board,
  where the board is.
- A **mesh activity log** per hub, `logs/_mesh/<day>.jsonl` (like
  `_bluetooth`; `_` cannot start a device name): links up and down with
  reason, handshake failures (address, claimed name), refused claims, route
  conflicts, holders released by the grace rule. Shown in Settings → Mesh.

### Security

- **What the mesh protects.** Hub to hub traffic is encrypted and
  authenticated (TLS 1.3 bound to the PSK proof): a passive listener on the
  LAN sees nothing; a man in the middle cannot complete a handshake; a
  recorded session cannot be replayed (fresh ECDHE keys per link); a
  hijacked TCP connection cannot inject a request, because every record is
  authenticated. This matters more than for a browser session, because one
  link speaks for many users.
- **What it does not change.** Browsers and agents still reach their own
  hub over plain HTTP; design.md's advice (SSH tunnel, TLS reverse proxy)
  stands. The mesh adds no TLS on the public port.
- **The secret** is generated with `crypto/rand` (32 bytes), shown once
  (the CLI prints it; the page shows it once with a copy button), stored
  only in `benchhub.yaml` (mode 0600), never returned by the API
  (`secret_set`), never logged, never placed in an error, and only ever
  used as an HMAC key. Rotating it (`benchhub link secret`, or the page)
  closes the link until the other side has the new one.
- **Trust is per neighbour.** A neighbour can claim any user its link
  allows and can announce routes to any hub name (route hijack). Both are
  inside the trust an owner gives by linking; the per-link `users` list
  bounds the first, and the docs say to link only hubs whose owners you
  trust with those users. Signed announcements and credentials are left for
  later.
- **No path to administration:** the mesh mux has no admin, login, ticket,
  settings or update route; `Admin` never crosses a link; `IsLocal` cannot
  be true for a mesh stream; mesh headers are stripped from public
  requests.
- **Limits against a misbehaving neighbour:** 256 routes, path length 16,
  256 streams, announcement batches at most every 200 ms, handshake
  throttling.
- **Never on the internet.** As for the hub itself: links are for a LAN or
  a VPN. The docs say so.

### Web UI

- **Device list.** This hub's boards first, then one group per reachable
  hub ("lab-b", with "2 hops" and the path in a tooltip). A hub that did not
  answer or is in conflict shows as a greyed group with the reason. Rows
  link to `#/devices/lab-b%2Fimx/console`; the router already keeps parts
  encoded until used (`internal/webui/static/app.js:643`).
- **A remote board's page** has the consoles, power, probe, flashing, file
  transfer and the timeline, all through the edge. Its settings tabs
  (General, Consoles, Access) are replaced by a line: "This board's
  settings are on lab-b." Holders show as `alice@lab-a`. The pane banner
  for `mesh_unreachable` says "The link to lab-b is down; reconnecting".
- **Settings → Mesh** (administrators):
  - this hub's name (and its ID, small, for telling hubs apart);
  - links: hub, address, state (connected, dialing, refused, off) with the
    last error and since when, the users limit; Add (generates a secret and
    shows it once, or takes the other side's pasted secret), Edit, Rotate
    secret, Remove;
  - reachable hubs with path and version, conflicts first;
  - the mesh activity log.
- **Access editor** of this hub's boards gets "Users of other hubs:
  none / view / operate / manage" next to the default.
- **Connect AI & people** mentions that boards of linked hubs show as
  `hub/board`.

### Admin API and REST

- `GET /api/v1/mesh/hubs`: reachable hubs and their state, for every
  signed-in user.
- `GET /api/v1/admin/mesh`: name, ID, `holder_grace`, links (`secret_set`,
  never the secret) with status.
- `PUT /api/v1/admin/mesh`: name and `holder_grace`. Renaming closes every
  link (the peers know this hub by name) and says so in the confirmation.
- `POST /api/v1/admin/mesh/links`: add; without `secret` in the body a new
  one is generated and returned **in this response only**.
- `PUT /api/v1/admin/mesh/links/{hub}`, `DELETE …`,
  `POST …/{hub}/secret` (rotate; returns the new secret once).
- These go through `api.Manager` (`internal/api/admin.go:15`) like devices
  and users; `app` validates, saves atomically, and calls
  `Node.SetConfig`.

### CLI

- `benchhub mesh name <name>` sets the hub name.
- `benchhub link add <hub> [--address host:port] [--users a,b] [--secret-stdin]`
  adds a link. Without `--secret-stdin` it generates the secret and prints
  it once, to paste into the other hub's `link add --secret-stdin`.
- `benchhub link list` (never prints secrets), `benchhub link rm <hub>`,
  `benchhub link secret <hub>` (rotate, prints the new secret).
- Like `benchhub user`, these edit the config file and refuse while a hub
  is serving it (`cmd/benchhub/user.go:107`).
- Client subcommands (`list`, `exec`, `attach`, `take`, ...) take
  `hub/board` unchanged: the client already escapes names
  (`internal/client/client.go:205`). `list` groups by hub.

### Wiring in `internal/app`

- `New` (`internal/app/app.go:91`): build `mesh.New(cfg.Mesh, nil, logger)`
  when `cfg.Mesh.Name` is set; set `srv.Remote = node` on the `api.Server`
  literal (`app.go:141`); build the mesh MCP handler next to the public one
  (`app.go:152`); then `node.SetInbound(srv.MeshHandler())`; mount
  `GET /mesh/v1/link` → `node.Accept` on the public mux.
- `Start` (`app.go:388`): `go node.Run(ctx)` and `go a.graceLoop(ctx)`,
  which every 10 s releases holders of hubs unreachable for longer than
  `holder_grace`, as `idleLoop` (`app.go:467`) does for idle holders.
- `mcpGroups` (`internal/app/mcptools.go:51`) adds the groups of reachable
  hubs, filtered by `groupOn` (`mcptools.go:64`).
- `Close` closes every link.

## Testing

All in-process, with `httptest` servers and `fakedev`, no network beyond
loopback. Denial paths first.

- **`internal/mesh`, routes (pure):**
  - a route containing this hub is dropped; path longer than 16 dropped;
  - shortest path wins; ties by neighbour name; the choice is the same on
    every hub;
  - a link down withdraws its routes; an alternative takes over;
  - two IDs for one name mark it in conflict, on every hub of a line of
    three; withdrawing one ends the conflict;
  - a triangle converges without loops after any one link drops.
- **`internal/mesh`, link:**
  - wrong secret, unknown hub name, link `off`: refused, identical replies,
    throttled, logged without secrets;
  - a man in the middle that terminates TLS on both sides and relays the
    proofs: refused (the exporters differ);
  - a reflected proof (acceptor's proof sent back as the dialer's):
    refused;
  - replaying a recorded dialer handshake: refused;
  - a peer presenting this hub's own name: refused;
  - simultaneous dial: one link survives, the lower ID's;
  - a secret shorter than 32 bytes: config refused.
- **Claims:**
  - a user not in the link's `users`: `403`, at the owner and at a transit
    hub;
  - `local`, `benchhub`, invalid names: refused; `local@lab-a` accepted;
  - a claimed `admin` has no effect; a claimed kind `human` for a user the
    owner knows as an agent stays an agent (no `manage`);
  - mesh headers sent by a browser to the public port are ignored.
- **`internal/target`:**
  - an actor with `Origin` and no grant gets `Access.Mesh` (default
    `none`: hidden, `not_found`), not `Default`;
  - a grant by name applies to the remote actor;
  - `ReleaseWhere` releases only matching actors, cancels their sessions,
    records the reason.
- **`internal/api`:**
  - `MeshHandler` answers `404` for admin, login, ws-ticket, settings,
    update, ports, relays, Bluetooth;
  - `/api/v1/admin/targets/lab-b%2Fimx` is not forwarded;
  - an agent on an edge with flash off cannot flash a remote board even
    when the owner allows it, and the reverse;
  - a stream's `RemoteAddr` never makes `IsLocal` true.
- **End to end (`internal/app`), three hubs `lab-a — lab-b — lab-c`,
  fakedev on `lab-c`:**
  - an agent on `lab-a` lists `lab-c/board`, acquires one console, runs
    `console_exec` and `console_expect_send` (autoboot interrupt) two hops
    away;
  - watcher (no grant, `mesh: none`) does not see `lab-c/board` and gets
    `not_found` for it; with `mesh: view` reads but cannot write
    (`forbidden`);
  - alice (`manage` on `lab-c`) takes the console from the agent through
    the mesh; the agent's pending exec fails `revoked`;
  - a browser WebSocket over two hops: hello, output, typing takes the
    console on the fly, `take` with `scope: board`;
  - a slow WebSocket reader over the mesh: memory stays bounded, the reader
    gets `lost`;
  - `lab-b` stops mid-exec: the agent gets `mesh_unreachable`, the console
    stays held, and is released after the (shortened) grace with the
    timeline entry; reconnecting within the grace keeps it;
  - a triangle `lab-a — lab-b — lab-c — lab-a`: requests take the direct
    link, and the two-hop path after it drops;
  - two hubs named `lab-c`: `mesh_conflict` on `lab-a`;
  - probe flash with an upload over the mesh (fakejlink), power cycle with
    expect (fakedev relay), serial flash (fake esptool);
  - forwarded MCP: a tool whose group is off on the owner gives
    `tool_off` naming the owner; `ble_*` with a remote target is refused.
- **Web:** static checks as today; a headless run with two hubs showing the
  grouped list and a remote pane.

## Left to the plan

- Whether `api.Remote` exposes `mesh.Hub` through a tiny shared package or
  an `api`-local type, so `api` never imports `mesh`.
- The exact JSON of the control stream, and how batches of route changes
  are framed.
- How the edge maps a broken mesh stream to `mesh_unreachable` inside
  `httputil.ReverseProxy` (its `ErrorHandler`), and how a proxied WebSocket
  close carries the reason.
- Where the hub prefix is added in `MeshHandler` replies (every handler
  that returns a `Status`) and in mesh MCP texts.
- Whether `yamux` stream windows of 256 KiB fit slow VPN links, or need a
  setting.
- The page layout of hub groups and of Settings → Mesh.
- Doc changes: `docs/design.md` (a Mesh section, the table of callers, the
  packages), `docs/mcp-tools.md`, a new `docs/mesh.md` (setting up two
  hubs, the trust model, what is not forwarded), both READMEs in the same
  commit.
- Order of work: config and `target` changes; `mesh` routes; link and
  handshake; inbound and transit; edge forwarding of REST and WebSocket;
  listing; MCP; failure handling and grace; page; CLI; docs.

## Decisions to confirm with the owner

Made while the owner was away; each is cheap to reverse before release.

1. **Remote users get `access.mesh`, default `none`, not the board's
   `default`.** Linking hubs shows nobody's boards until an owner opens them
   (`mesh: view` or a grant by name). Reversal: drop `Access.Mesh`.
2. **Hubs announce hubs, not boards**, so a board hidden from remote users
   is not even named. Listing is a fan-out with a 2 s cache.
3. **Link security is TLS 1.3 inside the WebSocket, with a throwaway
   certificate, authenticated by an HMAC proof of the shared secret bound to
   the TLS exporter** (channel binding). Only the standard library; the
   final review checks the construction.
4. **Hop-by-hop trust**: a neighbour may speak for any user its link allows;
   per-link `users` lists bound it.
5. **`hashicorp/yamux` (MPL-2.0) multiplexes a link.** MPL is file-level
   copyleft: linking it unmodified into an MIT program is fine; we do not
   modify it.
6. **Remote holders keep control 2 minutes** after their hub becomes
   unreachable.
7. **MCP calls for `hub/board` are forwarded as MCP calls** to the owner's
   stateless MCP handler. The first task that needs it pins, with a test,
   that go-sdk accepts a `tools/call` without `initialize` in stateless
   mode; if it does not, the edge opens a session per call instead.
8. **Not forwarded yet:** Bluetooth, GDB attach, SSH logins, administration.
9. **Same-name hubs fail closed**: the name is unreachable everywhere until
   one is renamed.
