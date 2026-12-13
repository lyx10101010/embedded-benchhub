# benchhub build helpers.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
DIST    := dist

.PHONY: all build windows linux package test vet fmt check clean web-vendor notices

all: check build

## build: binary for this machine
build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/benchhub ./cmd/benchhub

## windows: benchhub.exe for 64-bit Windows
windows:
	GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/benchhub-windows-amd64.exe ./cmd/benchhub

## linux: binaries for 64-bit Linux (x86 and ARM)
linux:
	GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/benchhub-linux-amd64 ./cmd/benchhub
	GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/benchhub-linux-arm64 ./cmd/benchhub

## package: release archives for Windows and Linux in dist/, as the release
## workflow makes them (macOS needs cgo and is built on a Mac)
package:
	CGO_ENABLED=0 scripts/package.sh $(VERSION) windows amd64
	CGO_ENABLED=0 scripts/package.sh $(VERSION) windows arm64
	CGO_ENABLED=0 scripts/package.sh $(VERSION) linux amd64
	CGO_ENABLED=0 scripts/package.sh $(VERSION) linux arm64

## test: unit and end-to-end tests (the e2e tests need a pseudo terminal)
test:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

## check: formatting, vet (also as for Windows, where most benches run
## and no test of this machine looks), tests and the third-party notices
## (the notices need every release platform's modules in the module
## cache: the first run downloads them)
check:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	go vet ./...
	GOOS=windows CGO_ENABLED=0 go vet ./...
	go test -race ./...
	go run ./scripts/notices -check

## notices: rewrite THIRD-PARTY-NOTICES.md from the modules a release
## compiles in (after adding or updating a dependency)
notices:
	go run ./scripts/notices

## web-vendor: refresh the vendored xterm.js files (needs npm)
web-vendor:
	./scripts/update-web-vendor.sh

clean:
	rm -rf $(DIST)
