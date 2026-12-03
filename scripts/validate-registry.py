#!/usr/bin/env python3
"""Minimal CPA pluginstore registry.json validator (schema v1 github-release)."""
from __future__ import annotations

import json
import re
import sys
from pathlib import Path

ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
VER_RE = re.compile(r"^[0-9][0-9A-Za-z.+-]*$")


def main() -> int:
    path = Path(sys.argv[1] if len(sys.argv) > 1 else "registry.json")
    data = json.loads(path.read_text())
    sv = data.get("schema_version")
    if sv not in (1, 2):
        raise SystemExit(f"unsupported schema_version {sv}")
    plugins = data.get("plugins") or []
    if not plugins:
        raise SystemExit("plugins empty")
    seen = set()
    for i, p in enumerate(plugins):
        for field in ("id", "name", "description", "author"):
            if not str(p.get(field, "")).strip():
                raise SystemExit(f"plugins[{i}]: missing {field}")
        pid = p["id"].strip()
        if not ID_RE.match(pid):
            raise SystemExit(f"plugins[{i}]: invalid id {pid!r}")
        if pid in seen:
            raise SystemExit(f"duplicate id {pid}")
        seen.add(pid)
        ver = str(p.get("version") or "").strip()
        if ver and not VER_RE.match(ver):
            raise SystemExit(f"plugins[{i}]: invalid version {ver!r}")
        install = p.get("install") or {}
        itype = (install.get("type") or "github-release").strip()
        if itype == "github-release":
            repo = str(p.get("repository") or "").strip()
            if "github.com" not in repo:
                raise SystemExit(f"plugins[{i}]: repository must be github for github-release")
        elif itype == "direct":
            if sv != 2:
                raise SystemExit("direct install requires schema_version 2")
            if not ver:
                raise SystemExit(f"plugins[{i}]: direct install needs version")
            # 与宿主 internal/pluginstore/registry.go 的 ValidateInstallPlan 对齐：
            # direct 类型的插件必须有至少一条 artifact，否则该插件非法；
            # 而宿主 ValidateRegistry 是全量校验，任一插件非法即丢弃整个源，
            # 连同源内完全合法的其它插件一起从 plugin-store 视图消失
            # （生产症状：install 返回 {"error":"plugin_not_found"}）。
            artifacts = install.get("artifacts") or []
            if not artifacts:
                raise SystemExit(
                    f"plugins[{i}]: direct install requires at least one artifact"
                )
            for j, a in enumerate(artifacts):
                if not str(a.get("goos") or "").strip():
                    raise SystemExit(f"plugins[{i}].artifacts[{j}]: missing goos")
                if not str(a.get("goarch") or "").strip():
                    raise SystemExit(f"plugins[{i}].artifacts[{j}]: missing goarch")
                url = str(a.get("url") or "").strip()
                if not url:
                    raise SystemExit(f"plugins[{i}].artifacts[{j}]: missing url")
                if not url.startswith(("http://", "https://")):
                    raise SystemExit(f"plugins[{i}].artifacts[{j}]: invalid artifact url")
                sha = str(a.get("sha256") or "").strip().lower()
                if not re.fullmatch(r"[0-9a-f]{64}", sha):
                    raise SystemExit(f"plugins[{i}].artifacts[{j}]: invalid sha256")
        else:
            raise SystemExit(f"plugins[{i}]: bad install type {itype}")
    print(f"OK {path}: {len(plugins)} plugin(s), schema_version={sv}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
