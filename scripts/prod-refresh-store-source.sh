#!/usr/bin/env bash
# 强制宿主重新解析插件源：移除源 -> 重启 -> 恢复源 -> 重启。
# 宿主对 registry 有缓存，且没有公开的刷新端点，只能靠配置变更触发重载。
set -u

KEY=$(docker exec cli-proxy-api awk '/cpa_management_key/{print $2}' /CLIProxyAPI/config.yaml | head -1 | tr -d '"')
CFG=/usr/local/src/cli-proxy-api/config/config.yaml
URL='https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/registry.json'

wait_up() {
  for i in $(seq 1 40); do
    if curl -s -o /dev/null -m 3 http://127.0.0.1:8317/v1/models; then
      echo "up after ~$((i*3))s"
      return 0
    fi
    sleep 3
  done
  echo "FATAL: host did not come up"
  return 1
}

store_version() {
  curl -s -m 25 -H "Authorization: Bearer $KEY" "http://127.0.0.1:8317/v0/management/plugin-store" \
    | python3 -c "
import json,sys
d=json.load(sys.stdin)
for p in d.get('plugins') or []:
    if p.get('id') == 'opencode-provider':
        print('store version', p.get('version'))
"
}

cp "$CFG" "$CFG.bak-$(date +%Y%m%d-%H%M%S)"

echo "--- 1) drop source ---"
python3 - "$CFG" "$URL" <<'PY'
import sys
path, url = sys.argv[1], sys.argv[2]
lines = open(path, encoding='utf-8').read().split('\n')
out, removed = [], 0
for line in lines:
    if line.strip() == '- "%s"' % url:
        removed += 1
        continue
    out.append(line)
open(path, 'w', encoding='utf-8').write('\n'.join(out))
print('removed source lines:', removed)
PY
docker restart cli-proxy-api >/dev/null 2>&1
wait_up

echo "--- 2) restore source ---"
python3 - "$CFG" "$URL" <<'PY'
import sys
path, url = sys.argv[1], sys.argv[2]
text = open(path, encoding='utf-8').read()
marker = '  store-sources:\n'
assert marker in text, 'store-sources section not found'
text = text.replace(marker, marker + '    - "%s"\n' % url, 1)
open(path, 'w', encoding='utf-8').write(text)
print('restored')
PY
docker restart cli-proxy-api >/dev/null 2>&1
wait_up

echo "--- 3) store version ---"
sleep 5
store_version
