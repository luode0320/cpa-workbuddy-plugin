#!/usr/bin/env bash
# 下载 opencode-provider 某个 release 的全部 zip 到 release-assets/<id>-<ver>/
# 并跑 sha256sum -c。Windows 上 urllib 会 SSL EOF，统一走 curl。
set -euo pipefail

VERSION=${1:?usage: fetch-opencode-assets.sh <version>}
PLUGIN_ID=opencode-provider
TAG="${PLUGIN_ID}-v${VERSION}"
API="https://api.github.com/repos/luode0320/cpa-workbuddy-plugin"
DEST="release-assets/${PLUGIN_ID}-${VERSION}"
TOK=$(tr -d '\r\n' < ~/.github/token)

mkdir -p "$DEST"

REL=$(curl -s -H "Authorization: Bearer $TOK" "$API/releases/tags/$TAG")
echo "$REL" | python -c "
import json,sys
d=json.load(sys.stdin)
for a in d['assets']:
    print(a['id'], a['name'])
" > /tmp/ocg_assets.txt

while read -r id name; do
  echo "downloading $name"
  # Git Bash on Windows rewrites a bare "/x/y" curl argument into "C:/Program Files/Git/x/y",
  # which silently turns the output name into "<name>_". MSYS_NO_PATHCONV=1 is
  # honoured by some Git-for-Windows builds only, so the suffix is stripped in a
  # separate pass below instead of relying on it.
  MSYS_NO_PATHCONV=1 curl -sL -H "Authorization: Bearer $TOK" -H "Accept: application/octet-stream" \
    "$API/releases/assets/$id" -o "$DEST/$name"
done < /tmp/ocg_assets.txt

# Strip the trailing underscore the path rewrite leaves behind.
shopt -s nullglob
for f in "$DEST"/*_; do
  mv -- "$f" "${f%_}"
done
shopt -u nullglob

cd "$DEST"
sha256sum -c checksums.txt
rm -f /tmp/ocg_assets.txt
