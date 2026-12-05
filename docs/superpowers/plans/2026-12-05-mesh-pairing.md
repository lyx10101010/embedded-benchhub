# Mesh pairing like Syncthing Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace shared-secret links with key-based hub IDs, link requests that an admin accepts with one click, and LAN discovery, so linking two hubs takes two clicks and never shows a failure while the other side has not answered yet.

**Architecture:** Each hub has a persistent Ed25519 key; its hub ID is derived from the public key. Links are mutual TLS 1.3 inside the existing `/mesh/v1/link` WebSocket, each side checking the other's key fingerprint. Links are keyed by ID; a hub's name is learned at the handshake. An unknown ID that dials in becomes a pending request. UDP broadcast on port 7300 announces hubs on the LAN as hints for "Add a hub" and for dynamic addresses.

**Tech Stack:** Go (stdlib crypto/tls, crypto/ed25519), coder/websocket, hashicorp/yamux, golang.org/x/sys, plain JS web UI.

**Spec:** The phase 3 spec `docs/superpowers/specs/2026-12-05-hub-mesh-design.md` stays the authority for everything this plan does not change: routing, forwarding, owner-side access, `access.mesh` default none, holder grace, the activity log, the error codes. The section **Design** below is the authority for how hubs link. Both the phase 3 spec and the shipped mesh are unreleased, so config, REST and protocol may break: no migration.

## Design (binding)

Why: the owner tried the shared-secret setup and found it hard. The secret is shown once and pasted into the other hub, and lab-a's link shows "refused" the moment it is saved, until lab-b is set up too, which misleads people. The owner asked for Syncthing's flow and chose:
- **LAN discovery: yes.**
- **An unknown hub that dials in shows a prompt; it is linked only when an admin clicks Add.**

Target flow:
1. On lab-a, open Settings → Mesh → **Add a hub**. Pick lab-b under "Nearby hubs", or paste its ID.
2. lab-a shows "Waiting for lab-b to accept this hub" (amber), not a failure.
3. lab-b shows "lab-a wants to link with this hub · ID … [Add] [Ignore]". **Add**, after a confirmation, brings the link up within a few seconds.

### Identity

- On first start each hub generates an Ed25519 key, stored as `mesh.key` in benchhub.yaml: the base64url of the 32-byte seed, without padding.
  - It is `json:"-"`. It never goes into a page, a log or an error.
- **Hub ID** = hex of the first 16 bytes of SHA-256 of the 32-byte public key, giving 32 lower-case hex digits. This is today's ID format, so the routes, claims and conflict code keep working.
  - It is shown grouped in 4s: `3f9c-0e12-…`, 8 groups.
  - Input accepts dashes, spaces and upper case.
  - `ShortHubID` is the first 8 digits, as `errors.go` `shortID` does today.
- **Default name.** An empty `mesh.name` gets a name derived from the host name:
  1. lower-case it;
  2. cut it at the first `.`;
  3. turn every character outside `[a-z0-9-]` into `-`;
  4. collapse runs of `-`;
  5. trim `-` at both ends;
  6. cut it to 32 characters and trim a trailing `-` again;
  7. use `hub` when nothing is left.
  
  The name stays editable.
- **Where they are made.** Key and name are filled in by `(*Config).EnsureMeshIdentity()` in `LoadOrCreate` (both paths, saving when changed) and in the CLI commands that edit the file. Never in `Load`/`parse`/`normalize`, otherwise every read would invent a new, unsaved key.
- **The mesh section always exists after `LoadOrCreate`.** A hub is always in the mesh: it accepts handshakes and records requests. Discovery is the switch for announcing.
- **Removed:**
  - `Mesh.ID`, `Link.Hub`, `Link.Secret`;
  - `NewHubID`, `NewLinkSecret`, `DecodeLinkSecret`, `MinLinkSecretBytes`;
  - the HMAC proof and the TLS exporter;
  - the cleartext `Benchhub-Mesh-Hub` header;
  - `RotateLinkSecret`, `LinkCreated.Secret`;
  - `benchhub link secret`, `--secret-stdin`.
  
  An old config with `mesh.id` or a link's `hub` or `secret` fails to load with one clear message, in the way `errOldTokens` does: "mesh: links now use hub IDs instead of names and secrets; remove the mesh section's id and links and add the hubs again (docs/mesh.md)".

### Handshake: mutual TLS 1.3, `Proto = 2`

