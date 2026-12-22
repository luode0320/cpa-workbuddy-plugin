// panel_theme_repro.mjs 校验shangtang面板骨架：三套主题 token、API 基址常量、
// 两段脚本语法与页头挂载容器。只读取 panel.html，不启动浏览器、不访问网络。
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, resolve } from "node:path";

const here = dirname(fileURLToPath(import.meta.url));
const panelPath = resolve(here, "../../xiaohuanxiong/panel.html");
const html = readFileSync(panelPath, "utf8");
const failures = [];
function check(condition, message) {
  if (!condition) failures.push(message);
}

// 1. 三套主题 token 块存在且各自含关键变量名。
const themeBlocks = {};
const blockRe = /:root(?:\[data-theme="(white|dark)"\])?\{([^}]*)\}/g;
let blockMatch;
while ((blockMatch = blockRe.exec(html)) !== null) {
  const key = blockMatch[1] || "light";
  themeBlocks[key] = blockMatch[2];
}
const requiredTokens = {
  light: ["--bg", "--card", "--border", "--fg", "--mut", "--acc", "--on-acc", "--ok", "--warn", "--err", "--surface", "--surface-muted", "--btn-sec", "--input-bg", "--code-bg", "--code-fg", "--placeholder", "--radius-md", "--radius-lg"],
  white: ["--bg", "--card", "--border", "--fg", "--mut", "--surface", "--surface-muted", "--btn-sec", "--input-bg", "--code-bg", "--code-fg", "--placeholder"],
  dark: ["--bg", "--card", "--border", "--fg", "--mut", "--acc", "--on-acc", "--ok", "--warn", "--err", "--surface", "--surface-muted", "--btn-sec", "--input-bg", "--code-bg", "--code-fg", "--placeholder"],
};
for (const [theme, tokens] of Object.entries(requiredTokens)) {
  const body = themeBlocks[theme];
  check(typeof body === "string" && body.length > 0, `缺少主题块 ${theme}`);
  if (typeof body !== "string") continue;
  for (const token of tokens) {
    check(body.includes(token + ":"), `主题 ${theme} 缺少 token ${token}`);
  }
}

// 2. const API 字面值必须指向本插件的管理路由前缀。
const apiMatch = html.match(/const\s+API\s*=\s*"([^"]+)"/);
check(apiMatch !== null, "未找到 const API 定义");
if (apiMatch !== null) {
  check(apiMatch[1] === "/v0/management/plugins/shangtang-provider", `const API 期望 /v0/management/plugins/shangtang-provider，实际 ${apiMatch[1]}`);
}

// 3. 恰好两个 script 块，且均通过语法校验（两段结构不合并）。
const scripts = [];
const scriptRe = /<script>([\s\S]*?)<\/script>/g;
let scriptMatch;
while ((scriptMatch = scriptRe.exec(html)) !== null) {
  scripts.push(scriptMatch[1]);
}
check(scripts.length === 2, `期望 2 个 script 块，实际 ${scripts.length}`);
scripts.forEach((code, index) => {
  try {
    new Function(code);
  } catch (error) {
    failures.push(`第 ${index + 1} 段 script 语法错误：${error.message}`);
  }
});

// 4. 页头、主题切换与两个挂载容器存在，HTML 注释使用中文。
check(html.includes('id="themeToggle"'), "缺少主题切换按钮 themeToggle");
check(html.includes('id="summaryMount"'), "缺少汇总卡挂载容器 summaryMount");
check(html.includes('id="accountsMount"'), "缺少账号卡挂载容器 accountsMount");
check(/<!--[^>]*[\u4e00-\u9fff][^>]*-->/.test(html), "缺少中文 HTML 注释");

if (failures.length > 0) {
  for (const failure of failures) console.error("FAIL: " + failure);
  console.error("PANEL_THEME: FAIL");
  process.exit(1);
}
console.log("PANEL_THEME: PASS");
