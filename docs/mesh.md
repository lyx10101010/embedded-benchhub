# A mesh of hubs

[简体中文](zh-CN/mesh.md)

Boards usually hang off several PCs, one benchhub per PC. Linking those hubs lets an agent connected to any one of them, and a person signed in to any one of them, use the boards of the others: a board of another hub is named `hub/board`, for example `lab-b/imx`, and works like a board of your own hub.

The hub a board is plugged into stays in charge of it. It decides who may see and do what, holds control, and writes the session log. The other hubs only carry requests. Each hub keeps working on its own: the mesh is something a hub joins, not something it depends on.

The design is in [the phase 3 spec](superpowers/specs/2026-12-05-hub-mesh-design.md).

## Setting up two hubs

Two hubs, `lab-a` and `lab-b`, on one network: `lab-a` at `192.0.2.10`, `lab-b` at `192.0.2.20`. Both listen on port 7300 on the network, not on `127.0.0.1` only (**Settings → Network**), because a link uses the hub's web port and there is no other TCP port to open. You do not set anything up beforehand: every hub has a name and an ID from its first start, and links are made by ID, like pairing devices in Syncthing. One side adds the other, the other side confirms.

### In the browser

You need an administrator on both hubs, signed in to each (on a new hub, create the first one with its setup code).

