# Users and Permissions (Phase 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace role tokens with named users (people and agents) and give every board an access policy (`none`/`view`/`operate`/`manage`, optionally per console) enforced in `internal/target`.

**Architecture:**
- `internal/target` owns the policy. Each `Target` holds an `Access` and answers `Level(actor, console)`. `Acquire`, `Session`, connect and the debugger check it.
- `internal/auth` turns a bearer secret (personal token or login session) into a `Principal`.
- `internal/config` stores `users:` and per-target `access:`.
- `internal/app` wires them together.
- `api`, `mcpserver` and `sshserver` only translate.

**Tech Stack:** Go 1.25, `golang.org/x/crypto/bcrypt`, `golang.org/x/term` (both already in go.mod), plain JS web UI.

**Spec:** `docs/superpowers/specs/2026-12-04-users-console-control-mesh-design.md` (Phase 1).

## Global Constraints

- Everything in English except `README.zh-CN.md`. Keep the two READMEs in sync.
- `gofmt`, `go vet` clean. Every exported identifier has a doc comment starting with its name.
- Layering: `target` knows nothing about HTTP, and transports only translate.
- Keep all three `auth.IsLocal` checks unchanged.
- Changes to `internal/target` and `internal/auth` need tests for denial paths.
- No real hosts, IPs, serials or tokens in code, tests or docs. Tests use `internal/fakedev`.
- Web UI stays plain HTML, CSS and JS with no build step.
- Breaking changes are allowed and old configs are not migrated. A config with `tokens:` or a top-level `ssh_authorized_keys:` fails to load with a message saying what to write instead.
- Levels are `none` < `view` < `operate` < `manage`. A target without `access` behaves as `default: view`.
- Agents are never admins and never above `operate`. This is enforced at load time and capped again at runtime.
- The user names `local` and `benchhub` are reserved. Names match `^[a-z0-9][a-z0-9._-]{0,31}$`, so they contain no `+` or `/`, which SSH login names use as separators.
- Browser sessions last 7 days, extended on activity, held in memory only.
- Agent idle release defaults to 10 minutes. People keep `idle_release`.
- **Commits:** the user approved one commit per task on the branch `worktree-feat-users` (local only, never push). The phase-1 issue is **#74**. Every `feat`/`fix` subject ends with ` (#74)`, for example `feat(hub): decide control by access level (#74)`. Conventional Commits, imperative, lower case, no trailing period. Use the repository's git identity. Each task ends with a green `make check` before its commit.

## Review Focus

1. **A hidden board looks exactly like a missing one.** A user whose level is `none` asks for the board by name over REST, MCP, SSH or WebSocket and gets the same `not_found` as for a name that does not exist. When `target` is omitted and the user can see exactly one board, that board is picked. *Test: Task 1 `TestRegistryGetForHidesBoards`, Task 3 `TestHiddenBoardIsNotFound`.*
2. **A failed login does not reveal which user names exist.** An unknown name and a wrong password give the same `401 bad_login`, and an unknown name still costs a bcrypt comparison. *Test: Task 2 `TestLoginDoesNotRevealUsers`.*
3. **A removed user loses access at once.** Their token and sessions stop working, and control they hold on any board is released. *Test: Task 3 `TestRemovedUserLosesTokenSessionsAndControl`.*
4. **A remote admin cannot lock everyone out.** An admin user cannot remove themselves or remove their own admin flag over the API (403 `forbidden`). The CLI and the local browser can. *Test: Task 3 `TestAdminCannotRemoveSelf`.*
5. **Edits that break a grant are refused, not silently changed.** If a device edit renames or removes a console that a grant names, the edit is refused with a message naming the user and the console. If a device is renamed, its grants move with it. *Test: Task 2 `TestGrantNamesMissingConsole`, Task 3 `TestRenameKeepsGrants`.*

---

### Task 1: Access policy in `internal/target`

**Files:**
- Create: `internal/target/access.go` and `internal/target/access_test.go`
- Modify:
  - `internal/target/target.go` (Actor, Role→Kind, Acquire, Session, ReleaseIdle, Registry, Status)
  - `internal/target/connect.go`, `ops.go`, `probe.go`, `power.go`, `flash.go`, `transfer.go` (Session callers)
  - Callers elsewhere, mechanically: `internal/bluetooth/bluetooth.go`, `internal/api/*.go`, `internal/mcpserver/*.go`, `internal/sshserver/sshserver.go`, `internal/auth/auth.go`, `internal/app/*.go`, `cmd/benchhub/cli.go`, `internal/client/client.go`
- Test: `internal/target/access_test.go`, plus existing tests updated for the new names

