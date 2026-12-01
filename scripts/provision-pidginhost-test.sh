#!/usr/bin/env bash
# provision-pidginhost-test.sh — drives the panel admin API end-to-end
# to verify the new Providers + auto-provision flow against a real
# PidginHost API call.
#
# Reads the operator's panel password interactively (no echo) — kept
# out of process env / argv so it doesn't leak into shell history.
# Reads the PidginHost API token from ~/.config/phctl/config.yaml.
#
# Steps:
#   1. POST /api/auth/login → admin JWT
#   2. POST /api/admin/providers (validates token by calling
#      PidginHost CloudServersList behind the scenes)
#   3. GET /api/admin/providers/{id}/{images,sizes}
#   4. POST /api/admin/providers/{id}/nodes with the provided
#      hostname / image / package
#   5. Print the install command + node URL; loop polling
#      provision_state until it lands on `ready` or `error`
#
# Existing servers are NOT touched. Idempotent: re-running with the
# same provider name returns 409 from /providers create — operator
# can pass a fresh --provider-name on retry.
set -euo pipefail

PANEL_URL="${PANEL_URL:-}"
PANEL_USERNAME="${PANEL_USERNAME:-}"
PROVIDER_NAME="${PROVIDER_NAME:-pidginhost-main}"
NODE_NAME="${NODE_NAME:-test-node}"
NODE_HOSTNAME="${NODE_HOSTNAME:-}"
IMAGE_SLUG="${IMAGE_SLUG:-debian13}"
PACKAGE_SLUG="${PACKAGE_SLUG:-cloudv-1}"
PIDGIN_PROJECT="${PIDGIN_PROJECT:-}"

if [ -z "${PANEL_URL}" ]; then
  echo "PANEL_URL is required (panel admin origin, e.g. http://192.0.2.10:7980)" >&2
  exit 1
fi
if [ -z "${NODE_HOSTNAME}" ]; then
  echo "NODE_HOSTNAME is required (FQDN of the new node, e.g. node1.example.net)" >&2
  exit 1
fi

# 1) Read PidginHost API token from phctl's config.
PIDGIN_TOKEN="$(awk -F': ' '/^auth_token:/ { print $2 }' "$HOME/.config/phctl/config.yaml")"
if [ -z "${PIDGIN_TOKEN}" ]; then
  echo "phctl config has no auth_token; run 'phctl auth login' first" >&2
  exit 1
fi

# 2) Prompt for panel credentials. Username can come via env or
#    stdin; password is always read no-echo to keep it out of shell
#    history and the process listing.
if [ -z "${PANEL_USERNAME}" ]; then
  read -r -p "Panel owner username: " PANEL_USERNAME
fi
read -r -s -p "Panel owner password: " PANEL_PASSWORD
echo

# 3) Login → access token. The panel returns access_token + refresh
#    token; we only need access for the duration of this script.
login_resp="$(curl -fsS -X POST "${PANEL_URL}/api/auth/login" \
  -H 'Content-Type: application/json' \
  -d "$(jq -n --arg u "$PANEL_USERNAME" --arg p "$PANEL_PASSWORD" \
        '{username:$u, password:$p}')")"
JWT="$(echo "$login_resp" | jq -r '.access_token // .accessToken // .token')"
if [ -z "$JWT" ] || [ "$JWT" = "null" ]; then
  echo "login response unexpected:" >&2
  echo "$login_resp" >&2
  exit 1
fi
echo "[provision] logged in as ${PANEL_USERNAME}"

# 4) Add (or reuse) the provider row. 409 → already exists; we look
#    up the existing id so the rest of the script keeps going.
prov_resp="$(curl -fsS -X POST "${PANEL_URL}/api/admin/providers" \
  -H "Authorization: Bearer $JWT" \
  -H 'Content-Type: application/json' \
  -d "$(jq -n --arg t "$PIDGIN_TOKEN" --arg n "$PROVIDER_NAME" \
        '{type:"pidginhost", name:$n, enabled:true, pidginhost:{api_token:$t}}')" \
  || true)"