1. On `lab-a`, open **Settings → Mesh** and click **Add a hub**.
2. Under **Nearby hubs**, click **Add** next to `lab-b`. If `lab-b` is not listed (another subnet, a VPN, discovery off), type its ID under **Hub ID** instead, as `lab-b` shows it in its own **Settings → Mesh**, and its host and port under **Address (optional)**, `192.0.2.20:7300`, then click **Add hub**.
3. Either way a dialog shows the full ID of the hub you are adding. Compare it with the ID `lab-b` shows in its own **Settings → Mesh**: anyone on the LAN can announce a hub called `lab-b`, and a name marked "Another hub also calls itself lab-b" is one that two hubs present. Fill in **Users it may speak for here** (empty for everyone; see [The trust model](#the-trust-model)) and click **Add**. A hub picked from Nearby hubs is added without an address: discovery, and the address it last dialed from, find it (see [Dynamic addresses](#dynamic-addresses)).
4. `lab-a` now shows `lab-b` as "Waiting for lab-b to accept this hub", in amber. That is not a failure: `lab-b` has not answered yet.
5. On `lab-b`, a dot appears on the **Settings** tab. In **Settings → Mesh**, a card at the top says "lab-a wants to link with this hub", with its address and ID. Compare that ID with the one `lab-a` shows in its own **Settings → Mesh** (see [Requests](#requests-and-the-id-you-compare)), then click **Add**. A dialog repeats the ID and asks **Users it may speak for here**; leave it empty for everyone, or limit it (see [The trust model](#the-trust-model)), and click **Add**.

Within a few seconds the link shows **Connected** on both sides, and **Hubs reached** lists the other hub with its version. `lab-b` needs no address for `lab-a`: it learns where `lab-a` is from the request.

Each hub can rename itself in **Settings → Mesh** under **Name in the mesh**: lower-case letters, digits and `-`, up to 32. Until then it has a name made from its host name. A hub always has a name: an empty one is refused. Other hubs know a hub by its ID and show whatever name it presents.

### On the command line

The same, for hubs without a browser. Like `benchhub user`, these commands edit `benchhub.yaml`, so stop benchhub first. `benchhub link list` may run any time, and so may `benchhub mesh` once the hub has an ID: run on a file with no key yet, it writes the key into the file first, which is refused while benchhub runs.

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
benchhub link list          # ID, name, address or "dynamic", users or "everyone", off
benchhub link rm lab-b      # by name or by ID
```

`--users alice,claude` on `link add` limits the users the other hub may speak for here (see [The trust model](#the-trust-model)); without it, everyone. `link rm` takes a name or an ID; when two links have the same name it asks for the ID.

### What an ID is

Every hub makes an Ed25519 key on its first start and keeps it as `mesh.key` in `benchhub.yaml`. Its **ID** is the first 16 bytes of the SHA-256 of the public key, 32 hex digits, shown in groups of four: `3f9c-0e12-7a4b-95d1-c08e-2b6f-41a7-d3e0`. The hub proves it holds the key in every handshake, so nobody else can present that ID.

- The ID is not a secret. Give it to the other hub's administrator in any way you like, and compare it by eye: the **Copy** button on **Settings → Mesh** copies it. Input accepts dashes, spaces and upper case.
- The key is a secret. It is only in `benchhub.yaml`, never in a page, a log or an error. Keep that file private, as you do for its tokens.
- A copy of `benchhub.yaml` on another PC is the same hub. To make a copy a hub of its own, remove `mesh.key` from the copy before it starts, and it gets a key and ID of its own. A hub that was linked to the old ID and dials the copy gets "the hub at … has another ID" and must add the new ID.
- A name is only what a hub calls itself: it can be changed, and anyone can claim any name. Trust belongs to the ID.

### Requests and the ID you compare

A hub with no link to the one that dials it is not turned away blindly: it is told "pending", and records a **request** in memory with the name the dialer gave, the address it came from and its ID. Requests are shown in **Settings → Mesh**, above everything else, and as a dot on the **Settings** tab, to administrators only. Add or **Ignore** each one.

- **Compare the ID before you click Add.** The name and address of a request are only what the dialer said, and anyone on your LAN can call themselves `lab-a`. The ID is derived from the key, so it cannot be copied. Open **Settings → Mesh** on the real `lab-a` (or run `benchhub mesh` there) and check that its ID is the one in the request. If it is not, **Ignore** it.
- A hub you add is dialed with the ID you added, and a hub at that address that has another key is refused before it hears anything. The link shows **Unreachable** with "the hub at 192.0.2.30:7300 has another ID (…)". That protects you only when the ID is the right one: one typed from what the other hub's administrator gave you is, but one from **Nearby hubs** is only what a broadcast said, and anyone on the LAN can announce their own key under the name `lab-b`. So the dialog that adds a hub shows its full ID: compare it with the other hub's **Settings → Mesh** before you click **Add**, as you do for a request. The short ID in the list (8 digits) is not enough to tell two keys apart.
- **Add** makes the link, with the users you chose, and dials the requester at once; the dial still checks the ID. **Ignore** drops the request and adds the ID to `mesh.ignored`: from then on that hub is refused, with the reason "this hub does not accept links from it", and records no request. Adding the ID by hand under **Add a hub**, or with `benchhub link add`, undoes it. Up to 256 hubs are ignored; ignoring one more drops the one ignored longest ago.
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

Links form a mesh with no centre: when `lab-a` is linked to `lab-b` and `lab-b` to `lab-c`, `lab-a` reaches the boards of `lab-c` through `lab-b`, and the page shows them as two hops away. A hub has at most 32 links, and a request passes at most 16 hubs. Each link is added on both of its ends, as above.

Renaming a hub closes every link, because the other hubs keep routes by the name its neighbours know. The links come back by themselves, and the other hubs learn the new name when they do; nobody has to edit a link. A link's name is only learned: it shows what the other hub presented last.

### Editing a link

**Edit** on a link changes its address (**Its address**), its users (**Users it may speak for here**) and whether it is down (**Keep the link down for now**); **Save link** applies it. Changing the users does not drop the link: it applies from the next request, and when you narrow the list, what that hub's users who are no longer allowed hold on your boards is released at once. Changing the address, or turning the link off, restarts it.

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
      users: [alice, claude]     # who lab-b may speak for here; omitted: everyone
      off: false            # keeps the link configured but down
  # Kept by benchhub, not edited (see "Other hubs' users, and renames that follow"):
  renames:                  # this hub's last 64 user renames, which other hubs follow
    - {seq: 1, from: bob, to: robert}
  applied: {91d25c07e8b34f16a2d97704bb3ec5a8: 4}       # by hub ID: its last rename applied here
  known_hubs: {91d25c07e8b34f16a2d97704bb3ec5a8: lab-b} # by hub ID: its name, for hub renames
  seen_versions: {91d25c07e8b34f16a2d97704bb3ec5a8: 1764979200123} # by hub ID: its directory's version when grants last moved
  directory_version: 1764979200456 # this hub's own, larger after every save
```

An older mesh section that names hubs instead of IDs is refused at start, with a message telling you to remove its `id` and its links and add the hubs again.

## Naming boards: `hub/board`

- A board of another hub is `hub/board` everywhere: in the page, in REST paths, in MCP tool arguments and in client commands (`benchhub exec lab-b/imx uname -a`, `benchhub attach lab-b/imx`). In a URL the slash is escaped: `/api/v1/targets/lab-b%2Fimx/consoles/uart/read`.
- A bare name is always a board of the hub you are connected to. It never leaves the hub, and the rule that the board name may be left out when there is only one board counts this hub's boards only.
- A hub's own name as the prefix means its own board: `lab-a/imx` on `lab-a` is `imx`. So a name copied from any hub's list works on any hub.
- Every board of another hub is listed with its prefix, so a remote `imx` and a local `imx` are never confused.

The page lists this hub's boards first, then one group per hub it reaches ("lab-b", "1 hop"). `benchhub list` does the same, under a line such as `lab-b (1 hop)`. A hub that did not answer in time, or whose name two hubs claim, shows as a greyed group with the reason. A board of another hub has its consoles, power, probe, flashing, file transfer and timeline, all through your hub; its settings are on its own hub ("This board's settings are on lab-b.").

## Who may do what

### `access.mesh` and grants that name the hub

Linking two hubs shows nobody's boards to the other hub until the boards' owner opens them. A board's `default` level is for its own hub's users only; users of other hubs get the board's `mesh` level, which is `none` unless set:

```yaml
targets:
  - name: imx
    access:
      default: view     # this hub's own signed-in users
      mesh: view        # users of other hubs without a grant; default none
      grants:
        - {user: yancy, level: manage}          # yancy of this hub only
        - {user: yancy@lab-b, level: operate}   # lab-b's yancy
        - {user: bob@*, level: view}            # bob, whichever linked hub he signs in to
```

In the page this is **Users of other hubs** on the device's **Access** tab. A grant is for one user, and its name says which hub's:

- `name` is a user of this hub. It never matches a user of another hub of the same name: the same name on two hubs is two users. If no user of that name exists here, the page warns that the grant matches nobody until one is added.
- `name@hub` is that hub's user: the hub they sign in to, also when their requests reach this hub through a hub in the middle. A grant to `name@<this hub>` is refused: write the name alone.
- `name@*` is that name on any linked hub. A `name@<hub>` grant wins over it for that hub's user.

On the **Access** tab, the user field suggests this hub's users by name, the users of every hub this one reaches as `name@hub` ("person of lab-b"), and each of their names as `name@*` ("bob of any linked hub"). A user of a hub that is not reached now can still be typed as `name@hub`. The note under each grant says which it is, and warns when a reached hub lists no user of that name that its link may speak for here. The levels and their rules are the same as for local users (`none` hides the board, which then reads as not found; `forbidden` for what the level does not allow). Connecting, disconnecting, power and flashing need `operate` on the whole board: a grant limited to some consoles shows the board but does not allow them, and the page disables **Connect** and says why.

**Upgrading.** Before this, a grant to `bob` applied to every hub's `bob`. The first start of a newer version rewrites each grant whose name is not a user of this hub to `name@*`, so it keeps working for the users of other hubs it was meant for, and records that in `benchhub.yaml` (`grants_by_hub: true`) so it happens once; the run log lists the grants it rewrote. A grant whose name is a user of this hub stays as it is and from then on means that user only: give a user of another hub of the same name a `name@hub` grant of their own.

**Renaming a hub** to a name that grants on it give to another hub (`x@<new name>`) is refused: remove those grants first. Other hubs follow the rename (below): their grants to `x@<old name>` become `x@<new name>`.

### Other hubs' users, and renames that follow

Each hub's route, which reaches every hub of the mesh, carries its **directory**: the names and kinds of its users (at most 256, the first by name) and its last 64 user renames. The hub signs its directory, with its name, its ID and a version that grows with every save of its `benchhub.yaml`, with its mesh key, and the route carries the public key. A hub that receives it checks that the key hashes to the hub's ID and that the signature holds; otherwise it drops the directory and keeps the route. So a directory is that hub's own word, whichever hubs passed it on. A hub signs one content per version: a directory read before a rename is not signed for the new name, the next save's version is. A receiving hub keeps, until it restarts, the newest directory of each hub whose signature held; it drops an older one and another one of the same version from any neighbour, and checks a directory it has already checked only once. The signed bytes are `benchhub mesh directory v1`, a line feed, then the JSON of the hub's ID, name, version, users and renames; both sides make them from the fields of the route. That context string is the format's version: a release that changes what is signed, or how, also changes the string, and hubs of earlier releases then drop those directories (and keep the routes), as they do for any directory whose signature fails. That is where the **Access** tab's suggestions come from (`GET /api/v1/admin/mesh/users`, administrators only). A hub lists another hub's users only as far as the link they come through may speak for them here: when this hub's link to `lab-b` lists `alice` only, it lists `alice@lab-b` and `alice@lab-c` (behind `lab-b`) and nobody else of theirs. A hub of an older version signs no directory: its users are listed nowhere and its renames, of users or of itself, are not followed, and it passes on no directory from the hubs behind it. Its users are typed by hand, and grants to them are moved by hand after a rename.

- **A user renamed** on their hub (**Rename** on the user's page under **Users**, or `benchhub user rename`) is added to that hub's `mesh.renames`, numbered by a `seq` that only grows. Every hub that grants that user moves the grant along: `alice@lab-b` becomes `alicia@lab-b`, at the same level and consoles. Renames are applied in order, so a swap (alice → tmp, bob → alice, tmp → bob) comes out right; a list whose last `seq` is lower than the one applied moves nothing. Each grant moved is an entry of the activity log, for example "grant alice@lab-b → alicia@lab-b on imx". A grant the board already had for the new name is dropped: it was for a user who did not exist when the rename was made.
- **A hub renamed** keeps its ID, so the hubs that grant its users move their grants from `x@<old name>` to `x@<new name>`, once its signed directory gives the new name. All hub renames seen at once are worked out together, so a chain (`lab-c` became `lab-d`, then `lab-b` became `lab-c`) and a swap come out right, and each grant moves once. A move is skipped, with an activity-log entry, when the old name may be another hub's (another ID was known by it, or is reached under it now, as when a machine was set up again under that name), when another hub has the new name, or when grants here already name the new name and no hub leaves it in the same step (a hub of an older version, or one granted while it was away): that would give one hub's grants to another hub's users, and two hubs' grants never merge. Rename one of the hubs, or move the grants by hand: once no grant names the old name, the hub's new name is taken on and its user renames are followed again.
- **A new hub ID under a known name** is not followed. When one ID was known as `lab-b` and another ID now calls itself `lab-b`, grants to `x@lab-b` stay with the first, the new one's renames move nothing, and the activity log says "hub 5e1d0a7c calls itself lab-b, which hub 91d25c07 is known as". Any linked hub can make up a key and sign directories for it, so a name is never handed to a new ID on its own word. When a machine was really set up again, forget the old ID: **Settings → Mesh** lists the known hubs that are not reached, each with **Forget**, and `benchhub mesh forget lab-b` (or the hub ID) does the same with benchhub stopped. The next hub reached under that name is then followed. A hub of an older version is remembered under the name it is reached by too, so that no other ID takes that name on, but nothing of it is followed.
- **A hub that was away** catches up when it reaches the other hub again. When more than 64 renames happened meanwhile, the activity log says that grants to users of that hub may name old users: check them on the **Access** tabs.
- What a hub has followed is in its `benchhub.yaml`: `mesh.applied` (by hub ID, the last rename applied), `mesh.known_hubs` (by hub ID, its name) and `mesh.seen_versions` (by hub ID, the version of the directory grants last moved on: an older directory sent again moves nothing back). A hub is forgotten as soon as no grant here names it, reached or not. A hub met for the first time, or granted for the first time, starts from its latest rename: renames before that were not for these grants.
- Hubs in conflict (two IDs of one name) are not followed until the conflict is solved. `name@*` grants and the links' `users` lists are never changed: a link's list of a renamed user is changed by hand.

On a user's page (the **Users** tab) the table of boards lists this hub's boards only, with a note under it: "Boards of other hubs are granted on those hubs: lab-b, lab-c." Each owner grants access to their own boards.

A grant to `bob@lab-b` is a grant to whoever `lab-b` says is `bob`, which is why each link has a list of the users it may speak for (below). Those lists hold plain names: each belongs to one link, so it is clear which hub's users it means. When a user is renamed on their own hub, the `name@hub` grants of the other hubs follow (above); change the name in the links' lists by hand. The other way round, a user of this hub cannot be renamed to a name that a link's list holds: that name is another hub's user.

### Who a user of another hub is

- A user arrives as `name@hub`, the hub they signed in to: the timeline and the session log say `alice@lab-a`, and the page shows that as the holder. Control is held by the name, so alice is one holder wherever she signs in.
- The person at another hub's bench PC signs in there like anyone else and arrives as `name@hub`. There is no `local@<hub>` any more: a link whose `users` list still has one makes the configuration refuse to load, with "local@<hub> is gone: users sign in by name now". Replace it with the people's names before starting benchhub.
- When the owning hub has a user of the same name, it takes that user's kind (person or agent) from its own user list, not from the other hub's word, so an agent cannot pass as a person there. For a name it does not know, it takes the kind the other hub gives.
- Administrator rights never cross a link. An administrator of `lab-a` is an ordinary user on `lab-b`, with the level `lab-b`'s boards give them, and no request over the mesh reaches the admin API, login, settings or updates. The Bluetooth permission does not cross either.
- Agents stay capped at `operate`, as on their own hub.
- An agent's tool switches apply on both hubs: those of the hub it is connected to (**Settings → AI tools** there), and those of the board's hub. An owner who keeps flashing off for agents keeps it off for every hub's agents.

## The trust model

- **Trust is hop by hop.** A hub believes which user a request is for only from a hub it has a link to, and only for the users that link's `users` list allows (everyone when the list is empty). A hub in the middle checks the same for its own neighbours, so each owner's list holds on the whole way behind it. A request a link may not carry is refused with `forbidden`, for example "lab-c does not let lab-b speak for alice here", and the refusal goes into the activity log: once per neighbour and user in 10 minutes, with the number of refusals left out since, so a page or an agent polling the board list does not crowd out the link events. Every request is still refused. The hub asking keeps such a refusal for a minute before it lists that hub's boards for the user again.
- **Accepting a request is the decision to trust.** A hub you link to can speak for any user its link allows, including users signed in to hubs behind it, and it can announce routes to any hub name. A grant to a user name (`bob`) applies to whoever a linked hub says is `bob`. So add only hubs whose owners you trust with those users, compare the ID before you click **Add**, and narrow the link's `users` to the people and agents who need your boards from there. When you narrow a link, what that hub's users who are no longer on the list hold on your boards is released at once, with the entry "control released: lab-a may no longer speak for bob here" in the board's timeline. **Remove** a link, or **Ignore** a hub, to end the trust.
- **User names are shared.** Every hub of the mesh learns the names and kinds of every other hub's users, and their renames, from the routes (see "Other hubs' users, and renames that follow"); never a token, password or key. Renames move only grants of the form `x@<that hub>`.
- **What a neighbour can and cannot forge.** Routes are not signed: a linked hub can announce routes to any hub name and ID, win the route to a hub behind it, and speak there for the users its link allows. Directories are signed by their hub, so a neighbour cannot make up users for another hub, a rename of another hub's users, or a new name for another hub: any of that fails the signature and is dropped. What it can do is leave a directory out (users are then typed by hand and renames wait), send an older directory of that hub again (one older than the newest this hub has seen of it since it started, or than the one grants last moved on, is ignored, and an older rename `seq` moves nothing; after a restart, only the second holds), or announce a false route under a name so that a rename is skipped as a conflict. It can also make up keys of its own and sign directories for them under any name. Such an ID is never taken on under a name another ID is known by (see "A new hub ID under a known name"), so the grants of a hub that was followed once, or of a hub of an older version that was reached once, stay with it. What remains is a name that grants use but whose hub this hub never reached: the first ID that signs a directory under it is followed. A hub of an older version signs nothing, so its users and renames are not taken from anyone.
- **No secrets are shared.** Hubs know each other by the hash of a public key, the ID; nothing a hub gives another can be used to impersonate either of them, and nothing needs to be copied between hubs but a public ID. A hub's private key never leaves its `benchhub.yaml`.
- **Links are encrypted and authenticated.** A link is a WebSocket on the hub's web port with mutual TLS 1.3 inside it. Each side presents a certificate of its key, and the ID is the hash of that key, so each side knows whose key the other holds. A hub that dials checks the ID of the hub it reaches before it says anything, so a hub at that address with another key learns nothing. What a listener on the network sees is encrypted; a man in the middle without a linked hub's key cannot take its place, and a recorded session cannot be replayed. Only a hub the acceptor has a link to, that is on, reaches a session; any other gets "pending" or "refused" and no session. Failed handshakes and new requests slow down the next ones from the same address, as failed password logins do.
- **Discovery is a hint.** What a LAN broadcast says (a name, an ID, a port) can be said by anyone on the LAN, and it only fills the **Nearby hubs** list. It links nothing and proves nothing: adding a nearby hub shows its full ID to compare with that hub's own **Settings → Mesh**, and the ID decides.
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

When a link drops, the side that has an address for the other (see [Dynamic addresses](#dynamic-addresses)) dials again, waiting from 1 s, doubling up to 60 s, between attempts. Each link's state is in **Settings → Mesh** (see [The states of a link](#the-states-of-a-link)); the last error says why a link is unreachable or refused. A link whose other hub speaks another mesh protocol is refused; different benchhub versions only show a notice.

### `mesh_conflict`: two hubs of one name

benchhub never guesses which of two hubs called `lab-c` you meant, because a guess could send your keystrokes to the wrong board. When two IDs claim one name anywhere in the mesh, that name becomes unreachable everywhere with `mesh_conflict`, until one of them is renamed or its link removed. **Settings → Mesh** lists names in conflict first, and the activity log records it. A link from a hub that presents this hub's own name is refused at the handshake, and so is a second linked hub that presents the name of one that is already up ("two linked hubs present the name lab-c"); the refused hub backs off rather than retrying every second. If another hub of this hub's name turns up further away, this hub keeps serving its own boards and shows the conflict.

### When a link drops: the holder grace

- Calls in flight end at once. The caller gets `mesh_unreachable`, and on the owning hub the request's work stops: `exec`, `expect` and waits end. A flash or erase, through the probe or over the serial port (esptool), runs to completion, as when a person takes control, because stopping halfway would leave the chip half-written, and the chip is reset when it finishes; the caller does not get its result, so check the console once the link is back.
- Control held by users of a hub the owner can no longer reach is **kept** for the holder grace, 2 minutes by default, so a short Wi-Fi drop does not cost an agent the board in the middle of a task. When the link comes back within that time, the control is still theirs.
- After the grace the owner releases it, with the entry "control released: lab-a unreachable for 2m" in the board's timeline.
- Set the grace in **Settings → Mesh** (**Keep control of users of an unreachable hub for**, from none to 1 hour) or as `mesh.holder_grace`, a duration from `0s` to `1h`. The usual idle release still applies.

## The activity log

Each hub keeps a log of its links: links up and down with the reason, refused handshakes (with the address and the hub name and ID it presented), link requests, discovery problems, refused claims (at most one entry per neighbour and user in 10 minutes), names in conflict, and holders released after the grace. **Settings → Mesh** shows the recent entries under **Activity**; the file is `logs/_mesh/<YYYY-MM-DD>.jsonl`.

What users do on a board is in the session log of the hub the board is plugged into, as for local users, with the user written as `alice@lab-a`. The hubs in between log no operations: there is one record per board, where the board is.

## For agents

An agent's MCP server is its own hub; nothing changes in its setup. `list_targets` lists the boards of every reachable hub it may see, named `hub/board`, and ends with a line `unreachable hubs: …` for hubs that did not answer. Tools that take a board's `target` are passed to the hub that owns it, and its answer comes back as it gave it. The details are in [mcp-tools.md](mcp-tools.md#boards-of-other-hubs).

## Limits

- Hub names: 1 to 32 lower-case letters, digits or `-`, starting with a letter or digit.
- At most 32 links per hub, 16 hubs on a path, 256 routes from one neighbour, 256 open requests or console streams per link.
- A route lists at most 256 users of its hub, the first by name, and its last 64 renames. A rename's `seq` is at most 2^53−1; a hub whose renames reach it refuses further renames until `mesh.renames` is emptied, after which other hubs no longer follow its renames. When the directories of many hubs do not fit in one announcement, those of the farthest hubs are left out; their boards are still reached, and their users are typed by hand.
- A listing waits up to 3 s for each hub; a hub that has not answered by then is shown as not answering.
