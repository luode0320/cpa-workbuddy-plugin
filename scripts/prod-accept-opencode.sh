#!/usr/bin/env bash
# 验收 opencode-provider 在生产的行为：注册状态、模型注册、管理面板路由、
# 宿主健康基线（11148 / panic）。
#
# 注意：management key 必须先落到临时文件再读取。把 docker exec + awk 的
# 命令替换直接内嵌在变量赋值里，会与 ssh -> 远端 bash 的引号处理叠加，
# 结果 key 被截断成 5~9 字符并产生假 401。
set -uo pipefail

PLUGIN_ID="opencode-provider"
BASE="http://127.0.0.1:8317"
CONTAINER="cli-proxy-api"
KEY_FILE=/tmp/ocg_key.txt

docker exec "$CONTAINER" awk '/cpa_management_key/{print $2}' /CLIProxyAPI/config.yaml \
  | head -1 | tr -d '"' > "$KEY_FILE"
KEY="$(cat "$KEY_FILE")"
echo "management key length: ${#KEY}"

echo "--- A) 注册日志（排除 usage 噪声）---"
docker logs --since 20m "$CONTAINER" 2>&1 \
  | grep -E "opencode-provider" \
  | grep -vE "token-usage-tracker|usage.handle" \
  | grep -E "registered|loaded|schema version|reconfigure failed|invalid metadata" \
  | tail -10

echo "--- B) 插件列表注册状态与 path ---"
curl -s -H "Authorization: Bearer ${KEY}" "${BASE}/v0/management/plugins" -o /tmp/l.json -w 'http=%{http_code}\n'
python3 - <<'PY'
import json
d = json.load(open('/tmp/l.json'))
items = d.get('plugins') if isinstance(d, dict) else d
if isinstance(items, dict):
    items = items.get('plugins', [])
for p in items:
    if 'opencode-provider' in str(p.get('id', '')):
        fields = {k: p.get(k) for k in
                  ('id', 'name', 'version', 'path', 'registered', 'effective_enabled')}
        print(json.dumps(fields, ensure_ascii=False))
        ok = bool(p.get('registered')) and bool(p.get('effective_enabled'))
        print('RESULT:', 'PASS' if ok else 'FAIL')
PY

echo "--- C) /v1/models 中 opencode-go 模型 ---"
curl -s "${BASE}/v1/models" -o /tmp/m.json -w 'http=%{http_code}\n'
python3 - <<'PY'
import json
try:
    d = json.load(open('/tmp/m.json'))
except Exception as exc:
    print('decode failed:', exc)
    raise SystemExit(0)
data = d.get('data', [])
print('total models:', len(data))
hits = [m.get('id') for m in data if str(m.get('owned_by', '')).lower().startswith('opencode')]
print('owned_by opencode*:', len(hits))
for h in hits[:10]:
    print('  ', h)
PY

echo "--- D) 面板与管理路由 ---"
for path in "/v0/resource/plugins/${PLUGIN_ID}/panel" \
            "/v0/management/plugins/${PLUGIN_ID}/status" \
            "/v0/management/plugins/${PLUGIN_ID}/accounts" \
            "/v0/management/plugins/${PLUGIN_ID}/models"; do
  CODE=$(curl -s -o /tmp/r.out -w '%{http_code}' -H "Authorization: Bearer ${KEY}" "${BASE}${path}")
  SIZE=$(wc -c < /tmp/r.out)
  echo "  ${CODE}  ${SIZE}B  ${path}"
done

echo "--- E) status 响应内容 ---"
curl -s -H "Authorization: Bearer ${KEY}" "${BASE}/v0/management/plugins/${PLUGIN_ID}/status" | head -c 700; echo

echo "--- F) 宿主健康基线 ---"
E=$(docker logs --since 40m "$CONTAINER" 2>&1 | grep -c "11148" || true)
P=$(docker logs --since 40m "$CONTAINER" 2>&1 | grep -ci "panic" || true)
echo "  error 11148: ${E}"
echo "  panic: ${P}"

rm -f /tmp/l.json /tmp/m.json /tmp/r.out "$KEY_FILE"
