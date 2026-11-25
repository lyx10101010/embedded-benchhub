# MCP tools

benchhub serves MCP over streamable HTTP at `/mcp`. Authenticate with `Authorization: Bearer <secret>` using a token whose role is `agent` (or `viewer` for read-only use).

```sh
claude mcp add --transport http benchhub http://<bench-pc>:7300/mcp \
  --header "Authorization: Bearer <agent secret>"
```

All tools accept `target` and `console`. Both can be omitted when there is only one target, and the console defaults to the target's first one. Errors start with a stable code in brackets, for example `[held]`.

## Tools

| Tool | Needs control | What it does |
|---|---|---|
| `list_targets` | no | Boards, consoles (connected, offsets, byte counts) and control state. |
| `status` | no | The same for one board. |
| `acquire_control` | — | Take control. Fails with `[held]` if a human or another agent holds it. |
| `release_control` | — | Give control back. |
| `console_read` | no | Without `since`: the latest output. With `since`: output after that offset, waiting up to `wait_ms` if nothing is new. Returns `next`. |
| `console_write` | yes | Send keys. C escapes: `\r` Enter, `\x03` Ctrl-C, `\x04` Ctrl-D, `\e` Escape. Set `literal` to send the text unchanged. |
| `console_expect` | no | Wait for a regexp in clean output. Without `since`, only new output counts. |
| `console_expect_send` | yes | Wait for a regexp and send a reply from inside the server the moment it matches. |
| `console_exec` | yes | Send a command line, skip the echo, wait for the prompt, return the output. |
| `console_break` | yes | Send a line break (`ms`, default 250, max 5000). |
| `console_set_lines` | yes | Set DTR and/or RTS. |
| `console_config` | yes | Change the baud rate. |
| `get_log` | no | Session log for a day: output, keys sent and by whom, control changes. |

Limits: waits default to 10 s and are capped at 120 s per call. A read returns at most 256 KiB (16 KiB by default).

## Error codes

| Code | Meaning | What to do |
|---|---|---|
| `not_holder` | You must call `acquire_control` first. | Acquire, then retry. |
| `held` | Someone else holds control. | Do not take it; ask the human. |
| `revoked` | A human took control while your call was waiting. | Stop, read the console, ask before acquiring again. |
| `read_only` | Your token is a viewer token. | — |
| `timeout` | The pattern or prompt did not appear in time. The message includes the output seen so far. | Read it; adjust the pattern or the timeout. After an `exec` timeout the command may still be running: send `\x03` and expect the prompt from the offset `console_write` returned. |
| `not_connected` | The serial port is closed (unplugged, in use by another program). | Check `list_targets` for `last_error`. |
| `unsupported` | The port lacks the feature (for example break). | — |
| `not_found` | Unknown target or console. | Check `list_targets`. |

## Typical session

```text
list_targets
acquire_control
console_read                                   → see what is on screen, note next
console_exec        cmd: "uname -a"
console_write       data: "reboot\r"
console_expect_send pattern: "Hit any key to stop autoboot"  send: "4"  timeout_ms: 90000
console_expect      pattern: "MT7628 # $"
console_exec        cmd: "printenv"
release_control
```

## REST equivalents

Every tool has a REST endpoint under `/api/v1/targets/{target}`:

| Method and path | Body |
|---|---|
| `GET /api/v1/targets` | |
| `POST …/control/acquire`, `POST …/control/release` | |
| `GET …/consoles/{console}/read?since=&max_bytes=&wait_ms=&raw=` | |
| `POST …/consoles/{console}/write` | `{"data": "ls\\r"}` → `{"written", "since"}`; pass `since` to `expect` |
| `POST …/consoles/{console}/expect` | `{"pattern": "...", "since": 0, "timeout_ms": 5000}` |
| `POST …/consoles/{console}/expect_send` | `{"pattern": "...", "send": "4", "timeout_ms": 90000}` |
| `POST …/consoles/{console}/exec` | `{"cmd": "uname -a", "prompt": "...", "timeout_ms": 10000}` |
| `POST …/consoles/{console}/break` | `{"ms": 250}` |
| `POST …/consoles/{console}/lines` | `{"dtr": false, "rts": true}` |
| `POST …/consoles/{console}/config` | `{"baud": 115200}` |
| `GET …/events?since=`, `GET …/log?day=&console=&limit=` | |

Errors use HTTP status codes (401, 403, 404, 408 timeout, 409 control, 501, 503) with a JSON body `{"error", "code", "holder"?, "partial"?}`.
