# Pre-baked Alpine image for shell-driven jobs (scripts-test, pages).
#
# Bundles the apk packages the root pipeline used to install in
# before_script (bash, coreutils, jq, make, curl, tar, git) and the
# mdbook binary required by the GitLab Pages job. Net effect: those
# jobs go from "apk add + curl tarball" on every run to a cold image
# pull (which the runner caches) followed by zero disk churn.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ENV MDBOOK_VERSION=v0.5.4 \
    MDBOOK_SHA256=5222beabd3e37dc5be0d18ff99b79058469354db5c220153a1b92db5ba12be89

RUN apk add --no-cache \
        bash \
        coreutils \
        curl \
        git \
        jq \
        make \
        tar && \
    curl -fsSL -o /tmp/mdbook.tar.gz "https://github.com/rust-lang/mdBook/releases/download/${MDBOOK_VERSION}/mdbook-${MDBOOK_VERSION}-x86_64-unknown-linux-musl.tar.gz" && \
    echo "${MDBOOK_SHA256}  /tmp/mdbook.tar.gz" | sha256sum -c - && \
    tar xzf /tmp/mdbook.tar.gz -C /usr/local/bin && \
    rm /tmp/mdbook.tar.gz && \
    mdbook --version
