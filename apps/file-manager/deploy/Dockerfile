# Build context: monorepo root
# docker build -f apps/file-manager/deploy/Dockerfile -t file-manager .

FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build-backend

ARG BUILD_VERSION=dev

RUN apk add --no-cache git ca-certificates

WORKDIR /monorepo

# Copy module files first for layer caching
COPY pkg/appsdk/go.mod pkg/appsdk/go.sum ./pkg/appsdk/
COPY apps/file-manager/go.mod apps/file-manager/go.sum ./apps/file-manager/

WORKDIR /monorepo/apps/file-manager
RUN go mod download

# Copy full source
COPY pkg/appsdk/ /monorepo/pkg/appsdk/
COPY apps/file-manager/ .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-w -s -X 'github.com/pidginhost/ph-panel/apps/file-manager/internal/api.Version=${BUILD_VERSION}'" \
    -o /out/app \
    ./cmd/server

FROM node:26-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS build-frontend

RUN npm install -g pnpm@12.30.1

WORKDIR /monorepo

COPY pnpm-workspace.yaml pnpm-lock.yaml package.json ./
COPY ui/ ./ui/
COPY apps/file-manager/frontend/ ./apps/file-manager/frontend/

RUN pnpm install --frozen-lockfile --filter @phpanel/file-manager-frontend...

RUN cd apps/file-manager/frontend && pnpm build

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

RUN apk add --no-cache 'busybox>=1.37.0-r33' ca-certificates tzdata

RUN adduser -D -u 1001 phpanel

WORKDIR /app

COPY --from=build-backend /out/app .
COPY --from=build-frontend /monorepo/apps/file-manager/frontend/dist ./frontend/dist

RUN chown -R phpanel:phpanel /app

USER phpanel

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://localhost:8080/api/health || exit 1

CMD ["./app"]
