# 6-review：tag 触发的发布容忍被取消的平台作业

- doc_id: "STYLE-tag-release-tolerate-cancelled-runner-2026-12-11"
- 来源对象：minimax-provider 0.2.3 发布连续 3 次 `Release` skipped（darwin/arm64 每次 0 秒 cancelled）
- 语义边界：Actions 只暴露 `cancelled`，**不区分 runner 池拿不到机器 / 手动取消 / concurrency 取消**。本轮实测到的形态是 `started_at == completed_at`、`runner_name` 为空、无日志；放行条件无法把范围收窄到仅该形态，这一点在评审中被明确记录，不声称更窄。
- 检查范围：`.github/workflows/build.yml`
- 真实测试：`python -c "import yaml;yaml.safe_load(open('.github/workflows/build.yml'))"` → jobs 五段齐全；行尾统计 CRLF 661 / LF-only 0；实际效果由 Actions run 48730277536 验证（Release success）
- 结论：**STYLE: PASS**

## 检查流水线

`scripts/static_owner_router.py` 依赖的来源映射
`code-style-consistency-rules/references/static-owner-source-map.json` 在仓库根下不存在，
沿用 2026-12-11_1420 那份文档的同一处置：按 6-review 固定检查范围人工核对。

## 逐项证据

| 检查项 | 结论 | 证据 |
|---|---|---|
| 格式与换行 | PASS | 全文保持仓库既有 CRLF（661 CRLF / 0 LF-only）；未做整档格式化，diff 仅 17 增 1 删 |
| YAML 合法性 | PASS | `yaml.safe_load` 解析成功，`jobs` 仍为 test/prepare/build/build-cross/release 五段 |
| 命名 | PASS | 新增 `id: assemble` 与既有 `id: meta`/`id: download_artifacts` 同风格；变量 `MISSING`/`MISSING_NOTE` 与该步骤既有 `MISSING` 一致 |
| 结构复用 | PASS | 复用既有 `$GITHUB_OUTPUT` 机制与 `steps.<id>.outputs` 引用；未引入新 action 或新 job |
| 注释 | PASS | 新增中文注释 1 处（说明缺失平台为何写进 notes）；`if: >-` 折叠标量内未放 `#`（会被当作字符串），注释只落在键外层 |
| 日志 | PASS | 沿用既有 `WARN partial release:` 口径，新增分支文案同前缀，便于 grep |
| 边界 | PASS | 放行条件要求「至少一个平台 success」且「另一个只能是 success/cancelled」；`failure`、`skipped`、双 cancelled 一律不放行 |
| 目录归位 | PASS | 只改 `.github/workflows/build.yml`，未新建文件 |

## 跟随依据

- tag 场景的判定沿用 `GITHUB_REF_TYPE`（同文件 :260 已在用），未引入 `startsWith(github.ref,'refs/tags/')` 的第二套写法到 shell 层。
- `allow_partial` 的 `workflow_dispatch` 语义保持不变，新分支与之并列而非覆盖。

## 发现与处理

- 顺带确认：`Assemble checksums.txt` 步骤此前在缺平台时直接 `exit 1`，与 `release.if` 是两道独立拦截，两处必须同步放宽，否则只改 `if` 仍会失败。
- 未顺手改动 `Sync registry.json version` 步骤（该步骤在 runner 上改 registry 但不提交，属既有形态，不在本轮目标内）。
