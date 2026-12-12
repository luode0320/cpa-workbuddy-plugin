#!/usr/bin/env python3
"""
DevEco Code（华为 DevEco Studio AI 编程助手）登录闭环探针

用途：在正式实现 deveco-provider 之前，用真实华为账号验证三段链路是否成立。
  1. 浏览器授权登录：拿 tempToken → 换 jwtToken → 换 accessToken
  2. 动态模型清单：GET /codeGenie/modelConfig
  3. 真实推理：POST /sse/codeGenie/maas/v2/chat/completions（流式 + 非流式各一次）

用法:
  python scripts/deveco_login_probe.py login     # 打印授权链接，浏览器完成登录后自动落盘凭据
  python scripts/deveco_login_probe.py probe     # 复用已存凭据，模型清单 + 双模式最小推理
  python scripts/deveco_login_probe.py all       # login → probe 一条龙

产物（均不入库）:
  .deveco-probe/credentials.json  jwtToken / accessToken / userInfo
  .deveco-probe/probe.log         全流程日志

安全约束:
  - 日志与终端只输出 token 指纹（sha256 前 12 位）与长度，绝不回显原值
  - 凭据目录在 .gitignore 内，用完可自行删除

协议来源:
  - 官方二进制 @deveco/deveco-code-windows-x64（deveco.exe 内硬编码端点常量）
  - 参考实现 @wanghui-code/deveco-oauth（MIT）
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import secrets
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer

BASE_URL = "https://cn.devecostudio.huawei.com"
APP_ID = "1008"
CALLBACK_PATH = "/callback"
CALLBACK_PORTS = [10101, 34567, 34568, 34569, 34570]
SUCCESS_REDIRECT = "console/DevEcoCode/loginSuccess"
FAILED_REDIRECT = "console/DevEcoCode/loginFailed"

MODEL_CONFIG_URL = f"{BASE_URL}/codeGenie/modelConfig"
MAAS_URL = f"{BASE_URL}/sse/codeGenie/maas/v2"
TEMP_TOKEN_URL = f"{BASE_URL}/authrouter/auth/api/temptoken/check"
JWT_TOKEN_URL = f"{BASE_URL}/authrouter/auth/api/jwToken/check"

PROBE_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), ".deveco-probe")
CRED_FILE = os.path.join(PROBE_DIR, "credentials.json")
LOG_FILE = os.path.join(PROBE_DIR, "probe.log")

CHROME_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)


def _log(msg: str) -> None:
    """[参数] msg 日志行；[返回] 无；最近修改时间：2026-12-13；改动原因：新增 DevEco 登录闭环探针。"""
    line = f"[{time.strftime('%H:%M:%S')}] {msg}"
    print(line, flush=True)
    try:
        os.makedirs(PROBE_DIR, exist_ok=True)
        with open(LOG_FILE, "a", encoding="utf-8") as fh:
            fh.write(line + "\n")
    except OSError:
        pass


def fingerprint(value: str) -> str:
    """[参数] value 敏感串；[返回] sha256 前 12 位指纹；仅用于日志，不回显原值。"""
    if not value:
        return "<empty>"
    return hashlib.sha256(value.encode("utf-8")).hexdigest()[:12]


def http_json(url: str, *, headers: dict | None = None, payload: dict | None = None,
              timeout: int = 25, method: str | None = None) -> tuple[int, str]:
    """[参数] url/headers/payload/timeout/method；[返回] (状态码, 响应体文本)。"""
    data = None
    if payload is not None:
        data = json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(url, data=data, method=method or ("POST" if payload is not None else "GET"))
    for key, val in (headers or {}).items():
        req.add_header(key, val)
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=ssl.create_default_context()) as resp:
            return resp.status, resp.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read().decode("utf-8", "replace")
    except Exception as exc:  # 网络异常统一转为 (0, 文本)
        return 0, f"{type(exc).__name__}: {exc}"


class CallbackHandler(BaseHTTPRequestHandler):
    """接收华为门户回调，提取 tempToken / siteId 并校验 code 一致性。"""

    client_secret = ""
    result: dict | None = None

    def log_message(self, fmt, *args):  # 静默默认 stderr 日志
        return

    def do_GET(self):
        parsed = urllib.parse.urlparse(self.path)
        self._handle(urllib.parse.parse_qs(parsed.query))

    def do_POST(self):
        # 华为门户实际用 POST 表单回传 code/tempToken/siteId；缺 do_POST 会回 501 并丢掉 tempToken。
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace") if length else ""
        params = urllib.parse.parse_qs(raw) if raw.strip() else {}
        if not params:
            params = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query)
        self._handle(params)

    def _handle(self, params: dict) -> None:
        code = (params.get("code") or [""])[0]
        temp_token = (params.get("tempToken") or [""])[0]
        site_id = (params.get("siteId") or [""])[0]
        quit_flag = (params.get("quit") or [""])[0]

        if code != self.client_secret:
            self.send_response(404)
            self.end_headers()
            self.wfile.write(b"Not Found")
            return

        if quit_flag in ("true", "access_denied"):
            self._finish({"error": "cancelled", "quit": quit_flag})
            return
        if not temp_token or not site_id:
            self._finish({"error": "missing_tempToken"})
            return
        if site_id != "1":
            self._finish({"error": "unsupported_region", "siteId": site_id})
            return

        self._finish({"tempToken": temp_token, "siteId": site_id})

    def _finish(self, payload: dict) -> None:
        # 结果必须写在基类上：start_callback_server 会派生出 BoundHandler 子类，
        # 写子类会让 do_login 轮询基类 result 时永远读到 None 而超时。
        CallbackHandler.result = payload
        target = FAILED_REDIRECT if payload.get("error") else SUCCESS_REDIRECT
        self.send_response(302)
        self.send_header("Location", f"{BASE_URL}/{target}")
        self.end_headers()
        self.wfile.write(b"OK")


def start_callback_server(client_secret: str) -> tuple[HTTPServer, int]:
    """[参数] client_secret；[返回] (服务器实例, 实际监听端口)。逐个尝试候选端口。"""
    for port in CALLBACK_PORTS:
        try:
            handler = type("BoundHandler", (CallbackHandler,), {"client_secret": client_secret})
            srv = HTTPServer(("127.0.0.1", port), handler)
            return srv, port
        except OSError:
            continue
    raise RuntimeError(f"所有候选回调端口都被占用: {CALLBACK_PORTS}")


def exchange_tokens(temp_token: str, site_id: str) -> tuple[str, dict]:
    """[参数] temp_token/site_id；[返回] (jwtToken, 解析出的用户信息)。

    1. 用 tempToken 换 jwtToken（响应体即 JWT 文本）
    2. 用 jwtToken 换 accessToken 与 userInfo
    """
    # 1. tempToken → jwtToken
    # tempToken 可能被服务端拼上 "&xxx" 后缀，按参考实现只取第一段。
    actual_temp_token = temp_token.split("&")[0]
    params = urllib.parse.urlencode({
        "tempToken": actual_temp_token, "site": "CN", "version": "1.0.0", "appid": APP_ID,
    })
    status, body = http_json(f"{TEMP_TOKEN_URL}?{params}", headers={"User-Agent": CHROME_UA,
                                                                  "accept-language": "zh-CN"})
    jwt_token = body.strip()
    if status != 200 or jwt_token.count(".") != 2:
        raise RuntimeError(f"temptoken/check 失败 status={status} body={body[:300]}")

    # 2. jwtToken → accessToken + userInfo
    # 首次取 userInfo 必须用 refresh:false；refresh:true 是"续期"语义，语义不同。
    status, body = http_json(JWT_TOKEN_URL, headers={"refresh": "false", "jwtToken": jwt_token,
                                                      "User-Agent": CHROME_UA, "accept-language": "zh-CN"})
    if status != 200:
        raise RuntimeError(f"jwToken/check 失败 status={status} body={body[:300]}")
    payload = json.loads(body)
    user_info = payload.get("userInfo") or {}
    access_token = user_info.get("accessToken") or ""
    if not access_token:
        raise RuntimeError(f"jwToken/check 未返回 accessToken，body={body[:300]}")
    return jwt_token, {"accessToken": access_token, "userInfo": user_info}


def do_login() -> None:
    """[参数] 无；[返回] 无。打印授权链接并等待浏览器回调，登录成功后落盘凭据。"""
    client_secret = secrets.token_hex(16)
    srv, port = start_callback_server(client_secret)
    import threading

    thread = threading.Thread(target=srv.serve_forever, daemon=True)
    thread.start()
    _log(f"回调服务器已监听 http://127.0.0.1:{port}{CALLBACK_PATH}")

    login_url = (f"{BASE_URL}/console/DevEcoIDE/apply?port={port}"
                 f"&appid={APP_ID}&code={client_secret}")
    _log("请在浏览器打开下面的授权链接，完成华为账号登录：")
    print("\n" + login_url + "\n", flush=True)
    _log("等待回调中（超时 10 分钟）……")

    deadline = time.time() + 600
    result = None
    while time.time() < deadline:
        result = CallbackHandler.result
        if result is not None:
            break
        time.sleep(0.5)
    srv.shutdown()

    if result is None:
        raise RuntimeError("等待回调超时")
    if result.get("error"):
        raise RuntimeError(f"登录未完成: {result}")

    _log(f"收到回调 tempToken 指纹={fingerprint(result['tempToken'])} siteId={result['siteId']}")
    jwt_token, info = exchange_tokens(result["tempToken"], result["siteId"])
    access_token = info["accessToken"]
    user_info = info["userInfo"]
    _log(f"换取成功 jwt 指纹={fingerprint(jwt_token)} access 指纹={fingerprint(access_token)}")
    _log(f"账号信息 name={user_info.get('name')} nickname={user_info.get('nickName')} "
         f"realName={user_info.get('realName')} countryCode={user_info.get('countryCode')}")

    os.makedirs(PROBE_DIR, exist_ok=True)
    with open(CRED_FILE, "w", encoding="utf-8") as fh:
        json.dump({"jwtToken": jwt_token, "accessToken": access_token, "userInfo": user_info},
                  fh, ensure_ascii=False, indent=2)
    _log(f"凭据已落盘 {CRED_FILE}（不入库，用完请删）")


def load_creds() -> dict:
    """[参数] 无；[返回] 凭据字典。"""
    if not os.path.exists(CRED_FILE):
        raise RuntimeError(f"未找到凭据文件 {CRED_FILE}，请先执行 login")
    with open(CRED_FILE, encoding="utf-8") as fh:
        return json.load(fh)


def fetch_models(access_token: str) -> dict:
    """[参数] access_token；[返回] 模型清单字典。"""
    url = f"{MODEL_CONFIG_URL}?localVersion=0&pluginVersion=CLI.0.2.6"
    status, body = http_json(url, headers={"Authorization": f"Bearer {access_token}",
                                           "Content-Type": "application/json"})
    _log(f"modelConfig status={status} len={len(body)}")
    if status != 200:
        raise RuntimeError(f"modelConfig 失败 status={status} body={body[:300]}")
    return json.loads(body)


def summarize_models(raw: dict) -> list[dict]:
    """[参数] raw modelConfig 原始响应；[返回] 精简后的模型条目列表。

    实测字段名：context_window / output / input_modalities / thinking_mode；
    无 model_name 字段（名称即 model_id）。
    """
    rows: list[dict] = []
    for group in (raw.get("body") or {}).get("inner_models") or []:
        for cfg in group.get("model_configs") or []:
            model_id = cfg.get("model_id")
            if not model_id:
                continue
            rows.append({
                "model_id": model_id,
                "context": cfg.get("context_window"),
                "max_output": cfg.get("output"),
                "input_modalities": cfg.get("input_modalities"),
                "thinking_mode": cfg.get("thinking_mode"),
                "tool_call_mode": cfg.get("tool_call_mode"),
            })
        tdm = group.get("task_default_model_map")
        if isinstance(tdm, dict):
            # blacklist 是模型 ID 字符串，不是数组；此处只记录键名，不回显账号相关标识。
            _log(f"task_default_model_map 键={sorted(tdm.keys())}")
    return rows


def chat(access_token: str, model: str, *, stream: bool) -> tuple[int, str]:
    """[参数] access_token/model/stream；[返回] (状态码, 响应体文本)。"""
    path = "chat/completions" if stream else "no-stream/chat/completions"
    url = f"{MAAS_URL}/{path}"
    headers = {
        "Authorization": f"Bearer {access_token}",
        "Content-Type": "application/json",
        "lang": "en",
        "Chat-Id": secrets.token_hex(16),
        "Session-Id": secrets.token_hex(16),
        "x-deveco-session": secrets.token_hex(16),
        "x-deveco-task": secrets.token_hex(16),
        "x-deveco-client": "cli",
        "User-Agent": CHROME_UA,
        "X-DevEco-Improvement-Enabled": "true",
    }
    payload = {"model": model, "messages": [{"role": "user", "content": "回复两个字：你好"}], "max_tokens": 64}
    if stream:
        payload["stream"] = True
    status, body = http_json(url, headers=headers, payload=payload, timeout=90)
    return status, body


def do_probe() -> None:
    """[参数] 无；[返回] 无。拉模型清单并各打一次流式/非流式推理。"""
    creds = load_creds()
    access_token = creds["accessToken"]
    _log(f"使用凭据 access 指纹={fingerprint(access_token)}")

    raw = fetch_models(access_token)
    rows = summarize_models(raw)
    _log(f"模型清单共 {len(rows)} 个")
    for row in rows:
        _log(f"  - {row['model_id']} | ctx={row['context']} out={row['max_output']} "
             f"| modalities={row['input_modalities']} | thinking={row['thinking_mode']} "
             f"| tool={row['tool_call_mode']}")

    if not rows:
        _log("未取到模型清单，跳过推理验证")
        return

    target = rows[0]["model_id"]
    for stream in (False, True):
        label = "流式" if stream else "非流式"
        status, body = chat(access_token, target, stream=stream)
        _log(f"[{label}] model={target} status={status} len={len(body)}")
        if stream:
            # 流式：逐个 data: 块还原完整增量内容与结束标志，确认不是只拿到首块。
            chunks: list[str] = []
            finish = ""
            for line in body.splitlines():
                if not line.startswith("data:"):
                    continue
                payload = line[5:].strip()
                if payload == "[DONE]":
                    finish = "DONE"
                    continue
                try:
                    obj = json.loads(payload)
                except json.JSONDecodeError:
                    continue
                for choice in obj.get("choices") or []:
                    delta = choice.get("delta") or {}
                    if delta.get("content"):
                        chunks.append(delta["content"])
                    if choice.get("finish_reason"):
                        finish = choice["finish_reason"]
            _log(f"[{label}] 块数={body.count('data:')} 增量内容={''.join(chunks)!r} 结束={finish}")
        else:
            _log(f"[{label}] 响应片段: {body[:600]}")


def main() -> int:
    parser = argparse.ArgumentParser(description="DevEco Code 登录闭环探针")
    parser.add_argument("action", choices=["login", "probe", "all"], help="要执行的动作")
    args = parser.parse_args()
    try:
        if args.action in ("login", "all"):
            do_login()
        if args.action in ("probe", "all"):
            do_probe()
        return 0
    except Exception as exc:
        _log(f"失败: {type(exc).__name__}: {exc}")
        return 1


if __name__ == "__main__":
    sys.exit(main())
