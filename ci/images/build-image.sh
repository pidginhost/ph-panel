#!/bin/sh
# Builds ci/images/$IMAGE_NAME with rootless BuildKit (ci/images/.gitlab-ci.yml).
#
# A merge request pushes $CI_IMAGES_TAG only to this project's GitLab
# registry under ci-images/mr-<iid>, with the job token. It never uses the
# Harbor credentials, so it cannot replace an image that main and release
# pipelines pull. main pushes to $CI_IMAGES_REGISTRY and skips a tag Harbor
# already has: published tags are immutable.
#
# Credentials go into the BuildKit auth file, never on a command line.
set -eu
: "${IMAGE_NAME:?}" "${CI_IMAGES_TAG:?}"
context="ci/images/$IMAGE_NAME"

write_auth() { # <registry-host> <user> <password>
    mkdir -p "$HOME/.docker"
    printf '{"auths":{"%s":{"auth":"%s"}}}\n' "$1" \
        "$(printf '%s:%s' "$2" "$3" | base64 | tr -d '\n')" >"$HOME/.docker/config.json"
}

if [ "${CI_PIPELINE_SOURCE:-}" = merge_request_event ]; then
    : "${CI_MERGE_REQUEST_IID:?}" "${CI_REGISTRY:?}" "${CI_REGISTRY_IMAGE:?}"
    write_auth "$CI_REGISTRY" "$CI_REGISTRY_USER" "$CI_REGISTRY_PASSWORD"
    image="$CI_REGISTRY_IMAGE/ci-images/mr-$CI_MERGE_REQUEST_IID/$IMAGE_NAME"
    exec buildctl-daemonless.sh build --progress plain --frontend dockerfile.v0 \
        --local context="$context" --local dockerfile="$context" --opt filename=Dockerfile \
        --output "type=image,name=$image:$CI_IMAGES_TAG,push=true"
fi

if [ "${CI_COMMIT_BRANCH:-}" != main ]; then
    echo "build-image: CI images build only on merge requests and main" >&2
    exit 1
fi
write_auth "${CI_IMAGES_REGISTRY%%/*}" "$CI_IMAGES_REGISTRY_USER" "$CI_IMAGES_REGISTRY_PASSWORD"
image="$CI_IMAGES_REGISTRY/$IMAGE_NAME"

# Resolving the tag as a base image succeeds only when Harbor serves it. A
# second try covers a BuildKit daemon that was slow to start. Any other
# failure falls through to the build, whose push Harbor refuses for an
# existing immutable tag.
probe="$(mktemp -d)"
printf 'FROM %s:%s\n' "$image" "$CI_IMAGES_TAG" >"$probe/Dockerfile"
for _ in 1 2; do
    if buildctl-daemonless.sh build --frontend dockerfile.v0 \
        --local context="$probe" --local dockerfile="$probe" >"$probe/log" 2>&1; then
        rm -rf "$probe"
        echo "build-image: $image:$CI_IMAGES_TAG is already published and tags are immutable;" \
            "bump CI_IMAGES_TAG in ci/images/.gitlab-ci.yml to publish a change"
        exit 0
    fi
    if grep -q 'not found' "$probe/log"; then break; fi
done
rm -rf "$probe"
exec buildctl-daemonless.sh build --progress plain --frontend dockerfile.v0 \
    --local context="$context" --local dockerfile="$context" --opt filename=Dockerfile \
    --import-cache "type=registry,ref=$image:latest" --export-cache type=inline \
    --output "type=image,\"name=$image:$CI_IMAGES_TAG,$image:latest\",push=true"
