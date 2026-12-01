#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""safeguard-killer 哨兵反证：逐条改坏修复点，要求对应测试真实 FAIL。

用途：把「测试真的能抓住这个 bug」变成可重复执行的监控，防止后续改动
把修复悄悄改回去而测试仍是绿的（假通过）。

用法：
    python scripts/safeguard_killer_sentinel.py          # 全部变异
    python scripts/safeguard_killer_sentinel.py S1 S2    # 只跑指定前缀

换行风格自适应（仓库 Go 文件为 CRLF）。
"""
import os
import shutil
import subprocess
import sys
import time

ROOT = r"F:\cpa-plugin"
PKG = os.path.join(ROOT, "safeguard-killer")
BACKUP = os.path.join(ROOT, ".sentinel-backup-safeguard-killer")

MUTATIONS = [
    # ── 污点请求头剔除（2026-11-29 修复：非 canonical key 删不掉） ──
    {
        "name": "S1 污点头剔除退回 Header.Del（小写 key 删不掉）",
        "file": "refusal.go",
        "old": "\t\t\tdeleteHeaderFold(headersOut, h)\n",
        "new": "\t\t\theadersOut.Del(h)\n",
        "expect": "TestSanitizeRequestStripsLowercaseTaintKeys",
        "all": False,
    },
    {
        "name": "S2 deleteHeaderFold 丢掉大小写无关扫描",
        "file": "refusal.go",
        "old": "\tfor key := range headers {\n"
               "\t\tif strings.EqualFold(key, name) {\n"
               "\t\t\tdelete(headers, key)\n"
               "\t\t}\n"
               "\t}\n",
        "new": "",
        "expect": "TestDeleteHeaderFoldRemovesAnyCase",
        "all": False,
    },
    {
        "name": "S3 污点头剔除开关失效（恒不剔除）",
        "file": "refusal.go",
        "old": "\tif cfg.Features.StripRefusalTaintHeaders {\n"
               "\t\tclearHeaders = append(clearHeaders, refusalTaintHeaders...)\n",
        "new": "\tif false {\n"
               "\t\tclearHeaders = append(clearHeaders, refusalTaintHeaders...)\n",
        "expect": "TestSanitizeRequestClearHeadersCoversTaint",
        "all": False,
    },
    {
        "name": "S4 分组非流式路径不剔除污点头",
        "file": "groups.go",
        "old": "\tsanitizedPayload, sanitizedHeaders, _, _ := sanitizeRequest(req.Payload, req.Headers, cfg)\n",
        "new": "\tsanitizedPayload, sanitizedHeaders, _, _ := sanitizeRequest(req.Payload, nil, cfg)\n",
        "expect": "TestExecuteGroupStripsTaintHeaders",
        "all": False,
    },
    # ── Anthropic-Beta 过滤（2026-11-29 修复：小写 key 读不到） ──
    {
        "name": "S5 beta 过滤退回 Values（小写 key 读不到）",
        "file": "refusal.go",
        "old": '\t\tif rawVals := headerFoldValues(headersOut, "Anthropic-Beta"); len(rawVals) > 0 {\n',
        "new": '\t\tif rawVals := headersOut.Values("Anthropic-Beta"); len(rawVals) > 0 {\n',
        "expect": "TestSanitizeRequestFiltersBetaWithLowercaseKey",
        "all": False,
    },
    {
        "name": "S6 headerFoldValues 丢掉大小写无关匹配",
        "file": "refusal.go",
        "old": '\t\tif strings.EqualFold(key, name) {\n'
               "\t\t\tout = append(out, values...)\n"
               "\t\t}\n",
        "new": '\t\tif key == name {\n'
               "\t\t\tout = append(out, values...)\n"
               "\t\t}\n",
        "expect": "TestHeaderFoldValuesReadsAnyCase",
        "all": False,
    },
    {
        "name": "S7 beta 过滤不再剔除危险 token",
        "file": "refusal.go",
        "old": '\t\tif f.DisableUpstreamServerFallback &&\n'
               '\t\t\t(strings.HasPrefix(token, "server-side-fallback-") || strings.HasPrefix(token, "fallback-credit-")) {\n'
               "\t\t\tcontinue\n"
               "\t\t}\n",
        "new": "",
        "expect": "TestSanitizeRequestFiltersBetaWithCanonicalKey",
        "all": False,
    },
    # ── 拒答降级与分组策略（既有契约，纳入持续监控） ──
    {
        "name": "S8 拒答降级总开关失效",
        "file": "groups.go",
        "old": "\tif !cfg.Features.FallbackOnRefusal {\n\t\treturn modelGroup{}, false\n\t}\n",
        "new": "\tif false {\n\t\treturn modelGroup{}, false\n\t}\n",
        "expect": "TestResolveTargetGroupFallbackDisabled",
        "all": False,
    },
    {
        "name": "S9 分组候选链不再按策略排序（random 变 order）",
        "file": "refusal.go",
        "old": "\tswitch strategy {\n",
        "new": '\tswitch "order" {\n',
        "expect": "TestOrderByStrategyRandomIsPermutation",
        "all": False,
    },
]


def read(path):
    with open(path, "r", encoding="utf-8", newline="") as f:
        return f.read()


def write(path, text):
    with open(path, "w", encoding="utf-8", newline="") as f:
        f.write(text)


def run_gate():
    proc = subprocess.run(
        [sys.executable, os.path.join(ROOT, "scripts", "cgo-shim-build.py"), "safeguard-killer"],
        cwd=ROOT, capture_output=True, text=True, encoding="utf-8", errors="replace",
        env=dict(os.environ, GOMAXPROCS="1", GOGC="20", GOFLAGS="-p=1"),
    )
    return proc.returncode, (proc.stdout or "") + (proc.stderr or "")


def is_env_failure(out):
    """区分「变异让测试失败」与「环境把编译杀掉」。"""
    markers = (
        "cannot allocate memory",
        "out of memory",
        "The paging file is too small",
        "virtual memory exhausted",
        "signal: killed",
        "not enough memory",
    )
    low = out.lower()
    return any(m.lower() in low for m in markers)


def main():
    try:
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    except Exception:
        pass
    only = sys.argv[1:]
    mutations = [m for m in MUTATIONS if not only or any(m["name"].startswith(p) for p in only)]
    if not mutations:
        print("NO_MUTATION_SELECTED")
        return 1

    if os.path.isdir(BACKUP):
        shutil.rmtree(BACKUP)
    os.makedirs(BACKUP)
    for m in mutations:
        src = os.path.join(PKG, m["file"])
        shutil.copy2(src, os.path.join(BACKUP, m["file"]))

    print("=== baseline ===")
    code, out = run_gate()
    if code != 0:
        print(out[-4000:])
        print("BASELINE_FAILED")
        return 1
    print("baseline all green")

    failures = []
    try:
        for m in mutations:
            src = os.path.join(PKG, m["file"])
            original = read(src)
            nl = "\r\n" if "\r\n" in original else "\n"
            old = m["old"].replace("\n", nl)
            new = m["new"].replace("\n", nl)
            if old not in original:
                print("[SKIP] %s: anchor not found" % m["name"])
                failures.append(m["name"] + " (anchor)")
                continue
            mutated = original.replace(old, new) if m.get("all") else original.replace(old, new, 1)
            write(src, mutated)
            try:
                code, out = run_gate()
                if code != 0 and is_env_failure(out):
                    # 宿主资源耗尽时编译器被杀：等额度回落后重试一次。
                    time.sleep(20)
                    code, out = run_gate()
                    if code != 0 and is_env_failure(out):
                        print("[ENV-FAILED] %s: 宿主资源耗尽" % m["name"])
                        write(src, original)
                        shutil.rmtree(BACKUP, ignore_errors=True)
                        return 2
            finally:
                write(src, original)
            hit = m["expect"] in out and code != 0
            print("[%s] %s -> expect %s" % ("FAIL-HIT" if hit else "NO-HIT", m["name"], m["expect"]))
            if not hit:
                failures.append(m["name"])
                print("\n".join(out.strip().splitlines()[-25:]))

        code, out = run_gate()
        print("=== restore recheck ===", "all green" if code == 0 else "STILL FAILING")
        if code != 0:
            print("\n".join(out.strip().splitlines()[-40:]))
            failures.append("restore")
    finally:
        shutil.rmtree(BACKUP, ignore_errors=True)

    if failures:
        print("SENTINEL_FAILURES:", failures)
        return 1
    print("SENTINEL_ALL_OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
