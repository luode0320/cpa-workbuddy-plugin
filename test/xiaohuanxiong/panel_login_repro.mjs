// panel_login_repro.mjs 校验shangtang面板的登录弹窗与导入导出动作：
// 三个动作有处理分支、/login/start 与 /login/poll 与 /import 与 /export 与 /export/zip 路径引用、请求方法与脚本语法。
// 只读取 panel.html，不启动浏览器、不访问网络。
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

// 1. 抽取两段 script 并用 new Function 校验语法。
const scripts = [];
const scriptRe = /<script>([\s\S]*?)<\/script>/g;
let scriptMatch;
while ((scriptMatch = scriptRe.exec(html)) !== null) scripts.push(scriptMatch[1]);
check(scripts.length === 2, `期望 2 个 script 块，实际 ${scripts.length}`);
scripts.forEach((code, index) => {
  try {
    new Function(code);
  } catch (error) {
    failures.push(`第 ${index + 1} 段 script 语法错误：${error.message}`);
  }
});
const appScript = scripts[1] || "";

// 2. data-action 值集合与 handlePanelAction 的 case 分支标签双向差集为空。
const actionValues = new Set();
const actionRe = /data-action="([^"]+)"/g;
let actionMatch;
while ((actionMatch = actionRe.exec(html)) !== null) actionValues.add(actionMatch[1]);
const caseLabels = new Set();
const caseRe = /case\s+"([^"]+)"\s*:/g;
let caseMatch;
while ((caseMatch = caseRe.exec(appScript)) !== null) caseLabels.add(caseMatch[1]);
for (const action of actionValues) {
  check(caseLabels.has(action), `data-action 值 ${action} 缺少对应 case 分支`);
}
for (const label of caseLabels) {
  check(actionValues.has(label), `case 分支 ${label} 缺少对应的 data-action 元素`);
}
for (const action of ["import-accounts", "export-accounts", "export-zip"]) {
  check(actionValues.has(action), `缺少 data-action=${action}`);
  check(caseLabels.has(action), `缺少 case 分支 ${action}`);
}

// 3. 按花括号配对截出函数体，核对登录与导入导出路径与方法。
function functionBody(source, name) {
  const start = source.indexOf(`function ${name}(`);
  if (start < 0) return "";
  const open = source.indexOf("{", start);
  if (open < 0) return "";
  let depth = 0;
  for (let i = open; i < source.length; i++) {
    if (source[i] === "{") depth++;
    else if (source[i] === "}") {
      depth--;
      if (depth === 0) return source.slice(start, i + 1);
    }
  }
  return "";
}
const openLoginBody = functionBody(appScript, "openLoginModal");
check(openLoginBody.length > 0, "缺少 openLoginModal 函数");
const startBody = functionBody(appScript, "startLogin");
check(startBody.length > 0, "缺少 startLogin 函数");
check(startBody.includes("/login/start"), "startLogin 未引用 /login/start");
check(startBody.includes('method: "POST"'), "startLogin 缺少 POST 方法");
const pollBody = functionBody(appScript, "pollLogin");
check(pollBody.length > 0, "缺少 pollLogin 函数");
check(pollBody.includes("/login/poll"), "pollLogin 未引用 /login/poll");
check(pollBody.includes("state"), "pollLogin 未携带 state 参数");
check(pollBody.includes('method: "GET"'), "pollLogin 缺少 GET 方法");
const importBody = functionBody(appScript, "submitImport");
check(importBody.length > 0, "缺少 submitImport 函数");
check(importBody.includes("/import"), "submitImport 未引用 /import");
check(importBody.includes('method: "POST"'), "submitImport 缺少 POST 方法");
const exportJsonBody = functionBody(appScript, "downloadExportJson");
check(exportJsonBody.length > 0, "缺少 downloadExportJson 函数");
check(exportJsonBody.includes("/export"), "downloadExportJson 未引用 /export");
const exportZipBody = functionBody(appScript, "downloadExportZip");
check(exportZipBody.length > 0, "缺少 downloadExportZip 函数");
check(exportZipBody.includes("/export/zip"), "downloadExportZip 未引用 /export/zip");
const actionBody = functionBody(appScript, "handlePanelAction");
check(actionBody.length > 0, "缺少 handlePanelAction 函数");
for (const action of ["import-accounts", "export-accounts", "export-zip"]) {
  check(actionBody.includes(action), `handlePanelAction 缺少 ${action} 分支`);
}

// 4. 弹窗 DOM 与内联入口按钮存在，且中文 HTML 注释齐备。
check(html.includes('id="loginModal"'), "缺少登录弹窗 loginModal");
check(html.includes('id="importModal"'), "缺少导入弹窗 importModal");
check(html.includes('onclick="openLoginModal()"'), "工具栏缺少账号登录入口");
check(html.includes('onclick="startLogin()"'), "登录弹窗缺少发起登录按钮");
check(html.includes('onclick="pollLogin()"'), "登录弹窗缺少提交并查询按钮");
check(html.includes('onclick="submitImport()"'), "导入弹窗缺少提交导入按钮");
check(/<!--[^>]*登录[^>]*-->/.test(html), "缺少登录弹窗的中文 HTML 注释");
check(/<!--[^>]*导入[^>]*-->/.test(html), "缺少导入弹窗的中文 HTML 注释");

// 5. 新样式只用主题变量，不写死颜色值。
const styleMatch = html.match(/<style>([\s\S]*?)<\/style>/);
const styleBody = styleMatch
  ? styleMatch[1].replace(/:root(?:\[data-theme="(?:white|dark)"\])?\{[^}]*\}/g, "")
  : "";
check(styleBody.length > 0, "缺少 style 样式块");
check(!/#[0-9a-fA-F]{3,8}\b/.test(styleBody), "样式中出现硬编码色值，应改用主题变量");

if (failures.length > 0) {
  for (const failure of failures) console.error("FAIL: " + failure);
  console.error("PANEL_LOGIN: FAIL");
  process.exit(1);
}
console.log("PANEL_LOGIN: PASS");
