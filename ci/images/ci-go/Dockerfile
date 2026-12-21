# Pre-baked Go CI toolchain.
#
# Bakes the linters/scanners that every Go job in this monorepo used to
# `go install` on its own runner: golangci-lint, gosec, govulncheck,
# staticcheck, golang-migrate. Pinning happens here once at image-build
# time instead of N times per pipeline, so pipelines stop touching disk
# (and the network) to materialize the same binaries on every job.
#
# Bump GOLANGCI_LINT_VERSION etc. to refresh; rebuild and republish the
# image, then bump the consuming pipelines to the new tag.
FROM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb

# renovate: datasource=go depName=github.com/golangci/golangci-lint/v2
ENV GOLANGCI_LINT_VERSION=v2.16.0
# renovate: datasource=go depName=github.com/securego/gosec/v2
ENV GOSEC_VERSION=v2.30.0
# renovate: datasource=go depName=golang.org/x/vuln
ENV GOVULNCHECK_VERSION=v1.11.0
# renovate: datasource=github-releases depName=dominikh/go-tools versioning=loose
ENV STATICCHECK_VERSION=2026.2.2
# renovate: datasource=go depName=github.com/golang-migrate/migrate/v4
ENV MIGRATE_VERSION=v4.20.1

# Tools install into /go/bin by default; move them to /usr/local/bin so
# jobs can call them without adding $(go env GOPATH)/bin to PATH.
# go clean -cache -modcache after install keeps the image small —
# pipelines bring their own module cache via GitLab cache.
RUN set -eux; \
    go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}; \
    go install github.com/securego/gosec/v2/cmd/gosec@${GOSEC_VERSION}; \
    go install golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION}; \
    go install honnef.co/go/tools/cmd/staticcheck@${STATICCHECK_VERSION}; \
    go install -tags 'postgres' github.com/golang-migrate/migrate/v4/cmd/migrate@${MIGRATE_VERSION}; \
    mv /go/bin/* /usr/local/bin/; \
    go clean -cache -modcache

# Quick verification that everything resolves on PATH; cheap smoke test
# so a busted image is caught at build time, not in the first CI run.
RUN golangci-lint version && \
    gosec --version && \
    govulncheck -version && \
    staticcheck -version && \
    migrate -version