**Interfaces:**
- Produces, all in package `target`:
  - `type Kind string` with `KindHuman Kind = "human"` and `KindAgent Kind = "agent"`. `Role`, `RoleHuman`, `RoleAgent` and `RoleViewer` are deleted.
  - `type Actor struct { Kind Kind \`json:"kind"\`; Name string \`json:"name"\`; Admin bool \`json:"admin,omitempty"\` }`
    - `func (a Actor) Same(b Actor) bool` compares Kind and Name only. It replaces every `==`/`!=` between actors in `target` and `bluetooth`.
    - `String()` stays `kind:name`.
  - `type Level int` with constants `LevelNone`, `LevelView`, `LevelOperate`, `LevelManage`.
    - `func ParseLevel(s string) (Level, error)`: an empty string is an error. Callers decide what default to use.
    - `func (l Level) String() string`.
    - `MarshalText` and `UnmarshalText` using the lower-case names.
  - `type Grant struct { User string; Level Level; Consoles []string }`. Empty `Consoles` means the whole board.
  - `type Access struct { Default Level; Grants []Grant }`. `New` sets `Access{Default: LevelView}`.
  - `func (t *Target) SetAccess(acc Access)`, guarded by `t.mu`.
  - `func (t *Target) Level(a Actor, console string) Level`. `console == ""` means the whole board. Algorithm:
    1. `a.Admin` → `LevelManage`.
    2. Otherwise find the grant whose `User == a.Name`. If it exists and either has no `Consoles` or (`console != ""` and `console` is in `Consoles`), the level is the grant's level.
    3. Otherwise the level is `Default`. A grant overrides the default, so a `none` grant hides a board from one user.
    4. If `a.Kind == KindAgent`, cap the result at `LevelOperate`.
  - `func (t *Target) Visible(a Actor) bool`: true when `Level` is at least `LevelView` for the whole board or for any console.
  - `var ErrForbidden = errors.New("you may not do this on this device")`. Errors wrap it with detail, for example `fmt.Errorf("%w: you may only watch console %q", ErrForbidden, name)`. `ErrReadOnly` is deleted.
  - `func (t *Target) Acquire(a Actor) (Control, error)`:
    - It requires `Level(a, c) >= LevelOperate` for the board or for at least one console; otherwise it returns `ErrForbidden`.
    - If someone else holds control, it takes control only when `Level(a, "") == LevelManage`; otherwise it returns `*HeldError`.
    - The revoke and event behaviour is unchanged.
  - `func (t *Target) Session(parent context.Context, a Actor, console string, autoAcquire bool) (context.Context, context.CancelFunc, error)`:
    - It first requires `Level(a, console) >= LevelOperate`, else `ErrForbidden`.
    - The rest is the existing logic.
    - Console operations (`Write`, `Break`, `SetLines`, `SetBaud`, `ExpectSend`, `Exec`, `SendFile`) pass the resolved `spec.Console.Name()`.
    - Probe, power and `SerialFlash` pass `""`.
    - Callers pass `autoAcquire` as `a.Kind == KindHuman`.
  - `mayConnect` and `Yield` require `Level(a, "") >= LevelOperate` (else `ErrForbidden`). "People may act while free" becomes "`KindHuman` may act while free".
  - `AttachDebugger` requires `a.Kind == KindHuman` and `Level(a, "") >= LevelOperate`.
  - `func (t *Target) ReleaseIdle(human, agent time.Duration) bool` releases a holder of either kind idle past its own limit. A limit of 0 means never.
  - `Control.State` is `"free"` or `string(holder.Kind)`.
  - `func (t *Target) StatusFor(a Actor) Status` is `Status()` plus a new field `YourLevel string \`json:"your_level,omitempty"\``, which is `Level(a, "")`, or the highest console level when that is higher.
  - `func (r *Registry) Visible(a Actor) []*Target` returns the visible targets in the order of `All`.
  - `func (r *Registry) GetFor(a Actor, name string) (*Target, error)`:
    - It is `Get`, restricted to visible targets.
    - A hidden target returns the same `ErrUnknown` error text as a missing one, and the error lists only visible names.
    - When `name` is empty and exactly one target is visible, it returns that target.
- **Interim wiring, replaced in Task 2.** `internal/app` maps config tokens to actors as follows:
  - a `human` token → `Actor{KindHuman, name}`;
  - an `agent` token → `Actor{KindAgent, name}`;
  - a `viewer` token → `Actor{KindHuman, name}`.
  - Every target gets the access `Default: view`, with grants of `manage` for human-role token names, `operate` for agent-role token names and `view` for viewer-role token names.
  - `auth.LocalAdmin()` gets `Admin: true`, and the update actor (`app/update.go`) gets `Admin: true`.
  - With this mapping, existing behaviour holds.
- **Transport lookups.** The transports switch to `GetFor` and `Visible`: `api.Server.target`, `listTargets`, the MCP `Registry.Get` call sites (helper `func (t *tools) lookup(a target.Actor, name string)`), and sshserver `lookup` and `forward`.
- **Bluetooth.** `bluetooth` drops its viewer checks. `Disconnect` keeps "the owner, or any `KindHuman`".
- **Error code.** `api.Classify` maps `ErrForbidden` to 403 with code `"forbidden"`. The `read_only` code is gone.

