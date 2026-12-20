## 0.1.2 (2026-12-21)

### 修复

- **生产 `/v0/resource/plugins/loomy-provider/login` 404（登录入口打不开）**：宿主的 resource 路由只放行 `managementRegistration().Resources` 里显式登记过的路径，`/panel` 之外一律在宿主层直接 404（同机 `doubao-provider` 的 `/login`、`/login/callback` 因已登记而 200，未登记的 `/callback` 同样 404）。loomy 的 `Resources` 此前只登记了 `/panel`，导致宿主登录弹窗打开的桥接页 URL 拿不到页面。
  - `loomy/management.go` 的 `Resources` 补登记 `/login` 与 `/login/submit`；
  - `test/loomy/loomy_test.go` 增加资源登记断言（`/panel` + `/login` + `/login/submit` 必须在 `Resources` 里），防回归。

### 涉及文件

- 修改：`loomy/management.go`、`loomy/VERSION`、`loomy/config.go`、`test/loomy/loomy_test.go`
- 新增：无

### 验证

- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿
- `code_rules_gate.py --root . --diff-only`：HEADER / HARDCODE / TEST-COMPANION 全 PASS

## 0.1.1 (2026-12-20)

### 修复

- **管理中心插件图标缺失**：`pluginRegistration()` 的 `pluginapi.Metadata` 未填 `Logo`，CPA 管理中心与登录弹窗都取不到图标。新增 `pluginLogoURL` 常量指向仓库自托管 `assets/icons/Loomy.png`，`Metadata.Logo` 与 `handleStartLogin` 的 `Metadata["logo"]` 同时补上（对齐 doubao / workbuddy 惯例）；图标取自 Loomy 官方 favicon `https://loomy.xunfei.cn/icon.png`（512×512）并缩放到 256×256。
- **管理面板每次都要手输管理密钥**：面板只读自己的 `loomy.mgmt.key`，既不读 CPA 主面板的 `cli-proxy-auth`，也不读 `?key=` 参数。按 `workbuddy/panel.html` 的三层回退重做密钥获取：`sessionStorage` → CPA 主面板 localStorage（`enc::v2::` / `enc::v1::` XOR+base64 解密取 `state.managementKey`，仅 iframe 嵌入时启用）→ `?key=`（读后 `history.replaceState` 抹掉）→ 手工输入；进入面板前用 `/accounts` 做一次探测，失败才回落到输入框。

### 涉及文件

- 新增：`assets/icons/Loomy.png`、`loomy/CHANGELOG.md`
- 修改：`loomy/config.go`（`pluginVersion` 0.1.1、新增 `pluginLogoURL`）、`loomy/plugin.go`（`Metadata.Logo`）、`loomy/login.go`（登录元数据 `logo`）、`loomy/panel.html`（三层密钥获取 + `probeStoredKey`）、`loomy/VERSION`

### 验证

- `node --check` 面板 `<script>`：`JS_SYNTAX_OK`
- `python scripts/cgo-shim-build.py loomy`：go build / vet / test 全绿
- `code_rules_gate.py --root . --diff-only`：HEADER / HARDCODE / TEST-COMPANION 全 PASS

### 已知限制

- `scan_test_pollution.py --root . --diff-only` 在本机因仓库根遗留 0 字节 `nul` 文件导致 ripgrep 退出码 2（既有限制 `BLK-02`），与本版改动无关。
