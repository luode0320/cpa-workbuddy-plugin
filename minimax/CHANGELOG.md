# Changelog

## 0.2.19 (2026-12-12)

### Fix - 存量 OAuth 凭据续期时补齐 base_url（0.2.18 未能覆盖已安装凭据）

- 现象：0.2.18 热重载生效（`hot reloaded active_version=0.2.18`、落盘 `.so` sha256 与 release 一致）后，
  生产 4 个 oauth 账号的宿主凭据属性仍为空，真实请求继续 401 `missing provider baseURL`，整池依旧不可用。
- 根因：`base_url` 只写进了 `ParseAuth` 的返回值，而存量凭据是 0.2.17 及更早版本材料化的，宿主已持久化的属性里没有该键；
  插件的 `RefreshAuth` 此前把 `req.Attributes` 原样透传，续期不会重新材料化属性，旧凭据永远补不上。
- 修复：`RefreshAuth` 在 `base_url` 缺失时按 `region` 补 `oauthAgentOrigin(region)`（cn → `https://agent.minimaxi.com`，
  intl → `https://agent.minimax.io`），只补缺失键，已存在的 `base_url` 与其他属性一律不改写。
- 回归：新增 `TestRefreshAuthBackfillsDerivedBaseURL`，断言缺 `base_url` 的存量属性续期后带上账号网关、既有属性保留、
  已带 `base_url` 的 API Key 凭据不被改写；撤销该修复时用例失败（`base_url = ""`），构成有效反证。
- 运维：热重载后触发一次账号续期/刷新即可让存量凭据重新材料化。

## 0.2.18 (2026-12-12)
