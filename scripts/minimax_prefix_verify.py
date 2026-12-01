#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""minimax-m3.1-flash 前缀缓存受控验证。

实验设计（三轮对照，组内固定会话，组间独立）：
  A 组 baseline    ：每轮在原前缀后追加一段“新内容”（模拟真实对话增长），
                     前缀前缀整体不变 ⇒ 应出现高 cache_ratio。
  B 组 前缀稳定     ：每轮请求体**完全相同**（同一 prompt、同一 seed），
                     仅换 SSE 流读取 ⇒ 测“完美稳定前缀”的上限。
  C 组 前缀移动     ：每轮在头部之后**插入**一段内容（前缀错位），
                     模拟滑动窗口移动裁剪点 ⇒ 应重现 cache_ratio 崩塌。

每组 8 轮，记录 ttft / cached / input / cache_ratio。
判据：A 组 cache_ratio 应 >=0.9 且 ttft < 8s；C 组应重现 ratio<0.3 且 ttft>10s。
若 A 组就无法达到高命中，说明问题不在“前缀移动”，而在更上游。

用法：python minimax_prefix_verify.py [--rounds 8] [--model minimax-m3.1-flash]
"""
import argparse
import json
import sys
import time
import urllib.request

BASE = "http://127.0.0.1:8317"
KEY = "Ld@588588"
MODEL = "minimax-m3.1-flash"

# 构造 ~130K token 的稳定前缀（minimax 生产 p50 在该量级）。
# 用可复现的填充文本，避免随机性导致前缀不可比。
FILLER_SEED = (
    "这是一段用于构造长上下文的可复现填充文本，内容本身没有语义价值，"
    "只用于把请求输入推到指定规模。编号 {i}：缓存验证填充段落。"
)


def build_filler(target_chars: int) -> str:
    """生成确定性的填充正文，长度约等于 target_chars 个字符。"""
    unit = FILLER_SEED.format(i=0)
    unit_len = len(unit)
    n = max(1, target_chars // unit_len)
    parts = [FILLER_SEED.format(i=i) for i in range(n)]
    return "".join(parts)


def make_history(prefix_body: str, turns: int, inserted: str | None,
                 mode: str) -> list:
    """构造 messages。

    mode="append"：前缀固定，每轮在尾部追加新的 user/assistant；
    mode="same"  ：每轮完全相同的 body（无历史增长）；
    mode="shift" ：每轮在**头部之后**插入一段，旧前缀整体后移（缓存错位）。
    """
    if mode == "same":
        return [
            {"role": "system", "content": "You are a helpful assistant."},
            {"role": "user", "content": prefix_body + "\n\n请只回复 OK。"},
        ]

    msgs = [{"role": "system", "content": "You are a helpful assistant."}]
    if mode == "shift" and inserted:
        # 头部之后插入新段落 ⇒ 第一个 user 之后的所有 token 位置整体后移
        msgs.append({"role": "user", "content": inserted})
        msgs.append({"role": "assistant", "content": "已记录。"})
    msgs.append({"role": "user", "content": prefix_body})
    msgs.append({"role": "assistant", "content": "已阅读全部材料。"})
    for t in range(turns):
        msgs.append({"role": "user", "content": f"第 {t + 1} 轮：追加的新内容 token-{t + 1}。只回复 OK。"})
        if t < turns - 1:
            msgs.append({"role": "assistant", "content": "OK"})
    return msgs


def call(messages: list, session_key: str, timeout: int = 180) -> dict:
    """发一次请求，返回 ttft/usage。"""
    body = {
        "model": MODEL,
        "messages": messages,
        "stream": True,
        "max_tokens": 32,
        "temperature": 0,
    }
    req = urllib.request.Request(
        BASE + "/v1/chat/completions",
        data=json.dumps(body).encode("utf-8"),
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + KEY,
            # 固定会话键：让插件把它当同一对话（路由粘性 + MaaS session 一致）
            "x-mm-client-trace-id": session_key,
        },
    )
    t0 = time.time()
    ttft = None
    usage = {}
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            for raw in resp:
                line = raw.decode("utf-8", "replace").strip()
                if not line.startswith("data:"):
                    continue
                payload = line[5:].strip()
                if payload == "[DONE]":
                    break
                if ttft is None:
                    ttft = (time.time() - t0) * 1000.0
                try:
                    obj = json.loads(payload)
                except Exception:
                    continue
                if obj.get("usage"):
                    usage = obj["usage"]
    except Exception as exc:  # 网络/上游错误都记下来，不中断整组
        return {"ttft": ttft if ttft else -1, "usage": usage, "error": str(exc)[:120]}
    return {"ttft": ttft if ttft else (time.time() - t0) * 1000.0, "usage": usage}


def usage_fields(usage: dict) -> tuple:
    """从 usage 取 input / cached，兼容三种形态。"""
    inp = usage.get("prompt_tokens") or usage.get("input_tokens") or 0
    cached = usage.get("cached_tokens") or 0
    ptd = usage.get("prompt_tokens_details") or {}
    if ptd.get("cached_tokens"):
        cached = ptd["cached_tokens"]
    if usage.get("cache_read_input_tokens"):
        cached = max(cached, usage["cache_read_input_tokens"])
    return int(inp), int(cached)


def run_group(name: str, mode: str, rounds: int, prefix_chars: int) -> list:
    """跑一组，返回每轮记录。"""
    prefix = build_filler(prefix_chars)
    sess = f"verify-{name}-{int(time.time())}"
    out = []
    print(f"\n=== {name} (mode={mode}) session={sess} ===", flush=True)
    for t in range(rounds):
        inserted = build_filler(2000) + f"\n[shift-{t}]" if mode == "shift" else None
        msgs = make_history(prefix, t, inserted, mode)
        res = call(msgs, sess)
        inp, cached = usage_fields(res.get("usage") or {})
        ratio = cached / inp if inp else 0.0
        rec = {
            "group": name, "round": t + 1, "mode": mode,
            "ttft_ms": round(res["ttft"], 1) if res.get("ttft") else None,
            "input": inp, "cached": cached, "cache_ratio": round(ratio, 4),
            "error": res.get("error", ""),
        }
        out.append(rec)
        print("  r%-2d ttft=%-8s input=%-7d cached=%-7d ratio=%.3f %s" % (
            t + 1,
            "%.0fms" % rec["ttft_ms"] if rec["ttft_ms"] else "-",
            inp, cached, ratio, rec["error"] or ""), flush=True)
    return out


def summarize(records: list) -> None:
    """打印各组汇总。"""
    print("\n" + "=" * 66)
    print("%-14s %6s %10s %10s %10s" % ("组", "n", "ttft_p50", "ratio_p50", ">10s"))
    for name in dict.fromkeys(r["group"] for r in records):
        g = [r for r in records if r["group"] == name and r["ttft_ms"]]
        if not g:
            print("%-14s %6d  (无有效样本)" % (name, 0))
            continue
        tt = sorted(r["ttft_ms"] for r in g)
        rt = sorted(r["cache_ratio"] for r in g)
        print("%-14s %6d %10.0f %10.3f %9.0f%%" % (
            name, len(g), tt[len(tt) // 2], rt[len(rt) // 2],
            sum(1 for v in tt if v > 10000) / len(tt) * 100))


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--rounds", type=int, default=8)
    ap.add_argument("--prefix-chars", type=int, default=300000,
                    help="前缀字符数（~130K token 约 300K 字符）")
    ap.add_argument("--groups", default="stable,append,shift")
    ap.add_argument("--out", default="verify_result.json")
    args = ap.parse_args()

    print("模型 %s  轮数 %d  前缀 %d 字符" % (MODEL, args.rounds, args.prefix_chars))
    all_recs = []
    for gname in args.groups.split(","):
        mode = {"stable": "same", "append": "append", "shift": "shift"}[gname]
        all_recs.extend(run_group(gname, mode, args.rounds, args.prefix_chars))

    summarize(all_recs)
    with open(args.out, "w", encoding="utf-8") as f:
        json.dump(all_recs, f, ensure_ascii=False, indent=2)
    print("\n结果已写入 %s" % args.out)
    return 0


if __name__ == "__main__":
    sys.exit(main())