- Each side presents a self-signed X.509 certificate of its persistent key, cached per key and renewed when half its 24 h life has passed.
- **Acceptor (TLS server):**
  - `ClientAuth: tls.RequireAnyClientCert`;
  - `VerifyPeerCertificate` requires exactly one Ed25519 leaf and records `HubIDOf(leaf key)`.
- **Dialer (TLS client):**
  - `InsecureSkipVerify` with a `VerifyConnection` that fails unless the leaf is Ed25519 and its ID equals the link's ID;
  - so the dialer never sends a hello to the wrong key.
- TLS 1.3 only (min = max).
- After TLS, one JSON line each way, at most 1 KiB, read byte by byte as `readLine` does today:
  - dialer → acceptor hello: `{"name","web_port","proto","version"}`. The ID comes from the certificate, never from the JSON.
  - acceptor → dialer result: `{"result":"accepted"|"pending"|"refused","reason","name","web_port","proto","version"}`.
  - `reason` and names are clipped with `printable` (`internal/mesh/claim.go`) before they are logged or shown.
- **The acceptor decides, in this order:**

| Condition | Result | Reason |
|---|---|---|
| the dialer's ID is this hub's ID | refused | "it has this hub's ID" |
| its name is invalid | refused | "a malformed name" |
| its name is this hub's name | refused | "it has this hub's name" |
| the proto differs | refused | "another mesh protocol (N)" |
| the ID is in `mesh.ignored` | refused | "this hub does not accept links from it" |
| there is no link with that ID | pending | — |
| the link is off | refused | "the link is off here" |
| otherwise | accepted | — |

- Only `accepted` goes on to the yamux session. `pending` and `refused` close the connection after the result line.
- The dialer turns them into a `pendingError` and a `refusedError` respectively.
- The dialer also refuses an `accepted` result whose proto differs.

### Links, states and dialing

- **`config.Link`:**
  - `ID string \`yaml:"id"\``, required and unique, never this hub's ID;
  - `Name string \`yaml:"name,omitempty"\``: the name the other hub last presented. It is learned and saved, empty until first contact, need not be unique, and is checked against the name rule when set.
  - `Address`: optional. Empty means dynamic.
  - `Users`, `Off` stay.
- **`config.Mesh`:**
  - `Name`, `Key`, `HolderGrace`, `Links`;
  - `Discovery *bool \`yaml:"discovery,omitempty"\``: nil means on;
  - `Ignored []string \`yaml:"ignored,omitempty"\``: hub IDs, at most 256, never a linked ID.
- **Learned names.**
  - When a session comes up presenting a name different from the saved `Name`, the node calls `Options.OnLinkName(id, name)` with no node lock held, and the app saves it.
  - `SetConfig` must treat a link whose only change is `Name` as the same link (`sameLink` ignores `Name`), so saving never restarts it.
  - A live session's `hub` (name) comes from the handshake, not from the config.
- **Same name twice.** Two live links presenting the same name: the second is refused at `register` with "two linked hubs present the name X". This error is local; the other side sees the link close. It never blocks startup.
- **Renaming this hub** still closes every link, because neighbours keep routes by neighbour name. The links come back by themselves and the other hubs learn the new name. The rename notice says so.
- **States** (`LinkStatus.State`):

| State | Meaning |
|---|---|
| `connected` | the link is up |
| `connecting` | a dial is in flight |
| `pending` | the other hub answered pending; the page says "Waiting for <name or short ID> to accept this hub" |
| `listening` | a dynamic link with no address known yet, waiting for the other hub to dial or for discovery |
| `unreachable` | dial failures: no answer, a wrong ID at an address, TLS errors; with the last error |
| `refused` | the other hub answered refused, with its reason, or a proto mismatch |
| `off` | the link is off |

- **Retry.**
  - Unreachable and refused keep today's backoff: 1 s doubling up to 60 s.
  - Pending retries every 5 s ±20% for the first 10 minutes of pending, then every 30 s ±20%.
- **Addresses tried, in order:**
  1. the configured `Address`;
  2. the source IP of the last authenticated session from that ID, with the web port it presented;
  3. discovery candidates for that ID.
  
  A candidate that presented the wrong ID is skipped for 5 minutes. The link shows `unreachable` with "the hub at 192.0.2.30:7300 has another ID".

### Link requests

