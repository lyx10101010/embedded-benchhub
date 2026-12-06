# Releasing

[简体中文](zh-CN/releasing.md)

A release is a version tag. Pushing `vX.Y.Z` runs [`.github/workflows/release.yml`](../.github/workflows/release.yml), which:

1. runs `make check` on Linux;
2. builds and packs benchhub for Windows, Linux and macOS, each for x86-64 and ARM64 (`scripts/package.sh`);
3. writes the release notes with [git-cliff](https://git-cliff.org/) from the Conventional Commits since the previous tag (`cliff.toml`);
4. publishes a GitHub release with the archives, the notes as `changelog-vX.Y.Z.md`, and `SHA256SUMS`.

If a step fails, nothing is published. Fix the cause, delete the tag on GitHub and locally, and push it again.

## Making one

```sh
git switch main && git pull
git cliff --unreleased --strip header   # what the notes will say
git tag v0.2.0
git push origin v0.2.0
```

Versions follow [semantic versioning](https://semver.org/). Until 1.0, the minor number goes up for new features and for changes that break a configuration or an API, and the patch number goes up for fixes.

Only plain `vX.Y.Z` tags start the workflow. benchhub's updater compares these versions, so never move a published tag to another commit.

## What a release contains

| File | Contents |
|---|---|
| `benchhub-vX.Y.Z-windows-amd64.zip`, `…-windows-arm64.zip` | `benchhub.exe`, `LICENSE`, `THIRD-PARTY-NOTICES.md`, both READMEs |
| `benchhub-vX.Y.Z-linux-amd64.tar.gz`, `…-linux-arm64.tar.gz` | `benchhub`, `LICENSE`, `THIRD-PARTY-NOTICES.md`, both READMEs |
| `benchhub-vX.Y.Z-darwin-amd64.tar.gz`, `…-darwin-arm64.tar.gz` | the same, for macOS |
| `changelog-vX.Y.Z.md` | the release notes |
| `SHA256SUMS` | checksums of all of the above |

The files sit at the top of each archive, so unpacking into a folder puts `benchhub.yaml` and `logs/` next to the program. benchhub's updater picks its archive by these names and checks it against `SHA256SUMS`, so keep the names as they are. `THIRD-PARTY-NOTICES.md` carries the licenses of the third-party code compiled into the program; `make notices` rewrites it, and `make check` fails when it is out of date.

The Windows and Linux builds are cross-compiled without cgo, and `make package` makes the same four archives locally. The macOS builds need cgo for the serial port library, so they are built on a macOS runner.

## Trying the updater without a release

`BENCHHUB_UPDATE_API` points benchhub at another server that answers like GitHub's releases API (`/repos/lyx10101010/embedded-benchhub/releases/latest`, with `browser_download_url`s for the archives and `SHA256SUMS`). Build a program with a release number (`go build -ldflags "-X main.version=v0.1.0" ./cmd/benchhub`), pack a later one with `scripts/package.sh v0.2.0 linux amd64`, serve that folder from a small local server, and start the older program with the variable set. The update tests in `internal/app` do the same with `internal/update/updatetest`.

## macOS: the first start

The macOS binaries are not signed. macOS marks a downloaded file and refuses to start it. Remove the mark once:

```sh
xattr -d com.apple.quarantine benchhub
```
