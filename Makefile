.PHONY: install doctor dev-core dev-all build lint vet fmt-check sec vuln test scripts-test ci tools dist-bundle

# Desktop apps embed their built frontend, so `go vet ./...` cannot load their
# root package before `pnpm build`. Their Makefiles vet every loadable package;
# the other in-repo workspace modules vet whole.
NON_APP_MODULES      := core pkg/agentclient pkg/appsdk pkg/metrics pkg/updater deploy/combined
EMBEDDED_APP_MODULES := apps/db-manager apps/dns-manager apps/file-manager
SERVER_APP_MODULES   := apps/webmail
APP_MODULES          := $(EMBEDDED_APP_MODULES) $(SERVER_APP_MODULES)
GO_MODULES           := $(NON_APP_MODULES) $(APP_MODULES)

# Pinned tool versions — Renovate raises them with core/Makefile and the ci-go image.
# renovate: datasource=go depName=github.com/golangci/golangci-lint/v2
GOLANGCI_LINT_VERSION := v2.16.0
# renovate: datasource=go depName=github.com/securego/gosec/v2
GOSEC_VERSION         := v2.30.0
# renovate: datasource=go depName=golang.org/x/vuln
GOVULNCHECK_VERSION   := v1.11.0
# GOBIN from the environment wins, the same order `go env GOBIN` uses, and
# without shelling out: the scripts-test image has make and bash but no Go
# toolchain, so `$(shell go env ...)` is empty there.
GO_TOOL_BIN            := $(GOBIN)
ifeq ($(GO_TOOL_BIN),)
GO_TOOL_BIN            := $(shell go env GOBIN 2>/dev/null)
endif
ifeq ($(GO_TOOL_BIN),)
GO_TOOL_BIN            := $(shell go env GOPATH 2>/dev/null | awk -F: '{print $$1}')/bin
endif
GOLANGCI_LINT          := $(GO_TOOL_BIN)/golangci-lint

# Wails v3 desktop apps compile GTK 4 and WebKitGTK 6.0 through cgo on Linux.
# There the Go gates use its CGO-free purego backend, as CI does, so they load
# without those headers. macOS keeps the native backend.
ifeq ($(shell go env GOOS 2>/dev/null),linux)
DESKTOP_GOFLAGS        := GOFLAGS="$(strip $(GOFLAGS) -tags=purego)"
endif

install:
	pnpm install
	@for dir in $(GO_MODULES); do \
		( cd $$dir && go mod download ) || exit 1; \
	done

doctor:
	./scripts/doctor.sh

dev-core:
	$(MAKE) -C core dev

dev-all:
	@./scripts/dev-all.sh

build:
	pnpm -r build
	$(MAKE) -C core build

# `config verify` first: golangci-lint v2 drops a config key it does not
# recognise without a word, so a stale key turns its gate off in silence.
lint:
	"$(GOLANGCI_LINT)" config verify
	pnpm -r lint
	@for dir in $(NON_APP_MODULES); do \
		echo "==> golangci-lint $$dir"; \
		( cd $$dir && "$(GOLANGCI_LINT)" run ./... ) || exit 1; \
	done
	@for dir in $(EMBEDDED_APP_MODULES); do \
		echo "==> golangci-lint $$dir"; \
		( cd $$dir && $(DESKTOP_GOFLAGS) "$(GOLANGCI_LINT)" run ./appinit ./cmd/... ./internal/... ) || exit 1; \
	done
	@( cd apps/webmail && "$(GOLANGCI_LINT)" run ./cmd/server ./internal/... ./test/... )

vet:
	@for dir in $(NON_APP_MODULES); do \
		echo "==> go vet $$dir"; \
		( cd $$dir && go vet ./... ) || exit 1; \
	done
	@for dir in $(EMBEDDED_APP_MODULES); do \
		$(DESKTOP_GOFLAGS) $(MAKE) -C $$dir vet || exit 1; \
	done
	@for dir in $(SERVER_APP_MODULES); do \
		$(MAKE) -C $$dir vet || exit 1; \
	done

