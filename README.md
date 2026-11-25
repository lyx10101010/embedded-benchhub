<p align="center">
  <img src="internal/webui/static/favicon.svg" width="72" alt="benchhub">
</p>

<h1 align="center">embedded-benchhub</h1>

<h3 align="center">Share the hardware on your bench between you and your AI agent.</h3>

<p align="center">
  <b>One serial console. You in the browser, the agent over MCP, and only one of you typing at a time.</b>
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License: MIT"></a>
  <img src="https://img.shields.io/badge/go-1.25-00ADD8" alt="Go 1.25">
  <img src="https://img.shields.io/badge/platform-Windows%20%7C%20Linux%20%7C%20macOS-lightgrey" alt="Windows | Linux | macOS">
  <img src="https://img.shields.io/badge/MCP-streamable%20HTTP-8A2BE2" alt="MCP streamable HTTP">
</p>

<p align="center">
  <b><a href="docs/">Docs</a></b> · <b><a href="docs/mcp-tools.md">MCP tools</a></b> · <b><a href="docs/windows-setup.md">Windows setup</a></b> · <b>English</b> · <a href="README.zh-CN.md">简体中文</a>
</p>

![benchhub web UI: an AI agent holds the board, the human can take it back](docs/images/web-ui.png)

## Is benchhub for you?

Your board's UART is plugged into one PC. Your AI coding agent runs somewhere else and can only reach the board over SSH. Then the network goes down, an upgrade bricks the rootfs, or you need the bootloader, and the agent is stuck while you type into PuTTY.

benchhub runs on the PC with the serial adapter and becomes the only program that opens the port. Then:

- you watch and type in a browser terminal, from that PC or anywhere on the LAN;
- your agent reads, waits for patterns and runs commands through MCP tools;
- one of you holds control at a time. You can always take it back, and the agent's pending call stops at once.

It is probably not for you if the agent already runs on the machine with the serial port and you never need to watch. Use a local serial MCP server then.

## Quick start

```sh
git clone https://github.com/lyx10101010/embedded-benchhub.git
cd embedded-benchhub
make build                    # or: make windows → dist/benchhub-windows-amd64.exe

dist/benchhub ports           # list serial ports
dist/benchhub init -port /dev/ttyUSB0
# edit benchhub.yaml: baud, prompt, and listen: 0.0.0.0:7300 to share on the LAN
dist/benchhub serve
```

Open `http://localhost:7300/` and paste the `human` secret from `benchhub.yaml`. Connect your agent with the `agent` secret:

```sh
claude mcp add --transport http benchhub http://<bench-pc>:7300/mcp \
  --header "Authorization: Bearer <agent secret>"
```

No hardware at hand? On Linux or macOS, `go run ./cmd/fakedev` simulates a board with a bootloader countdown and a shell on a pseudo terminal, and prints the port to put in the config.

On Windows, see the [setup guide](docs/windows-setup.md) (firewall, COM ports).

## How it fits together

```
board UART ── USB adapter ── bench PC: benchhub (owns the port)
                                 ├── web UI (xterm.js over WebSocket)   ← you
                                 ├── MCP, streamable HTTP at /mcp       ← AI agents
                                 └── REST at /api/v1                    ← scripts
```

- **One ring buffer, many readers.** Every byte from the board gets an offset. The browser, the agent and scripts each read from their own cursor, so nobody steals output from anyone else.
- **Human-first control.** A board is free, held by a human, or held by an agent. Agents must acquire it, and get it only when it is free. Humans can take it at any time.
- **Target → resources → drivers.** A board owns resources: consoles today, debug probes and power switches next. Control covers all of them at once.

More in [docs/design.md](docs/design.md).

## What it does

### Control handover

| You do | What happens |
|---|---|
| Type on a free board | You get control, like a normal terminal. |
| Click **Hand to AI** | You release control, so the agent can acquire it. |
| Type while the agent holds the board | Nothing is sent. A banner offers **Take back**. |
| Click **Take back** | You get control. The agent's pending `exec` or `expect_send` fails with `revoked`. |

### Tools for agents

| Tool | What it is for |
|---|---|
| `console_read` | Latest output, or everything after an offset. Escape sequences are removed. |
| `console_exec` | Run a command line and get its output without the echo and the prompt. |
| `console_expect` | Wait for a regular expression in the output. |
| `console_expect_send` | Wait for a pattern and reply **from inside the server** the moment it appears. This catches a 2-second "Hit any key to stop autoboot". |
| `console_write` | Send raw keys: `\r`, `\x03` (Ctrl-C), … |
| `console_break`, `console_set_lines`, `console_config` | Line break, DTR/RTS, baud rate. |
| `acquire_control`, `release_control`, `list_targets`, `get_log` | Control and inspection. |

Full reference: [docs/mcp-tools.md](docs/mcp-tools.md). Every tool also has a REST endpoint.

### Browser terminal and timeline

The web UI is embedded in the binary, so there is nothing to install. It shows the console, who holds control, and a timeline of every write, break, exec and control change, with agent actions highlighted. **Esc** and **Ctrl-C** buttons send those keys even when a browser extension such as Vimium intercepts them, and a hint appears whenever the terminal loses keyboard focus.

### Session log

Everything received, everything sent (with who sent it) and every control change goes to `logs/<target>/<date>.jsonl`.

## Security

A serial console is usually a root shell. Treat benchhub like one:

- every request needs a bearer token. Tokens have roles: `human`, `agent` and read-only `viewer`;
- `benchhub init` generates random secrets into a config file created with mode 0600;
- it listens on `127.0.0.1` by default. Opening it to the LAN is your choice;
- never expose it to the internet.

## Roadmap

- **P0 (now)**: serial consoles, control handover, web terminal, MCP and REST, token auth.
- **P1**: several boards per bench, matching ports by USB serial number, tray icon, a CLI client, a raw TCP port for PuTTY.
- **P2**: desktop window (Wails), USB relay power control, YMODEM/Kermit file transfer for bootloaders.
- **P3**: SEGGER J-Link: flash, erase, reset and RTT logs as another console. It will drive the J-Link software you install yourself. OpenOCD / probe-rs may follow for other probes.

## License

[MIT](LICENSE). The web UI bundles [xterm.js](https://github.com/xtermjs/xterm.js) (MIT); its license is in `internal/webui/static/vendor/`.
