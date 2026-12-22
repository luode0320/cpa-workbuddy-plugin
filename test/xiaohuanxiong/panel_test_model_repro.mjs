// panel_test_model_repro.mjs 校验shangtang面板的模型测试弹窗与账号选择动作：
// 两个动作有处理分支、/models 与 /test-active 与 /select 路径引用、请求体键名与脚本语法。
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

// 2. data-action 值集合与 case 分支标签集合均包含 test-account 与 select-account。
const actionValues = new Set();
const actionRe = /data-action="([^"]+)"/g;
let actionMatch;
while ((actionMatch = actionRe.exec(html)) !== null) actionValues.add(actionMatch[1]);
const caseLabels = new Set();
const caseRe = /case\s+"([^"]+)"\s*:/g;
let caseMatch;
while ((caseMatch = caseRe.exec(appScript)) !== null) caseLabels.add(caseMatch[1]);
for (const action of ["test-account", "select-account"]) {
  check(actionValues.has(action), `缺少 data-action=${action}`);
  check(caseLabels.has(action), `缺少 case 分支 ${action}`);
}

// 3. 按花括号配对截出函数体，核对路径引用与请求体键名。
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
const openBody = functionBody(appScript, "openTestModal");
check(openBody.length > 0, "缺少 openTestModal 函数");
check(openBody.includes("/models"), "openTestModal 未引用 /models");
check(openBody.includes("renderModelOptions"), "openTestModal 未调用 renderModelOptions");
const optionsBody = functionBody(appScript, "renderModelOptions");
check(optionsBody.length > 0, "缺少 renderModelOptions 函数");
check(optionsBody.includes("models"), "renderModelOptions 未消费 /models 响应的 models 字段");
const runBody = functionBody(appScript, "runModelTest");
check(runBody.length > 0, "缺少 runModelTest 函数");
check(runBody.includes("/test-active"), "runModelTest 未引用 /test-active");
check(runBody.includes('method: "POST"'), "runModelTest 缺少 POST 方法");
check(runBody.includes("auth_id"), "runModelTest 请求体缺少 auth_id 键");
check(runBody.includes("model"), "runModelTest 请求体缺少 model 键");
const actionBody = functionBody(appScript, "handlePanelAction");
check(actionBody.length > 0, "缺少 handlePanelAction 函数");
check(actionBody.includes("/select"), "handlePanelAction 未引用 /select");
check(actionBody.includes("test-account"), "handlePanelAction 缺少 test-account 分支");
check(actionBody.includes("select-account"), "handlePanelAction 缺少 select-account 分支");
check(actionBody.includes("auth_id"), "select-account 分支请求体缺少 auth_id 键");

// 4. 弹窗 DOM 存在且模型下拉不写死模型名。
check(html.includes('id="testModal"'), "缺少模型测试弹窗 testModal");
check(html.includes('id="testModelSelect"'), "缺少模型下拉 testModelSelect");
check(/<!--[^>]*模型测试[^>]*-->/.test(html), "缺少模型测试弹窗的中文 HTML 注释");

if (failures.length > 0) {
  for (const failure of failures) console.error("FAIL: " + failure);
  console.error("PANEL_TEST_MODEL: FAIL");
  process.exit(1);
}
console.log("PANEL_TEST_MODEL: PASS");
