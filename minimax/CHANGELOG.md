# Changelog

## 0.2.18 (2026-12-12)

### Fix - oauth 账号缺 base_url 导致整池 503 auth_unavailable

- 现象：生产 `minimax-flash` 全渠道 503 `auth_unavailable: no auth available (providers=minimax, model=minimax-flash;
  last upstream error: missing provider baseURL)`，4 个 oauth 账号同时 `status=error / unavailable=true`，
  各带一条 `scope=model, model_key=minimax/MiniMax-M3.1-Flash, reason=unauthorized, http_status=401` 的 30 分钟模型级冷却。
- 根因：宿主 `hasNativeOpenAICompatExecutorConfig` 以「provider 名下存在带 `Attributes["base_url"]` 的凭据」为条件保留原生
  OpenAI-compat executor；生产 `config.yaml` 的 `openai-compatibility` 有原生条目 `name: minimax`，而本插件 `parseOAuthRecord`
  材料化的属性里没有 `base_url`，于是宿主把插件凭据路由给 compat executor，后者 `resolveCredentials` 取不到 `base_url` 直接返回
  `statusErr{401, "missing provider baseURL"}`。401 被判为终态未授权，逐号失败后整池不可选，对外 503。清理冷却无效，真实请求立即重现。
- 修复：
  1. `parseOAuthRecord` 材料化 oauth 属性时补 `base_url = oauthAgentOrigin(region)`（cn → `https://agent.minimaxi.com`，
     intl → `https://agent.minimax.io`），属性恒非空，宿主不再保留原生 compat executor，插件 executor 稳定持有该 provider 键。
  2. `resolveCredential` 对 `key_type=oauth` 且 `base_url` 为空的记录补同款区域端点，作为凭据层兜底。
  3. `resolveExecution` 在解析出口再兜一次，兼容尚未重新材料化属性的旧宿主/旧凭据。
- 边界：真实推理端点仍由插件按区域自行拼装（账号网关 mavis `/messages`），补入的 `base_url` 只用于让宿主路由判定有值，不参与出站。
- 回归：新增 `TestOAuthRecordCarriesDerivedBaseURL`，经 `(authProvider{cfg: m.cfg}).ParseAuth(...)` 断言 `Attributes["base_url"]`
  为区域网关；撤销 `auth.go` 改动时该用例失败，构成有效反证。
- 运维：已存在的 4 个凭据不会自动获得新属性，热重载后需刷新/重新导入触发 `ParseAuth` 材料化。

## 0.2.17 (2026-12-12)