# A mesh of hubs

Boards usually hang off several PCs, one benchhub per PC. Linking those hubs lets an agent connected to any one of them, and a person signed in to any one of them, use the boards of the others: a board of another hub is named `hub/board`, for example `lab-b/imx`, and works like a board of your own hub.

The hub a board is plugged into stays in charge of it. It decides who may see and do what, holds control, and writes the session log. The other hubs only carry requests. Each hub keeps working on its own: the mesh is something a hub joins, not something it depends on.

The design is in [the phase 3 spec](superpowers/specs/2026-12-05-hub-mesh-design.md).

## Setting up two hubs

Two hubs, `lab-a` and `lab-b`. `lab-b` listens on `192.0.2.20:7300`. A link uses the hub's web port, so there is no other port to open, but the hub that is dialed must listen where the other can reach it, not on `127.0.0.1` only (**Settings → Network**).

### In the browser

1. On `lab-a`, as an administrator (the browser on the bench PC is one), open **Settings → Mesh** and set **Name in the mesh** to `lab-a`. Lower-case letters, digits and `-`, up to 32. Other hubs know this hub by it.
2. Still there, click **Add a link**. **Other hub's name**: `lab-b`; **Its address**: `192.0.2.20:7300`. Leave **Secret from the other hub** empty and click **Add link**. `lab-a` makes a secret and shows it once, with a copy button. Copy it.
3. On `lab-b`, open **Settings → Mesh**, set its name to `lab-b`, and add a link: **Other hub's name** `lab-a`, the address empty (then `lab-b` waits for `lab-a` to dial; give it `lab-a`'s address and either side dials), and paste the secret.

Within a few seconds the link shows **connected** on both sides, and **Hubs reached** lists the other hub with its version.

### On the command line

The same, for hubs without a browser. Like `benchhub user`, these commands edit `benchhub.yaml`, so stop benchhub first (`link list` may run any time).

On `lab-a`:

```sh
benchhub mesh name lab-a
benchhub link add lab-b --address 192.0.2.20:7300
# link to lab-b added
# secret (shown once; on lab-b, run: benchhub link add lab-a --secret-stdin):
# <43 characters>
```

On `lab-b`, paste that secret and press Enter:

```sh
benchhub mesh name lab-b
benchhub link add lab-a --secret-stdin
```

