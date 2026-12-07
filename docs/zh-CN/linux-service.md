# 在 Linux 上作为服务运行 benchhub

[English](../linux-service.md)

工作台不一定是一台带浏览器的台式机。benchhub 可以跑在一台插着串口适配器和调试探针的 Linux 机器上，开机自动启动，再从另一台电脑的浏览器里管理。本文用 systemd 用户服务来搭建，全程不需要 root 运行。

## 1. 安装程序

从 [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest) 解压 Linux 包（或者用 `make linux` 自己编译），把程序放到下面服务文件要找的位置：

```sh
mkdir -p ~/.local/bin ~/.config/benchhub
install -m 0755 benchhub ~/.local/bin/benchhub
```

配置文件是 `~/.config/benchhub/benchhub.yaml`。benchhub 第一次启动时会创建它，会话日志（`logs/`）和上传的文件也放在它旁边。

## 2. 让你的用户能打开串口

大多数发行版上，串口属于 `dialout` 组（有些是 `uucp`）。把自己加进去，然后重新登录：

```sh
sudo usermod -aG dialout "$USER"
```

服务运行在你的用户管理器（user manager）里，它只带着启动时的那些组。如果它已经在运行，比如开了 lingering（第 4 步），要重启后才能拿到 `dialout`：`sudo systemctl restart user@$(id -u)`，或者重启机器。

USB 上的调试探针或继电器可能还需要一条 udev 规则，见 [openocd.md](openocd.md) 和 [power.md](power.md)。

## 3. 设置主人的密码

每个页面、每个请求都要登录，所以在 hub 的主人（就是你）有密码之前，别的机器上的浏览器进不来。设密码有两种办法。

**用设置码。** 启动 benchhub（第 4 步），然后找到它生成的设置码。设置码在 journal 里（`journalctl --user -u benchhub`，以“Setup: open … and enter the setup code”开头的那一行；benchhub 只往标准输出打印一次，它自己的 `logs/benchhub.log` 里只写文件名），也在配置文件旁边的 `setup-code.txt` 里（按下面的服务文件就是 `~/.config/benchhub/setup-code.txt`，只有文件所有者能读）。在自己的电脑上打开 `http://<服务器>:7300/`，输入设置码，再把密码输两遍，你就以主人的身份登录了。设置码每次启动都会换，只在主人还没有密码时有效，设置完成后文件会被删除。

**用命令行。** 在 benchhub 没有运行时执行：

```sh
benchhub password -config ~/.config/benchhub/benchhub.yaml
```

它会让你输两遍密码（标准输入不是终端时，读一行作为密码）。配置文件不存在就会创建，之后不再需要设置码。AI agent 以后在浏览器的 **设置 → AI 工具**（Settings → AI tools）里添加。

`benchhub password`、`benchhub token`（给主人换一个新令牌，打印一次）和 `benchhub agent add|token|rename|rm` 会修改配置文件，所以 benchhub 正在使用这个配置时它们会拒绝运行：先停掉服务，或者在 **设置** 里改。`benchhub agent list` 随时可以用。

## 4. 服务文件

把下面的内容保存为 `~/.config/systemd/user/benchhub.service`：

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

然后加载并启动：

```sh
systemctl --user daemon-reload
systemctl --user enable --now benchhub
```

用户服务在所有者最后一个会话结束时停止，所有者登录时才启动。要让它从开机一直跑到关机，不管有没有人登录，开一次 lingering：

```sh
loginctl enable-linger "$USER"
```

## 5. 从另一台电脑登录

