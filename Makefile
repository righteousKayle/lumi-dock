.PHONY: all build build-web build-cli build-hub build-agent test test-hub test-agent test-web e2e e2e-cli clean

CARGO := $(HOME)/.cargo/bin/cargo
GO ?= go
PNPM := pnpm

all: build

build-web:
	cd web && $(PNPM) install --frozen-lockfile
	cd web && $(PNPM) run build
	mkdir -p hub/internal/webui/dist
	find hub/internal/webui/dist -type f ! -name .gitkeep -delete
	cp -r web/dist/* hub/internal/webui/dist/

build-cli:
	mkdir -p bin
	cd hub && $(GO) build -o ../bin/lumi ./cmd/lumi

build-hub:
	mkdir -p bin
	cd hub && $(GO) build -o ../bin/lumi-hub ./cmd/lumi-hub

build-agent:
	mkdir -p bin
	cd agent && PATH="$(HOME)/.cargo/bin:$$PATH" $(CARGO) build --release --bin lumi-agent
	cp agent/target/release/lumi-agent bin/lumi-agent

build: build-web build-hub build-agent build-cli

test-hub:
	cd hub && $(GO) test -race -v ./...

test-agent:
	cd agent && PATH="$(HOME)/.cargo/bin:$$PATH" $(CARGO) test --workspace

test-web:
	cd web && $(PNPM) run typecheck && $(PNPM) run build

test: test-hub test-agent test-web

e2e: build
	bash scripts/e2e_verify.sh
	python3 -B scripts/cli_verify.py

e2e-cli: build-cli
	python3 -B scripts/cli_verify.py

clean:
	rm -rf bin web/dist agent/target

.PHONY: package-linux package-windows package-macos
package-linux:
	bash packaging/build.sh linux
package-windows:
	bash packaging/build.sh windows
package-macos:
	bash packaging/macos/build.sh