- [ ] **Step 1: Write the failing tests** in `internal/target/access_test.go`, using `New(...)` with two fake consoles, `shell` and `uart` (reuse the console helper in `target_test.go`):
  - `TestLevelGrantOverridesDefault`:
    - with Default view and the grant `{agent-x, operate, [shell]}`, `Level(agent-x, "shell") == LevelOperate`, `Level(agent-x, "uart") == LevelView` and `Level(agent-x, "") == LevelView`;
    - the grant `{bob, none}` makes `Visible(bob) == false`.
  - `TestAgentCappedAtOperate`: the grant `{agent-x, manage}` gives `Level(agent-x, "") == LevelOperate`.
  - `TestAdminIsManage`: `Actor{Admin: true}` gets `LevelManage` with Default `none`.
  - `TestOperateCannotTakeOver`: alice (operate) acquires; bob (operate) acquiring gets a `*HeldError`, and alice still holds control.
  - `TestManageTakesOver`: an agent (operate) acquires; a manager acquires and gets control; the agent's `Session` context is cancelled with cause `ErrRevoked`.
  - `TestViewCannotAcquireOrWrite`:
    - with Default view, `Acquire` returns `ErrForbidden`;
    - `Write` with a human and autoAcquire returns `ErrForbidden`;
    - `Connect` returns `ErrForbidden`.
  - `TestConsoleGrantLimitsWrites`: agent-x (operate on shell) acquires control.
    - `Write(..., "shell", ...)` succeeds.
    - `Write(..., "uart", ...)` returns `ErrForbidden`.
    - `PowerSet`, `ProbeReset` and `Connect` return `ErrForbidden`. Use the fake power and probe already used in `power_test.go`.
  - `TestReleaseIdleAgents`: `ReleaseIdle(0, time.Millisecond)` releases an idle agent holder; `ReleaseIdle(0, 0)` releases nobody.
  - `TestRegistryGetForHidesBoards`:
    - board a has Default none, board b has Default view;
    - `GetFor(u, "a")` returns an error matching `ErrUnknown` with the same text as `GetFor(u, "nope")` apart from the quoted name;
    - `GetFor(u, "")` returns b;
    - `Visible(u)` returns `[b]`.
- [ ] **Step 2:** Run `go test ./internal/target/ -run 'Level|Agent|Admin|Operate|Manage|View|ConsoleGrant|ReleaseIdle|GetFor'`. Expected: build failure, because `Level`, `Access` and `GetFor` are undefined.
- [ ] **Step 3:** Implement the target-side interfaces above in `access.go` and `target.go`, then update the Session callers in `ops.go`, `probe.go`, `power.go`, `flash.go`, `transfer.go` and `connect.go`.
- [ ] **Step 4:** Make the rest of the tree compile with the mechanical changes and the interim wiring listed above. Update existing tests that asserted `read_only` or `RoleViewer` to expect `forbidden` and `KindHuman`.
- [ ] **Step 5:** Run `make check`. Expected: PASS, with existing e2e tests unchanged in behaviour.

### Task 2: Users in config and auth, wired through the app

**Files:**
- Modify:
  - `internal/config/config.go` (types, normalize, Clone, Default, helpers)
  - `internal/auth/auth.go`
  - `internal/app/app.go` (`tokensOf` → `usersOf`, `accessOf`, `setSSHKeys`, idle loop)
  - `internal/app/debug.go`
- Create: `internal/auth/session.go`, `internal/config/users.go`
- Test: `internal/config/users_test.go`, `internal/auth/auth_test.go`, and the e2e harness `internal/app/e2e_test.go` and `ble_e2e_test.go`

