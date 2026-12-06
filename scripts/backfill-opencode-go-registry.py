"""用已下载的 release 资产回填 registry.json 中的 opencode-go-provider 条目。

工作流：
  1. 等 CI Release 完成；
  2. curl 下载 5 个平台的 zip 到 release-assets/opencode-go-provider-<version>/；
  3. 运行本脚本，计算 sha256 + size 并写回 registry.json；
  4. python scripts/validate-registry.py registry.json 必须 OK。

之所以要单独回填：registry 的 artifacts.sha256 必须是 64 位十六进制，而取值
只能来自真实构建产物；此前把空 sha256 直接写进 registry 会让全仓 CI 校验失败。
"""
import hashlib
import io
import json
import sys
from pathlib import Path

PATH = "registry.json"
PLUGIN_ID = "opencode-go-provider"
VERSION = "1.0.0"
ASSET_DIR = Path("release-assets") / "{}-{}".format(PLUGIN_ID, VERSION)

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
    # allow_partial 发布下该平台会被丢弃；此处按实际资产回填，不做硬性要求。
    ("darwin", "arm64"),
    ("windows", "amd64"),
]

# REQUIRED_TARGETS 是必须存在的平台；其余平台存在则收录，缺失只提示不阻断。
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
        "name": "OpenCode Go",
        "description": DESCRIPTION,
        "author": "luode0320 (cpa-workbuddy-plugin)",
        "version": VERSION,
        "repository": "https://github.com/luode0320/cpa-workbuddy-plugin",
        "logo": "https://raw.githubusercontent.com/luode0320/cpa-workbuddy-plugin/main/assets/icons/OpenCodeGo.png",
        "homepage": "https://github.com/luode0320/cpa-workbuddy-plugin/tree/main/opencode-go",
        "license": "MIT",
        "tags": ["Provider", "OpenCode", "OAuth", "DeviceFlow", "Quota", "Management"],
        "install": {"type": "direct", "artifacts": artifacts},
    }


def main() -> int:
    entry = build_entry()
    doc = json.load(io.open(PATH, encoding="utf-8"))
    doc["plugins"] = [p for p in doc["plugins"] if p.get("id") != PLUGIN_ID]
    doc["plugins"].append(entry)
    io.open(PATH, "w", encoding="utf-8").write(
        json.dumps(doc, ensure_ascii=False, indent=2) + "\n")
    for a in entry["install"]["artifacts"]:
        print("{}/{}  {}  {}".format(a["goos"], a["goarch"], a["sha256"][:16], a["size"]))
    print("已回填 {}，插件事数 = {}".format(PLUGIN_ID, len(doc["plugins"])))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
