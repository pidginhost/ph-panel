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
FROM docker:29.10.1-cli-alpine3.24@sha256:4e60c31615e83523afbb59773b25d055c0da9edcd5f80a4c6a6eebad49de1a25

USER root

RUN apk add --no-cache \
        bash \
        ca-certificates \
        git \
        jq
