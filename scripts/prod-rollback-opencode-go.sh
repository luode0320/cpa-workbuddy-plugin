#!/usr/bin/env bash
# 回滚 opencode-go-provider 1.0.0（本轮新插件）的误装。
#
# 背景：宿主已存在同名第三方插件（xspeed1989/opencode-go-cliproxyapi），
# 其 configs 段与 store 元数据占用同一个 id。本轮安装写入的 v1.0.0 so 与
# 该插件的配置不兼容，reconfigure 直接失败、注册被丢弃。为避免污染同名
# 插件的状态，先卸下本轮产物，恢复"未安装"的原始状态。
set -uo pipefail

PLUGIN_ID="opencode-go-provider"
BASE="http://127.0.0.1:8317"
CONTAINER="cli-proxy-api"
KEY_FILE=/tmp/ocg_key.txt

docker exec "$CONTAINER" awk '/cpa_management_key/{print $2}' /CLIProxyAPI/config.yaml \
  | head -1 | tr -d '"' > "$KEY_FILE"
KEY="$(cat "$KEY_FILE")"

echo "--- 插件列表（删除前）---"
curl -s -H "Authorization: Bearer ${KEY}" "${BASE}/v0/management/plugins" -o /tmp/before.json -w 'http=%{http_code}\n'
python3 - <<'PY'
import json
d = json.load(open('/tmp/before.json'))
items = d.get('plugins') if isinstance(d, dict) else d
if isinstance(items, dict):
    items = items.get('plugins', [])
for p in items:
    if 'opencode-go-provider' in str(p.get('id', '')):
        print('  ', json.dumps({k: p.get(k) for k in ('id', 'path', 'enabled')}, ensure_ascii=False))
PY

echo "--- 执行 uninstall ---"
CODE=$(curl -s -o /tmp/uninstall.json -w '%{http_code}' -X DELETE \
  -H "Authorization: Bearer ${KEY}" "${BASE}/v0/management/plugins/${PLUGIN_ID}")
echo "uninstall http=${CODE}"
head -c 400 /tmp/uninstall.json; echo

echo "--- 落盘 so 是否移除 ---"
docker exec "$CONTAINER" ls -la /CLIProxyAPI/plugins/linux/amd64/ | grep -i "opencode-go-provider" || echo "  已移除"

echo "--- 同名第三方插件是否仍完好 ---"
docker exec "$CONTAINER" ls -la /CLIProxyAPI/plugins/linux/amd64/ | grep -i "opencode" || echo "  无 opencode 插件"

rm -f /tmp/before.json /tmp/uninstall.json "$KEY_FILE"
