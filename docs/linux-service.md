# Running benchhub as a service on Linux

[简体中文](zh-CN/linux-service.md)

A bench doesn't have to be a desktop PC with a browser. benchhub can run on a Linux machine with the serial adapters and probes plugged in, start at boot, and be administered from a browser on another machine. This page sets that up with a systemd user unit, so nothing runs as root.

## 1. Install the program

Unpack the Linux package from [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest) (or build it with `make linux`) and put the program where the unit below expects it:

```sh
mkdir -p ~/.local/bin ~/.config/benchhub
install -m 0755 benchhub ~/.local/bin/benchhub
```

The configuration lives in `~/.config/benchhub/benchhub.yaml`. benchhub creates it on the first start, and keeps session logs (`logs/`) and uploads next to it.

## 2. Let your user open the serial ports

On most distributions serial ports belong to the `dialout` group (`uucp` on some). Add yourself, then log in again:

```sh
sudo usermod -aG dialout "$USER"
```

The service runs in your user manager, which keeps the groups it started with. If the manager was already running, for example because lingering is on (step 4), it picks up `dialout` only after a restart: `sudo systemctl restart user@$(id -u)`, or reboot.

A debug probe or a relay on USB may need a udev rule as well; see [openocd.md](openocd.md) and [power.md](power.md).

## 3. Create the first administrator

Every page and every request needs a sign-in, so a browser on another machine has no way in until an administrator exists. There are two ways to create the first one.

**With the setup code.** Start benchhub (step 4), then find the code it made. It is in the journal (`journalctl --user -u benchhub`, on a line starting "Setup: open … and enter the setup code"; benchhub prints it to standard output once, and its own `logs/benchhub.log` only names the file) and in `setup-code.txt` next to the configuration file (`~/.config/benchhub/setup-code.txt` with the unit below, readable by its owner only). Open `http://<server>:7300/` on your own PC and enter the code, a name and a password: you are signed in as the first administrator. The code changes at every start, works only while no administrator can sign in, and the file is deleted when you are done.

**With the command line.** Run this while benchhub is not running:

```sh
benchhub user add alice -admin -config ~/.config/benchhub/benchhub.yaml
```

It asks for a password twice (or reads one line from standard input when that is not a terminal) and prints the user's personal token once. The file is created if it is missing, and no setup code is needed afterwards. Add other users and AI agents later on the **Users** tab in the browser.

`benchhub user add|list|passwd|token|rename|rm` edit the file, so they refuse to run while benchhub is serving that configuration: stop the service first, or use the **Users** tab. `benchhub user list` works at any time.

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

A user unit stops when its owner's last session ends and starts only when they log in. To keep it running from boot to shutdown whether or not anyone is logged in, turn on lingering once:

```sh
loginctl enable-linger "$USER"
```

## 5. Sign in from another machine

Open `http://<server>:7300/` in a browser on your own PC and sign in with the administrator's name and password. Administrators get **Settings** from any machine, so adding devices, users and agents needs neither an SSH tunnel nor a browser on the server. Someone who is not an administrator signs in the same way and sees the boards they have access to; see [Security in the README](../README.md#security).

Devices start disconnected after every start, as on any bench: click **Connect** on a device when you need it.

## Passwords cross the network in clear text

benchhub serves plain HTTP. On a LAN, anyone who can watch the traffic can read the password you type and the token your browser sends afterwards. You have two ways around that:

- Keep benchhub on the server (**Settings → Network → Listen on → This computer only**, or `-listen 127.0.0.1:7300`) and reach it through an SSH tunnel: `ssh -N -L 7300:127.0.0.1:7300 <server>`, then open `http://localhost:7300/`. The tunnel signs nobody in: everyone still signs in with their own name and password, as from any other machine. It only keeps the password off the LAN.
- Put a reverse proxy that terminates TLS (nginx, Caddy) in front of benchhub and let people and agents use its `https://` address. The proxy must forward WebSockets and pass the original `Host` header on.

Either way, never expose benchhub to the internet: a console is usually a root shell.

## Other accounts on the server

Every request needs a sign-in, from the server itself too, so another account on the server gets no web access without a name and password or a token. Two things are open to every account on the machine, though.

A device with a debug probe opens a GDB port on `127.0.0.1` (see [debugging.md](debugging.md)), and that port cannot ask who connects. Any account can attach a debugger to the probe when nobody holds any part of the board, or when a person of this hub holds the whole board, in that person's name.

The files benchhub keeps are protected by file permissions only: `benchhub.yaml` (password hashes and tokens), `sessions.json` and `setup-code.txt` (mode 0600). Keep the configuration directory private. While setup is needed, the setup code is also in the journal, which the unit's owner and members of groups such as `adm` or `systemd-journal` can read; `logs/benchhub.log` does not hold it.

On a server that others log in to, run benchhub under an account of its own, give the others users in benchhub rather than shell accounts, and set **GDB port for people** to `-1` on devices whose probe they must not reach.

## Day to day

```sh
systemctl --user status benchhub
systemctl --user restart benchhub
journalctl --user -u benchhub            # what benchhub says; add -f to follow
```

benchhub also keeps its own log in `logs/benchhub.log` next to the configuration.

**Updates.** **Check for updates** works as on any bench: click your name at the top right of the page, which opens **Settings → About & updates**. When an administrator installs a release, benchhub replaces the program file and restarts in place with the same process ID, so systemd sees no stop. Devices that were connected are connected again. The unit's user must be able to write to `~/.local/bin/`. While a board is being flashed over its serial port, the update is refused until the flash is done. A `systemctl --user stop` or `restart` during such a flash stops esptool, and the chip may be left half-written.

## Configurations from before users existed

Older versions of benchhub kept role tokens (`tokens:`) and one list of SSH keys (`ssh_authorized_keys:`) in the configuration. benchhub now has [users](../README.md#security) and refuses to start with a file that still has either section; the error points here. To move over:

1. Stop benchhub.
2. Delete the `tokens:` and `ssh_authorized_keys:` sections from `benchhub.yaml`.
3. Create the users with `benchhub user add`, or sign in with the setup code (step 3) and use the **Users** tab: one administrator for yourself, one `-kind agent` user for each agent, and one user for each colleague. SSH keys go under their owner's `ssh_keys:`, or into **SSH public keys (optional)** on the **Users** tab later.
4. Start benchhub. Every signed-in user of this hub can watch a board without an `access:` block, and only administrators can operate it. Give people and agents `operate` on a board under **Boards** on their page in the **Users** tab, or in the device's **Access** tab.
5. Run the new `claude mcp add …` command from the **Connect** tab wherever an agent runs. The old shared agent token no longer works.
