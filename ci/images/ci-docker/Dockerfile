# Pre-baked image for the build-web job (and any future docker-driven
# pipeline step that also needs git for sibling-repo clones).
#
# Wraps the upstream docker CLI image with git + bash + jq so we never
# apk-install at GitLab runtime: the pidginhost mirror of the docker
# image runs as a non-root user that cannot write /var/log/apk, and
# even on an image where it worked, runtime installs balloon every
# job by several seconds of network + disk churn.
#
# Base image is the public docker.io/library/docker:cli-alpine to avoid
# the private pidginhost/container-images namespace (the `.build-ci-image`
# runner only carries phpanel/* push credentials, not pull credentials
# for pidginhost/container-images, so a FROM against that namespace
# fails with 401 inside the docker build step).
FROM docker:29.10.0-cli-alpine3.24@sha256:34507eb5069d8be82c95dd3b6987d4250fd5fee49b82e2509b7d7a7030740d6d

USER root

RUN apk add --no-cache \
        bash \
        ca-certificates \
        git \
        jq
