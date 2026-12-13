# CLAUDE.md

Guidance for AI coding agents (and humans) working in this repository.

## What this is

**embedded-benchhub** (binary and MCP server name: `benchhub`) is an open-source Go program that runs on the PC next to the hardware and shares it between humans in a browser and AI agents over MCP. Serial and SSH consoles, debug probes (J-Link, and others through OpenOCD), flashing over a serial port (esptool), power switches (USB relays) and Bluetooth LE through the PC's adapter are implemented. Hubs can be linked into a mesh, so the boards of other hubs are used as `hub/board` (`docs/mesh.md`). Read `docs/design.md` before changing behaviour.

## Language

- **Everything in this repository is in English**: commit messages, code comments, identifiers, docs, issue and PR text, log and error messages.
- The exceptions are `README.zh-CN.md`, the Chinese translation of `README.md`; `docs/zh-CN/`, the Chinese translation of `docs/*.md`; and the web UI's translation tables `internal/webui/static/i18n.js` and `server-i18n.js`.
- Keep the two READMEs in sync: when you change one, change the other in the same commit. The same goes for the docs: when you change an English doc in `docs/`, change its `docs/zh-CN/` version in the same commit, and add a new doc in both.
- Error messages stay English in the code. When you add or change one that people see in the page, add its translation to `server-i18n.js` (the `internal/webui` tests fail when a translated message no longer exists).

## Commits

- Conventional Commits: `type(scope): subject`, imperative mood, lower-case subject, no trailing period.
  - Types: `feat`, `fix`, `docs`, `refactor`, `test`, `build`, `ci`, `chore`, `perf`.
  - Scopes: `stream`, `hub` (targets and control), `serial`, `ssh`, `jlink`, `openocd`, `ble`, `mesh`, `api`, `mcp`, `web`, `audit`, `config`, `cli`, `update`, `build`, `docs`. The scope may be omitted for repository-wide changes.
- `feat` and `fix` commits must end the subject with the GitHub issue they belong to, for example `feat(mcp): add console_exec tool (#1)`. Put the number in the subject only, not again in the body.
  - If no issue exists, open one first in `lyx10101010/embedded-benchhub`. Agents do this through the GitHub REST API with the `GITHUB_TOKEN` environment variable, and never print the token.
  - Other types may reference an issue when there is one.
- Commit under your own name and email. An agent committing for someone uses that person's identity from the repository's git config (`git config user.name`, `git config user.email`): check that it is set before committing, and never commit as a bot or a made-up identity.
- Agents do not push, tag, or add or change remotes unless the person they work for explicitly asks. A pushed `vX.Y.Z` tag publishes a release (see `docs/releasing.md`).
- `main` has a linear history: no merge commits. Rebase a branch onto `main`, then merge it with `git merge --ff-only`. Never `git merge --no-ff`, and never a merge that creates a merge commit.

## Code style

- Go: `gofmt`, `go vet` clean. Every exported identifier has a doc comment that starts with its name. Comments explain why, not what.
- Keep packages small and layered as in `docs/design.md`: `stream` knows nothing about control, `target` knows nothing about HTTP, transports (`api`, `mcpserver`) only translate.
- Device-specific facts (baud rates, prompts, bootloader key sequences) belong in `examples/` configs and docs, never in code.
- The bench machine has no special rights: every request needs a sign-in, its own browser included. The one exception is the loopback GDB port (`auth.LocalAdmin`, `internal/app/debug.go`), which cannot sign in. `internal/auth.IsLocal` only tells the launcher and the tray that a page is open on this machine and grants nothing; keep its three checks (loopback peer, loopback `Host`, matching `Origin`): they stop other machines, DNS rebinding and cross-site requests from being counted as that page. Never write the setup code anywhere but the start-up print on stdout and `setup-code.txt`: the run log only names that file.
- No internal or private information anywhere: company names, internal host names, IP addresses, MAC addresses, serial numbers, tokens. Tests use the simulated board in `internal/fakedev`.
- The web UI has no build step. xterm.js is vendored by `scripts/update-web-vendor.sh`. Keep `internal/webui/static` plain HTML, CSS and JavaScript.

## Build and test

```sh
make check      # gofmt check, go vet (also for Windows), go test -race ./..., THIRD-PARTY-NOTICES.md up to date
make notices    # rewrite THIRD-PARTY-NOTICES.md after adding or updating a dependency
make build      # dist/benchhub
make windows    # dist/benchhub-windows-amd64.exe
make linux      # dist/benchhub-linux-{amd64,arm64}
make package    # release archives for Windows and Linux, as the release workflow makes them
```

- A pushed `vX.Y.Z` tag builds every platform and publishes a GitHub release with git-cliff notes: see `docs/releasing.md`.

- End-to-end tests (`internal/app`) drive a simulated board on a pseudo terminal, so they run on Linux and macOS only.
- New behaviour needs a test. Bugs get a failing test first.
- For manual runs, start `go run ./cmd/fakedev`, then `go run ./cmd/benchhub -config /tmp/bh/benchhub.yaml -no-browser`. Open http://localhost:7300/ and set the owner's password with the setup code that benchhub prints (`-no-browser` leaves it out of the address; it is also in `setup-code.txt` next to the config), then add a device with the printed pseudo-terminal path as its port and click **Connect** (devices start disconnected). The first start creates the config.

## Safety

- `benchhub.yaml` holds secrets and is git-ignored. Never commit a real config or a session log (`logs/`).
- The MCP tools give an agent a root shell on real hardware. Changes to control arbitration (`internal/target`) or authentication (`internal/auth`) need tests for the denial paths, not just the happy path.
