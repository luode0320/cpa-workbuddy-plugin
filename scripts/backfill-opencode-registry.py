"""用已下载的 release 资产回填 registry.json 中的 opencode-provider 条目。

工作流：
  1. 等 CI Release 完成；
  2. 下载平台 zip 到 release-assets/opencode-provider-<version>/；
  3. 运行本脚本，计算 sha256 + size 并写回 registry.json；
  4. python scripts/validate-registry.py registry.json 必须 OK。

为什么不能直接把空 sha256 写进 registry：宿主的 ValidateRegistry 是全量校验，
任一 install.type=direct 条目 artifacts 不合格会整源丢弃（症状 plugin_not_found），
CI 的 validate-registry.py 也会直接失败。sha256 只能来自真实产物，故分两步。

命名注意：插件 id 曾定为 opencode-go-provider，与宿主已有的同名第三方插件
（xspeed1989/opencode-go-cliproxyapi）冲突导致 reconfigure 失败、注册被丢弃，
因此改名为 opencode-provider。不要改回。
"""
import hashlib
import io
import json
import os
import sys
from pathlib import Path

PATH = "registry.json"
PLUGIN_ID = "opencode-provider"
# 版本必须显式给出：曾经默认写成 "1.0.3"，于是每次发版都静默读回 1.0.3 的旧资产、
# 把 registry 从新版本"回填"成 1.0.3（URL 回退、sha256 取旧产物），且校验照样 OK。
# argv 优先，其次 OPENCODE_VERSION；两者都没有就报错退出，绝不猜。
VERSION = (sys.argv[1] if len(sys.argv) > 1 else os.environ.get("OPENCODE_VERSION", "")).strip()
if not VERSION:
    raise SystemExit("用法: backfill-opencode-registry.py <version>  (或设 OPENCODE_VERSION)")
ASSET_DIR = Path("release-assets") / "{}-{}".format(PLUGIN_ID, VERSION)
if not ASSET_DIR.is_dir():
    raise SystemExit("资产目录不存在: {}（先跑 fetch-opencode-assets.sh {}）".format(ASSET_DIR, VERSION))

DESCRIPTION = (
    "OpenCode Go / Go Plus provider for CLIProxyAPI: OAuth device-code login with automatic "
    "token refresh, 44-model catalog merged from live discovery and models.dev metadata, "
    "per-model native wire routing (OpenAI chat / OpenAI responses / Anthropic messages / "
    "Gemini), allowance telemetry with rolling 5h-weekly-monthly quota buckets, and a "
    "management dashboard for plan, quota and catalog."
)

TARGETS = [
    ("linux", "amd64"),
    ("linux", "arm64"),
    ("darwin", "amd64"),
    # darwin/arm64 的 GitHub runner 常态拿不到机位（job 直接 cancelled），
    # allow_partial 发布下会被丢弃；存在则收录，缺失不阻断。
    ("darwin", "arm64"),
    ("windows", "amd64"),
]

REQUIRED_TARGETS = {("linux", "amd64"), ("linux", "arm64"), ("windows", "amd64")}


def sha256_of(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def build_entry() -> dict:
    base = ("https://github.com/luode0320/cpa-workbuddy-plugin/releases/download/"
            + PLUGIN_ID + "-v" + VERSION)
    artifacts = []
    missing_required = []
    skipped_optional = []
    for goos, goarch in TARGETS:
        name = "{}_{}_{}_{}.zip".format(PLUGIN_ID, VERSION, goos, goarch)
        path = ASSET_DIR / name
        if not path.is_file():
            if (goos, goarch) in REQUIRED_TARGETS:
                missing_required.append(str(path))
            else:
                skipped_optional.append("{}/{}".format(goos, goarch))
            continue
        artifacts.append({
            "goos": goos,
            "goarch": goarch,
            "url": "{}/{}".format(base, name),
            "sha256": sha256_of(path),
            "size": path.stat().st_size,
        })
    if missing_required:
        raise SystemExit("缺少必需资产，需先下载：\n  " + "\n  ".join(missing_required))
    if skipped_optional:
        print("跳过缺失的可选平台（allow_partial）：" + ", ".join(skipped_optional))
    return {
        "id": PLUGIN_ID,
        # 不能叫 "OpenCode Go"：宿主 OAuth 页用显示名渲染插件卡片，与第三方
        # opencode-go-oauth 同名会出现两张一模一样的卡片，用户点谁都像进了对方。
        "name": "OpenCode Provider",
        "description": DESCRIPTION,
        "author": "luode0320 (cpa-workbuddy-plugin)",
        "version": VERSION,
        "repository": "https://github.com/luode0320/cpa-workbuddy-plugin",
        "logo": "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/OpenCodeGo.png",
        "homepage": "https://github.com/luode0320/cpa-workbuddy-plugin/tree/main/opencode",
        "license": "MIT",
        "tags": ["Provider", "OpenCode", "OAuth", "DeviceFlow", "Quota", "Management"],
        "install": {"type": "direct", "artifacts": artifacts},
    }


def main() -> int:
    entry = build_entry()
    doc = json.load(io.open(PATH, encoding="utf-8"))
    # 一并清掉历史 id，避免同一插件以两个 id 出现。
    doc["plugins"] = [p for p in doc["plugins"]
                      if p.get("id") not in (PLUGIN_ID, "opencode-go-provider")]
    doc["plugins"].append(entry)
    io.open(PATH, "w", encoding="utf-8").write(
        json.dumps(doc, ensure_ascii=False, indent=2) + "\n")
    for a in entry["install"]["artifacts"]:
        print("{}/{}  {}  {}".format(a["goos"], a["goarch"], a["sha256"][:16], a["size"]))
    print("已回填 {}，插件事数 = {}".format(PLUGIN_ID, len(doc["plugins"])))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
