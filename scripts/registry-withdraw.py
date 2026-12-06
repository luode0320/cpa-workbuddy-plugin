"""从 registry.json 移除指定插件条目（回填前的临时撤出用）。

背景：registry.json 是 CI 与宿主共同校验的产物，artifacts 的 sha256 必须是
64 位十六进制。新插件的 sha256 只能由构建产物算出，因此发布流程分两步：
  1. 先撤出条目，让 CI 转绿并完成构建上传资产；
  2. 用 release-assets/<id>-<version>/ 下的实际文件回填 sha256/size 后再加入。

用法：
    python scripts/registry-withdraw.py <plugin-id>
"""
import io
import json
import sys

PATH = "registry.json"


def main(argv: list) -> int:
    if len(argv) != 2:
        print(__doc__)
        return 2
    plugin_id = argv[1]
    doc = json.load(io.open(PATH, encoding="utf-8"))
    before = len(doc["plugins"])
    doc["plugins"] = [p for p in doc["plugins"] if p.get("id") != plugin_id]
    after = len(doc["plugins"])
    if before == after:
        print("条目不存在：", plugin_id)
        return 1
    io.open(PATH, "w", encoding="utf-8").write(
        json.dumps(doc, ensure_ascii=False, indent=2) + "\n")
    print("已撤出 {}，插件总数 {} -> {}".format(plugin_id, before, after))
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
