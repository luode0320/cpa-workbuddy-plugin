#!/usr/bin/env bash
# Full purge of opencode-provider from the production host so the next install
# resolves the entry fresh from the upstream registry.
#
# Why a full purge is needed
# --------------------------
# The host keeps three pieces of state for an installed plugin and any one of
# them can pin the plugin to an old version:
#   1. plugins/linux/amd64/<id>-<version>.so   (the binary itself)
#   2. plugins/linux/amd64/.shadow/<hash>.so   (dedupe copy used for loading)
#   3. config.yaml  plugins.configs.<id>.store  (version + artifact URLs)
# Piece 3 is rewritten by the host on every install, so clearing it before an
# install is only half the job -- pieces 1 and 2 have to go too, otherwise the
# host reuses the recorded version instead of re-resolving the registry entry.
set -u

CONTAINER=cli-proxy-api
HOST_CFG=/usr/local/src/cli-proxy-api/config/config.yaml
HOST_PLUGINS=/usr/local/src/cli-proxy-api/plugins/linux/amd64
PLUGIN_ID=opencode-provider
BASE=http://127.0.0.1:8317
KEY_FILE=/tmp/ocg_key.txt

echo "--- before ---"
ls -la "${HOST_PLUGINS}" 2>/dev/null | grep -i "$PLUGIN_ID" || echo "no .so"
ls -la "${HOST_PLUGINS}/.shadow" 2>/dev/null | grep -i "$PLUGIN_ID" || echo "no shadow"

echo "--- remove binary + shadow ---"
rm -f "${HOST_PLUGINS}/${PLUGIN_ID}"-v*.so
rm -f "${HOST_PLUGINS}/.shadow/cliproxy-plugin-${PLUGIN_ID}-"*.so
ls -la "${HOST_PLUGINS}" 2>/dev/null | grep -i "$PLUGIN_ID" || echo "so removed"

echo "--- clear store block in config ---"
python3 /tmp/clear_plugin_store.py "${HOST_CFG}" "$PLUGIN_ID"

echo "--- restart to drop in-memory registrations ---"
docker restart "$CONTAINER" >/dev/null 2>&1
for i in $(seq 1 40); do
  if curl -s -o /dev/null -m 3 "${BASE}/v1/models"; then
    echo "up after ~$((i*3))s"
    break
  fi
  sleep 3
done

echo "--- store snapshot version ---"
docker exec "$CONTAINER" awk '/cpa_management_key/{print $2}' /CLIProxyAPI/config.yaml \
  | head -1 | tr -d '"' > "$KEY_FILE"
KEY="$(cat "$KEY_FILE")"
curl -s -H "Authorization: Bearer ${KEY}" "${BASE}/v0/management/plugin-store" > /tmp/ocg_store.json
python3 - <<'PY'
import json
d = json.load(open('/tmp/ocg_store.json'))
for p in d.get('plugins') or []:
    if p.get('id') == 'opencode-provider':
        arts = p.get('install', {}).get('artifacts') or []
        print('version:', p.get('version'), '| platforms:', len(p.get('platforms') or []))
        if arts:
            print('first artifact url:', arts[0].get('url'))
        break
else:
    print('absent')
PY

echo "--- install ---"
CODE=$(curl -s -o /tmp/ocg_install.json -w '%{http_code}' -X POST \
  -H "Authorization: Bearer ${KEY}" -H 'Content-Type: application/json' \
  "${BASE}/v0/management/plugin-store/${PLUGIN_ID}/install")
echo "install http=${CODE}"
head -c 600 /tmp/ocg_install.json; echo

echo "--- after ---"
ls -la "${HOST_PLUGINS}" 2>/dev/null | grep -i "$PLUGIN_ID" || echo "no .so"

rm -f "$KEY_FILE" /tmp/ocg_store.json /tmp/ocg_install.json