**Interfaces:**
- Consumes: Task 1's `target.Kind`, `Level`, `ParseLevel`, `Access`, `Grant` and `Target.SetAccess`.
- Produces, in `config`:
  - `type User struct`:
    ```go
    Name         string   `yaml:"name" json:"name"`
    Kind         string   `yaml:"kind" json:"kind"`
    Admin        bool     `yaml:"admin,omitempty" json:"admin"`
    PasswordHash string   `yaml:"password_hash,omitempty" json:"-"`
    Token        string   `yaml:"token" json:"token"`
    SSHKeys      []string `yaml:"ssh_keys,omitempty" json:"ssh_keys"`
    BLE          bool     `yaml:"ble,omitempty" json:"ble"`
    ```
  - `type Access struct`: `Default string \`yaml:"default,omitempty" json:"default,omitempty"\``; `Grants []Grant \`yaml:"grants,omitempty" json:"grants,omitempty"\``.
  - `type Grant struct`: `User string \`yaml:"user" json:"user"\``; `Level string \`yaml:"level" json:"level"\``; `Consoles []string \`yaml:"consoles,omitempty" json:"consoles,omitempty"\``.
  - New fields on existing types:
    - `Config.Users []User \`yaml:"users"\``;
    - `Config.AgentIdleRelease string \`yaml:"agent_idle_release,omitempty"\``, which defaults to `10m` (`"0"` means off);
    - `Target.Access *Access \`yaml:"access,omitempty" json:"access,omitempty"\``.
  - Fields read only to reject old files: `OldTokens any \`yaml:"tokens,omitempty"\`` and `OldSSHKeys any \`yaml:"ssh_authorized_keys,omitempty"\``, both with `json:"-"`. Delete `Token`, `Tokens`, `SSHAuthorizedKeys`, `Secret`, `RotateSecret`, `ensureTokens` and the `Role*` constants.
  - Helper functions:
    - `func (c *Config) User(name string) (*User, bool)`
    - `func (c *Config) UserKeys() (map[string][]AuthorizedKey, error)`, keyed by user name. It replaces `AuthorizedKeys`.
    - `func (c *Config) AgentIdleReleaseDuration() (time.Duration, error)`
    - `func (c *Config) GrantsOf(user string) []UserGrant`, with `type UserGrant struct { Target string \`json:"target"\`; Level string \`json:"level"\`; Consoles []string \`json:"consoles,omitempty"\` }`
    - `func (c *Config) SetGrantsOf(user string, g []UserGrant) error` replaces that user's grants on every target and validates them like `normalize`.
    - `func (c *Config) RemoveUser(name string) error` also removes the user's grants.
  - Validation in `normalize`:
    - names follow the Global Constraints rule, are not reserved and are unique;
    - kind is `human` or `agent`;
    - an agent may not have `admin` or `password_hash`;
    - a token has at least 16 characters and is unique;
    - a `password_hash`, when present, starts with `$2`;
    - in every target, `access.default` and each grant level are valid;
    - grant users are unique per target, and a grant user may be unknown (Phase 3);
    - a grant of `manage` to a known agent is an error;
    - every grant console exists on that target. The error reads `targets[i]: access: user "x" is granted console "y", which this device does not have`.
  - Error messages for old files:
    - `OldTokens` → `tokens: benchhub now has users instead of tokens; delete the tokens section and create users in Settings, Users, or with "benchhub user add" (docs/linux-service.md)`.
    - `OldSSHKeys` → the same idea, pointing to each user's `ssh_keys`.
  - `Default()` creates no users.
  - `func NewToken() string` is the renamed `NewSecret`, with prefix `bh_` as today.
- Produces, in `auth`:
  - `type User struct { Name string; Kind target.Kind; Admin, BLE bool; PasswordHash, Token string }`
  - `type Principal struct { target.Actor; BLE bool \`json:"ble,omitempty"\` }`. `Admin` is now promoted from `Actor`, so `p.Admin` call sites keep compiling.
  - `func New(users []User) *Auth` and `func (a *Auth) SetUsers(users []User)`. `SetUsers` drops the sessions of users who are gone.
  - `func (a *Auth) Lookup(secret string) (Principal, bool)` accepts a personal token or a session. Sessions resolve against the current user list, so admin and ble changes apply at once.
  - `func (a *Auth) Login(name, password string) (session string, p Principal, ok bool)`:
    - it compares against a fixed dummy bcrypt hash when the user is unknown or has no password;
    - a session has prefix `bhs_` and 32 random bytes in hex;
    - `const SessionTTL = 7 * 24 * time.Hour`, extended by `Lookup`.
  - `func (a *Auth) Logout(session string)`.
  - `func (a *Auth) Password(name, password string) (Principal, bool)`, for SSH.
  - `func HashPassword(pw string) (string, error)` uses bcrypt at the default cost and rejects passwords shorter than 8 characters.
  - `BLE` in a principal is `user.BLE || user.Admin`.
  - `LocalAdmin()` returns `Principal{Actor{KindHuman, "local", Admin: true}, BLE: true}`.
  - `RequireAdmin` says `only benchhub's administrators can change devices, users and settings`.
- Produces, in `app`:
  - `func usersOf(cfg *config.Config) []auth.User`
  - `func accessOf(tc config.Target) target.Access`: a nil `access` becomes `Default: view`.
  - `func (a *App) applyAccessLocked()` calls `SetAccess` on every target from `a.cfg`.
  - `build` calls `SetAccess`.
  - `setSSHKeys` maps each key to that user's `auth.Principal`, and the map holds principals.
  - The idle loop passes `(humanIdle, agentIdle)`.
  - The Task 1 interim token mapping is deleted.

- [ ] **Step 1: Write failing config tests** in `internal/config/users_test.go`:
  - `TestOldTokensRefused` loads YAML with `tokens:` and checks the error contains `benchhub now has users`.
  - `TestUserValidation` is table-driven. Each row fails:
    - name `local`;
    - name `a+b`;
    - a duplicate name;
    - kind `viewer`;
    - an agent with admin;
    - an agent with a password_hash;
    - a token of 15 characters;
    - a duplicate token.
  - `TestGrantNamesMissingConsole` gives the error text above.
  - `TestAgentManageGrantRefused`.
  - `TestUnknownGrantUserAllowed`.
  - `TestSetGrantsOfRewritesTargets`:
    - `SetGrantsOf("agent-x", [{b1, operate, [shell]}])` adds the grant to b1 and removes agent-x's old grant on b2;
    - `GrantsOf` returns exactly the new list.
  - `TestRemoveUserDropsGrants`.
