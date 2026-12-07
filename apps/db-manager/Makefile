APP_NAME ?= db-manager
VERSION ?= dev
PLATFORM ?= $(shell go env GOOS)/$(shell go env GOARCH)

.PHONY: embed-stub vet dev-desktop dev-web dev-backend dev-frontend build-desktop build-web lint test test-integration test-db-up test-db-down

dev-desktop:
	wails3 task dev

dev-web:
	$(MAKE) -j2 dev-backend dev-frontend

dev-backend:
	PHPANEL_DEV_MODE=1 go run ./cmd/server

dev-frontend:
	cd frontend && pnpm dev

# Writes build/bin/$(APP_NAME).app on macOS, and the binary elsewhere.
build-desktop:
	wails3 package GOOS=$(word 1,$(subst /, ,$(PLATFORM))) GOARCH=$(word 2,$(subst /, ,$(PLATFORM)))

build-web:
	CGO_ENABLED=0 go build \
		-ldflags="-w -s -X 'github.com/pidginhost/ph-panel/apps/$(APP_NAME)/internal/api.Version=$(VERSION)'" \
		-o bin/$(APP_NAME) ./cmd/server
	cd frontend && pnpm build

lint:
	golangci-lint config verify
	golangci-lint run ./appinit ./cmd/... ./internal/...
	cd frontend && pnpm lint

test:
	go test -v -race -short ./appinit ./cmd/... ./internal/...

test-db-up:
	docker compose -f docker-compose.test.yml up -d --wait

test-db-down:
	docker compose -f docker-compose.test.yml down -v

test-integration: test-db-up
	PHPANEL_INTEGRATION=1 go test -v -race -count=1 -run '^TestIntegrationServicesReachable$$' ./internal/adapter/
	PHPANEL_INTEGRATION=1 go test -v -race -count=1 -p 1 ./appinit ./cmd/... ./internal/...
	$(MAKE) test-db-down

# The root package embeds frontend/dist. A stub lets the Go tools load it
# without a frontend build, so main.go is covered like every other package.
embed-stub:
	@mkdir -p frontend/dist
	@test -e frontend/dist/index.html || : > frontend/dist/index.html

vet: embed-stub
	go vet ./...