在你自己电脑的浏览器里打开 `http://<服务器>:7300/`，用主人的密码登录。主人在任何一台机器上都能进 **设置**（Settings），所以添加设备和 agent 都不需要 SSH 隧道，也不需要服务器上有浏览器。别人不登录这个 hub：他们跑自己的 hub，你把板子共享给那个 hub，见 [README 里的“安全”一节](../../README.zh-CN.md#安全)和 [mesh.md](mesh.md)。

和任何工作台一样，每次启动后设备都是断开的：要用哪个设备时，点它的 **连接**（Connect）。如果希望某个设备在服务每次启动时（比如服务器重启后）都自动连上，就在它的 **常规**（General）标签页里勾上 **benchhub 启动时连接**（Connect when benchhub starts）。

## 密码在网络上是明文

benchhub 提供的是普通 HTTP。在局域网里，能看到流量的人就能读到你输入的密码，以及浏览器之后发送的令牌。有两种办法：

- 让 benchhub 只在服务器本机监听（**设置 → 网络 → 监听地址 → 仅本机**，Settings → Network → Listen on → This computer only；或者 `-listen 127.0.0.1:7300`），通过 SSH 隧道访问：`ssh -N -L 7300:127.0.0.1:7300 <服务器>`，然后打开 `http://localhost:7300/`。隧道不会替任何人登录：你还是要用密码登录，和从别的机器访问一样。隧道只是让密码不经过局域网。
- 在 benchhub 前面放一个终结 TLS 的反向代理（nginx、Caddy），让你的浏览器和 agent 用它的 `https://` 地址。代理必须转发 WebSocket，并原样传递 `Host` 头。

不管哪种办法，都不要把 benchhub 暴露到公网：控制台通常就是 root shell。

## 服务器上的其它账户

每个请求都要登录，从服务器本机发出的也一样，所以服务器上的其它账户没有密码或令牌就用不了网页。不过有两样东西对这台机器上的所有账户开放。

带调试探针的设备会在 `127.0.0.1` 上打开一个 GDB 端口（见 [debugging.md](debugging.md)），这个端口没法问是谁连进来。没有人持有这块板子的任何部分时，任何账户都能把调试器接到探针上；主人持有整块板子时，也能以主人的名义接入。

benchhub 保存的文件只靠文件权限保护：`benchhub.yaml`（密码哈希和令牌）、`sessions.json` 和 `setup-code.txt`（权限 0600）。配置目录要保持私有。需要设置时，设置码也会出现在 journal 里，服务的所有者以及 `adm`、`systemd-journal` 等组的成员都能读到；`logs/benchhub.log` 里没有设置码。

在别人也会登录的服务器上，用一个专门的账户运行 benchhub，让其他人从他们自己的 hub 使用板子，而不是给他们开 shell 账户，并在不想让他们碰到探针的设备上把 **供人使用的 GDB 端口**（GDB port for people）设为 `-1`。

## 日常操作

```sh
systemctl --user status benchhub
systemctl --user restart benchhub
journalctl --user -u benchhub            # benchhub 的输出；加 -f 持续跟踪
```

benchhub 还在配置文件旁边的 `logs/benchhub.log` 里记自己的日志。

**更新。** **检查更新**（Check for updates）和在其它工作台上一样：点页面右上角你的名字，会打开 **设置 → 关于与更新**（Settings → About & updates）。主人安装新版本时，benchhub 替换程序文件，并以同一个进程 ID 原地重启，所以 systemd 看不到停止。原来连着的设备会重新连接。服务的用户必须对 `~/.local/bin/` 有写权限。有板子正在通过串口烧录时，更新会被拒绝，等烧录完成再装。烧录期间执行 `systemctl --user stop` 或 `restart` 会停掉 esptool，芯片可能只写了一半。

## 登录功能出现之前的配置

很早的 benchhub 在配置里保存角色令牌（`tokens:`）和一份 SSH 密钥列表（`ssh_authorized_keys:`）。现在 benchhub 有了[主人和有名字的 agent](../../README.zh-CN.md#安全)，配置文件里还有这两节中的任何一节都会拒绝启动，报错会指向本文。迁移步骤：

1. 停掉 benchhub。
2. 从 `benchhub.yaml` 里删掉 `tokens:` 和 `ssh_authorized_keys:` 两节。
3. 还要用的 SSH 公钥放到 `owner:` 下的 `ssh_keys:` 里，或者以后在 **设置 → 账户**（Settings → Account）里添加。
4. 用 `benchhub password` 设主人的密码，或者启动 benchhub 后用设置码（第 3 步）。每个 AI agent 用 `benchhub agent add 名字` 添加一个，或者以后在 **设置 → AI 工具** 里添加。
5. 启动 benchhub。本 hub 的 agent 可以操作每块板子，除非你在设备的 **共享**（Sharing）标签页里改掉。
6. 在每个运行 agent 的地方，执行新的 `claude mcp add …` 命令：添加 agent 或给它换新令牌时，**设置 → AI 工具** 会显示这条命令。旧的共享 agent 令牌已经不能用了。

有多个用户的较新版本的配置文件不用这样做：benchhub 加载时会自动转换，journal 里会写明改了什么。如果先运行的是会修改文件的命令，例如 `benchhub password` 或 `benchhub agent add`，它也会转换文件，并把改动打印出来；`benchhub agent list` 会保存转换结果，这样它显示的 agent ID 不会再变。见 [README 里的“安全”一节](../../README.zh-CN.md#安全)。