- [ ] **Step 2: Write failing auth tests** in `internal/auth/auth_test.go`:
  - `TestLookupTokenAndSession`: the token gives a principal with the right kind and admin; `Login` returns a session that `Lookup` accepts; after `Logout` it is refused.
  - `TestSessionFollowsUserChanges`: `SetUsers` with alice no longer an admin makes alice's existing session return `Admin == false`; removing alice makes the session invalid.
  - `TestLoginDoesNotRevealUsers`: an unknown user and a wrong password both return `ok == false`. A counting hook (`var compareHash = bcrypt.CompareHashAndPassword`) is called once in each case.
  - `TestAgentHasNoPasswordLogin`.
  - `TestHashPasswordMinimum`.
  - `TestBLEFromAdmin`.
- [ ] **Step 3:** Run `go test ./internal/config/ ./internal/auth/`. Expected: FAIL, undefined symbols.
- [ ] **Step 4:** Implement the config and auth interfaces above.
- [ ] **Step 5:** Wire `app` as described and delete the interim mapping.
  - Change the e2e harness in `newDisconnectedBench`:
    - users: `alice` (human, token `humanSecret`), `claude` (agent, `agentSecret`), `watcher` (human, `viewerSecret`);
    - `board-01` access: `Default: view`, with the grants `alice: manage` and `claude: operate`.
  - `withBLE` adds `codex` (agent, `agent2Secret`, `ble: true`) and sets `BLE: true` on claude.
  - Tests that create devices through the admin API and then use agent tokens add an `access` block to the posted device.
- [ ] **Step 6:** Run `make check`. Expected: PASS.

### Task 3: REST and MCP: login, users administration, Bluetooth permission, your level

**Files:**
- Modify:
  - `internal/api/api.go` (login and logout routes, whoami, listTargets and getTarget with `StatusFor`, `agentMayUse` by Kind)
  - `internal/api/admin.go` (Manager interface, users routes, Settings cleanup)
  - `internal/api/ble.go` (permission gate)
  - `internal/mcpserver/mcpserver.go` and `internal/mcpserver/ble.go`
  - `internal/app/app.go` (Manager methods, settings)
- Create: `internal/app/users.go`
- Test: `internal/app/users_e2e_test.go`, plus updates in `admin_e2e_test.go` and `ble_e2e_test.go`

**Interfaces:**
- Consumes: Task 2's `auth.Auth.Login`, `Logout`, `SetUsers`, `auth.HashPassword`, the `config` user and grant helpers, and `App.applyAccessLocked`.
- Produces, in `api`:
  - `POST /api/v1/login`, outside the auth middleware.
    - Body: `{name, password}`.
    - On success, 200 with `{"token": session, "actor": ..., "admin": bool}`.
    - On failure, 401 with code `bad_login` and message `wrong user name or password`.
  - `POST /api/v1/logout`, authenticated, ends the caller's session.
  - Admin routes, all behind `RequireAdmin`:
    | Route | Body | Returns |
    |---|---|---|
    | `GET /api/v1/admin/users` | none | `[]UserInfo` |
    | `POST /api/v1/admin/users` | `UserUpdate` | 201 `UserInfo` |
    | `PATCH /api/v1/admin/users/{name}` | `UserUpdate` | `UserInfo` |
    | `DELETE /api/v1/admin/users/{name}` | none | 204 |
    | `POST /api/v1/admin/users/{name}/token` | none | `UserInfo` with a fresh token |
    | `GET /api/v1/admin/users/{name}/grants` | none | `[]config.UserGrant` |
    | `PUT /api/v1/admin/users/{name}/grants` | `[]config.UserGrant` | `[]config.UserGrant` |
  - Delete `POST /api/v1/admin/tokens/{role}/rotate`.
  - Types:
    - `type UserInfo struct { Name, Kind string; Admin, BLE, HasPassword bool; Token string; SSHKeys []string }`, with JSON names in snake_case.
    - `type UserUpdate struct { Name *string; Kind *string; Admin, BLE *bool; Password *string; SSHKeys *[]string }`.
    - `Password` set to `""` removes the password.
    - `Name` and `Kind` are honoured only on create.
  - `Manager` gains `Users() []UserInfo`, `AddUser(UserUpdate) (UserInfo, error)`, `UpdateUser(by auth.Principal, name string, u UserUpdate) (UserInfo, error)`, `RemoveUser(by auth.Principal, name string) error`, `RotateUserToken(name string) (UserInfo, error)`, `UserGrants(name string) ([]config.UserGrant, error)` and `SetUserGrants(name string, g []config.UserGrant) ([]config.UserGrant, error)`. It loses `RotateToken`.
  - `Settings` loses `AgentToken`, `ShareToken`, `ViewerToken` and `SSHKeys`, and gains `AgentIdleRelease string \`json:"agent_idle_release"\``, which `SettingsUpdate` can set. `Address` loses `ShareURL` and `ViewerURL`.
  - Every BLE route first requires `principal(r).BLE`. Otherwise it returns `ErrForbidden` wrapped as `Bluetooth is not turned on for you; an administrator can turn it on under Settings, Users`.
  - `listTargets` and `getTarget` return `StatusFor(actor)`.
