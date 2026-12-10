# A mesh of hubs

[简体中文](zh-CN/mesh.md)

Boards usually hang off several PCs, one benchhub per PC, and each hub belongs to one person, its owner. Linking those hubs lets the owner of one hub, and the agents connected to it, use the boards that the other hubs share with it: a board of another hub is named `hub/board`, for example `lab-b/imx`, and works like a board of your own hub.

The hub a board is plugged into stays in charge of it. Its owner decides which hubs may see the board and what they may do, the hub holds control and writes the session log, and the other hubs only carry requests. Each hub keeps working on its own: the mesh is something a hub joins, not something it depends on.

The design is in [the phase 3 spec](superpowers/specs/2026-12-05-hub-mesh-design.md).

## Setting up two hubs

Two hubs, `lab-a` and `lab-b`, on one network: `lab-a` at `192.0.2.10`, `lab-b` at `192.0.2.20`. Both listen on port 7300 on the network, not on `127.0.0.1` only (**Settings → Network**), because a link uses the hub's web port and there is no other TCP port to open. You do not set anything up beforehand: every hub has a name and an ID from its first start, and links are made by ID, like pairing devices in Syncthing. One side adds the other, the other side confirms.

### In the browser

Sign in to both hubs as their owner (on a new hub, set the owner's password with its setup code first).

1. On `lab-a`, open **Settings → Mesh** and click **Add a hub**.
2. Under **Nearby hubs**, click **Add** next to `lab-b`. If `lab-b` is not listed (another subnet, a VPN, discovery off), type its ID under **Hub ID** instead, as `lab-b` shows it in its own **Settings → Mesh**, and its host and port under **Address (optional)**, `192.0.2.20:7300`, then click **Add hub**.
3. Either way a dialog shows the full ID of the hub you are adding. Compare it with the ID `lab-b` shows in its own **Settings → Mesh**: anyone on the LAN can announce a hub called `lab-b`, and a name marked "Another hub also calls itself lab-b" is one that two hubs present. Click **Add**. A hub picked from Nearby hubs is added without an address: discovery, and the address it last dialed from, find it (see [Dynamic addresses](#dynamic-addresses)).
4. `lab-a` now shows `lab-b` as "Waiting for lab-b to accept this hub", in amber. That is not a failure: `lab-b` has not answered yet.
5. On `lab-b`, a dot appears on the **Settings** tab. In **Settings → Mesh**, a card at the top says "lab-a wants to link with this hub", with its address and ID. Compare that ID with the one `lab-a` shows in its own **Settings → Mesh** (see [Requests](#requests-and-the-id-you-compare)), then click **Add**. A dialog repeats the ID; click **Add** there too.

Within a few seconds the link shows **Connected** on both sides, and **Hubs reached** lists the other hub with its version. `lab-b` needs no address for `lab-a`: it learns where `lab-a` is from the request.

A link shares no board. Each hub still sees only its own boards until an owner opens one to the other hub on the board's **Sharing** tab (see [Who may do what](#who-may-do-what)).

Each hub can rename itself in **Settings → Mesh** under **Name in the mesh**: lower-case letters, digits and `-`, up to 32. Until then it has a name made from its host name. A hub always has a name: an empty one is refused. Other hubs know a hub by its ID and show whatever name it presents.

### On the command line

The same, for hubs without a browser. Like `benchhub agent`, these commands edit `benchhub.yaml`, so stop benchhub first. `benchhub link list` may run any time, and so may `benchhub mesh` once the hub has an ID: run on a file with no key yet, it writes the key into the file first, which is refused while benchhub runs.

On each hub, print its name and ID. The first run makes the hub's key, so the ID is the one the hub will use. It also gives the hub a name, which `link add` needs:

```sh
benchhub mesh
# name: lab-b
# id: 91d2-5c07-e8b3-4f16-a2d9-7704-bb3e-c5a8
benchhub mesh name lab-b    # optional: choose the name
```

On `lab-a`, add `lab-b` by the ID `lab-b` printed, and its address if it has a fixed one:

```sh
benchhub link add 91d2-5c07-e8b3-4f16-a2d9-7704-bb3e-c5a8 --address 192.0.2.20:7300
# link to hub 91d2-5c07-e8b3-4f16-a2d9-7704-bb3e-c5a8 added
```

Start both hubs. `lab-b` then shows a request from `lab-a` in its page: click **Add** there. (To skip the click, run `benchhub link add <lab-a's ID>` on `lab-b` too, before starting it: each side having added the other is a link.) `link add` of an ID this hub ignores lifts the ignore, as **Add a hub** does.

Also available:

```sh
benchhub link list          # ID, name, address or "dynamic", off
benchhub link rm lab-b      # by name or by ID
```

`link rm` takes a name or an ID; when two links have the same name it asks for the ID.

### What an ID is

Every hub makes an Ed25519 key on its first start and keeps it as `mesh.key` in `benchhub.yaml`. Its **ID** is the first 16 bytes of the SHA-256 of the public key, 32 hex digits, shown in groups of four: `3f9c-0e12-7a4b-95d1-c08e-2b6f-41a7-d3e0`. The hub proves it holds the key in every handshake, so nobody else can present that ID.

- The ID is not a secret. Give it to the other hub's owner in any way you like, and compare it by eye: the **Copy** button on **Settings → Mesh** copies it. Input accepts dashes, spaces and upper case.
- The key is a secret. It is only in `benchhub.yaml`, never in a page, a log or an error. Keep that file private, as you do for its tokens.
- A copy of `benchhub.yaml` on another PC is the same hub. To make a copy a hub of its own, remove `mesh.key` from the copy before it starts, and it gets a key and ID of its own. A hub that was linked to the old ID and dials the copy gets "the hub at … has another ID" and must add the new ID.
- A name is only what a hub calls itself: it can be changed, and anyone can claim any name. Trust, and what a board is shared with, belong to the ID.

### Requests and the ID you compare

A hub with no link to the one that dials it is not turned away blindly: it is told "pending", and records a **request** in memory with the name the dialer gave, the address it came from and its ID. Requests are shown in **Settings → Mesh**, above everything else, and as a dot on the **Settings** tab, to the owner only. Add or **Ignore** each one.

- **Compare the ID before you click Add.** The name and address of a request are only what the dialer said, and anyone on your LAN can call themselves `lab-a`. The ID is derived from the key, so it cannot be copied. Open **Settings → Mesh** on the real `lab-a` (or run `benchhub mesh` there) and check that its ID is the one in the request. If it is not, **Ignore** it.
- A hub you add is dialed with the ID you added, and a hub at that address that has another key is refused before it hears anything. The link shows **Unreachable** with "the hub at 192.0.2.30:7300 has another ID (…)". That protects you only when the ID is the right one: one typed from what the other hub's owner gave you is, but one from **Nearby hubs** is only what a broadcast said, and anyone on the LAN can announce their own key under the name `lab-b`. So the dialog that adds a hub shows its full ID: compare it with the other hub's **Settings → Mesh** before you click **Add**, as you do for a request. The short ID in the list (8 digits) is not enough to tell two keys apart.
- **Add** makes the link and dials the requester at once; the dial still checks the ID. **Ignore** drops the request and adds the ID to `mesh.ignored`: from then on that hub is refused, with the reason "this hub does not accept links from it", and records no request. Adding the ID by hand under **Add a hub**, or with `benchhub link add`, undoes it. Up to 256 hubs are ignored; ignoring one more drops the one ignored longest ago.
- A hub keeps asking while it is waiting, so a request you did not answer reappears after it expires (15 minutes after the last attempt) and after a restart. At most 16 requests are kept, 2 per address; the first stay. Each new request is one line in the activity log ("lab-a (ID 3f9c0e12) at 192.0.2.10 asks to link with this hub"), and, like a failed login, it slows down the next handshakes from that address.

### Mesh always on, and discovery

There is no switch for the mesh itself. Every hub accepts link handshakes and records requests; a hub nobody links to only ever shows a request or nothing. What the **Show this hub to other hubs on the local network** switch controls is whether this hub announces itself, and listens for others, on the LAN.

- Discovery is on by default, and runs only while the web server listens on a network address (**Settings → Network → Listen on**, not "this computer only"). The switch is in **Settings → Mesh**, under **This hub**; change it and click **Save**.
- A hub announces its ID, name, web port and version by UDP broadcast, at start and about every 30 s. Listening hubs show what they hear under **Nearby hubs** in **Add a hub**, for 90 s after the last announcement; one host on the LAN is listed at most twice, however many hubs it announces. Announcements are only hints: they link nothing, a link needs each side to add the other, and adding a nearby hub asks you to compare its full ID first. They reach only the local subnet; across subnets or a VPN add the hub by its ID and address.
- The port is always **UDP 7300**, whatever the web port is. Where a firewall is on, allow UDP 7300 in for benchhub. Windows asks once, the first time discovery starts, whether to allow benchhub through its firewall: allow it on private networks. If the port cannot be opened, or nothing can be sent, the hub carries on and says so once in the activity log; links with an address still work.

### Dynamic addresses

A link's **Address** is optional. Without one the link is "dynamic", and a hub's address may change (DHCP, a laptop on Wi-Fi) without anyone editing a link. A side with no address tries, in order:

1. the configured address, if any;
2. the address the other hub last connected from (its source IP, with the web port it presented);
3. the hubs heard by discovery under that ID, the four heard last.

A hub whose web page listens on this computer only (**Settings → Network**) presents no web port to hubs on other machines, because they could not dial it there. Such a hub's request has no address, and **Add** on the other side does not dial it back: the link comes up when it asks again, within a few seconds.

A dynamic link with none of these yet shows **Waiting to be dialed**: it waits for the other hub to dial in, or to be heard on the LAN. Give a link an address on both sides and either side can dial; the link is made by whichever gets there first.

### The states of a link

| State | Meaning |
|---|---|
| Connected | The link is up. |
| Connecting | A dial is in flight. |
| Waiting for lab-b to accept this hub | The other hub answered "pending": it has no link to this hub yet and shows a request. Not a failure. This hub asks again every 5 s for the first 10 minutes, then every 30 s, so the link comes up soon after the other side clicks **Add**. |
| Waiting to be dialed | A link with no address known yet. |
| Unreachable | Nobody answered at the address, or the hub there has another ID, or TLS failed. The last error is under the state. Tried again from 1 s, doubling to 60 s. |
| Refused | The other hub answered "refused", with its reason: the link is off there, it ignores this hub, another mesh protocol, a name it may not have (this hub's own, or one another linked hub already presents). Tried again like Unreachable. |
| Link off | The link is kept in the file but down (**Keep the link down for now** in its **Edit** form). |

A hub refused because another linked hub presents the same name does not retry every second: it backs off from 1 s up to 60 s like any other refusal. Rename one of them (or remove one link) to end it.

### More hubs

Links form a mesh with no centre: when `lab-a` is linked to `lab-b` and `lab-b` to `lab-c`, `lab-a` reaches the boards of `lab-c` through `lab-b`, and the page shows them as two hops away. A request for a hub that is not linked directly goes through an end-to-end tunnel: the hubs in between carry its bytes, but cannot read them or speak for either end (see [The trust model](#the-trust-model)). A hub has at most 32 links, and a request passes at most 16 hubs. Each link is added on both of its ends, as above.

Renaming a hub closes every link, because the other hubs keep routes by the name its neighbours know. The links come back by themselves, and the other hubs learn the new name when they do; nobody has to edit a link. A link's name is only learned: it shows what the other hub presented last. Boards are shared by ID, so a renamed hub keeps what was shared with it, and control it holds stays its own.

### Editing a link

**Edit** on a link changes its address (**Its address**) and whether it is down (**Keep the link down for now**); **Save link** applies it and restarts the link.

### In `benchhub.yaml`

```yaml
mesh:
  name: lab-a
  key: Zk3...               # generated on the first start; a secret, never edited or shared
  discovery: true           # false: do not announce or listen on the LAN; omitted: on
  holder_grace: 2m          # 0s to 1h; see "When a link drops"
  ignored:                  # hubs that may not ask again (up to 256 IDs; the oldest goes first)
    - 5a07c3e19b2d48f6a1c0d7e3b9f2486c
  links:
    - id: 91d25c07e8b34f16a2d97704bb3ec5a8   # the other hub's ID
      name: lab-b           # what it called itself last; learned, may be left out
      address: 192.0.2.20:7300   # optional: without it the link is dynamic
      off: false            # keeps the link configured but down
```

An older mesh section that names hubs instead of IDs is refused at start, with a message telling you to remove its `id` and its links and add the hubs again. A file from the releases with several users per hub loads: the first start drops the links' `users` lists and the `renames`, `applied`, `known_hubs`, `seen_versions` and `directory_version` entries, and saves the file without them.

## Naming boards: `hub/board`

- A board of another hub is `hub/board` everywhere: in the page, in REST paths, in MCP tool arguments and in client commands (`benchhub exec lab-b/imx uname -a`, `benchhub attach lab-b/imx`). In a URL the slash is escaped: `/api/v1/targets/lab-b%2Fimx/consoles/uart/read`.
- A bare name is always a board of the hub you are connected to. It never leaves the hub, and the rule that the board name may be left out when there is only one board counts this hub's boards only.
- A hub's own name as the prefix means its own board: `lab-a/imx` on `lab-a` is `imx`. So a name copied from any hub's list works on any hub.
- Every board of another hub is listed with its prefix, so a remote `imx` and a local `imx` are never confused.

The page lists this hub's boards first, then one group per hub it reaches ("lab-b", "1 hop"). In the device list on the left, clicking a group's head folds its boards away and shows how many it holds; clicking again shows them. The browser remembers which groups are folded. `benchhub list` does the same, under a line such as `lab-b (1 hop)`. A hub that did not answer in time, or whose name two hubs claim, shows as a greyed group with the reason. A board of another hub has its consoles, power, probe, flashing, file transfer and timeline, all through your hub; its settings are on its own hub ("This board's settings are on lab-b.").

## Who may do what

### Sharing a board with other hubs

Linking two hubs shows neither hub's boards to the other. A board's owner opens it on the device's **Sharing** tab, which says what this hub's agents may do on it and what other hubs may:

- **This hub's AI agents may**: none, view or operate (the default). This hub's owner always manages every board.
- **Other hubs**: one row for each hub this one reaches now, by its name and the first 8 digits of its ID, and one for each hub the board is shared with that is not reached now, under the name it had when last seen. Each row is **as all other hubs**, or its own level: none, view, operate or manage.
- **All other hubs**: the level of every hub that has no row of its own. The default is none.

In `benchhub.yaml`:

```yaml
targets:
  - name: imx
    agents: view            # this hub's agents; omitted: operate
    share:
      hubs:
        - {hub: 91d25c07e8b34f16a2d97704bb3ec5a8, name: lab-b, level: operate}
        - {hub: 5e1d0a7c2b9f4e83a6c1d0f7b2e94a58, name: lab-c, level: none}
      others: view          # every other hub; omitted: none
```

A level given to a hub is for its owner and for its agents, and its agents never get more than `operate`. A hub's own row wins over `others`, also when it is lower: `lab-c` above sees nothing although every other hub may view. The levels are those of the board's own hub: `none` hides the board, which then reads as not found; `view` watches the consoles, the status and the logs; `operate` also acquires free control and writes, switches power, flashes and connects; `manage` also takes control from whoever holds it. A call the level does not allow fails with `forbidden`.

A share names the hub by its ID. `name` is only a label: benchhub sets it to the name the hub presents whenever it reaches it, so a renamed hub keeps its share and the tab shows its new name within a few seconds. A share with this hub's own ID is refused, and so is `manage` for this hub's agents.

A save takes effect at once and leaves the device running: its ports, streams and history stay. Whoever loses the right to operate the board loses the control they hold on it, with "control released: access changed" in the board's timeline. When two people edit the sharing of one device at the same time, the second save is refused with "the sharing of this device changed since you opened it; reopen the device", so it cannot undo the first.

**Upgrading.** Earlier releases had several users per hub, grants per user and per console, and grants to `name@hub` and `name@*`. The first start of this release converts the file once: the first administrator who is a person becomes the owner, with the same password, token and SSH keys; each agent keeps its name and token and gets an ID; other people and every grant are dropped; a board's `access.mesh` level becomes its `share.others`, and its `agents` level the most any agent could do on it before, at most operate (view on a board without an `access` block). Each change is a warning in the log. Share the boards with the other hubs again on their **Sharing** tabs. This release speaks mesh protocol 4 and earlier ones speak 3 or 2, so a hub of an earlier release does not link to it: the link shows **Refused** with "another mesh protocol (…)", naming the protocol of the hub that refused. Upgrade every hub of a mesh together.

### Who a caller of another hub is

- A request from another hub is for that hub's owner or for one of its agents. It comes from the hub whose key the link, or the tunnel it came through, proved (see [The trust model](#the-trust-model)): which hub it is from is never something another hub says. It carries whether it is the owner or an agent, the agent's ID, and the names of the hub and of the caller, which are only shown. The timeline and the session log name the caller with their hub: `claude@lab-a` for an agent, `lab-a@lab-a` for an owner who kept the default name, which is the hub's. The page shows that owner as just `lab-a`.
- Control is held by who the caller is, not by name: the kind, the agent's ID and the hub's ID. A caller keeps the control they hold when their hub or the agent is renamed, and two agents called `claude` on two hubs are two holders.
- Owner rights never cross a link. The owner of `lab-a` has on `lab-b`'s boards the level `lab-b` shares with `lab-a`, and no request over the mesh reaches the admin API, login, settings or updates. Nobody of another hub may use the bench's Bluetooth adapter.
- An agent's tool switches apply on both hubs: those of the hub it is connected to (**Settings → AI tools** there), and those of the board's hub. An owner who keeps flashing off for agents keeps it off for every hub's agents.
- An agent removed on its own hub, or given a new token there, can no longer reach anything, and its hub tells every hub it reaches, over the link or the tunnel, so the note is known to come from the agent's own hub. Those hubs release at once the control the agent holds on their boards, with "control released: the agent was removed or got a new token on lab-a" in the board's timeline, and end its console streams. A hub that is not reached at that moment is told when it is reached again, for as long as the agent's own hub's idle release (`agent_idle_release`, 10 minutes by default); after that, that hub's own idle release has freed the board anyway. With its new token the agent works again at once.

## The trust model

- **Every request is from the hub whose key was proved.** A request that comes over a link is for the owner or the agents of the hub at its other end, whose key the link's handshake proved, whatever the request says. A request for a hub that is not linked directly goes through a **tunnel**: the hub asking opens a stream on its link to the next hub on the way and asks for a tunnel to the other hub's ID; each hub on the way opens the next hop by its routes and passes the bytes on, both ways. The two ends then run the handshake of a link over the tunnel, mutual TLS 1.3 with their keys: the hub of the board learns the key of the hub asking, and the hub asking checks that it reached the hub of that ID before it says anything. So the hub of the board serves the requests as from the hub it saw the key of, as over a link. The hubs in between see only encrypted bytes: they can drop a tunnel, but they cannot read it, change it, or speak for either end. One tunnel carries every request of one hub to another, and closes after a minute without requests; the end closes one that has carried nothing for two minutes. Only the hub that opened a tunnel sends requests through it.
- **What a hub on the way checks.** It carries a tunnel only over a link that is on, to a hub it has a route to, not back to the neighbour that asked (`mesh_loop`) and not past 16 hubs. It needs no rights on either end: what goes through is between them. Each tunnel takes one of the 256 streams of every link it passes, and a tunnel carries at most 256 requests or console streams at once, like a link. The tunnels one neighbour asked for may take at most half of the streams of the link they go on over (`mesh_busy` past them), so one neighbour cannot make that link busy for every other. A refused tunnel goes into the hub's activity log once per neighbour and reason in 10 minutes, with the number of refusals left out since.
- **What the end of a tunnel checks.** The hub at the end takes a tunnel from a hub that has another ID and name than its own, is not the neighbour that brought it (a neighbour uses its link), speaks the same protocol, is not ignored there, and has a route there. It needs no link to that hub. It shows the hub by the name its routes give it, not by the name it presents in the tunnel. It keeps one tunnel per hub, a new one replacing the old, at most 256, and at most 64 brought by one neighbour, so that a neighbour that announces made-up hubs and opens a tunnel as each takes a share only. When a limit is reached, a new tunnel takes the place of the one that has carried nothing longest; only when every one carries a request is the new one refused ("too many tunnels"). The tunnels of a hub you **Ignore** end at once. A hub whose tunnel was refused keeps the refusal for a minute before it lists that hub's boards again.
- **Accepting a request is the decision to trust.** A hub you link to speaks for itself only, and so does every hub you reach through it. A board shared with `lab-c`, which this hub reaches only through `lab-b`, is open to `lab-c`'s owner and agents; `lab-b` carries their requests and cannot make its own pass for theirs. A board whose **All other hubs** level is above none is open to every hub that reaches yours, linked to it or not. Link only hubs whose owners you trust, compare the ID before you click **Add**, and share each board with the hubs that need it rather than with all other hubs. **Remove** a link, or **Ignore** a hub, to end the trust.
- **What a neighbour can and cannot forge.** Routes are not signed: a linked hub can announce routes to any hub name and ID and win the route to a hub behind it. Then it carries that hub's tunnels, or drops them; it still cannot read them or answer in that hub's place, because the hub asking checks the key at the end. It cannot present another hub's ID, on its own link or through a tunnel, because every handshake checks the key, and it cannot claim this hub's ID.
- **No secrets are shared.** Hubs know each other by the hash of a public key, the ID; nothing a hub gives another can be used to impersonate either of them, and nothing needs to be copied between hubs but a public ID. A hub's private key never leaves its `benchhub.yaml`. Tokens and passwords never cross a link.
- **Links are encrypted and authenticated.** A link is a WebSocket on the hub's web port with mutual TLS 1.3 inside it. Each side presents a certificate of its key, and the ID is the hash of that key, so each side knows whose key the other holds. A hub that dials checks the ID of the hub it reaches before it says anything, so a hub at that address with another key learns nothing. What a listener on the network sees is encrypted; a man in the middle without a linked hub's key cannot take its place, and a recorded session cannot be replayed. Only a hub the acceptor has a link to, that is on, reaches a session; any other gets "pending" or "refused" and no session. Failed handshakes and new requests slow down the next ones from the same address, as failed password logins do.
- **Discovery is a hint.** What a LAN broadcast says (a name, an ID, a port) can be said by anyone on the LAN, and it only fills the **Nearby hubs** list. It links nothing and proves nothing: adding a nearby hub shows its full ID to compare with that hub's own **Settings → Mesh**, and the ID decides.
- **What it does not change.** Browsers and agents still reach their own hub over plain HTTP; the advice in [linux-service.md](linux-service.md) (an SSH tunnel, or a TLS reverse proxy) stands.
- **Never on the internet.** Links are for a LAN or a VPN, like the hubs themselves.

## What is not forwarded

These work only on the hub the hardware is plugged into. Sign in to that hub directly to use them:

- **Bluetooth LE.** The adapter belongs to its PC. The `ble_*` tools with another hub's board are refused ("Bluetooth is that of the hub you are connected to"), and the **Bluetooth** tab is always your own hub's adapter.
- **Your own debugger (GDB).** The page offers no GDB button for another hub's board, and its status over the mesh has no `gdb_port`; attach through that hub's SSH server ([debugging.md](debugging.md)).
- **SSH console logins.** `ssh -p 7322 imx@<lab-b's PC>` works on `lab-b` itself, for `lab-b`'s owner and agents; another hub does not pass SSH logins on.
- **Administration.** Devices and their sharing, agents, settings, updates, serial port and relay listings of another hub. Each owner administers their own hub; `/api/v1/admin/…` is never forwarded.

## Probe cores on other hubs

A board of another hub whose J-Link reaches several cores (`cores` in `list_targets`) takes `core` on the probe tools like a local one; over REST a core is a path, `…/probe/cores/<core>/…`. A hub older than 0.11.0 does not know cores: your hub answers `no_such_core` ("hub lab-b does not support cores; update it") instead of letting the call reach that board's main core. The other way round, a hub refuses an agent's flash or erase on a core when the agent's own hub is older than 0.11.0 (`tool_off`), because that hub may not have checked its owner's flash setting for the core routes. Update both hubs.

## When things go wrong

| Code | HTTP | Meaning |
|---|---|---|
| `mesh_unreachable` | 502 | No route to that hub, or the link broke while the request was on it. The page says "The link to lab-b is down; reconnecting". Wait and retry; do not look for the board elsewhere. |
| `mesh_conflict` | 409 | Two hubs claim the name. The message names both IDs (their first 8 digits) and the hubs the claims came through. |
| `mesh_busy` | 503 | Too many requests at once on one link (256). Try again. |
| `mesh_loop` | 508 | A tunnel would go back to the hub it came from, or pass more than 16 hubs, which can happen for a moment while routes change. Try again. |
| `forbidden` | 403 | The hub at the end of the tunnel refused it, or a hub that answered on the way is not the hub asked for (see [The trust model](#the-trust-model)), or the board is not shared with your hub at a level that allows it. |

### `mesh_unreachable`

When a link drops, the side that has an address for the other (see [Dynamic addresses](#dynamic-addresses)) dials again, waiting from 1 s, doubling up to 60 s, between attempts. Each link's state is in **Settings → Mesh** (see [The states of a link](#the-states-of-a-link)); the last error says why a link is unreachable or refused. A link whose other hub speaks another mesh protocol is refused; different benchhub versions only show a notice.

### `mesh_conflict`: two hubs of one name

benchhub never guesses which of two hubs called `lab-c` you meant, because a guess could send your keystrokes to the wrong board. When two IDs claim one name anywhere in the mesh, that name becomes unreachable everywhere with `mesh_conflict`, until one of them is renamed or its link removed. **Settings → Mesh** lists names in conflict first, and the activity log records it. A link from a hub that presents this hub's own name is refused at the handshake, and so is a second linked hub that presents the name of one that is already up ("two linked hubs present the name lab-c"); the refused hub backs off rather than retrying every second. If another hub of this hub's name turns up further away, this hub keeps serving its own boards and shows the conflict.

### When a link drops: the holder grace

- Calls in flight end at once. The caller gets `mesh_unreachable`, and on the owning hub the request's work stops: `exec`, `expect` and waits end. A flash or erase, through the probe or over the serial port (esptool), runs to completion, as when a person takes control, because stopping halfway would leave the chip half-written, and the chip is reset when it finishes; the caller does not get its result, so check the console once the link is back.
- Control held by the owner or agents of a hub that the board's hub can no longer reach is **kept** for the holder grace, 2 minutes by default, so a short Wi-Fi drop does not cost an agent the board in the middle of a task. When the link comes back within that time, the control is still theirs.
- After the grace the board's hub releases it, with the entry "control released: lab-a unreachable for 2m" in the board's timeline.
- Set the grace in **Settings → Mesh** (**Keep control held from an unreachable hub for**, from none to 1 hour) or as `mesh.holder_grace`, a duration from `0s` to `1h`. The usual idle release still applies.

## The activity log

Each hub keeps a log of its links: links up and down with the reason, refused handshakes (with the address and the hub name and ID it presented), link requests, discovery problems, refused tunnels (at most one entry per neighbour and reason in 10 minutes), names in conflict, holders released after the grace, and agents of other hubs released because their hub removed them or gave them a new token. **Settings → Mesh** shows the recent entries under **Activity**; the file is `logs/_mesh/<YYYY-MM-DD>.jsonl`.

What callers of other hubs do on a board is in the session log of the hub the board is plugged into, as for its own owner and agents, with the caller written as `claude@lab-a`. The hubs in between log no operations: there is one record per board, where the board is.

## For agents

An agent's MCP server is its own hub; nothing changes in its setup. `list_targets` lists the boards of every reachable hub it may see, named `hub/board`, and ends with a line `unreachable hubs: …` for hubs that did not answer; with `hub` or `local` it asks only that hub, or none. Tools that take a board's `target` are passed to the hub that owns it, and its answer comes back as it gave it. The details are in [mcp-tools.md](mcp-tools.md#boards-of-other-hubs).

## Limits

- Hub names: 1 to 32 lower-case letters, digits or `-`, starting with a letter or digit.
- At most 32 links per hub, 16 hubs on a path, 256 routes from one neighbour, 256 open requests or console streams per link.
- A listing waits up to 3 s for each hub; a hub that has not answered by then is shown as not answering.