- An unknown ID that completes TLS becomes a pending **request**, kept in memory: `{ID, Name, Address (source IP + presented web_port), First, Last}`.
- **Limits:**
  - at most 16 requests;
  - at most 2 per source IP;
  - when full, a new ID is not recorded (still answered pending), and the first ones stay;
  - a request expires 15 minutes after its last attempt;
  - a repeat attempt updates `Last`, `Name` and `Address`.
- **Throttling.** A new request counts as a failed handshake for the per-address `LinkTurn` throttle (`internal/auth/remote.go`). A repeat from an already-recorded ID does not.
- **Activity.** One `link_requested` entry per new request: "lab-a (ID 3f9c0e12) at 192.0.2.10 asks to link with this hub". Refused handshakes stay rate-limited (reuse the `refusalLog` pattern, keyed per ID).
- **Ignore** adds the ID to `mesh.ignored` and drops the request. From then on that ID is refused without a request.
- **Add (accept)** creates the link `{ID, Name: request name, Users: all, Address: ""}`, removes the ID from `ignored`, and starts a dial to the request's address at once. The dial still checks the ID.
  - In the page, Add first shows a confirmation with the full grouped ID ("compare it with that hub's Settings → Mesh"), the users field, and the warning: "A grant to a user name applies to whoever this hub says is that user; limit the users if you do not trust its owner with all of them."
- `access.mesh` still defaults to none, so a new link sees no boards until an owner opens them.

### LAN discovery

- **Port.** Fixed UDP port 7300 (`DiscoveryPort`), whatever the web port is.
- **Packet.** JSON `{"magic":"benchhub-mesh","v":1,"id","name","web_port","version"}`.
  - It is sent at start and every 30 s ±20%, to 255.255.255.255 and to the broadcast address of each up, non-loopback IPv4 interface.
  - A receiver reads at most 512 bytes and drops anything with the wrong magic or `v`, bad JSON, a malformed ID or name, a port outside 1–65535, or its own ID.
  - The host is the UDP source address, never a field of the packet.
- **Nearby list.**
  - Entries `{ID, Name, Address (source IP:web_port), Version, Seen}` expire 90 s after they were last seen.
  - At most 64 entries; the oldest is dropped.
- **Runs only when** the web server listens on a non-loopback address (unspecified counts) and `mesh.discovery` is not false.
- **Socket.** The UDP socket uses `SO_REUSEADDR` (and `SO_REUSEPORT` where it exists) through `net.ListenConfig.Control` with golang.org/x/sys. These are platform files: `discovery_unix.go` and `discovery_windows.go`, and `GOOS=windows go vet ./...` must pass.
  - A bind failure is logged once in the mesh activity and does not stop the hub.
- **Testing seam.** `Options.Discovery func() (PacketConn, error)` (or an equivalent seam) lets tests replace the socket and the broadcast targets.
- **Trust.** Discovery is only a hint: trust comes from the key fingerprint and from each side adding the other.
- **Web port and LAN flag.** The node learns them through `(*Node).SetWeb(port int, lan bool)`. The app calls it at the end of `App.Listen` and in `commitLocked` when the web listener moves (`internal/app/ports.go`, using `listenerPort` and `hostOf`/`needsLoopback`).
  - Tests that serve through `httptest` do not call `Listen`, so the port is 0 and discovery stays off.
  - Dial-back tests call `SetWeb` themselves.

### REST (`internal/api/meshadmin.go`, `internal/app/meshadmin.go`)

- **`MeshInfo`:** `{name, id, discovery bool, holder_grace, links, hubs, pending: [{id, name, address, first, last}], nearby: [{id, name, address, version, linked bool}], notice}`.
- **`LinkInfo`:** `{id, name, address, users, off, state, error, since, version}`.
- **Routes** (admin only; never over the mesh, as today):
  - `GET /api/v1/admin/mesh`;
  - `PUT /api/v1/admin/mesh` `{name?, holder_grace?, discovery?}`;
  - `POST /api/v1/admin/mesh/links` `{id, address?, users?}`: adding an ignored ID removes it from `ignored`;
  - `PUT /api/v1/admin/mesh/links/{id}` `{address?, users?, off?}`;
  - `DELETE /api/v1/admin/mesh/links/{id}`;
  - `POST /api/v1/admin/mesh/pending/{id}/accept` `{users?}`;
  - `POST /api/v1/admin/mesh/pending/{id}/ignore`.
