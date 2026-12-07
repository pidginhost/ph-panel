APP_NAME ?= file-manager
VERSION ?= dev
PLATFORM ?= $(shell go env GOOS)/$(shell go env GOARCH)

.PHONY: embed-stub vet dev-desktop dev-web dev-backend dev-frontend build-desktop build-web lint test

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
		-ldflags="-w -s -X 'github.com/pidginhost/ph-panel/apps/file-manager/internal/api.Version=$(VERSION)'" \
		-o bin/$(APP_NAME) ./cmd/server
	cd frontend && pnpm build

lint:
	golangci-lint config verify
	golangci-lint run ./appinit ./cmd/... ./internal/...
	cd frontend && pnpm lint

test:
	go test -v -race -short ./appinit ./cmd/... ./internal/...

# The root package embeds frontend/dist. A stub lets the Go tools load it
# without a frontend build, so main.go is covered like every other package.
embed-stub:
	@mkdir -p frontend/dist
	@test -e frontend/dist/index.html || : > frontend/dist/index.html

vet: embed-stub
	go vet ./...
