#!/usr/bin/env python3
"""
DevEco 生产监控：把 2026-12-14 那轮排查固化成一键复现的只读脚本

用途:
  对着生产宿主采集 deveco-provider 的真实运行画像，回答四个问题：
    1. 客户端层面的失败率是多少（不是「上游尝试」口径）
    2. 首字延时 TTFT 与总耗时的关系（是否被缓冲到末尾）
    3. 502 / 连接错误 / 超时各自占多少，以及是否聚成时间窗
    4. 单个客户端请求被放大成多少次上游调用（换号重试放大）

关键口径（踩过的坑，务必保留）:
  - 宿主 docker logs 的时间戳是 CST；tracker 的 time 字段是 UTC，两者差 8 小时。
    跨源比较前必须换算，否则「某个时段零失败」全是换算错误。
  - tracker 的 failed=true 记录的是「一次上游尝试」，
    不是「一个客户端请求」。客户端最终结果看宿主访问日志的 HTTP 状态。
  - tracker 的 failure_status 字段与真实失败类型不符（全 0 / 499 / 400），不可用于分类。
  - 生产凭据在容器内 /root/.cli-proxy-api/deveco-*.json，宿主机同路径不存在。

用法:
  python scripts/deveco_prod_monitor.py --host root@45.207.222.65 --port 18998 \
      --key ~/.ssh/id_ed25519_cpa-server --hours 24

  # 或在生产宿主机上直接跑（已具备 docker 与 python3）：
  python3 scripts/deveco_prod_monitor.py --local --hours 24

输出:
  stdout 输出人读摘要；--json 输出机器可读结果，便于接入周期巡检。
"""
from __future__ import annotations

import argparse
import collections
import datetime
import json
import os
import re
import subprocess
import sys

# 宿主访问日志行：[2026-12-14 16:20:38] [50618f6c] [info ] [gin_logger.go:114] 200 | 5m12s | 127.0.0.1 | POST "/v1/responses"
RID_RE = re.compile(r"\[([0-9a-f]{8})\]")
ACCESS_RE = re.compile(r"\] (\d{3}) \|\s*([0-9a-z.]+(?:m[0-9]+s)?)\s*\|")
TS_RE = re.compile(r"^\[(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)\]")


def run(cmd, timeout=180):
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    return (p.stdout or "") + (p.stderr or "")


def parse_duration(value):
    """把宿主访问日志的耗时字段解析成秒。"""
    value = value.strip()
    try:
        if value.endswith("ms"):
            return float(value[:-2]) / 1000.0
        if "m" in value and value.endswith("s"):
            head, tail = value[:-1].split("m", 1)
            return int(head) * 60.0 + float(tail.rstrip("s"))
        if value.endswith("s"):
            return float(value[:-1])
        return float(value)
    except ValueError:
        return 0.0


def classify(line):
    if "upstream http 502" in line:
        return "502"
    if "use of closed network connection" in line:
        return "closed_conn"
    if "timeout awaiting response headers" in line:
        return "header_timeout"
    if "TLS handshake timeout" in line:
        return "tls_timeout"
    if "empty_stream" in line:
        return "empty_stream"
    return "other"


