# minimax provider 名解耦与 base_url 属性清理 测试记录

- 时间：2026-12-12 19:20
- 测试对象：minimax-provider 插件（未发布版本）
- 入口：`python scripts/cgo-shim-build.py minimax`
- 结论：build / vet / test 全绿

## 改动前基线

改动前首轮执行结果为 3 个失败，均因旧测试断言的是已被源码研究推翻的旧结论：

```
--- FAIL: TestExecutorIdentifierAndCountTokens
    identifier envelope = {"ok":true,"result":{"identifier":"minimax-oauth"}}
--- FAIL: TestOAuthRecordCarriesDerivedBaseURL
    oauth credential base_url = "", want the account gateway origin
--- FAIL: TestRefreshAuthBackfillsDerivedBaseURL
    legacy oauth credential base_url = "", want the account gateway origin
```

这三条正是本轮要改变的行为，失败符合预期；已按新语义改写。

## 最终执行结果

```
[cgo-shim] running: go build ./... ...
[cgo-shim] OK: go build ./...
[cgo-shim] running: go vet ./... ...
[cgo-shim] OK: go vet ./...
[cgo-shim] running: go test ./... ...
?   github.com/luode0320/cpa-workbuddy-plugin/minimax            [no test files]
ok  github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/catalog        0.031s
ok  github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/config         0.021s
ok  github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/errclass       0.014s
?   github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/modelmeta      [no test files]
ok  github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/plugin        14.765s
ok  github.com/luode0320/cpa-workbuddy-plugin/minimax/internal/protocol      0.019s
[cgo-shim] OK: go test ./...
[cgo-shim] all green (minimax)
```

## 用例覆盖

| 用例 | 断言内容 | 结果 |
| --- | --- | --- |
| `TestOAuthRecordOmitsBaseURL` | OAuth 记录材料化属性里**没有** base_url；region/key_type 仍正确 | PASS |
| `TestRefreshAuthStripsLegacyOAuthBaseURL` | 续期摘掉遗留 base_url；API Key 的 base_url 原样保留；非本插件 provider 属性不动 | PASS |
| `TestAuthParseAcceptsLegacyProviderRecord` | 旧 `type:"minimax"` / 旧 `provider:"minimax"` / 新旧混用 三种存量形态均 Handled=true 且材料化为新 ProviderID；无关 provider 与无关记录 Handled=false | PASS |
| `TestExecutorIdentifierAndCountTokens` | executor identifier 等于 ProviderID | PASS |
| `TestRefreshAuthRewritesLegacyProvider` | 续期把旧 provider 名回写为当前 ProviderID；非本插件 provider 不被改写 | PASS |
| `TestPublicID` | 对外模型名仍为 `minimax/MiniMax-M3` | PASS |

## 未验证项（诚实声明）

- **生产行为未验证**：本轮未发布、未热重载、未重启容器。宿主是否如源码推断那样在属性去掉 base_url 后改注册插件 executor，只能在上线后由真实请求证实。
- **存量凭据重新材料化路径未验证**：`RefreshAuth` 摘除 base_url 依赖宿主在续期时重新材料化属性，生产 4 个账号的实际属性变化未观测。
- **宿主版本对应关系**：源码判读基于本地 `v8.0.32` 与 `v8.1.17`，生产 commit 为 `a372e61`；已逐段比对 `service_executors.go` 语义一致。`hasNativeOpenAICompatExecutorConfig` 在 v8.0.32 与 v8.1.17 中都含 `compat_name` 分支，两个版本该项一致（本插件不写 `compat_name`，故不被该分支命中）。