- `{id}` is parsed with `config.ParseHubID`:
  - malformed → 400;
  - an unknown link or an unknown/expired request → 404;
  - adding a duplicate or this hub's own ID → 400 with a clear message.

### CLI (`cmd/benchhub/link.go`; edits benchhub.yaml with the hub stopped; `link list` and `mesh` may run any time)

- `benchhub mesh` prints `name: lab-a` and `id: 3f9c-0e12-…`. It first runs `EnsureMeshIdentity` and saves if needed, so the ID it prints is the one the hub will use.
- `benchhub mesh name X`.
- `benchhub link add <ID> [--address host:port] [--users a,b]`.
- `benchhub link list`: ID (grouped), name, address or "dynamic", users or "everyone", off.
- `benchhub link rm <name|ID>`: an ID match wins; a name shared by two links is an error that asks for the ID.

### Web (Settings → Mesh; plain JS, `textContent` only, no `innerHTML`)

- **"This hub" card:** name (editable), ID grouped with a Copy button, a switch "Show this hub to other hubs on the local network" (discovery), holder grace.
- **Requests**, above everything else: one card per request — "lab-a wants to link with this hub", its address, the grouped ID, **Add** (confirmation as above) and **Ignore**.
- **Settings tab dot.** For admins, a dot on the Settings tab while requests exist, from polling `GET /api/v1/admin/mesh`.
- **"Linked hubs" rows:** name (or short ID before first contact), state chip (connected green, pending/listening/connecting amber, unreachable/refused red, off grey) with the error under it, version, Edit (address, users, off), Remove.
- **"Add a hub" dialog:** "Nearby hubs" lists discovery entries not yet linked (name, address, short ID; click to add), plus a manual "Hub ID" and an optional "Address" for other subnets or a VPN.
- **"Hubs reached" and "Activity"** stay.
- Every secret element and word is removed.

## Global Constraints

- English everywhere except `README.zh-CN.md`, which changes together with `README.md`.
- Conventional Commits; `feat`/`fix` subjects end with ` (#77)`. Commit as the repository's git identity (`git config user.name`/`user.email`). Never push, tag or touch remotes.
- `gofmt`, `go vet`, `make check` green after every task; `GOOS=windows go vet ./...` clean after any change touching `internal/mesh` or `cmd`.
- Every exported identifier has a doc comment starting with its name; comments explain why.
- Changes to authentication (handshake, claims, admin routes) need denial-path tests, not only happy paths. Bugs get a failing test first.
- No private information in code, tests or docs: example addresses only from 192.0.2.0/24 and 198.51.100.0/24, example hubs `lab-a`, `lab-b`, `lab-c`.
- Tests use `internal/fakedev` and in-process hubs; no real network broadcast in tests (inject the discovery socket).
- The key, its seed and the TLS private key never appear in JSON, logs, errors or the activity log.
- Hub name rule stays `^[a-z0-9][a-z0-9-]{0,31}$`; ID is 32 lower-case hex digits.
- Web UI: no build step, no `innerHTML`/`insertAdjacentHTML`/`outerHTML`.
- Do not open any browser or GUI program; headless only.

## Review Focus

- A hub whose host name has dots, underscores or upper case (e.g. `Lab_PC.example`) gets a valid default name, and the same key/ID across restarts. Owner: Task 1 (`TestDefaultHubName`, `TestLoadOrCreateKeepsMeshKey`).
- Saving a learned name or editing a link's users does not drop a connected link. Owner: Task 4 (`TestLearnedNameDoesNotRestartLink`).
- Accepting a request while the requester is mid-backoff connects within seconds without restarting either hub. Owner: Task 4 (`TestAcceptDialsBack`).
- Discovery on a host with no broadcast-capable interface, or port 7300/UDP already taken, does not stop the hub and says why once. Owner: Task 5 (`TestDiscoveryBindFailureIsLogged`).
- Old configs from the trial build (with `mesh.id`, link `hub`/`secret`) fail with the one clear message, not a YAML field error. Owner: Task 1 (`TestOldMeshConfigIsExplained`).

---

### Task 1: Config identity

**Files:**
- Create: `internal/config/meshid.go`, `internal/config/meshid_test.go`
- Modify: `internal/config/mesh.go`, `internal/config/config.go`, `internal/config/mesh_test.go` (or wherever mesh config tests live)