- Produces, in `app` (`users.go`):
  - The Manager methods above.
  - After any change: save, `a.Auth.SetUsers(usersOf(cfg))`, `setSSHKeys`, `applyAccessLocked`.
  - `RemoveUser` also calls `Release` on every target held by that user's actor.
  - `UpdateUser` and `RemoveUser` return `target.ErrForbidden` when `by.Name == name` and the change removes the caller or the caller's admin flag, unless `by` is the local admin.
  - `UpdateTarget` keeps `access` across a rename. It comes from the posted body, which the UI sends back unchanged.
- Produces, in `mcpserver`:
  - The verifier sets `TokenInfo{UserID: p.Name, Scopes: []string{string(p.Kind)}, Extra: map[string]any{"principal": p}}`.
  - `func principalFrom(req *mcp.CallToolRequest) (auth.Principal, error)` replaces `actorFrom`.
  - BLE tools refuse with the same error as REST unless `p.BLE`.
  - `list_targets` and `status` use `Visible` and `GetFor` with `StatusFor`.

- [ ] **Step 1: Write failing e2e tests** in `internal/app/users_e2e_test.go`, using the Task 2 harness plus a second board, `board-02`, added through a setup function on the same fake device path, disconnected:
  - `TestTwoAgentsExclude`: a second agent, `codex` (operate on board-01), acquires while claude holds control, over MCP. The tool error starts with `[held]`.
  - `TestAgentOnlyItsConsoleAndBoard`:
    - claude has the grant `{board-01, operate, [uart0]}`, and `board-01` gets a second fake console;
    - writing the other console gives `[forbidden]`;
    - `power_set` on board-01 gives `[forbidden]`;
    - acquiring board-02 gives `[not_found]` when board-02 is `default: none`, and `[forbidden]` when it is `default: view`.
  - `TestHiddenBoardIsNotFound`: for a `none` board, REST `GET /api/v1/targets/board-02`, the MCP `status`, and `list_targets` (the board is absent) all behave as for a nonexistent board.
  - `TestLoginAndRemoteAdmin`:
    - `POST /api/v1/admin/users` from the local admin creates `root` (human, admin, password `correct horse`);
    - `/api/v1/login` with the wrong password returns 401 `bad_login`;
    - with the right password it returns a token, and `GET /api/v1/admin/settings` with that token returns 200;
    - alice's token gets 403 there.
  - `TestUserGrantsEndpointEditsTargets`: `PUT /api/v1/admin/users/claude/grants` with `[{target: board-02, level: operate}]` makes `GET /api/v1/admin/targets/board-02` show the grant and removes claude's grant on board-01.
  - `TestRemovedUserLosesTokenSessionsAndControl`: alice logs in and acquires board-01; the local admin deletes alice. Then alice's token gets 401, her session gets 401, and `board-01` control is `free`.
  - `TestAdminCannotRemoveSelf`: root, logged in, gets 403 `forbidden` on `DELETE /api/v1/admin/users/root` and on `PATCH {admin: false}`. The local admin succeeds.
  - `TestRenameKeepsGrants`: a `PUT` to the device with a new name and the same `access` makes claude still able to acquire it under the new name.
  - `TestBLENeedsPermission`, in `ble_e2e_test.go`: alice, without `ble`, scanning over REST gets 403 `forbidden`. With `PATCH {ble: true}`, she gets 200.
- [ ] **Step 2:** Run `go test ./internal/app/ -run 'TwoAgents|OnlyIts|Hidden|LoginAndRemote|GrantsEndpoint|RemovedUser|CannotRemoveSelf|RenameKeeps|BLENeeds'`. Expected: FAIL.
- [ ] **Step 3:** Implement the interfaces in `api`, `app/users.go` and `mcpserver`. Update `admin_e2e_test.go`, which used the share token for its 403 checks: use alice's token instead.
- [ ] **Step 4:** Run `make check`. Expected: PASS.

### Task 4: SSH logins name the user

**Files:**
- Modify: `internal/sshserver/sshserver.go`, `internal/app/app.go` (`sshKeyOwner` returns `auth.Principal`)
- Test: `internal/sshserver/sshserver_test.go` or the existing SSH e2e test file (`grep -l sshserver internal/app/*_test.go`)