def analyze(lines):
    """从宿主日志行里还原客户端请求视角的画像。"""
    failures = []
    access = {}
    for line in lines:
        rid_match = RID_RE.search(line)
        if not rid_match:
            continue
        rid = rid_match.group(1)
        if "provider=deveco-provider" in line and "upstream execution failed" in line:
            failures.append((rid, line))
            continue
        # 访问日志行本身不带 provider 字段，只能靠请求 ID 关联，
        # 因此这一段必须遍历全部日志行，不能按 provider 过滤。
        access_match = ACCESS_RE.search(line)
        if access_match:
            access[rid] = (int(access_match.group(1)), parse_duration(access_match.group(2)))

    # 按请求 ID 聚合上游尝试次数
    attempts = collections.Counter(rid for rid, _ in failures)
    rid_status = {}
    for rid, (code, dur) in access.items():
        rid_status[rid] = (code, dur)

    # 客户端层面：出现过上游失败的请求，最终返回什么
    client_fail = 0
    client_ok = 0
    client_unknown = 0
    recovered_latency = []
    amplify = collections.Counter()
    for rid, count in attempts.items():
        amplify[count] += 1
        status = rid_status.get(rid)
        if status is None:
            client_unknown += 1
            continue
        if status[0] >= 400:
            client_fail += 1
        else:
            client_ok += 1
            recovered_latency.append(status[1])

    # 错误类型分布
    kinds = collections.Counter(classify(line) for _, line in failures)

    # 时间聚类：相邻失败间隔 > 180 秒视为不同故障期
    events = []
    for rid, line in failures:
        ts_match = TS_RE.match(line)
        if ts_match:
            events.append((datetime.datetime.strptime(ts_match.group(1), "%Y-%m-%d %H:%M:%S"), rid))
    events.sort()
    clusters = []
    current = []
    for ts, rid in events:
        if current and (ts - current[-1][0]).total_seconds() > 180:
            clusters.append(current)
            current = []
        current.append((ts, rid))
    if current:
        clusters.append(current)
    big_clusters = [c for c in clusters if len(c) >= 3]

    return {
        "upstream_attempts_failed": len(failures),
        "distinct_client_requests_with_failure": len(attempts),
        "client_final_ok": client_ok,
        "client_final_failed": client_fail,
        "client_unknown": client_unknown,
        "error_kinds": dict(kinds),
        "amplification_distribution": {str(k): v for k, v in sorted(amplify.items())},
        "max_amplification": max(attempts.values()) if attempts else 0,
        "failure_clusters_total": len(clusters),
        "failure_clusters_ge3": len(big_clusters),
        "failures_in_big_clusters": sum(len(c) for c in big_clusters),
        "recovered_latency_p50": (sorted(recovered_latency)[len(recovered_latency) // 2]
                                 if recovered_latency else 0.0),
        "recovered_latency_max": max(recovered_latency) if recovered_latency else 0.0,
        "cluster_detail": [
            {
                "start": c[0][0].isoformat(sep=" "),
                "count": len(c),
                "duration_sec": int((c[-1][0] - c[0][0]).total_seconds()),
            }
            for c in sorted(big_clusters, key=lambda x: -len(x))[:10]
        ],
    }


def analyze_tracker(items):
    """从 tracker 面板数据里算 TTFT 与总耗时的关系。"""
    ratios = []
    ttfts = []
    latencies = []
    for item in items:
        if item.get("failed"):
            continue
        try:
            ttft = float(item.get("ttft_ns") or 0)
            latency = float(item.get("latency_ns") or 0)
        except (TypeError, ValueError):
            continue
        if ttft <= 0 or latency <= 0:
            continue
        ratios.append(ttft / latency)
        ttfts.append(ttft / 1e9)
        latencies.append(latency / 1e9)
    if not ratios:
        return {}
    ratios_sorted = sorted(ratios)
    return {
        "samples": len(ratios),
        "ttft_over_latency_min": round(ratios_sorted[0], 4),
        "ttft_over_latency_p50": round(ratios_sorted[len(ratios_sorted) // 2], 4),
        "ttft_over_latency_max": round(ratios_sorted[-1], 4),
        "buffered_ratio_ge_0_97": round(
            sum(1 for r in ratios_sorted if r >= 0.97) / len(ratios_sorted), 4),
        "ttft_p50_sec": round(sorted(ttfts)[len(ttfts) // 2], 2),
        "ttft_max_sec": round(max(ttfts), 2),
        "latency_p50_sec": round(sorted(latencies)[len(latencies) // 2], 2),
        "latency_max_sec": round(max(latencies), 2),
    }


def fetch_tracker(ssh_prefix, curl_cmd):
    out = run(curl_cmd)
    try:
        data = json.loads(out)
    except json.JSONDecodeError:
        return {}
    items = data.get("items") or []
    return analyze_tracker(items)


def main():
    parser = argparse.ArgumentParser(description="DevEco 生产只读监控")
    parser.add_argument("--host", default="", help="SSH 目标 user@host")
    parser.add_argument("--port", type=int, default=0)
    parser.add_argument("--key", default="", help="SSH 私钥路径")
    parser.add_argument("--local", action="store_true", help="直接在生产宿主机上运行")
    parser.add_argument("--hours", type=int, default=24)
    parser.add_argument("--json", action="store_true", help="输出 JSON")
    args = parser.parse_args()

    if args.local:
        log_cmd = ["docker", "logs", "cli-proxy-api", "--since", "%dh" % args.hours]
        # 管理密钥只在生产宿主机上，且只输出长度不输出原值。
        key = ""
        for candidate in ("/tmp/mkey", os.path.expanduser("~/.mkey")):
            if os.path.isfile(candidate):
                with open(candidate, encoding="utf-8") as handle:
                    key = handle.read().strip()
                break
        if not key:
            print("找不到管理密钥（/tmp/mkey），跳过 tracker 面板口径", file=sys.stderr)
            curl_cmd = None
        else:
            curl_cmd = ['curl', '-s', '-H', 'Authorization: Bearer ' + key,
                        'http://127.0.0.1:8317/v0/resource/plugins/workbuddy-token-usage/requests'
                        '?source=deveco-provider&limit=500']
    else:
        if not args.host:
            parser.error("需要 --host 或 --local")
        ssh = ["ssh", "-o", "ConnectTimeout=30", "-o", "BatchMode=yes"]
        if args.key:
            ssh += ["-i", args.key]
        if args.port:
            ssh += ["-p", str(args.port)]
        ssh += [args.host]
        log_cmd = ssh + ["docker logs cli-proxy-api --since %dh 2>&1" % args.hours]
        curl_cmd = ssh + ['K=$(cat /tmp/mkey); curl -s -H "Authorization: Bearer $K" '
                          '"http://127.0.0.1:8317/v0/resource/plugins/workbuddy-token-usage/requests'
                          '?source=deveco-provider&limit=500"']

    lines = run(log_cmd).splitlines()
    result = {
        "generated_at": datetime.datetime.now().isoformat(timespec="seconds"),
        "window_hours": args.hours,
        "host_view": analyze(lines),
    }
    if curl_cmd:
        try:
            tracker = fetch_tracker(None, curl_cmd)
            if tracker:
                result["tracker_view"] = tracker
        except Exception as exc:  # 监控脚本不允许因面板不可读而整体失败
            result["tracker_error"] = str(exc)[:200]

    if args.json:
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return 0

    host = result["host_view"]
    print("=== DevEco 生产监控（近 %d 小时）===" % args.hours)
    print("上游尝试失败次数        : %d" % host["upstream_attempts_failed"])
    print("涉及客户端请求数        : %d" % host["distinct_client_requests_with_failure"])
    print("客户端最终成功/失败/未知 : %d / %d / %d" % (
        host["client_final_ok"], host["client_final_failed"], host["client_unknown"]))
    print("错误类型                : %s" % json.dumps(host["error_kinds"], ensure_ascii=False))
    print("放大倍数分布            : %s" % json.dumps(host["amplification_distribution"], ensure_ascii=False))
    print("最大放大倍数            : %d 次上游调用" % host["max_amplification"])
    print("故障聚类(>=3次)         : %d 个，覆盖 %d 次失败" % (
        host["failure_clusters_ge3"], host["failures_in_big_clusters"]))
    print("换号救回后耗时 p50/max  : %.1fs / %.1fs" % (
        host["recovered_latency_p50"], host["recovered_latency_max"]))
    if "tracker_view" in result:
        t = result["tracker_view"]
        print()
        print("=== 首字延时（tracker 口径）===")
        print("样本数                  : %d" % t["samples"])
        print("ttft/latency 比值 p50   : %.4f" % t["ttft_over_latency_p50"])
        print("ttft/latency >=0.97 占比 : %.1f%%  (接近 1 即首帧被缓冲到末尾)" % (
            t["buffered_ratio_ge_0_97"] * 100))
        print("ttft p50/max            : %.1fs / %.1fs" % (t["ttft_p50_sec"], t["ttft_max_sec"]))
    return 0


if __name__ == "__main__":
    sys.exit(main())