**Interfaces:**
- Produces:
  - `func NewMeshKey() string`
  - `func (m *Mesh) Identity() (ed25519.PrivateKey, string, error)`: the key and the hub ID. The error never shows the key.
  - `func HubIDOf(pub ed25519.PublicKey) string`
  - `func ParseHubID(s string) (string, error)`
  - `func FormatHubID(id string) string`
  - `func ShortHubID(id string) string`
  - `func DefaultHubName(host string) string`
  - `var Hostname = os.Hostname`
  - `func (c *Config) EnsureMeshIdentity() bool`: creates `c.Mesh` when nil, fills `Key` and `Name`, reports a change.
  - `func (m *Mesh) LinkByID(id string) (*Link, bool)`
  - `func (m *Mesh) FindLink(nameOrID string) (*Link, error)`: an ID wins; an ambiguous name is an error.
  - `func (m *Mesh) DiscoveryOn() bool`
- Fields:
  - `Mesh.Key`, `Mesh.Discovery`, `Mesh.Ignored`;
  - `Link.ID`, `Link.Name`;
  - `Mesh.ID`, `Link.Hub` and `Link.Secret` are kept as unexported-from-YAML "old" fields only so their presence produces the clear error (or are detected another way).
- In this task the old secret-based code in `internal/mesh` must still compile and its tests pass. Keep `Link.Secret`/`Link.Hub`/`Mesh.ID` and the helpers until Task 3 removes them, but `CheckMesh` must accept links with `ID` set. Recommended: add the new fields alongside; Task 3 deletes the old ones and adds the old-config error.

- [ ] Write failing tests:
  - `TestParseHubID`: accepts `3F9C-0E12 …` forms; rejects 31/33 digits and non-hex.
  - `TestHubIDOfKnownKey`: a fixed seed of 32 zero bytes gives a fixed expected ID, computed once and pinned.
  - `TestDefaultHubName`: `Lab_PC.example`→`lab-pc`, `---`→`hub`, `""`→`hub`, a 40-character name is cut to ≤32 with no trailing `-`, `UPPER`→`upper`.
  - `TestLoadDoesNotCreateMeshKey`
  - `TestLoadOrCreateKeepsMeshKey`: two `LoadOrCreate` calls give the same `Identity` ID; a new file gets a key and a name from `Hostname`.
  - `TestMeshKeyNotInJSON`
  - `TestBadMeshKeyErrorHidesIt`
  - `TestCheckMeshLinkIDs`: duplicate ID, own ID, malformed ID, ignored+linked, more than 256 ignored all fail.
  - `TestFindLink`
- [ ] Implement; run `go test ./internal/config/ -race`; `make check`.
- [ ] Commit `feat(config): give each hub a key-based mesh identity (#77)`.

### Task 2: Mutual-TLS handshake

**Files:**
- Modify: `internal/mesh/handshake.go`, `internal/mesh/handshake_test.go`

**Interfaces:**
- Consumes: `config.HubIDOf`, `config.CheckHubName`, `printable`.
- Produces:
  - `type helloLine struct{ Name string; WebPort int; Proto int; Version string }`
  - `type resultLine struct{ Result, Reason, Name string; WebPort, Proto int; Version string }`
  - `type peer struct{ Name, ID string; WebPort int; Version string }` (extend the existing one)
  - `func dialHandshake(ctx context.Context, raw net.Conn, key ed25519.PrivateKey, wantID string, hello helloLine) (*tls.Conn, peer, error)`: returns `*pendingError` or `*refusedError` for those results, and a wrong-ID error type for `VerifyConnection` failures.
  - `type decision struct{ Result, Reason string }`
  - `func acceptHandshake(ctx context.Context, raw net.Conn, key ed25519.PrivateKey, self helloLine, decide func(p peer) decision) (*tls.Conn, peer, error)`: on pending or refused it writes the result, returns a `*refusal` (pending is distinguishable, e.g. `errors.Is(err, errPending)`) and no conn.
- The new functions may coexist with the old ones in this task. Task 3 switches callers and deletes the old ones, so `make check` stays green.

