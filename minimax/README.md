# minimax-provider

MiniMax 的 CLIProxyAPI（CPA）原生 Go 插件：把 **M Plan 订阅密钥**与**按量付费 API 密钥**放进同一个账号池，统一对外提供模型，
并提供与仓库内其它插件同风格的账号管理面板。

- 上游来源：[dillonzq/cpa-minimax](https://github.com/dillonzq/cpa-minimax)（MIT）。本仓库只做插件 ID、模块路径与元数据归位，并新增账号面板。
- 插件 ID：`minimax-provider`；provider 与默认模型前缀：`minimax`（例如 `minimax/MiniMax-M3`）。
- 宿主要求：CLIProxyAPI v8.0.0+；源码构建需要 Go 1.26.10+、CGO 与目标平台 C 编译器。

## 能力

- Chat Completions / Messages / Responses / Google GenerateContent 四类协议双向转换，含流式。
- 国际区与国内区密钥同池，支持全局与单密钥级别的 base-url 覆盖。
- 订阅优先调度：按 CPA priority 排队，错误驱动冷却，并提供原生配额上报。
- 内置 `MiniMax-M3.1-Flash` / `MiniMax-M3`，可选模型发现、思考档位控制、Claude/Google/Responses 请求的 token 计数。
- 账号面板：区域与套餐、滚动/每周额度窗口、单账号探活、额度刷新、优先级调整、删除插件自建账号。

## 配置

```yaml
plugins:
  enabled: true
  configs:
    minimax-provider:
      enabled: true
      region: global          # global（api.minimax.io）或 cn（api.minimax.cn）
      api-keys:
        - value: "${MINIMAX_API_KEY}"
          type: subscription  # subscription（M Plan）或 api（按量）；缺省按 sk-cp- 前缀猜测
```

完整字段（混合区域、按密钥 base-url、模型声明、协议切换、配额端点等）见 [docs/configuration.md](docs/configuration.md)。

## 面板

插件注册了 `/panel` 浏览器资源，宿主侧边栏出现 **MiniMax** 菜单。面板通过下列管理路由工作，
全部位于 `/v0/management/plugins/minimax-provider`：

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/accounts` | 账号列表（区域、套餐、优先级、额度快照、探活结果） |
| POST | `/refresh` | 刷新额度，body 可选 `auth_index` 只刷单个 |
| POST | `/test` | 单账号最小推理探活，body: `{auth_index}` |
| POST | `/delete` | 删除插件自建账号，body: `{auth_index}` |
| POST | `/priority` | 调整调度优先级，body: `{auth_index, priority}` |

## 构建与测试

```bash
make test    # go vet ./... && go test ./...
make         # 生成 build/minimax-provider-v<version>-debug.<so|dylib|dll>
```

CI（`.github/workflows/build.yml`）会交叉构建六个平台产物并按 `<id>_<version>_<goos>_<goarch>.zip` 打包发布到 GitHub Release。
