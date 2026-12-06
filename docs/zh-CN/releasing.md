# 发布版本

[English](../releasing.md)

一个版本就是一个版本标签。推送 `vX.Y.Z` 会运行 [`.github/workflows/release.yml`](../../.github/workflows/release.yml)，它会：

1. 在 Linux 上运行 `make check`；
2. 为 Windows、Linux 和 macOS 各编译并打包 x86-64 和 ARM64 两个版本（`scripts/package.sh`）；
3. 用 [git-cliff](https://git-cliff.org/) 根据上一个标签以来的 Conventional Commits 生成发布说明（`cliff.toml`）；
4. 发布一个 GitHub release，附上各个压缩包、发布说明 `changelog-vX.Y.Z.md` 和 `SHA256SUMS`。

任何一步失败，都不会发布任何东西。修好问题，在 GitHub 和本地删掉这个标签，再推送一次。

## 发布步骤

```sh
git switch main && git pull
git cliff --unreleased --strip header   # 预览发布说明
git tag v0.2.0
git push origin v0.2.0
```

版本号遵循[语义化版本](https://semver.org/lang/zh-CN/)。1.0 之前，新功能以及会破坏配置或 API 的改动升次版本号，修复升修订号。

只有形如 `vX.Y.Z` 的标签才会触发工作流。benchhub 的更新程序会比较这些版本号，所以标签发布后绝不能再移到别的提交上。

## 发布包里有什么

| 文件 | 内容 |
|---|---|
| `benchhub-vX.Y.Z-windows-amd64.zip`、`…-windows-arm64.zip` | `benchhub.exe`、`LICENSE`、`THIRD-PARTY-NOTICES.md`、两份 README |
| `benchhub-vX.Y.Z-linux-amd64.tar.gz`、`…-linux-arm64.tar.gz` | `benchhub`、`LICENSE`、`THIRD-PARTY-NOTICES.md`、两份 README |
| `benchhub-vX.Y.Z-darwin-amd64.tar.gz`、`…-darwin-arm64.tar.gz` | 同上，macOS 版 |
| `changelog-vX.Y.Z.md` | 发布说明 |
| `SHA256SUMS` | 以上所有文件的校验和 |

文件都放在压缩包的顶层，所以解压到一个文件夹后，`benchhub.yaml` 和 `logs/` 会在程序旁边。benchhub 的更新程序按这些文件名挑选压缩包，并用 `SHA256SUMS` 校验，所以文件名不要改。`THIRD-PARTY-NOTICES.md` 列出编译进程序的第三方代码的许可证；`make notices` 重新生成它，它过时的话 `make check` 会失败。

Windows 和 Linux 版本不开 cgo 交叉编译，`make package` 能在本地做出同样的四个压缩包。macOS 版本的串口库需要 cgo，所以在 macOS runner 上编译。

## 不发布也能试更新程序

`BENCHHUB_UPDATE_API` 让 benchhub 去另一个服务器找版本，这个服务器要像 GitHub 的 releases API 那样应答（`/repos/lyx10101010/embedded-benchhub/releases/latest`，带有指向各压缩包和 `SHA256SUMS` 的 `browser_download_url`）。编译一个带版本号的程序（`go build -ldflags "-X main.version=v0.1.0" ./cmd/benchhub`），用 `scripts/package.sh v0.2.0 linux amd64` 打包一个更新的版本，用一个本地小服务器提供这个文件夹，再设好这个变量启动旧程序。`internal/app` 里的更新测试用 `internal/update/updatetest` 做的是同一件事。

## macOS：第一次启动

macOS 版的程序没有签名。macOS 会给下载的文件打上标记并拒绝运行。去掉一次标记即可：

```sh
xattr -d com.apple.quarantine benchhub
```
