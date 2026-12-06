#!/usr/bin/env python3
"""Remove a plugin's stale inline `store:` block from the host config.yaml.

Why this exists
---------------
When the host installs a plugin it copies that plugin's registry metadata (the
whole `store:` sub-tree: version, install artifacts, source-url, ...) into
config.yaml. On every startup the host reloads that block and it wins over the
remote registry, so an installed plugin keeps resolving to the version that was
current at install time. Restarting the container does not refresh it -- the
stale block is on disk. To upgrade, the block has to go first; the next install
then re-resolves the plugin from the upstream registry.

Implementation note
-------------------
The file is edited line-by-line instead of via yaml.safe_load/safe_dump on
purpose: config.yaml is ~70KB of hand-maintained settings and a round-trip
through PyYAML would rewrite quoting, ordering and comments. We only locate the
`store:` key under the target plugin and delete the lines belonging to it.

Usage
-----
    python3 clear_plugin_store.py <config.yaml> <plugin-id> [--dry-run]

A timestamped backup is written next to the original unless --dry-run is given.
"""

from __future__ import annotations

import datetime
import re
import shutil
import sys


def indent_of(line: str) -> int:
    return len(line) - len(line.lstrip(" "))


def is_blank(line: str) -> bool:
    stripped = line.strip()
    return not stripped or stripped.startswith("#")


def find_plugin_block(lines: list[str], plugin_id: str) -> tuple[int, int] | None:
    """Return (start, end) line indices of the plugin entry, end exclusive."""
    header = re.compile(r"^(\s+)" + re.escape(plugin_id) + r":\s*$")
    start = None
    for i, line in enumerate(lines):
        if header.match(line):
            start = i
            break
    if start is None:
        return None

    base = indent_of(lines[start])
    end = len(lines)
    for j in range(start + 1, len(lines)):
        line = lines[j]
        if is_blank(line):
            continue
        if indent_of(line) <= base:
            end = j
            break
    return start, end


def strip_store(lines: list[str], start: int, end: int) -> tuple[list[str], int]:
    """Delete the `store:` sub-block inside lines[start:end]. Returns new range."""
    store_idx = None
    for i in range(start + 1, end):
        if re.match(r"^\s+store:\s*$", lines[i]):
            store_idx = i
            break
    if store_idx is None:
        return lines, 0

    store_indent = indent_of(lines[store_idx])
    stop = end
    for j in range(store_idx + 1, end):
        line = lines[j]
        if is_blank(line):
            continue
        if indent_of(line) <= store_indent:
            stop = j
            break

    removed = stop - store_idx
    return lines[:store_idx] + lines[stop:], removed


def main(argv: list[str]) -> int:
    args = [a for a in argv[1:] if not a.startswith("--")]
    dry_run = "--dry-run" in argv
    if len(args) != 2:
        print(__doc__)
        return 2

    path, plugin_id = args
    with open(path, encoding="utf-8", newline="") as handle:
        lines = handle.readlines()

    found = find_plugin_block(lines, plugin_id)
    if found is None:
        print("plugin {} not found in {}".format(plugin_id, path))
        return 1
    start, end = found
    print("plugin block at lines {}-{}".format(start + 1, end))

    new_lines, removed = strip_store(lines, start, end)
    if removed == 0:
        print("no store block under {}. nothing to do".format(plugin_id))
        return 0

    print("removing store block: {} lines".format(removed))
    if dry_run:
        print("--dry-run: not writing")
        return 0

    stamp = datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
    backup = "{}.bak-{}".format(path, stamp)
    shutil.copy2(path, backup)
    print("backup: {}".format(backup))

    with open(path, "w", encoding="utf-8", newline="") as handle:
        handle.writelines(new_lines)
    print("written {} ({} lines -> {})".format(path, len(lines), len(new_lines)))
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