# fmt-check fails if any Go file is not gofmt-clean. It runs first in `ci`
# because a formatting miss is the cheapest failure to surface.
fmt-check:
	@files="$$(gofmt -l $(GO_MODULES))"; status=$$?; \
		if [ "$$status" -ne 0 ]; then exit "$$status"; fi; \
		if [ -n "$$files" ]; then \
			echo "Files not formatted:"; \
			printf '%s\n' "$$files"; \
			exit 1; \
		fi

# Static security analysis. Loadable packages exclude G104 because
# golangci-lint's errcheck already covers unhandled errors with a curated
# exclusion list. Embedded desktop entry points need a separate G104 pass
# because the linter cannot load them before frontend assets are built.
sec:
	@for dir in $(NON_APP_MODULES); do \
		echo "==> gosec $$dir"; \
		( cd $$dir && "$(GO_TOOL_BIN)/gosec" -quiet -exclude=G104 -exclude-dir=frontend ./... ) || exit 1; \
	done
	@for dir in $(EMBEDDED_APP_MODULES); do \
		echo "==> gosec $$dir"; \
		mkdir -p $$dir/frontend/dist; \
		test -e $$dir/frontend/dist/index.html || : > $$dir/frontend/dist/index.html; \
		( cd $$dir && $(DESKTOP_GOFLAGS) "$(GO_TOOL_BIN)/gosec" -quiet -exclude=G104 -exclude-dir=frontend ./... ) || exit 1; \
	done
	@( cd apps/webmail && "$(GO_TOOL_BIN)/gosec" -quiet -exclude=G104 -exclude-dir=frontend ./cmd/server ./internal/... ./test/... )

# Scan reachable code in every loadable package. Embedded desktop entry points
# need built frontend assets, so scan their complete module graphs separately.
vuln:
	@for dir in $(NON_APP_MODULES); do \
		echo "==> govulncheck $$dir"; \
		( cd $$dir && "$(GO_TOOL_BIN)/govulncheck" ./... ) || exit 1; \
	done
	@for dir in $(EMBEDDED_APP_MODULES); do \
		echo "==> govulncheck $$dir"; \
		mkdir -p $$dir/frontend/dist; \
		test -e $$dir/frontend/dist/index.html || : > $$dir/frontend/dist/index.html; \
		( cd $$dir && $(DESKTOP_GOFLAGS) "$(GO_TOOL_BIN)/govulncheck" ./... ) || exit 1; \
	done
	@( cd apps/webmail && "$(GO_TOOL_BIN)/govulncheck" ./cmd/server ./internal/... ./test/... )

test:
	pnpm -r --if-present test
	( cd core && go test -v -race -short ./... )
	( cd pkg/agentclient && go test -v -race -short ./... )
	( cd pkg/appsdk && go test -v -race -short ./... )
	( cd pkg/metrics && go test -v -race -short ./... )
	( cd pkg/updater && go test -v -race -short ./... )
	( cd deploy/combined && go test -v -race -short ./... )
	$(DESKTOP_GOFLAGS) $(MAKE) -C apps/db-manager test
	$(DESKTOP_GOFLAGS) $(MAKE) -C apps/dns-manager test
	$(DESKTOP_GOFLAGS) $(MAKE) -C apps/file-manager test
	$(MAKE) -C apps/webmail test
	$(MAKE) scripts-test

# Install the Go analysis tools used by the root gates at pinned versions.
tools:
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	go install github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)
	go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

scripts-test:
	@for script in scripts/test-*.sh; do \
		echo "==> $$script"; \
		"$$script" || exit 1; \
	done

# Single-command pre-tag gate for the panel repo. Mirrors the agent's
# `make ci` so discipline stays uniform across both repos; docs builds remain
# a separate explicit release gate.
ci: fmt-check vet lint sec vuln test build

# Builds dist/phpanel-deploy.tar.gz — a self-contained bundle
# (panel + admin/account SPAs + 4 apps + deploy/bare-vm scripts +
# agent binaries if available). See scripts/build-deploy-bundle.sh
# for the full layout and the AGENT_* / VERSION knobs.
dist-bundle:
	./scripts/build-deploy-bundle.sh
