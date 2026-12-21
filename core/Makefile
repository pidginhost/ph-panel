.PHONY: dev dev-backend dev-frontend dev-admin dev-account build lint sec vuln fmt fmt-check vet test ci tools clean migrate apiref

VERSION ?= dev

# Pinned tool versions — Renovate raises them with the root Makefile and the ci-go image.
# renovate: datasource=go depName=github.com/golangci/golangci-lint/v2
GOLANGCI_LINT_VERSION := v2.16.0
# renovate: datasource=go depName=github.com/securego/gosec/v2
GOSEC_VERSION         := v2.30.0
# renovate: datasource=go depName=golang.org/x/vuln
GOVULNCHECK_VERSION   := v1.11.0
# renovate: datasource=go depName=golang.org/x/tools
GOIMPORTS_VERSION     := v0.54.0
GOBIN                 := $(shell go env GOPATH)/bin

dev:
	$(MAKE) -j2 dev-backend dev-frontend

dev-backend:
	PHPANEL_DEV_MODE=1 PHPANEL_ACCOUNT_PUBLIC_URL="$${PHPANEL_ACCOUNT_PUBLIC_URL:-http://localhost:7979}" go run ./cmd/phpanel

dev-frontend:
	$(MAKE) -j2 dev-admin dev-account

dev-admin:
	cd admin && pnpm dev

dev-account:
	cd account && pnpm dev

build:
	CGO_ENABLED=0 go build \
		-ldflags="-w -s -X 'github.com/pidginhost/ph-panel/core/internal/api.Version=$(VERSION)'" \
		-o bin/phpanel ./cmd/phpanel
	CGO_ENABLED=0 go build -ldflags="-w -s" -o bin/phpanelctl ./cmd/phpanelctl
	cd admin && pnpm build
	cd account && pnpm build

# `config verify` first: golangci-lint v2 drops a config key it does not
# recognise without a word, so a stale key turns its gate off in silence.
lint:
	$(GOBIN)/golangci-lint config verify
	$(GOBIN)/golangci-lint run ./...
	cd admin && pnpm lint
	cd account && pnpm lint

# Static security analysis. -exclude=G104 because golangci-lint's errcheck
# already covers unhandled errors with a curated exclusion list. Running
# both gosec+errcheck without coordination just duplicates findings.
sec:
	$(GOBIN)/gosec -exclude=G104 -exclude-dir=frontend ./...

# Vulnerability scan against the Go module graph.
vuln:
	$(GOBIN)/govulncheck ./...

vet:
	go vet ./...

fmt:
	gofmt -w -s .
	@test -f $(GOBIN)/goimports && $(GOBIN)/goimports -w -local github.com/pidginhost/ph-panel . || true

# fmt-check fails if any Go file is not gofmt-clean. CI runs this first
# because a formatting miss is the cheapest failure to surface.
fmt-check:
	@test -z "$$(gofmt -l .)" || (echo "Files not formatted:" && gofmt -l . && exit 1)

test:
	go test -v -race -short ./...

# ci is the single-command entrypoint every commit should pass before
# push. Mirrors the agent's `make ci` so discipline is uniform across
# both repos.
ci: fmt-check vet lint sec vuln test build

# Install dev tools at pinned versions.
tools:
	go install golang.org/x/tools/cmd/goimports@$(GOIMPORTS_VERSION)
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	go install github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)
	go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

clean:
	rm -rf bin/

migrate:
	PHPANEL_DEV_MODE=1 go run ./cmd/phpanel

# Regenerates the API reference in docs/book from the router.
apiref:
	go test ./internal/api/apiref -run '^TestAPIReferenceUpToDate$$' -count=1 -update
