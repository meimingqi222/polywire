GO ?= go
BUN ?= bun
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.2.0-dev)

.PHONY: test test-race bench vet build-web build build-desktop build-release package-macos clean

test:
	cd proto && $(GO) test ./...
	$(GO) test ./...

test-race:
	cd proto && $(GO) test -race -count=1 ./...
	$(GO) test -race -count=1 ./...

bench:
	cd proto && $(GO) test -bench=. -benchmem ./pipeline

vet:
	cd proto && $(GO) vet ./...
	$(GO) vet ./...
	@if [ "$$($(GO) env GOOS)" = "darwin" ]; then \
		cd cmd/polywire-desktop && GOWORK=off $(GO) vet ./...; \
	else \
		cd cmd/polywire-desktop && GOWORK=off CGO_ENABLED=0 $(GO) vet -tags purego ./...; \
	fi

build-web:
	cd web && $(BUN) run build

# Local developer build into bin/ (includes .app on macOS)
build:
	VERSION=$(VERSION) ./scripts/build.sh --target cli --keep-bin

build-desktop:
	VERSION=$(VERSION) ./scripts/build.sh --target desktop --keep-bin

# Release packages into dist/ for current OS/arch (arm64 + amd64)
build-release:
	VERSION=$(VERSION) ./scripts/build.sh --release --package --arch all

package-macos:
	./scripts/package-macos.sh --arch arm64 --out-dir bin --arm64-bin bin/polywire-desktop --version $(VERSION)

clean:
	rm -rf bin dist web/dist