**Interfaces:**
- `func splitLogin(login string) (user, device string)`:
  - `"alice+board-01/uart0"` gives `("alice", "board-01/uart0")`;
  - `"board-01"` gives `("", "board-01")`.
  - `lookup`, `forward` and `attach` use the device part.
- Password callback:
  - With a user part: accept `auth.Password(user, pw)`, or `auth.Lookup(pw)` when its name equals the user part.
  - Without a user part: accept only `auth.Lookup(pw)`.
  - Error text: `wrong user name or password`.
- Public key callback: the key owner's principal. With a user part, the owner must match it.
- Permissions extensions carry `kind`, `name`, `admin` and `ble`. `handleConn` rebuilds the `auth.Principal` from them.
- `attach` shows `watch only` when `t.Level(actor, console) < target.LevelOperate`, and the banner example becomes `ssh -p <port> <user>+<device>@<bench-pc>`.
- `forward` requires `KindHuman` and `Level(actor, "") >= LevelOperate`, else it rejects with `ErrForbidden`'s text.

- [ ] **Step 1:** Write the failing tests:
  - `TestSplitLogin` is table-driven.
  - `TestSSHPasswordNeedsUser`:
    - `alice+board-01` with alice's password logs in;
    - `board-01` with alice's password fails;
    - `board-01` with alice's token logs in;
    - `bob+board-01` with alice's token fails.
  - `TestSSHWatchOnlyByLevel`: watcher (view) sees the `watch only` banner, and keys typed are not written. Assert the fake device received nothing.
  - `TestSSHHiddenBoard`: a `none` board gives `unknown device`.
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `make check`. Expected: PASS.

### Task 5: `benchhub user` subcommand and CLI display

**Files:**
- Create: `cmd/benchhub/user.go` and `cmd/benchhub/user_test.go`
- Modify: `cmd/benchhub/main.go` (dispatch and usage text), `cmd/benchhub/cli.go:565` (holder shows `kind name`), `internal/client/client.go` (the `Role` field becomes `Kind`)

**Interfaces:**
- `func runUser(args []string, stdin io.Reader, stdout, stderr io.Writer) int` with subcommands:
  - `add NAME [-kind human|agent] [-admin] [-ble] [-no-password]`: humans are asked for a password unless `-no-password`. It prints `token: bh_…` once.
  - `list` prints name, kind, admin, ble, password yes/no. It never prints tokens.
  - `passwd NAME`
  - `token NAME` rotates the token and prints the new one.
  - `rm NAME`
- All take `-config FILE` with the same default as `serve`.
- Passwords:
  - When stdin is a terminal (`term.IsTerminal`), read with `term.ReadPassword`, twice, and the two must match.
  - Otherwise read one line, so scripts can pipe it.
- `func serverRunning(cfg *config.Config) bool`:
  - `GET http://127.0.0.1:<port>/healthz` with a 1 s timeout, where the port comes from `cfg.Listen`.
  - When it answers, every subcommand except `list` exits 1 with: `benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or change users in Settings, Users`.

- [ ] **Step 1:** Write the failing tests in `user_test.go` against a temp config:
  - `add` writes a valid user (reload with `config.Load`), and its printed token matches the file.
  - `add` with `-kind agent -admin` exits 1.
  - `passwd` changes the hash.
  - `rm` removes the user and their grants.
  - With an `httptest` server answering `/healthz` on the configured port, `add` exits 1 with the running message.
- [ ] **Step 2:** Run `go test ./cmd/benchhub/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `make check`. Expected: PASS.

### Task 6: Web UI: signing in, the connect dialog, settings cleanup

**Files:**
- Modify: `internal/webui/static/index.html` (`#login` dialog, `#connect-dialog`, `#settings-dialog`), `internal/webui/static/app.js` (boot from line ~414, `askToken`, connect dialog ~1800-1840, request headers ~2698)

**Behaviour (no JS unit tests exist; verified headless in Step 3):**
- **Login dialog.** It asks for a user name and password, with a "use a token instead" toggle that keeps the current token field.
  - Login posts `/api/v1/login` and stores the returned session in `localStorage` under the existing `benchhub.token` key.
  - A 401 shows `wrong user name or password`.
  - The `#token=` URL fragment keeps working for personal tokens.
- **Header.** It shows the signed-in name and a Sign out button, which posts `/logout`, clears storage and shows the login dialog. Hide the button in local mode.
- **Settings.**
  - Show Settings when `whoami.admin` is true, in local mode or for a remote admin.
  - Remove the token, share-link and SSH-key fields.
  - Add `Agent idle release (minutes)` next to the existing idle field.
- **Connect AI & people.**
  - It lists agent users (from `/api/v1/admin/users`) in a select, with "New agent…", which asks for a name and the boards to tick. The board list uses Task 7's component when it exists, otherwise a plain checkbox list that sets `operate`.
  - It shows that agent's `claude mcp add --transport http benchhub <mcp_url> --header "Authorization: Bearer <token>"` and the JSON form.
  - The people section says to create a user under Settings, Users, and shows `ssh -p <port> <user>+<device>@<host>`.
