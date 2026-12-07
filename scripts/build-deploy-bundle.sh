#!/usr/bin/env bash
# Produces dist/phpanel-deploy.tar.gz — a self-contained tarball
# matching the layout deploy/bare-vm/install.sh + install-apps.sh
# expect. Run from the repo root or via `make dist-bundle`.
#
# What gets bundled:
#   - core/bin/phpanel                  cross-built linux/amd64
#   - core/bin/phpanelctl               cross-built linux/amd64
#   - core/admin/dist/                  pnpm vite build
#   - core/account/dist/                pnpm vite build
#   - apps/<each>/bin/<app>             cross-built linux/amd64
#   - apps/<each>/frontend/dist/        pnpm vite build
#   - deploy/bare-vm/                   install scripts + readme
#   - agent/phpanel-agent-linux-amd64        from $AGENT_BINARY
#   - agent/phpanel-agent-tool-linux-amd64   from $AGENT_TOOL_BINARY
#   - agent/phpanel-cgexec-linux-amd64       from $AGENT_CGEXEC_BINARY
#
# Inputs:
#   AGENT_BINARY  path to a pre-built phpanel-agent linux/amd64 binary.
#                 Defaults to ../phpanel-server-agent/dist/phpanel-agent-linux-amd64
#                 if that file exists, else the agent stage is skipped
#                 (panel still works; fresh-node bootstrap returns 503).
#   AGENT_TOOL_BINARY, AGENT_CGEXEC_BINARY
#                 the other binaries the agent package ships. Default to
#                 phpanel-agent-tool-linux-amd64 and phpanel-cgexec-linux-amd64
#                 beside $AGENT_BINARY, where the agent's `make build-linux`
#                 writes them. The bundle stages all three or none.
#                 All three must carry the same clean Git revision in their
#                 Go build settings (the default for builds from Git).
#   VERSION       ldflags version stamp; defaults to `git describe`.
#
# Output: dist/phpanel-deploy.tar.gz

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
DEFAULT_AGENT="$ROOT/../phpanel-server-agent/dist/phpanel-agent-linux-amd64"
AGENT_BINARY="${AGENT_BINARY:-$DEFAULT_AGENT}"
AGENT_TOOL_BINARY="${AGENT_TOOL_BINARY:-$(dirname "$AGENT_BINARY")/phpanel-agent-tool-linux-amd64}"
AGENT_CGEXEC_BINARY="${AGENT_CGEXEC_BINARY:-$(dirname "$AGENT_BINARY")/phpanel-cgexec-linux-amd64}"

STAGE="$(mktemp -d)"
BUNDLE_ROOT="$STAGE/phpanel-deploy"
trap 'rm -rf "$STAGE"' EXIT

echo "==> stage $BUNDLE_ROOT"
mkdir -p "$BUNDLE_ROOT/bin" \
         "$BUNDLE_ROOT/admin" \
         "$BUNDLE_ROOT/account" \
         "$BUNDLE_ROOT/agent" \
         "$BUNDLE_ROOT/apps" \
         "$BUNDLE_ROOT/deploy/bare-vm" \
         "$BUNDLE_ROOT/deploy/panel-https"

echo "==> build core binaries (linux/amd64)"
( cd core
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
      -ldflags="-w -s -X 'github.com/pidginhost/ph-panel/core/internal/api.Version=$VERSION'" \
      -o "$BUNDLE_ROOT/bin/phpanel" ./cmd/phpanel
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
      -ldflags="-w -s" \
      -o "$BUNDLE_ROOT/bin/phpanelctl" ./cmd/phpanelctl
)

echo "==> build core SPAs (admin + account)"
pnpm --filter @phpanel/core-admin build >/dev/null
pnpm --filter @phpanel/core-account build >/dev/null
cp -r core/admin/dist "$BUNDLE_ROOT/admin/dist"
cp -r core/account/dist "$BUNDLE_ROOT/account/dist"

