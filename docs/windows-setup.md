# Running benchhub on a Windows bench PC

The common setup: the board's USB-serial adapter is plugged into a Windows PC, and the AI agent runs on another machine on the same network.

## 1. Get the binary

Build it on any machine with Go 1.25 or newer:

```sh
make windows        # → dist/benchhub-windows-amd64.exe
```

Copy the `.exe` into a folder of its own on the Windows PC, for example `C:\benchhub\`. benchhub keeps its configuration (`benchhub.yaml`) and session logs (`logs\`) next to it.

## 2. Start it

Close any terminal program (PuTTY, SecureCRT, MobaXterm) that has the board's COM port open: a COM port can be opened by only one program.

Double-click `benchhub-windows-amd64.exe`. A console window shows the addresses, and the browser opens `http://localhost:7300/`.

The first time, Windows Defender Firewall asks whether benchhub may communicate on networks. Allow **private networks** so agents on other machines can connect. This covers both ports, 7300 for the web UI and MCP, and 7322 for SSH. Never forward them to the internet.

## 3. Add the board

On the **Add your first device** page, pick the COM port. Ports are listed with their USB product names, for example `COM8 — CP2102 USB to UART Bridge Controller`. Set the baud rate and click **Add device**.

- The **Shell prompt** preset tells agents' `console_exec` when a command has finished. "Linux shell + U-Boot" covers OpenWrt and most U-Boot builds.
- **Advanced** has data bits, parity, stop bits and the key sent for Enter.
- A board that is on the network can be added with **SSH** instead of a serial port: its address, the user, and a password or a private key file on the bench PC. The board's host key is saved on the first connection; if the board is reinstalled, open the device and click **Forget** next to the key.
- Change or delete a device later with the pencil button in the header.

## 4. Connect the AI agent and colleagues

Click **Connect AI & people** in the sidebar.

- Copy the `claude mcp add …` command and run it on the computer where Claude Code runs. Other MCP clients can use the JSON snippet.
- Send the share link to colleagues who should be able to type. Send the watch-only link to those who should only watch.
- If a link or the agent token leaks, make a new one in the same dialog. The old one stops working at once.

- People who prefer PuTTY or `ssh` use the command under **Your own terminal (SSH)**, for example `ssh -p 7322 router-01@192.168.1.20`, with the share link's token as the password. <kbd>Ctrl</kbd>+<kbd>]</kbd> opens the menu (take control, hand to AI, break, quit). Set `ssh_listen: off` in `benchhub.yaml` to turn SSH off.

If the PC has several network adapters, choose the address the other machines can reach.

## 5. Working together

- The control pill in the header shows who holds the board: you, a colleague, or the AI agent.
- **Hand to AI** releases control so the agent can acquire it. **Take control** takes it back at any time; any call the agent is waiting on fails with `revoked`.
- While someone else holds the board, your keys are not sent and a banner says who has it.
- If you stop typing for 10 minutes, control is released automatically. Change or turn this off in **Settings**.
- The activity panel on the right lists every action, with agent actions highlighted.

## Running without a window

`benchhub-windows-amd64.exe -no-browser` skips opening the browser. Other options:

- `-listen 127.0.0.1:7300` keeps benchhub on this PC only;
- `-config D:\bench\benchhub.yaml` uses another configuration file.

## Troubleshooting

| Symptom | Cause |
|---|---|
| "Port closed" in the header, `Access is denied` in the console window | Another program has the COM port open. |
| The COM number changed after replugging | Windows assigned a new number; edit the device (USB serial matching is planned). |
| Garbage characters | Wrong baud rate. |
| Keys stop reaching the board after pressing Esc (for example vi will not quit); a "Keys are not going to the terminal" hint appears | A browser extension with Vim-style keys (Vimium, Vimium C, Surfingkeys, …) takes Esc and moves focus out of the terminal. Exclude the benchhub address in the extension, or use the **Esc** button in the header. |
| The agent cannot connect | Check the firewall prompt was allowed for the network the agent is on, that the address in **Connect AI & people** is reachable from the agent's machine, and that the agent uses the current token. |
| `cannot listen on 0.0.0.0:7300` | benchhub is already running, or another program uses port 7300 (`-listen 0.0.0.0:7400`). |