- [ ] Write failing tests:
  - `TestHandshakeAccepted`: both sides learn each other's ID, name, web port.
  - `TestHandshakeWrongIDAtAddress`: an acceptor with another key; the dialer fails before writing its hello (check the acceptor never reads a hello).
  - `TestHandshakeMITM`: a relay terminating TLS with its own key on both sides; both fail.
  - `TestHandshakeNoClientCert`
  - `TestHandshakeNonEd25519ClientCert`
  - `TestHandshakeTLS12Refused`
  - `TestHandshakeOversizeHello`
  - `TestHandshakeMalformedHello`
  - `TestHandshakePending`: the dialer gets `pendingError`; the acceptor returns no conn and the decide func saw the dialer's ID from its certificate.
  - `TestHandshakeRefusedReasonClipped`
- [ ] Implement; `go test ./internal/mesh/ -race -run Handshake`; `make check`.
- [ ] Commit `feat(mesh): authenticate links by hub keys over mutual TLS (#77)`.

### Task 3: Wire it in, ID-keyed links, drop secrets

**Files:**
- Modify:
  - `internal/mesh/{link.go,node.go,claim.go,errors.go}` and their tests;
  - `internal/config/mesh.go`, `config.go`;
  - `internal/app/{mesh.go,meshadmin.go}`;
  - `internal/app/mesh_e2e_test.go`, `mesh_holders_e2e_test.go`, `meshadmin_e2e_test.go`;
  - `internal/api/meshadmin.go` (only what removing secrets forces);
  - `cmd/benchhub/link.go` (only what removing secrets forces: `link add <ID>`, drop `secret`/`--secret-stdin`).

**Interfaces:**
- `Proto = 2`.
- `Node.links map[string]*linkState` keyed by ID; `byName map[string]*session` for live sessions; `session.id`.
- The context carries `*session` (not the name) so `checkClaim` reads `n.links[s.id]`.
- `LinkStatus{ID, Name, State, Error, Since, Version}`.
- `register` refuses a second live session presenting a name another ID holds.
- `releaseDisallowed` matches `h.Origin == l.Name`, skipping empty names.
- Delete the old secret helpers and fields; add the old-config error from Design.
- The e2e harness gives each hub `config.NewMeshKey()` and links by `HubIDOf`.

- [ ] Write failing tests:
  - `TestUnknownIDIsPendingWithoutSession`: no yamux session, no stream, `Links()` unchanged.
  - `TestOffLinkRefused`
  - `TestDialerWithOwnNameOrIDRefused`
  - `TestTwoLinksOneNameRefused`
  - `TestProtoMismatchRefused`
  - `TestOldMeshConfigIsExplained`
  - Keep the existing duplicate, simultaneous-dial, routing, forwarding, claim and e2e tests green, adapted to IDs.
- [ ] Implement; `go test ./... -race`; `GOOS=windows go vet ./...`; `make check`.
- [ ] Commit `feat(mesh): link hubs by ID instead of name and secret (#77)`.

### Task 4: Requests, ignore, dial-back, retry, learned names

**Files:**
- Create: `internal/mesh/pending.go`, `internal/mesh/pending_test.go`
- Modify: `internal/mesh/{node.go,link.go}`, `internal/app/{mesh.go,meshadmin.go}`, the e2e tests

**Interfaces:**
- `type Request struct{ ID, Name, Address string; First, Last time.Time }`
- `func (n *Node) Pending() []Request`
- `func (n *Node) Forget(id string)`
- `func (n *Node) DialNow(id, address string)`: used on accept.
- `Options.OnLinkName func(id, name string)`
- `Options.OnRequest func(Request)`: for the activity entry, or log inside the node's activity hook as other events do.
- The app gets `learnLinkName`, `AcceptRequest(id string, users []string) (LinkInfo, error)` and `IgnoreRequest(id string) error` (the REST mapping comes in Task 6).
- Link states and retry timings as in Design. `sameLink` ignores `Name`.

- [ ] Write failing tests:
  - `TestIgnoredIDLeavesNoRequest`
  - `TestRequestCap`: the 17th distinct ID is not recorded, the first 16 stay; the third from one IP is not recorded.
  - `TestRequestExpiry`
  - `TestRequestNameClipped`
  - `TestRequestFloodThrottled`
  - `TestAcceptDialsBack`: a requester in pending; accept on the other side; both connected within 5 s without restart.
  - `TestDialBackChecksID`
  - `TestPendingStateNotRefused`: a link to a hub without one back shows `pending`, never `refused`.
  - `TestLearnedNameDoesNotRestartLink`
  - `TestLinkRequestedActivity`
