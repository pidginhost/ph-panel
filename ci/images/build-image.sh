#!/bin/sh
# Builds ci/images/$IMAGE_NAME with rootless BuildKit (ci/images/.gitlab-ci.yml).
# Keep auth outside both build contexts and remove it even on a failed push.
set -eu
: "${IMAGE_NAME:?}" "${CI_IMAGES_TAG:?}"
context="ci/images/$IMAGE_NAME"

write_auth() {
    unset CI_JOB_TOKEN CI_REGISTRY_USER CI_REGISTRY_PASSWORD
    unset CI_IMAGES_REGISTRY_USER CI_IMAGES_REGISTRY_PASSWORD
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' EXIT
    export DOCKER_CONFIG="$tmp/auth"
    mkdir "$DOCKER_CONFIG"
    auth="$(printf '%s:%s' "$2" "$3" | base64)"
    auth="$(printf '%s' "$auth" | tr -d '\n')"
    printf '{"auths":{"%s":{"auth":"%s"}}}\n' "$1" "$auth" >"$DOCKER_CONFIG/config.json"
    unset auth
}

if [ "${CI_PIPELINE_SOURCE:-}" = merge_request_event ]; then
    : "${CI_MERGE_REQUEST_IID:?}" "${CI_COMMIT_SHA:?}" "${CI_REGISTRY:?}" "${CI_REGISTRY_IMAGE:?}"
    if [ "$CI_IMAGES_TAG" != "mr-$CI_MERGE_REQUEST_IID-$CI_COMMIT_SHA" ]; then
        echo "build-image: expected the merge request tag for this commit" >&2
        exit 1
    fi
    write_auth "$CI_REGISTRY" gitlab-ci-token "${CI_JOB_TOKEN:?}"
    image="$CI_REGISTRY_IMAGE/ci-images/$IMAGE_NAME"
    buildctl-daemonless.sh build --progress plain --frontend dockerfile.v0 \
        --local context="$context" --local dockerfile="$context" --opt filename=Dockerfile \
        --output "type=image,name=$image:$CI_IMAGES_TAG,push=true"
    exit 0
fi

if [ "${CI_COMMIT_BRANCH:-}" != main ]; then
    echo "build-image: CI images build only on merge requests and main" >&2
    exit 1
fi
: "${CI_IMAGES_REGISTRY:?}"
write_auth "${CI_IMAGES_REGISTRY%%/*}" "${CI_IMAGES_REGISTRY_USER:?}" "${CI_IMAGES_REGISTRY_PASSWORD:?}"
image="$CI_IMAGES_REGISTRY/$IMAGE_NAME"

# Only an explicit lookup miss for this reference permits a push. Retry
# other failures once in case the daemon was slow to start.
probe="$tmp/probe"
mkdir "$probe"
printf 'FROM %s:%s\n' "$image" "$CI_IMAGES_TAG" >"$probe/Dockerfile"
for attempt in 1 2; do
    if buildctl-daemonless.sh build --progress plain --frontend dockerfile.v0 \
        --opt image-resolve-mode=pull --local context="$probe" --local dockerfile="$probe" >"$tmp/log" 2>&1; then
        echo "build-image: $image:$CI_IMAGES_TAG is already published;" \
            "bump CI_IMAGES_TAG in ci/images/.gitlab-ci.yml to publish a change"
        exit 0
    fi
    case "$(tail -n 1 "$tmp/log")" in
        "error: failed to solve: $image:$CI_IMAGES_TAG: not found"|\
        "error: failed to solve: "*" $image:$CI_IMAGES_TAG: not found") break ;;
    esac
    if [ "$attempt" = 2 ]; then
        echo "build-image: cannot determine whether $image:$CI_IMAGES_TAG exists, refusing to push" >&2
        exit 1
    fi
done
buildctl-daemonless.sh build --progress plain --frontend dockerfile.v0 \
    --local context="$context" --local dockerfile="$context" --opt filename=Dockerfile \
    --import-cache "type=registry,ref=$image:latest" --export-cache type=inline \
    --output "type=image,\"name=$image:$CI_IMAGES_TAG,$image:latest\",push=true"
