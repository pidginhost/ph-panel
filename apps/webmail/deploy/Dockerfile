# Build context: monorepo root
# docker build -f apps/webmail/deploy/Dockerfile -t webmail .

FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build-backend

RUN apk add --no-cache git ca-certificates

WORKDIR /monorepo/apps/webmail

COPY apps/webmail/go.mod apps/webmail/go.sum ./
COPY pkg/agentclient/go.mod pkg/agentclient/go.sum /monorepo/pkg/agentclient/
COPY pkg/metrics/go.mod pkg/metrics/go.sum /monorepo/pkg/metrics/
COPY phpanel-server-agent/go.mod phpanel-server-agent/go.sum /phpanel-server-agent/
RUN go mod download

COPY apps/webmail/ .
COPY pkg/agentclient/ /monorepo/pkg/agentclient/
COPY pkg/metrics/ /monorepo/pkg/metrics/
COPY phpanel-server-agent/ /phpanel-server-agent/
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-w -s" \
    -o /out/webmail \
    ./cmd/server

FROM node:26-alpine@sha256:6bd9ab43c0ec0190ca7b2d193906cb8b7edf6e7f4afa43ddeccd6452710bffb5 AS build-frontend

RUN npm install -g pnpm@12.28.0

WORKDIR /monorepo

COPY pnpm-workspace.yaml pnpm-lock.yaml package.json ./
COPY ui/ ./ui/
COPY apps/webmail/frontend/ ./apps/webmail/frontend/

RUN pnpm install --frozen-lockfile --filter @phpanel/webmail-frontend...

RUN cd apps/webmail/frontend && pnpm build

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# Pull the latest base-image security patches (e.g. openssl/libcrypto3/libssl3)
# so a freshly-disclosed CVE in the pinned base layer does not fail the image
# scan, then add the runtime deps.
RUN apk upgrade --no-cache && apk add --no-cache 'busybox>=1.37.0-r33' ca-certificates tzdata

RUN adduser -D -u 1001 phpanel

WORKDIR /app

COPY --from=build-backend /out/webmail ./app
COPY --from=build-frontend /monorepo/apps/webmail/frontend/dist ./frontend/dist

RUN chown -R phpanel:phpanel /app

USER phpanel

EXPOSE 8080 9177

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://localhost:8080/api/health || exit 1

CMD ["./app"]
