# Pre-baked Node CI image.
#
# Installs the repo-pinned pnpm version (see root package.json
# "packageManager") so jobs start with it. Node 25+ no longer ships corepack,
# so pnpm comes from npm. The pnpm store is rooted at /pnpm-store so pipelines
# can cache it cleanly through GitLab cache.
FROM node:26-alpine@sha256:6bd9ab43c0ec0190ca7b2d193906cb8b7edf6e7f4afa43ddeccd6452710bffb5

# pnpm version mirrors the "packageManager" field in the repo root
# package.json; scripts/test-pnpm-pins.sh fails when they differ.
ENV PNPM_VERSION=12.24.0

RUN apk add --no-cache git && \
    npm install -g pnpm@${PNPM_VERSION} && \
    pnpm --version

# Jobs override store-dir to a CI_PROJECT_DIR-relative path so GitLab
# cache can hold the store between runs (GitLab cache only captures
# paths inside the project dir). Image leaves the default in place so
# nothing weird happens if someone forgets to override.
