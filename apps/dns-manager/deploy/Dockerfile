# Build context: monorepo root
# docker build -f apps/dns-manager/deploy/Dockerfile -t dns-manager .

FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build-backend

ARG BUILD_VERSION=dev

RUN apk add --no-cache git ca-certificates

WORKDIR /monorepo

# Copy module files first for layer caching
COPY pkg/appsdk/go.mod pkg/appsdk/go.sum ./pkg/appsdk/
COPY apps/dns-manager/go.mod apps/dns-manager/go.sum ./apps/dns-manager/

WORKDIR /monorepo/apps/dns-manager
RUN go mod download

# Copy full source
COPY pkg/appsdk/ /monorepo/pkg/appsdk/
COPY apps/dns-manager/ .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-w -s -X 'github.com/pidginhost/ph-panel/apps/dns-manager/internal/api.Version=${BUILD_VERSION}'" \
    -o /out/app \
    ./cmd/server

FROM node:26-alpine@sha256:6bd9ab43c0ec0190ca7b2d193906cb8b7edf6e7f4afa43ddeccd6452710bffb5 AS build-frontend

RUN npm install -g pnpm@12.28.0

WORKDIR /monorepo

COPY pnpm-workspace.yaml pnpm-lock.yaml package.json ./
COPY ui/ ./ui/
COPY apps/dns-manager/frontend/ ./apps/dns-manager/frontend/

RUN pnpm install --frozen-lockfile --filter @phpanel/dns-manager-frontend...

RUN cd apps/dns-manager/frontend && pnpm build

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

RUN apk add --no-cache 'busybox>=1.37.0-r33' ca-certificates tzdata

RUN adduser -D -u 1001 phpanel

WORKDIR /app

COPY --from=build-backend /out/app .
COPY --from=build-frontend /monorepo/apps/dns-manager/frontend/dist ./frontend/dist

RUN chown -R phpanel:phpanel /app

USER phpanel

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://localhost:8080/api/health || exit 1

CMD ["./app"]
