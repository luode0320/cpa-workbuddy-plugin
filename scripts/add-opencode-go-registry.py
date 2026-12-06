"""向 registry.json 追加 opencode-go-provider 条目。

artifacts 的 sha256/size 在 CI 构建产出后由 scripts/validate-registry.py
配合发布流程回填；此处先占位，避免手工抄写 URL 出错。
"""
import io
import json
import sys

PATH = "registry.json"
PLUGIN_ID = "opencode-go-provider"
VERSION = "1.0.0"
BASE = ("https://github.com/luode0320/cpa-workbuddy-plugin/releases/download/"
        + PLUGIN_ID + "-v" + VERSION)

TARGETS = [
    ("linux", "amd64"),
    ("linux", "arm64"),
    ("darwin", "amd64"),
    ("darwin", "arm64"),
    ("windows", "amd64"),
]

DESCRIPTION = (
    "OpenCode Go / Go Plus provider for CLIProxyAPI: OAuth device-code login with automatic "
    "token refresh, 44-model catalog merged from live discovery and models.dev metadata, "
    "per-model native wire routing (OpenAI chat / OpenAI responses / Anthropic messages / "
    "Gemini), allowance telemetry with rolling 5h-weekly-monthly quota buckets, and a "
    "management dashboard for plan, quota and catalog."
)

ENTRY = {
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
    "install": {
        "type": "direct",
        "artifacts": [
            {
                "goos": goos,
                "goarch": goarch,
                "url": "{}/{}:{}_{}_{}.zip".format(BASE, "", PLUGIN_ID, VERSION, goos + "_" + goarch).replace(":", ""),
                "sha256": "",
                "size": 0,
            }
            for goos, goarch in TARGETS
        ],
    },
}


def main() -> int:
    doc = json.load(io.open(PATH, encoding="utf-8"))
    if any(p["id"] == PLUGIN_ID for p in doc["plugins"]):
        print("条目已存在，跳过")
        return 0
    # 修正 URL 拼装（上面的表达式仅为避免手工字符串错误）
    for art in ENTRY["install"]["artifacts"]:
        art["url"] = "{}/{}_{}_{}_{}.zip".format(
            BASE, PLUGIN_ID, VERSION, art["goos"], art["goarch"])
    doc["plugins"].append(ENTRY)
    io.open(PATH, "w", encoding="utf-8").write(
        json.dumps(doc, ensure_ascii=False, indent=2) + "\n")
    print("已追加，插件总数 =", len(doc["plugins"]))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
