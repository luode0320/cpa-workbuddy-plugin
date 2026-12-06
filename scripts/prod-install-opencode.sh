#!/usr/bin/env bash
# 在生产宿主上通过插件商店安装 opencode-provider 并验证热重载。
#
# 为什么走脚本：远程执行会经历 ssh -> 远端 bash 两层引号剥落，
# management key 与路径里的特殊字符会被吃掉，导致假 401 / 假 404。
# 因此固定为「本地写脚本 -> 上传 -> 服务器执行 -> 验收后删除」。
set -uo pipefail

PLUGIN_ID="opencode-provider"
VERSION="1.0.4"
BASE="http://127.0.0.1:8317"
CONTAINER="cli-proxy-api"

# management key 从插件 configs 段读取（config.yaml 里的是 bcrypt，无明文）
KEY="$(docker exec "$CONTAINER" sh -c "awk '/cpa_management_key/{print \$2}' /CLIProxyAPI/config.yaml | head -1 | tr -d '\"'")"
if [ -z "${KEY}" ]; then
  echo "FATAL: 未能从 config.yaml 读取 cpa_management_key"
  exit 1
fi
echo "management key length: ${#KEY}"

echo "--- 1) install ---"
# 不要带 ?version=：宿主在带版本号时会去已安装版本映射里查找，找不到即报
# plugin_not_found（实测 opencode-provider?version=1.0.1 返回 404，而不带
# 版本返回 200）。版本以 registry 中的最新条目为准。
CODE=$(curl -s -o /tmp/ocg_install.json -w '%{http_code}' -X POST \
  -H "Authorization: Bearer ${KEY}" \
  -H 'Content-Type: application/json' \
  "${BASE}/v0/management/plugin-store/${PLUGIN_ID}/install")
echo "install http=${CODE}"
head -c 600 /tmp/ocg_install.json; echo

echo "--- 1b) 安装是否触发了加载（关键判据）---"
# 宿主 install 只落盘不加载，registered 必须重启容器后才为 true。
# 这一行决定是否还需要一步 docker restart。
docker logs --since 3m "$CONTAINER" 2>&1 \
  | grep -iE "plugin loaded|plugin registered" | grep -i "${PLUGIN_ID}" | tail -3
echo "(空 = 未加载，需要重启容器)"

echo "--- 2) plugin list (按 path 判定已加载) ---"
curl -s -H "Authorization: Bearer ${KEY}" "${BASE}/v0/management/plugins" \
  -o /tmp/ocg_list.json -w 'list http=%{http_code}\n'
python3 - <<'PY'
import json
try:
    d = json.load(open('/tmp/ocg_list.json'))
except Exception as exc:
    print('list decode failed:', exc); raise SystemExit(0)
items = d.get('plugins') or d.get('data') or d
if isinstance(items, dict):
    items = items.get('plugins', [])
for p in items:
    if 'opencode' in str(p.get('id', '')):
        print('  id=%s version=%s path=%s' % (p.get('id'), p.get('version'), p.get('path')))
PY

echo "--- 3) 落盘 so sha256 ---"
docker exec "$CONTAINER" sh -c "sha256sum /CLIProxyAPI/plugins/linux/amd64/${PLUGIN_ID}-v${VERSION}.so 2>/dev/null || ls -la /CLIProxyAPI/plugins/linux/amd64/ | grep -i opencode"

echo "--- 4) 热重载日志 ---"
docker logs --since 10m "$CONTAINER" 2>&1 | grep -i "opencode" | tail -10

rm -f /tmp/ocg_install.json /tmp/ocg_list.json