- [ ] Implement; `go test ./internal/mesh/ ./internal/app/ -race`; `make check`.
- [ ] Commit `feat(mesh): accept link requests from hubs that dial in (#77)`.

### Task 5: LAN discovery

**Files:**
- Create: `internal/mesh/discovery.go`, `internal/mesh/discovery_unix.go`, `internal/mesh/discovery_windows.go`, `internal/mesh/discovery_test.go`
- Modify: `internal/mesh/node.go`, `internal/app/ports.go`, `internal/app/mesh.go`

**Interfaces:**
- `const DiscoveryPort = 7300`
- `type Nearby struct{ ID, Name, Address, Version string; Seen time.Time }`
- `func (n *Node) Nearby() []Nearby`
- `func (n *Node) SetWeb(port int, lan bool)`
- `Options.Discovery` seam (socket factory and broadcast targets).
- Dynamic-address dialing uses nearby entries, and bad candidates are skipped for 5 minutes as in Design.

- [ ] Write failing tests:
  - `TestDiscoveryIgnoresSelfAndMalformed`: covers wrong magic, wrong v, bad JSON, bad ID, bad name, port 0 and 70000, a 600-byte packet.
  - `TestDiscoveryHostFromSource`
  - `TestNearbyExpiryAndCap`
  - `TestDiscoverySilentOnLoopbackOrOff`
  - `TestSpoofedCandidateMarkedBad`: inbound from the real key still connects.
  - `TestDynamicLinkDialsDiscoveredAddress`
  - `TestDiscoveryBindFailureIsLogged`
- [ ] Implement; `go test ./internal/mesh/ -race`; `GOOS=windows go vet ./...`; `make check`.
- [ ] Commit `feat(mesh): find other hubs on the local network (#77)`.

### Task 6: REST and CLI

**Files:**
- Modify: `internal/api/meshadmin.go`, `internal/app/meshadmin.go`, `cmd/benchhub/link.go`, `internal/app/meshadmin_e2e_test.go`, `cmd/benchhub/*_test.go`

**Interfaces:** the REST and CLI shapes in Design.

- [ ] Write failing tests:
  - `TestMeshAdminRequiresAdmin`: the new routes refuse non-admins and anything served over the mesh.
  - `TestAcceptUnknownRequest404`
  - `TestMalformedID400`
  - `TestIgnoreStopsRequests`
  - `TestAddIgnoredIDUnignores`
  - `TestMeshInfoHasNoKey`
  - CLI: `TestMeshPrintsStableID`, `TestLinkAddByID`, `TestLinkRmAmbiguousName`
- [ ] Implement; `make check`.
- [ ] Commit `feat(api): manage link requests and links by hub ID (#77)`.

### Task 7: Web UI

**Files:**
- Modify: `internal/webui/static/index.html`, `app.js`, `app.css`, `internal/webui/webui_test.go`

The Settings → Mesh layout follows the Design's Web section, in the existing magpie-style cards, chips and dialogs.

- [ ] Tests:
  - `TestMeshPageHasNoSecret`: no element id or visible text containing "secret" in the mesh section or the script.
  - the existing element-id test passes;
  - the add dialog, request card and discovery switch ids exist.
  - a user's page on the Users tab carries the owner's Boards note under the grants table: "Boards of other hubs are granted on those hubs: lab-b, lab-c.", hidden when no other hub is reached.
- [ ] Implement.
- [ ] Headless check with two hubs: the pending state, the request card, accepting, connected.
- [ ] `make check`.
- [ ] Commit `feat(web): link hubs from requests and nearby hubs (#77)`.

### Task 8: Docs

**Files:**
- Modify: `docs/mesh.md`, `docs/design.md` (Mesh section and trust table), `README.md` and `README.zh-CN.md` (mesh parts, together), `docs/mcp-tools.md` only if it mentions secrets.

`docs/mesh.md` must cover:
- setup in the page;
- setup on the command line;
- what an ID is;
- requests, and that comparing the ID before Add protects against an impostor on the LAN;
- that the mesh is always on, and the discovery switch;
- UDP 7300 in the firewall (Windows asks once);
- dynamic addresses;
- the new states;
- the trust model updated: no secrets, keys, the risk of accepting, `users` lists.

- [ ] Write; grep the docs for `secret`, `Rotate`, `--secret-stdin`, `mesh.id` and leave none that describe the old flow.
- [ ] Commit `docs: describe linking hubs by ID, requests and discovery (#77)`.
