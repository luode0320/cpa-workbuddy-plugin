// panel_accounts_repro.mjs 校验shangtang面板的积分汇总卡与账号卡：
// 两段脚本语法、data-action 与 case 分支一一对应、汇总与账号渲染函数字段。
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

// 2. data-action 值集合与 handlePanelAction 的 case 分支标签差集为空。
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
check(actionValues.has("refresh-credits"), "缺少 data-action=refresh-credits");
check(actionValues.has("checkin-account"), "缺少 data-action=checkin-account");

// 3. 按花括号配对截出函数体，核对渲染字段与动作路径。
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
const summaryBody = functionBody(appScript, "renderCreditsSummary");
check(summaryBody.length > 0, "缺少 renderCreditsSummary 函数");
check(summaryBody.includes("total"), "renderCreditsSummary 函数体缺少 total");
check(summaryBody.includes("unknown_count"), "renderCreditsSummary 函数体缺少 unknown_count");
const accountsBody = functionBody(appScript, "renderAccounts");
check(accountsBody.length > 0, "缺少 renderAccounts 函数");
check(accountsBody.includes("items"), "renderAccounts 函数体缺少 items");
const actionBody = functionBody(appScript, "handlePanelAction");
check(actionBody.length > 0, "缺少 handlePanelAction 函数");
check(/panelApi\("\/credits"/.test(actionBody), "refresh-credits 动作未向 API 拼接 /credits 发 GET");
check(/panelApi\("\/checkin"/.test(actionBody), "checkin-account 动作未向 API 拼接 /checkin 发 POST");
check(actionBody.includes('method: "POST"'), "checkin-account 动作缺少 POST 方法");
check(actionBody.includes("auth_index"), "checkin-account 动作请求体缺少 auth_index 键");

// 4. captcha_required 反馈存在，并提示到客户端完成每日领取。
check(appScript.includes("captcha_required"), "缺少 captcha_required 反馈处理");
check(appScript.includes("每日领取"), "缺少到客户端完成每日领取的提示文案");

// 5. 面板管理 API 请求必须携带从 CPA 主面板解析的 management key（否则浏览器端 401、账号区空白）。
check(appScript.includes('const PANEL_STORE = "cli-proxy-auth"'), "缺少 CPA 主面板 localStorage 密钥来源");
check(appScript.includes("function getKey()"), "缺少 getKey 密钥读取函数");
check(appScript.includes("function authHeaders(k)"), "缺少 authHeaders 函数");
const panelApiBody = functionBody(appScript, "panelApi");
check(panelApiBody.length > 0, "缺少 panelApi 函数");
check(panelApiBody.includes("authHeaders(getKey())"), "panelApi 未携带 Authorization 头");
check(panelApiBody.includes("resp.status === 401"), "panelApi 缺少 401 密钥提示处理");
const exportZipAuthBody = functionBody(appScript, "downloadExportZip");
check(exportZipAuthBody.includes("authHeaders(getKey())"), "downloadExportZip 未携带 Authorization 头");
check(html.includes('id="authBox"'), "缺少管理密钥输入兜底 authBox");
check(html.includes('id="keyInput"'), "缺少管理密钥输入框 keyInput");

// 6. 新样式只用主题变量，不写死颜色值。
const styleMatch = html.match(/<style>([\s\S]*?)<\/style>/);
const styleBody = styleMatch
  ? styleMatch[1].replace(/:root(?:\[data-theme="(?:white|dark)"\])?\{[^}]*\}/g, "")
  : "";
check(styleBody.length > 0, "缺少 style 样式块");
check(!/#[0-9a-fA-F]{3,8}\b/.test(styleBody), "样式中出现硬编码色值，应改用主题变量");

if (failures.length > 0) {
  for (const failure of failures) console.error("FAIL: " + failure);
  console.error("PANEL_ACCOUNTS: FAIL");
  process.exit(1);
}
console.log("PANEL_ACCOUNTS: PASS");
