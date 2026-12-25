# Pre-baked Node CI image.
#
# Installs the repo-pinned pnpm version (see root package.json
# "packageManager") so jobs start with it. Node 25+ no longer ships corepack,
# so pnpm comes from npm. The pnpm store is rooted at /pnpm-store so pipelines
# can cache it cleanly through GitLab cache.
FROM node:26-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33

# pnpm version mirrors the "packageManager" field in the repo root
# package.json; scripts/test-pnpm-pins.sh fails when they differ.
ENV PNPM_VERSION=12.30.1

RUN apk add --no-cache git && \
    npm install -g pnpm@${PNPM_VERSION} && \
    pnpm --version

# Jobs override store-dir to a CI_PROJECT_DIR-relative path so GitLab
# cache can hold the store between runs (GitLab cache only captures
# paths inside the project dir). Image leaves the default in place so
# nothing weird happens if someone forgets to override.