Then start both hubs. `benchhub link list` shows the links, never their secrets; `benchhub link rm lab-b` removes one. `--users alice,claude` on `link add` limits the users the other hub may speak for here (see [The trust model](#the-trust-model)); without it, everyone.

### The secret

A link's secret is 32 random bytes that benchhub generates; a typed password is refused, because someone who recorded a handshake could guess it offline. Both sides of a link hold the same secret. It is stored only in `benchhub.yaml`, shown once when it is made, and never sent to a page, logged or put in an error. Copy it to the other hub over a channel you trust.

To replace it, click **Rotate secret** on the link in **Settings → Mesh**, or run `benchhub link secret lab-b`. The link goes down until the other hub has the new secret: paste it there into the **Edit** form of its link, or on the command line remove that link and add it again with `--secret-stdin`.

### More hubs

Every hub needs a name of its own, and each link is made on both of its ends. Links form a mesh with no centre: when `lab-a` is linked to `lab-b` and `lab-b` to `lab-c`, `lab-a` reaches the boards of `lab-c` through `lab-b`, and the page shows them as two hops away. A hub has at most 32 links, and a request passes at most 16 hubs.

Renaming a hub closes every link, because the other hubs know it by its name: each of them must change its link to the new name.

### In `benchhub.yaml`

```yaml
mesh:
  name: lab-a
  id: 3f9c0e...             # generated on the first start, never edited
  holder_grace: 2m          # 0s to 1h; see "When a link drops"
  links:
    - hub: lab-b            # the name the other hub presents
      address: 192.0.2.20:7300   # optional: without it this side only accepts
      secret: q0S...        # generated; never typed
      users: [alice, claude]     # who lab-b may speak for here; omitted: everyone
      off: false            # keeps the link configured but down
```

The ID tells two hubs of one name apart. It is not a secret.

## Naming boards: `hub/board`

- A board of another hub is `hub/board` everywhere: in the page, in REST paths, in MCP tool arguments and in client commands (`benchhub exec lab-b/imx uname -a`, `benchhub attach lab-b/imx`). In a URL the slash is escaped: `/api/v1/targets/lab-b%2Fimx/consoles/uart/read`.
- A bare name is always a board of the hub you are connected to. It never leaves the hub, and the rule that the board name may be left out when there is only one board counts this hub's boards only.
- A hub's own name as the prefix means its own board: `lab-a/imx` on `lab-a` is `imx`. So a name copied from any hub's list works on any hub.
- Every board of another hub is listed with its prefix, so a remote `imx` and a local `imx` are never confused.

The page lists this hub's boards first, then one group per hub it reaches ("lab-b", "1 hop"). `benchhub list` does the same, under a line such as `lab-b (1 hop)`. A hub that did not answer in time, or whose name two hubs claim, shows as a greyed group with the reason. A board of another hub has its consoles, power, probe, flashing, file transfer and timeline, all through your hub; its settings are on its own hub ("This board's settings are on lab-b.").

## Who may do what

### `access.mesh` and grants by name

Linking two hubs shows nobody's boards to the other hub until the boards' owner opens them. A board's `default` level is for its own hub's users only; users of other hubs get the board's `mesh` level, which is `none` unless set:

```yaml
targets:
  - name: imx
    access:
      default: view     # this hub's own signed-in users
      mesh: view        # users of other hubs without a grant; default none
      grants:
        - {user: bob, level: operate}   # bob, wherever he signs in
```

In the page this is **Users of other hubs** on the device's **Access** tab. A grant names a user, and applies to that user whichever linked hub they sign in to; the name does not have to be a user of this hub. The levels and their rules are the same as for local users (`none` hides the board, which then reads as not found; `forbidden` for what the level does not allow).

User names are meant to be unique across the team. A grant to `bob` is a grant to whoever a linked hub says is `bob`, which is why each link has a list of the users it may speak for (below).

### Who a user of another hub is

- A user arrives as `name@hub`, the hub they signed in to: the timeline and the session log say `alice@lab-a`, and the page shows that as the holder. Control is held by the name, so alice is one holder wherever she signs in.
- The person at another hub's bench PC (the browser that needs no login there) arrives as `local@<hub>`, for example `local@lab-a`. No user can be called that, so another hub never takes it for its own bench browser. It gets the board's `mesh` level.
- When the owning hub has a user of the same name, it takes that user's kind (person or agent) from its own user list, not from the other hub's word, so an agent cannot pass as a person there. For a name it does not know, it takes the kind the other hub gives.
- Administrator rights never cross a link. An administrator of `lab-a` is an ordinary user on `lab-b`, with the level `lab-b`'s boards give them, and no request over the mesh reaches the admin API, login, settings or updates. The Bluetooth permission does not cross either.
- Agents stay capped at `operate`, as on their own hub.
- An agent's tool switches apply on both hubs: those of the hub it is connected to (**Settings → AI tools** there), and those of the board's hub. An owner who keeps flashing off for agents keeps it off for every hub's agents.

## The trust model

- **Trust is hop by hop.** A hub believes which user a request is for only from a hub it has a link to, and only for the users that link's `users` list allows (everyone when the list is empty). A hub in the middle checks the same for its own neighbours, so each owner's list holds on the whole way behind it. A request a link may not carry is refused with `forbidden`, for example "lab-c does not let lab-b speak for alice here", and the refusal goes into the activity log: once per neighbour and user in 10 minutes, with the number of refusals left out since, so a page or an agent polling the board list does not crowd out the link events. Every request is still refused. The hub asking keeps such a refusal for a minute before it lists that hub's boards for the user again.
- **So a hub you link to can speak for any user its link allows**, including users signed in to hubs behind it, and it can announce routes to any hub name. Link only hubs whose owners you trust with those users, and narrow each link's `users` to the people and agents who need your boards from there. `local@lab-a` in a list is the person at `lab-a`'s bench PC. When you narrow a link, what that hub's users who are no longer on the list hold on your boards is released at once, with the entry "control released: lab-a may no longer speak for bob here" in the board's timeline.
- **Links are encrypted and authenticated.** A link is a WebSocket on the hub's web port with TLS 1.3 inside it, and both sides prove they hold the link's secret, bound to that TLS session. What a listener on the network sees is encrypted (only the hub name in the request that opens the link is in the clear), a man in the middle cannot complete a handshake, and a recorded session cannot be replayed. A handshake for a hub without a link, for a link that is off, and with a wrong secret all get the same answer. Failed handshakes slow down the next ones from the same address, as failed password logins do.
- **What it does not change.** Browsers and agents still reach their own hub over plain HTTP; the advice in [linux-service.md](linux-service.md) (an SSH tunnel, or a TLS reverse proxy) stands.
- **Never on the internet.** Links are for a LAN or a VPN, like the hubs themselves.

## What is not forwarded

These work only on the hub the hardware is plugged into. Sign in to that hub directly to use them:

- **Bluetooth LE.** The adapter belongs to its PC. The `ble_*` tools with another hub's board are refused ("Bluetooth is that of the hub you are connected to"), and the **Bluetooth** tab is always your own hub's adapter.
- **Your own debugger (GDB).** The page offers no GDB button for another hub's board, and its status over the mesh has no `gdb_port`; attach through that hub's SSH server ([debugging.md](debugging.md)).
- **SSH console logins.** `ssh -p 7322 alice+imx@<lab-b's PC>` works on `lab-b` itself; another hub does not pass SSH logins on.
- **Administration.** Devices, users, grants, settings, updates, serial port and relay listings of another hub. Each owner administers their own hub; `/api/v1/admin/…` is never forwarded.

## When things go wrong

| Code | HTTP | Meaning |
|---|---|---|
| `mesh_unreachable` | 502 | No route to that hub, or the link broke while the request was on it. The page says "The link to lab-b is down; reconnecting". Wait and retry; do not look for the board elsewhere. |
| `mesh_conflict` | 409 | Two hubs claim the name. The message names both IDs (their first 8 digits) and the hubs the claims came through. |
| `mesh_busy` | 503 | Too many requests at once on one link (256). Try again. |
| `mesh_loop` | 508 | A request came back to a hub it already passed, which can happen for a moment while routes change. Try again. |
| `forbidden` | 403 | A link does not let its hub speak for this user, or the board's access does not allow it. |

### `mesh_unreachable`

When a link drops, the side that has the other's address dials again, waiting from 1 s, doubling up to 60 s, between attempts. Each link's state is in **Settings → Mesh**: connected, dialing, waiting (for the next attempt, or for the other hub to dial), refused (a wrong secret, a hub without a link to this one, another protocol version; the last error says which) or off. A link whose other hub speaks another mesh protocol is refused; different benchhub versions only show a notice.

### `mesh_conflict`: two hubs of one name

benchhub never guesses which of two hubs called `lab-c` you meant, because a guess could send your keystrokes to the wrong board. When two IDs claim one name anywhere in the mesh, that name becomes unreachable everywhere with `mesh_conflict`, until one of them is renamed or its link removed. **Settings → Mesh** lists names in conflict first, and the activity log records it. A link from a hub that presents this hub's own name is refused at the handshake; if another hub of this hub's name turns up further away, this hub keeps serving its own boards and shows the conflict.

### When a link drops: the holder grace

- Calls in flight end at once. The caller gets `mesh_unreachable`, and on the owning hub the request's work stops: `exec`, `expect` and waits end. A probe flash or erase runs to completion, as when a person takes control, because stopping halfway would leave the chip half-written. A flash over the serial port (esptool) is stopped instead, and the chip may be left half-written: flash it again once the link is back.
- Control held by users of a hub the owner can no longer reach is **kept** for the holder grace, 2 minutes by default, so a short Wi-Fi drop does not cost an agent the board in the middle of a task. When the link comes back within that time, the control is still theirs.
- After the grace the owner releases it, with the entry "control released: lab-a unreachable for 2m" in the board's timeline.
- Set the grace in **Settings → Mesh** (**Keep control of users of an unreachable hub for**, from none to 1 hour) or as `mesh.holder_grace`, a duration from `0s` to `1h`. The usual idle release still applies.

## The activity log

Each hub keeps a log of its links: links up and down with the reason, refused handshakes (with the address and the hub name it claimed, never the secret or the proof), refused claims (at most one entry per neighbour and user in 10 minutes), names in conflict, and holders released after the grace. **Settings → Mesh** shows the recent entries under **Activity**; the file is `logs/_mesh/<YYYY-MM-DD>.jsonl`.

What users do on a board is in the session log of the hub the board is plugged into, as for local users, with the user written as `alice@lab-a`. The hubs in between log no operations: there is one record per board, where the board is.

## For agents

An agent's MCP server is its own hub; nothing changes in its setup. `list_targets` lists the boards of every reachable hub it may see, named `hub/board`, and ends with a line `unreachable hubs: …` for hubs that did not answer. Tools that take a board's `target` are passed to the hub that owns it, and its answer comes back as it gave it. The details are in [mcp-tools.md](mcp-tools.md#boards-of-other-hubs).

## Limits

- Hub names: 1 to 32 lower-case letters, digits or `-`, starting with a letter or digit.
- At most 32 links per hub, 16 hubs on a path, 256 routes from one neighbour, 256 open requests or console streams per link.
- A listing waits up to 3 s for each hub; a hub that has not answered by then is shown as not answering.