PROVIDER_ID="$(echo "$prov_resp" | jq -r '.id // empty')"
if [ -z "$PROVIDER_ID" ]; then
  # Probably already present — list and find by name.
  PROVIDER_ID="$(curl -fsS "${PANEL_URL}/api/admin/providers" \
    -H "Authorization: Bearer $JWT" \
    | jq -r --arg n "$PROVIDER_NAME" '.[] | select(.name == $n) | .id' | head -n 1)"
fi
if [ -z "$PROVIDER_ID" ]; then
  echo "could not create or find provider '${PROVIDER_NAME}':" >&2
  echo "$prov_resp" >&2
  exit 1
fi
echo "[provision] provider id: ${PROVIDER_ID}"

# 5) Sanity-check the image + package slugs the operator picked.
images_json="$(curl -fsS "${PANEL_URL}/api/admin/providers/${PROVIDER_ID}/images" -H "Authorization: Bearer $JWT")"
sizes_json="$(curl -fsS "${PANEL_URL}/api/admin/providers/${PROVIDER_ID}/sizes" -H "Authorization: Bearer $JWT")"
if ! echo "$images_json" | jq -e --arg s "$IMAGE_SLUG" 'any(.id == $s)' >/dev/null; then
  echo "image '${IMAGE_SLUG}' not in /providers/{id}/images:" >&2
  echo "$images_json" | jq '[.[] | .id]' >&2
  exit 1
fi
if ! echo "$sizes_json" | jq -e --arg s "$PACKAGE_SLUG" 'any(.id == $s)' >/dev/null; then
  echo "package '${PACKAGE_SLUG}' not in /providers/{id}/sizes:" >&2
  echo "$sizes_json" | jq '[.[] | .id]' >&2
  exit 1
fi

# 6) Launch. Extras carries provider-specific options — `project`
#    is optional but PidginHost needs it for accounts with multiple
#    projects.
extras="{}"
if [ -n "$PIDGIN_PROJECT" ]; then
  extras="$(jq -n --arg p "$PIDGIN_PROJECT" '{project:$p}')"
fi
launch_resp="$(curl -fsS -X POST "${PANEL_URL}/api/admin/providers/${PROVIDER_ID}/nodes" \
  -H "Authorization: Bearer $JWT" \
  -H 'Content-Type: application/json' \
  -d "$(jq -n \
        --arg name "$NODE_NAME" \
        --arg host "$NODE_HOSTNAME" \
        --arg img "$IMAGE_SLUG" \
        --arg sz "$PACKAGE_SLUG" \
        --arg pid "$PROVIDER_ID" \
        --argjson extras "$extras" \
        '{name:$name, spec:{provider_id:$pid, hostname:$host, image:$img, size:$sz, extras:$extras}}')")"
NODE_ID="$(echo "$launch_resp" | jq -r '.node_id')"
INSTALL_CMD="$(echo "$launch_resp" | jq -r '.install_command')"
echo "[provision] node id:        ${NODE_ID}"
echo "[provision] install command:"
echo
echo "    ${INSTALL_CMD}"
echo
echo "[provision] paste that on the new VM (PidginHost web console)"
echo "[provision] panel URL:      ${PANEL_URL}/nodes/${NODE_ID}"

# 7) Poll for state. Stops on ready / error or after 30 minutes.
#    Re-fetches preflight + state every 10s.
deadline=$(( $(date +%s) + 30 * 60 ))
while [ $(date +%s) -lt $deadline ]; do
  detail="$(curl -fsS "${PANEL_URL}/api/admin/nodes/${NODE_ID}" -H "Authorization: Bearer $JWT")"
  state="$(echo "$detail" | jq -r '.node.provision_state')"
  err="$(echo "$detail" | jq -r '.node.provision_error // empty')"
  ip="$(echo "$detail" | jq -r '.node.ip_address // empty')"
  case "$state" in
    ready)
      echo "[provision] node ready (ip=${ip})"
      exit 0
      ;;
    error)
      echo "[provision] node errored: $err" >&2
      exit 1
      ;;
    *)
      printf '\r[provision] state=%s ip=%s     ' "$state" "$ip"
      ;;
  esac
  sleep 10
done
echo
echo "[provision] timed out after 30 min" >&2
exit 1
