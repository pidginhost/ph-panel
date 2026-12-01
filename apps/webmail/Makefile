APP_NAME ?= webmail
VERSION ?= dev
PLATFORM ?= $(shell go env GOOS)/$(shell go env GOARCH)

TYGO_VERSION ?= v0.2.21

.PHONY: vet dev-web dev-backend dev-frontend build-web lint test typegen

dev-web:
	$(MAKE) -j2 dev-backend dev-frontend

dev-backend:
	go run ./cmd/server

dev-frontend:
	cd frontend && pnpm dev

build-web:
	CGO_ENABLED=0 go build \
		-ldflags="-w -s" \
		-o bin/$(APP_NAME) ./cmd/server
	cd frontend && pnpm build

lint:
	golangci-lint config verify
	golangci-lint run ./cmd/server ./internal/... ./test/...
	cd frontend && pnpm lint

test:
	go test -v -race -short ./cmd/server ./internal/... ./test/...

typegen:
	go install github.com/gzuidhof/tygo@$(TYGO_VERSION)
	$(shell go env GOPATH)/bin/tygo generate

# The root package embeds frontend/dist, which does not exist before a
# frontend build, so vet covers the same packages lint and test do.
vet:
	go vet ./cmd/server ./internal/... ./test/...