- **Errors.** Anywhere the UI showed `read_only`, it now handles `forbidden` with the server's message.

- [ ] **Step 1:** Implement the behaviour above.
- [ ] **Step 2:** Run `make check` (the static files are embedded, so this catches nothing in the JS, but keeps Go green).
- [ ] **Step 3: Verify headless (no GUI on this host).**
  - Start `go run ./cmd/fakedev` and `go run ./cmd/benchhub -config /tmp/bh/benchhub.yaml -no-browser -listen 127.0.0.1:7301`, after `benchhub user add root -admin` (password piped).
  - Write a short Playwright script in the session scratchpad, run with `npx playwright`, using the installed `chromium_headless_shell`. The script:
    - opens `http://127.0.0.1:7301/` with a non-loopback Host override, or binds benchhub to the LAN IP and visits that IP, so the page is not local admin;
    - logs in as root;
    - asserts the Settings button is visible;
    - signs out;
    - logs in with a wrong password and asserts the error text.
  - Save a screenshot to the scratchpad and look at it.

### Task 7: Web UI: Users page and grants from both sides

**Files:**
- Modify: `internal/webui/static/index.html` (new `#users-dialog`, an Access section in `#device-dialog`), `internal/webui/static/app.js`, `internal/webui/static/app.css`

**Behaviour:**
- **Users dialog.** Settings gets a "Users" button that opens it.
  - It is a table with the columns name, kind, admin, Bluetooth, password set, and actions: Edit, New token (shows the token once with Copy), Delete (with confirmation).
  - "Add user" opens a form with the fields name, kind, admin (disabled for agents), Bluetooth, password (humans only), SSH keys (textarea, one per line).
  - Each user row expands to a "Boards" table: one row per device, with a level select (none, view, operate, manage, where manage is hidden for agents; the device default appears as "default (view)") and a consoles multi-select (empty means the whole board).
  - Saving calls `PUT /api/v1/admin/users/{name}/grants`.
- **Device dialog.** It gets an "Access" section: a default level select, and a grants list (user select from `/admin/users` plus free text for users of other hubs, a level, and consoles from the device's own console list).
  - The section is saved with the device through the existing `PUT /admin/targets/{name}`, so it travels with renames.
- One shared JS function renders a grant row for both places, which keeps it DRY.
- Server errors (for example `is granted console "y", which this device does not have`) show in the dialog's existing error line.

- [ ] **Step 1:** Implement.
- [ ] **Step 2:** Extend Task 6's Playwright script:
  - as root, create agent `agent-x` with operate on `board-01` (the fakedev board) via the Users page;
  - reopen the device dialog and assert the Access section lists `agent-x operate`;
  - change it to `view` there, reopen the Users page, and assert agent-x's board row shows `view`.
  - Look at the screenshots.
- [ ] **Step 3:** Run `make check`. Expected: PASS.

### Task 8: Documentation and the service setup

**Files:**
- Create: `docs/linux-service.md`
- Modify: `docs/design.md` (auth, control and roles sections), `docs/mcp-tools.md` (`forbidden` code, `your_level`, Bluetooth permission), `README.md` and `README.zh-CN.md` (Quick start, Security, SSH and CLI sections, plus a short "Run as a service on Linux" section linking the new doc), `internal/mcpserver` instructions text (the paragraph about roles: say an agent sees only the boards it was granted, and that `forbidden` means ask the owner for access)

**Content of `docs/linux-service.md`:**
- the user unit (`ExecStart=%h/.local/bin/benchhub serve -config %h/.config/benchhub/benchhub.yaml -no-browser`, `Restart=always`, `RestartSec=10`, `WantedBy=default.target`);
- `systemctl --user daemon-reload` and `enable --now`;
- `loginctl enable-linger $USER`;
- the `dialout` group for serial ports;
- creating the first admin with `benchhub user add NAME -admin` before starting;
- signing in from another machine at `http://<server>:7300/`;
- that passwords cross the LAN in clear text, with an SSH tunnel or a TLS reverse proxy as the remedy;
- `journalctl --user -u benchhub`;
- that self-update restarts in place under systemd.

- [ ] **Step 1:** Write the docs.
- [ ] **Step 2:** Check that both READMEs say the same thing. Run `grep -n "share link\|watch-only\|viewer" README.md README.zh-CN.md docs/*.md internal/mcpserver/*.go`. Expected: no stale mentions, except in the release notes history if any.
- [ ] **Step 3: Manual end-to-end check on this host (no browser).**
  - Install the unit with the built `dist/benchhub`.
  - Create root and two agents with the CLI, then start the service.
  - Through `curl` to `/mcp`, agent A acquires `board-01` and agent B gets `[held]`.
  - Ask the user to open `http://192.168.7.8:7300/` on their own PC and sign in as root.
- [ ] **Step 4:** Run `make check`. Expected: PASS.
