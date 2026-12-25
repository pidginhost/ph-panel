# Combined PH Panel image — core + all tool apps in a single binary.
# Build context: monorepo root
# docker build -f deploy/Dockerfile -t phpanel .

# ── Stage 1: Build all Go binaries ──
FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build-backend

ARG BUILD_VERSION=dev

RUN apk add --no-cache git ca-certificates

WORKDIR /monorepo

# Module graph covers everything the combined binary transitively needs.
# go.work is used (not GOWORK=off) because core imports agent.v1 / panel.v1
# protos from the sibling phpanel-server-agent module; go.work is the
# single place that defines the workspace layout in local dev and here.
#
# The sibling is brought into the build context by CI's before_script as
# `./phpanel-server-agent/`. go.work's "../phpanel-server-agent" path is
# rewritten below so the workspace still resolves inside the container.
COPY go.work go.work.sum ./
COPY core/go.mod core/go.sum ./core/
COPY pkg/agentclient/go.mod pkg/agentclient/go.sum ./pkg/agentclient/
COPY pkg/appsdk/go.mod pkg/appsdk/go.sum ./pkg/appsdk/
COPY pkg/metrics/go.mod pkg/metrics/go.sum ./pkg/metrics/
COPY apps/file-manager/go.mod apps/file-manager/go.sum ./apps/file-manager/
COPY apps/dns-manager/go.mod apps/dns-manager/go.sum ./apps/dns-manager/
COPY apps/db-manager/go.mod apps/db-manager/go.sum ./apps/db-manager/
COPY deploy/combined/go.mod deploy/combined/go.sum ./deploy/combined/
COPY phpanel-server-agent/go.mod phpanel-server-agent/go.sum ./phpanel-server-agent/

# Drop workspace entries that are not needed for the combined build and
# rewrite the sibling path so it points at the in-context copy. Also drop
# webmail (no module in CI's phased copy) and pkg/agentclient (loaded through
# core's replace, so its sibling-repo replace cannot point outside the image
# context) so go.work stays consistent.
RUN sed -i \
      -e 's|\.\./phpanel-server-agent|./phpanel-server-agent|' \
      -e '/\.\/apps\/webmail/d' \
      -e '/\.\/pkg\/agentclient/d' \
      -e '/\.\/pkg\/updater/d' \
      go.work

WORKDIR /monorepo/deploy/combined
RUN go mod download

WORKDIR /monorepo

# Copy full source
COPY core/ ./core/
COPY pkg/ ./pkg/
COPY apps/file-manager/ ./apps/file-manager/
COPY apps/dns-manager/ ./apps/dns-manager/
COPY apps/db-manager/ ./apps/db-manager/
COPY deploy/combined/ ./deploy/combined/
COPY phpanel-server-agent/ ./phpanel-server-agent/

WORKDIR /monorepo/deploy/combined
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-w -s -X 'github.com/pidginhost/ph-panel/core/internal/api.Version=${BUILD_VERSION}'" \
    -o /out/phpanel \
    .

# ── Stage 2: Build all frontends ──
FROM node:26-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS build-frontend

RUN npm install -g pnpm@12.30.1

WORKDIR /monorepo

COPY pnpm-workspace.yaml pnpm-lock.yaml package.json ./
COPY ui/ ./ui/
COPY core/shared/ ./core/shared/
COPY core/admin/ ./core/admin/
COPY core/account/ ./core/account/
COPY apps/file-manager/frontend/ ./apps/file-manager/frontend/
COPY apps/dns-manager/frontend/ ./apps/dns-manager/frontend/
COPY apps/db-manager/frontend/ ./apps/db-manager/frontend/

RUN pnpm install --frozen-lockfile

# Build each frontend with the correct base path for prefix routing
RUN cd core/admin && pnpm build
RUN cd core/account && pnpm build
RUN cd apps/file-manager/frontend && VITE_BASE=/file-manager/ pnpm build --base=/file-manager/
RUN cd apps/dns-manager/frontend && VITE_BASE=/dns-manager/ pnpm build --base=/dns-manager/
RUN cd apps/db-manager/frontend && VITE_BASE=/db-manager/ pnpm build --base=/db-manager/

# ── Stage 3: Final image ──
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

RUN apk add --no-cache 'busybox>=1.37.0-r33' ca-certificates tzdata

RUN adduser -D -u 1001 phpanel

WORKDIR /app

# Binary
COPY --from=build-backend /out/phpanel .

# Frontend assets
COPY --from=build-frontend /monorepo/core/admin/dist ./admin/dist
COPY --from=build-frontend /monorepo/core/account/dist ./account/dist
COPY --from=build-frontend /monorepo/apps/file-manager/frontend/dist ./apps/file-manager/frontend/dist
COPY --from=build-frontend /monorepo/apps/dns-manager/frontend/dist ./apps/dns-manager/frontend/dist
COPY --from=build-frontend /monorepo/apps/db-manager/frontend/dist ./apps/db-manager/frontend/dist

RUN chown -R phpanel:phpanel /app

USER phpanel

# Account panel + tool apps
EXPOSE 7979
# Admin panel
EXPOSE 7980

ENV PHPANEL_PORT=7979 \
    PHPANEL_ADMIN_PORT=7980 \
    ADMIN_STATIC_DIR=admin/dist \
    ACCOUNT_STATIC_DIR=account/dist \
    FILE_MANAGER_STATIC_DIR=apps/file-manager/frontend/dist \
    DNS_MANAGER_STATIC_DIR=apps/dns-manager/frontend/dist \
    DB_MANAGER_STATIC_DIR=apps/db-manager/frontend/dist

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://localhost:7979/api/health || exit 1

CMD ["./phpanel"]
