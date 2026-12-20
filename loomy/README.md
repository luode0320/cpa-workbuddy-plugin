# loomy-provider

Loomy 桌面客户端的 CLIProxyAPI 动态插件：把本机 Loomy 会话接成 `loomy/` 前缀的 OpenAI 兼容 Provider，
带多账号池、动态模型、流式执行、阶梯换号冷却、积分签到任务与统一管理面板。

- 插件 ID：`loomy-provider`
- 模型前缀：`loomy/`
- 首版：`0.1.0`
- 许可证：MIT（协议研究源自 MYSTERY2019/Loomy2api-CPAMC，见 `LICENSE`）

## 能力

- **账号池**：凭据文件 `~/.antigravity_cockpit/loomy_accounts/<prefix><uid>.json`，支持导入导出往返不降级。
- **动态模型**：`/models` 实时拉取并缓存 30 分钟，对外模型 id 统一带 `loomy/` 前缀；空列表不注销已有模型。
- **流式执行**：SSE 首帧即返回，遇到 `[DONE]` 立即关流。
- **换号与冷却**：429 / 401 / 5xx 阶梯冷却（60 秒起步、每档 +60 秒、上限 10 分钟），成功后清零；
  账号乘模型失败只冷却该模型。
- **积分与活动**：积分概览（总积分与每账号积分）、7 天用量折叠、每日签到、新手任务、邀请码绑定；
  遇 `FREE_REWARD_VERIFICATION_REQUIRED` 走受限分支并返回明确提示，绝不假成功。
- **护栏与风控**：`daily_only` / `prefer_daily` / `daily_floor` 积分护栏与偏好排序，风控熔断可解除。
- **自测与探活**：`/selftest` 一键批量自测（并发上限 4、停用账号跳过），`/ping` 单会话探活首帧即返回。
- **面板**：`/v0/resource/plugins/loomy-provider/panel`，九项要点：运行概览、账号管理、每日签到、新手任务、
  邀请码绑定、用量看板、导入导出、积分护栏、风控熔断。

## 管理接口

前缀 `/v0/management/plugins/loomy-provider`：

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/accounts` | 账号列表与凭据存活信息 |
| GET | `/points` | 积分概览 |
| GET | `/usage` | 7 天用量看板 |
| GET | `/activities` | 签到、任务与邀请码状态 |
| POST | `/checkin` | 每日签到 |
| POST | `/tasks/claim` | 领取新手任务 |
| POST | `/invite/bind` | 绑定邀请码 |
| GET | `/export`、`/export/zip` | 导出账号备份 |
| POST | `/import` | 导入账号备份 |
| POST | `/guard/settings` | 读写积分护栏 |
| POST | `/risk/release` | 解除风控熔断 |
| POST | `/selftest` | 一键自测 |
| POST | `/ping` | 单会话探活 |

## 本地验证

Windows 无 CGO 环境下统一走 shim：

```bash
python scripts/cgo-shim-build.py loomy
```

面板内联脚本语法检查：

```bash
python - <<'PYEOF'
import re, io
s = io.open('loomy/panel.html', encoding='utf-8').read()
b = re.findall(r'<script>(.*?)</script>', s, re.S)
io.open('loomy/_pc.js', 'w', encoding='utf-8', newline='\n').write('\n'.join(b))
PYEOF
node --check loomy/_pc.js && rm -f loomy/_pc.js
```
