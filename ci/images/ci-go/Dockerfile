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
FROM golang:1.27.4@sha256:205c7636d74e0ffbe3d007162df7d74f859f5a8c8322dfb9f907977686c126cf

ENV GOLANGCI_LINT_VERSION=v2.15.0 \
    GOSEC_VERSION=v2.30.0 \
    GOVULNCHECK_VERSION=v1.10.0 \
    STATICCHECK_VERSION=2026.2.2 \
    MIGRATE_VERSION=v4.20.1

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
