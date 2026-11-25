# Design

benchhub runs next to the hardware and is the only process that opens it. Humans reach it from a browser; AI agents reach it over MCP. Both see the same byte stream. A control token decides who may write.

```
board UART ── USB adapter ── bench PC: benchhub (owns the port)
                                 ├── web UI (xterm.js over WebSocket)   ← humans
                                 ├── MCP, streamable HTTP at /mcp       ← AI agents
                                 └── REST at /api/v1                    ← scripts
```

## Targets, resources, drivers

A **target** is one board on the bench. A target owns **resources**:

| Kind | Interface | Drivers |
|---|---|---|
| Console | `stream.Port` (read, write, optional break / DTR / RTS / baud) | serial (today) |
| Debug probe | planned `Probe` (flash, erase, reset, halt, read memory) | J-Link (planned) |
| Power | planned `Power` (on, off, cycle) | USB relay (planned) |

Control is held per target. Whoever holds a board may write to any of its resources. Nobody else may write to any of them. That rules out an agent flashing a chip while a human types on its console.

## Reading: one ring, many cursors

Each console keeps a ring buffer (4 MiB by default). Every byte the board sends gets an absolute offset. Readers never consume data. Each reader keeps its own cursor and asks for "everything after offset N":

- the browser streams from the offset where it connected (plus 64 KiB of history);
- an agent calls `console_read` without `since` to see the latest output, then passes the returned `next` to follow along;
- `console_expect` and `console_exec` scan from an offset without disturbing anyone else.

When a reader falls more than a ring behind, the read reports how many bytes were `lost`. Nothing is skipped silently.

Agents get text with ANSI escape sequences, carriage returns and other control characters removed. Matching runs on that clean text, while results still point at raw offsets.

## Writing: human-first control

A target is `free`, held by a `human`, or held by an `agent`. Tokens carry a role: `human`, `agent` or `viewer`.

- Anyone may read. Viewers may only read.
- An agent must call `acquire_control`. It only succeeds when the target is free.
- A human can take control at any time, including from an agent. Every agent call that is waiting on the device fails at once with `revoked`. The browser makes this an explicit click: keystrokes never take control by accident.
- A human typing on a *free* target takes control automatically, so the console behaves like a normal terminal.
- Each holder gets a context that is cancelled when control is lost. Device operations that write (`exec`, `expect_send`) run under that context.

## Catching short windows

Bootloaders often give one or two seconds to interrupt autoboot. A round trip through the network and a language model can miss that. `console_expect_send` registers the pattern and the reply inside the server. The reply goes out the moment the pattern appears in the stream.

## Running commands

`console_exec` takes the current end offset, sends the command and the console's newline, and waits for the end of the echoed line. It then waits for the prompt regexp and returns the clean text in between. Each console has a default prompt in the configuration, and callers can override it per call.

## Timeline and session log

Every control change, agent write, break, exec, `expect_send` and port state change is an event in the target's in-memory timeline. The browser shows it, so a human can see exactly what an agent did.

The same events, plus every received line and every write, are appended to a JSON-lines session log: `logs/<target>/<YYYY-MM-DD>.jsonl`. Each write records who sent it. Agents can read the log with `get_log`.

## Security

- Every REST and MCP request needs a bearer token. The browser trades its token for a single-use, 30-second ticket to open the WebSocket.
- `benchhub init` generates random secrets. The config file is created with mode 0600 and must not be shared.
- The default listen address is `127.0.0.1`. Sharing on a LAN is an explicit choice. benchhub must never be exposed to the internet: a console is usually a root shell.
- The web UI is served with a strict Content-Security-Policy and same-origin WebSocket checks.

## Packages

| Package | Role |
|---|---|
| `internal/stream` | ring buffer, console port loop, ANSI stripping, expect / expect-send / exec |
| `internal/target` | targets, control arbitration, timeline, device operations |
| `internal/drivers/serial` | serial ports via go.bug.st/serial |
| `internal/auth` | bearer tokens and WebSocket tickets |
| `internal/audit` | session logs |
| `internal/api` | REST and WebSocket |
| `internal/mcpserver` | MCP tools (official Go SDK, stateless streamable HTTP) |
| `internal/webui` | embedded browser UI |
| `internal/app` | wiring from configuration to a running server |
| `internal/fakedev` | simulated board on a pseudo terminal for tests and demos |
