# minimax 插件 provider 名与原生 openai-compatibility 撞车解耦需求

- 时间：2026-12-12 19:00
- 来源对象：minimax-provider 插件（免费 OAuth 账号通道）
- 触发：生产 401「missing provider baseURL」消除后通道仍 404，根因定位到 provider 名撞车

## 背景

插件服务的 provider 名历史上是 `minimax`。生产 `config.yaml` 的 `openai-compatibility` 下存在一条同名条目（`name: "minimax"`，挂 `sk-cp-…` 付费 Key）。宿主 `sdk/cliproxy/service_executors.go` 的 `hasNativeOpenAICompatExecutorConfig` 有两条判定，命中任一就为该 provider 保留原生 openai-compatibility executor 并跳过插件 executor 注册：

1. 凭据属主 `Attributes["base_url"]` 非空，**立即返回 true**（先于任何 config 遍历）；
2. 由 `providerKey` / `Attributes["provider_key"]` / `a.Provider` 推导出的候选名，与 `cfg.OpenAICompatibility[i].Name` 相等。

0.2.18 / 0.2.19 为消除 401 主动把账号网关写进属性层 `base_url`，恰好命中第 1 条，反而把插件凭据持续钉在原生 executor 上；原生 executor 的出站路径写死为 `baseURL + "/chat/completions"`（`internal/runtime/executor/openai_compat_executor.go`），落点 404。

## 需求

1. **插件不再与 `minimax` 这个 provider 名撞车**：ProviderID 改用独立名。**不实现付费 Key 能力** —— 付费 Key 继续由 CPA 原生 `openai-compatibility` 承担，插件只服务免费 OAuth 账号。
2. **属性层不再写 `base_url`**：让第 1 条判定恒为 false。上游端点仍由插件按 region 自行推导（账号网关 origin + `/mavis/api/v1/llm/v1/messages`），功能不受影响。
3. **存量凭据不得失效**：旧凭据文件里 `type`/`provider` 是 `minimax`，改 ID 后 `ParseAuth` 必须继续接管，否则生产 4 个在用账号会同时掉线。
4. **对外模型名不变**：客户端可见的模型 ID 仍由 `config.DefaultModelPrefix = "minimax"` 决定，保持 `minimax/MiniMax-M3` 等形态。
5. **不修改生产 config.yaml**：原生付费 Key 条目一个字都不动。

## 非范围

- 不实现付费 Key 的插件侧支持。
- 不删除、不改名、不停用 config.yaml 里的原生 `minimax` 条目。
- 不修改宿主 CLIProxyAPI 源码（属上游实现）。
- 不重启 `cli-proxy-api` 容器：重启不在默认授权范围，需当轮明确确认。验证优先走热重载。

## 交付要求

用户已批准「按修正方案做并发布新版本」，故本轮包含版本号递增、CHANGELOG、tag、CI 构建、
registry 更新与生产热重载；生产验证以 `/v1/models` 与真实 `POST /v1/chat/completions` 为准。

## 验收标准

- `python scripts/cgo-shim-build.py minimax` 的 build / vet / test 全绿。
- 属性层实参不含 `base_url`（OAuth 记录），有测试断言。
- 旧 `type:"minimax"` 记录返回 `Handled: true` 且材料化 provider 为 `ProviderID`，有测试断言。
- API Key 记录的 `base_url` 与非本插件 provider 的属性均原样透传，有测试断言。
- 对外模型名 `minimax/MiniMax-M3` 契约测试通过。
