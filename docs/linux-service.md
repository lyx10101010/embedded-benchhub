# Running benchhub as a service on Linux

A bench does not have to be a desktop PC with a browser. benchhub can run on a Linux machine with the serial adapters and probes plugged in, start at boot, and be administered from another machine's browser. This page sets that up with a systemd user unit, so nothing runs as root.

## 1. Install the program

Unpack the Linux package from [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest) (or build it with `make linux`) and put the program where the unit below expects it:

```sh
mkdir -p ~/.local/bin ~/.config/benchhub
install -m 0755 benchhub ~/.local/bin/benchhub
```

The configuration lives in `~/.config/benchhub/benchhub.yaml`. benchhub creates it on first start; session logs (`logs/`) and uploads go next to it.

## 2. Let your user open the serial ports

Serial ports belong to the `dialout` group on most distributions (`uucp` on some). Add yourself, then log in again:

```sh
sudo usermod -aG dialout "$USER"
```

The service runs in your user manager, which keeps the groups it started with. If it was already running, for example because lingering is on (step 4), it picks up `dialout` only after it restarts: `sudo systemctl restart user@$(id -u)`, or reboot.

A debug probe or a relay on USB may need a udev rule as well; see [openocd.md](openocd.md) and [power.md](power.md).

## 3. Create the first administrator

Every page and every request needs a sign-in, so a browser on another machine has no way in until an administrator exists. There are two ways to make the first one.

**With the setup code.** Start benchhub (step 4), then read the code it made, either in the journal (`journalctl --user -u benchhub`, a line starting "Setup: open … and enter the setup code"; benchhub prints it to standard output once, and its own `logs/benchhub.log` only points to the file) or in `setup-code.txt` next to the configuration file (`~/.config/benchhub/setup-code.txt` with the unit below; readable by its owner only). Open `http://<server>:7300/` on your own PC, enter the code, a name and a password, and you are signed in as the first administrator. The code is new at every start, works only while no administrator can sign in to the page, and the file is deleted when you are done.

**With the command line.** Run this while benchhub is not running:

```sh
benchhub user add alice -admin -config ~/.config/benchhub/benchhub.yaml
```

It asks for a password twice (or reads one line from standard input when it is not a terminal) and prints the user's personal token once. The file is created if it is missing, and no setup code is needed afterwards. Other users, and AI agents, can be added later in the browser on the **Users** tab.

`benchhub user add|list|passwd|token|rename|rm` edit the file, so they refuse to run while benchhub is serving that configuration: stop the service first, or use the **Users** tab in the browser. `benchhub user list` works at any time.

## 4. The unit

Save this as `~/.config/systemd/user/benchhub.service`:

```ini
[Unit]
Description=benchhub: share bench hardware between people and AI agents
After=network-online.target

[Service]
ExecStart=%h/.local/bin/benchhub serve -config %h/.config/benchhub/benchhub.yaml -no-browser
Restart=always
RestartSec=10

[Install]
WantedBy=default.target
```

Then load and start it:

```sh
systemctl --user daemon-reload
systemctl --user enable --now benchhub
```

A user unit stops when its owner's last session ends, and starts only when they log in. To run it from boot to shutdown whether or not anyone is logged in, turn on lingering once:

```sh
loginctl enable-linger "$USER"
```

## 5. Sign in from another machine

Open `http://<server>:7300/` in a browser on your own PC and sign in with the administrator's name and password. Administrators have **Settings** from any machine, so adding devices, users and agents needs no SSH tunnel and no browser on the server. A person who is not an administrator signs in the same way and sees the boards they have access to; see [Security in the README](../README.md#security).

Devices start disconnected after every start, as on any bench: click **Connect** on a device when you need it.

## Passwords cross the network in clear text

benchhub serves plain HTTP. On a LAN, the password you type and the token your browser then sends can be read by anyone who can watch the traffic. Either:

- keep benchhub on the server (**Settings → Network → Listen on → this computer only**, or `-listen 127.0.0.1:7300`) and reach it through an SSH tunnel: `ssh -N -L 7300:127.0.0.1:7300 <server>`, then open `http://localhost:7300/`. Through the tunnel nobody is signed in: everyone signs in with their own name and password, as from any other machine. The tunnel only keeps the password off the LAN; or
- put a reverse proxy that terminates TLS in front of it (nginx, Caddy) and let people and agents use its `https://` address. The proxy must forward WebSockets and pass the original `Host` header on.

Never expose benchhub to the internet either way: a console is usually a root shell.

## Other accounts on the server

Every request needs a sign-in, from the server itself too, so another account on the server gets no web access without a name and password or a token. Two things are open to every account on the machine, though. A device with a debug probe opens a GDB port on `127.0.0.1` (see [debugging.md](debugging.md)), which cannot ask who connects: any account can attach a debugger to the probe when nobody holds any part of the board, and in the name of a person of this hub who holds the whole board. And the files that benchhub keeps are protected by file permissions only: `benchhub.yaml` (password hashes and tokens), `sessions.json` and `setup-code.txt` (mode 0600), so keep the configuration directory private. While setup is needed, the setup code is also in the journal, which the unit's owner and the members of groups such as `adm` or `systemd-journal` can read; `logs/benchhub.log` does not hold it. On a server that others log in to, run benchhub under an account of its own, give the others users in benchhub rather than shell accounts, and set **GDB port for people** to `-1` on devices whose probe they must not reach.

## Day to day

```sh
systemctl --user status benchhub
systemctl --user restart benchhub
journalctl --user -u benchhub            # what benchhub says; add -f to follow
```

benchhub also keeps its own log in `logs/benchhub.log` next to the configuration.

**Updates.** **Check for updates** (your name at the top right of the page, which opens **Settings → About & updates**) works as on any bench. When an administrator installs a release, benchhub replaces the program file and restarts in place with the same process ID, so systemd does not see a stop. Devices that were connected are connected again. The unit's user must be able to write to `~/.local/bin/` for this to work.

## Configurations from before users existed

Older versions of benchhub kept role tokens (`tokens:`) and one list of SSH keys (`ssh_authorized_keys:`) in the configuration. benchhub now has [users](../README.md#security), and refuses to start with a file that still has either section, saying so and pointing here. To move over:

1. Stop benchhub.
2. Delete the `tokens:` and `ssh_authorized_keys:` sections from `benchhub.yaml`.
3. Create the users with `benchhub user add`, or sign in with the setup code (step 3) and use the **Users** tab: one administrator for yourself, one `-kind agent` user for each agent, and one user for each colleague. SSH keys go under their owner's `ssh_keys:`, or into the **Users** tab later.
4. Start benchhub. Boards without an `access:` block can be watched by every signed-in user and operated only by administrators; give people and agents `operate` on a board on the **Users** tab (a user's **Boards**), or in the device's **Access** tab.
5. Run the new `claude mcp add …` command from the **Connect** tab wherever an agent runs: the old shared agent token no longer works.
