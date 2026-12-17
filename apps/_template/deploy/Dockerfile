# Build context: monorepo root
# docker build -f apps/APPNAME/deploy/Dockerfile -t APPNAME .

FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build-backend

RUN apk add --no-cache git ca-certificates

WORKDIR /monorepo

COPY pkg/appsdk/go.mod pkg/appsdk/go.sum ./pkg/appsdk/
COPY apps/APPNAME/go.mod apps/APPNAME/go.sum ./apps/APPNAME/

WORKDIR /monorepo/apps/APPNAME
RUN go mod download

COPY pkg/appsdk/ /monorepo/pkg/appsdk/
COPY apps/APPNAME/ .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-w -s" \
    -o /out/app \
    ./cmd/server

FROM node:26-alpine@sha256:6bd9ab43c0ec0190ca7b2d193906cb8b7edf6e7f4afa43ddeccd6452710bffb5 AS build-frontend

RUN npm install -g pnpm@12.28.0

WORKDIR /monorepo

COPY pnpm-workspace.yaml pnpm-lock.yaml package.json ./
COPY ui/ ./ui/
COPY apps/APPNAME/frontend/ ./apps/APPNAME/frontend/

RUN pnpm install --frozen-lockfile --filter @phpanel/APPNAME-frontend...

RUN cd apps/APPNAME/frontend && pnpm build

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

RUN apk add --no-cache 'busybox>=1.37.0-r33' ca-certificates tzdata

RUN adduser -D -u 1001 phpanel

WORKDIR /app

COPY --from=build-backend /out/app .
COPY --from=build-frontend /monorepo/apps/APPNAME/frontend/dist ./frontend/dist

RUN chown -R phpanel:phpanel /app

USER phpanel

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://localhost:8080/api/health || exit 1

CMD ["./app"]
