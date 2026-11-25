# Running benchhub on a Windows bench PC

This guide covers the most common setup: the board's serial adapter is plugged into a Windows PC, and the AI agent runs on another machine on the same LAN.

## 1. Get the binary

Build it on any machine with Go 1.25 or newer:

```sh
make windows        # → dist/benchhub-windows-amd64.exe
```

Copy the `.exe` to a folder on the Windows PC, for example `C:\benchhub\`.

## 2. Find the port

Close any terminal program (PuTTY, SecureCRT, MobaXterm) that has the port open: a COM port can only be opened by one program. Then run:

```powershell
cd C:\benchhub
.\benchhub-windows-amd64.exe ports
```

```text
PORT  USB   VID:PID    SERIAL    PRODUCT
COM5  true  10c4:ea60  0001      CP2102 USB to UART Bridge Controller
```

## 3. Create the configuration

```powershell
.\benchhub-windows-amd64.exe init -port COM5
```

This writes `benchhub.yaml` with three fresh tokens (human, agent, viewer). Edit it:

- `listen: 0.0.0.0:7300` to accept connections from the LAN;
- `baud`, and a `prompt` that matches your board's shell (see `examples/targets/`).

Keep the file private: the secrets give full control of the board.

## 4. Allow the port in the firewall

In an administrator PowerShell:

```powershell
New-NetFirewallRule -DisplayName "benchhub" -Direction Inbound -Protocol TCP -LocalPort 7300 -Action Allow -Profile Private
```

Restrict it to the private profile, and if you can, to the agent machine's address (`-RemoteAddress`). Never forward this port to the internet.

## 5. Start it

```powershell
.\benchhub-windows-amd64.exe serve
```

Open `http://localhost:7300/` in a browser and paste the `human` secret. On the agent machine, register the MCP endpoint with the `agent` secret:

```sh
claude mcp add --transport http benchhub http://<windows-pc-ip>:7300/mcp \
  --header "Authorization: Bearer <agent secret>"
```

## 6. Working together

- The control chip in the header shows who holds the board.
- When the agent holds it, your keystrokes are not sent. Click **Take back** to take control; the agent's pending call fails with `revoked`.
- **Hand to AI** releases your control so the agent can acquire it.
- The timeline on the right lists every action, with agent actions highlighted.
- Session logs are in `logs\<target>\<date>.jsonl` next to the config.

## Troubleshooting

| Symptom | Cause |
|---|---|
| "port closed" in the header, `Access is denied` in the log | Another program has the COM port open. |
| The COM number changed after replugging | Windows assigned a new number; update `port` (USB serial matching is planned). |
| Garbage characters | Wrong `baud`. |
| Keys stop reaching the board after pressing Esc (for example vi will not quit); a "Keys are not going to the terminal" hint appears | A browser extension with Vim-style keys (Vimium, Vimium C, Surfingkeys, …) takes Esc and moves focus out of the terminal. Exclude the benchhub address in the extension, or use the **Esc** button in the toolbar. |
| The agent cannot connect | Check `listen`, the firewall rule, and that the agent uses the `agent` secret. |