echo "==> build per-tenant apps"
for app in file-manager db-manager dns-manager webmail; do
    echo "    $app"
    ( cd "apps/$app"
      version_package="github.com/pidginhost/ph-panel/apps/$app/internal/api"
      if [[ "$app" == webmail ]]; then
          version_package="github.com/pidginhost/ph-panel/apps/webmail/internal/http"
      fi
      CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
          -ldflags="-w -s -X '$version_package.Version=$VERSION'" \
          -o "$BUNDLE_ROOT/apps/$app/$app" ./cmd/server
    )
    pnpm --filter "@phpanel/${app}-frontend" build >/dev/null
    cp -r "apps/$app/frontend/dist" "$BUNDLE_ROOT/apps/$app/dist"
done

if [[ -f "$AGENT_BINARY" ]]; then
    # The panel refuses to hand out an install script without all three,
    # so a partial set is a build error, not a bundle that fails later.
    for bin in "$AGENT_TOOL_BINARY" "$AGENT_CGEXEC_BINARY"; do
        if [[ ! -f "$bin" ]]; then
            echo "agent binary $AGENT_BINARY found but $bin is missing; build every agent binary (make build-linux in the agent repo)" >&2
            exit 1
        fi
    done
    echo "==> stage agent binaries $AGENT_BINARY $AGENT_TOOL_BINARY $AGENT_CGEXEC_BINARY"
    install -m 0755 "$AGENT_BINARY" "$BUNDLE_ROOT/agent/phpanel-agent-linux-amd64"
    install -m 0755 "$AGENT_TOOL_BINARY" "$BUNDLE_ROOT/agent/phpanel-agent-tool-linux-amd64"
    install -m 0755 "$AGENT_CGEXEC_BINARY" "$BUNDLE_ROOT/agent/phpanel-cgexec-linux-amd64"
else
    echo "==> agent binary not found at $AGENT_BINARY; bundle ships without one"
    rmdir "$BUNDLE_ROOT/agent"
fi

echo "==> stage install scripts"
cp deploy/bare-vm/install.sh \
   deploy/bare-vm/install-apps.sh \
   deploy/bare-vm/upgrade.sh \
   deploy/bare-vm/README.md \
   "$BUNDLE_ROOT/deploy/bare-vm/"
chmod +x "$BUNDLE_ROOT/deploy/bare-vm/"*.sh

# bare-vm/install.sh tells the operator to run the TLS overlay next, so
# it has to travel in the same bundle.
cp deploy/panel-https/install.sh \
   deploy/panel-https/README.md \
   "$BUNDLE_ROOT/deploy/panel-https/"
chmod +x "$BUNDLE_ROOT/deploy/panel-https/"*.sh

mkdir -p "$ROOT/dist"
# BUILD-INFO names the panel and staged agent commits and the schema version.
# A copy beside the tarball identifies the immutable registry snapshot.
echo "==> BUILD-INFO"
VERSION="$VERSION" ./scripts/write-build-info.sh "$BUNDLE_ROOT/BUILD-INFO" \
    "$ROOT" "$BUNDLE_ROOT/agent" "$ROOT/core/migrations"
cp "$BUNDLE_ROOT/BUILD-INFO" "$ROOT/dist/BUILD-INFO"
cat "$ROOT/dist/BUILD-INFO"

OUT="$ROOT/dist/phpanel-deploy.tar.gz"
echo "==> tar $OUT"
# COPYFILE_DISABLE=1 keeps macOS bsdtar from prepending AppleDouble
# `._*` resource forks for each file. GNU tar on the target host
# extracts those as visible siblings (`._phpanel`, `._install.sh`,
# …) which clutter the deploy dir and, in the bin/ case, look like
# bogus executables. Forcing it off here keeps the tarball portable
# regardless of which OS produced it. --no-xattrs drops extended
# attributes (macOS tags every file with com.apple.provenance), which
# bsdtar stores as pax headers GNU tar warns about on every entry.
COPYFILE_DISABLE=1 tar --no-xattrs -C "$STAGE" -czf "$OUT" phpanel-deploy
echo
ls -lh "$OUT"
echo "bundle ready"
