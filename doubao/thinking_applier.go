package main

// thinking_applier.go 实现宿主的 ThinkingApplier 能力：把宿主归一后的思考配置
// 翻译成豆包上游的私有档位字段，并同步回宿主可提取的原生请求字段。
//
// 为什么插件要自己实现这一层：宿主在插件 applier 路径下不再执行 ValidateConfig，
// 档位换算的责任落在插件身上。同时宿主的档位名（minimal/low/medium/high/xhigh/max）
// 与豆包上游的私有数字档位（2-7）不是同一套编码，必须显式映射。
//
// 三条形态都要支持：宿主把请求翻译成插件声明的输入格式后才下发，
// 插件收到的请求体形态由客户端协议决定，没有额外字段可依赖，只能按内容识别。
//
// 三处上游私有字段必须一致：
//   - conversation_init_ext.reasoning_effort（字符串）
//   - model_config.reasoning_effort（整数）
//   - aggregate_params.reasoning_effort（字符串）
// 任一处不一致，上游会按其中一处的值回落默认档，用户以为设了档位却没生效。
//
// 宿主可提取的原生字段也要同步写入，否则 token-usage-tracker 看不到档位：
//   - OpenAI 形态：顶层 reasoning_effort
//   - Claude 形态：output_config.effort（thinking.type 与 thinking.budget_tokens 优先级更高）
//   - Responses 形态：reasoning.effort
//
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，思考档位应用与上游私有字段同步。

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// thinkingApplier 是本插件的思考配置应用器。
type thinkingApplier struct{}

// Identifier 返回本插件处理的 provider 键。
//
// 宿主按 providerKey 优先、providerFormat 次之查插件 applier，
// 键必须与 executor 声明的 provider 一致（doubao-provider），
// 否则宿主会落到内建 applier 或直接透传。
// [参数] 无。
// [返回] provider 键。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，applier 标识。
func (a *thinkingApplier) Identifier() string {
	return providerName
}

// ApplyThinking 把宿主归一后的思考配置写进请求体。
//
// 三步：先识别请求形态，再算豆包私有档位，最后同时写入上游私有字段与宿主可提取字段。
// 任一步失败都返回错误，由宿主回退原 body，不影响请求可用性。
// [参数] ctx: 上下文；req: 宿主下发的思考应用请求。
// [返回] 改写后的请求体与错误。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，思考应用主流程。
func (a *thinkingApplier) ApplyThinking(ctx context.Context, req pluginapi.ThinkingApplyRequest) (pluginapi.PayloadResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return pluginapi.PayloadResponse{}, err
	}
	if len(req.Body) == 0 {
		return pluginapi.PayloadResponse{}, fmt.Errorf("思考应用请求体为空")
	}

	doc := map[string]any{}
	if err := json.Unmarshal(req.Body, &doc); err != nil {
		return pluginapi.PayloadResponse{}, fmt.Errorf("解析思考应用请求体失败：%w", err)
	}

	// 1. 识别请求形态：三种形态的思考字段位置不同，必须先判型再写。
	shape := detectThinkingShape(doc)

	// 2. 换算豆包上游私有档位；宿主未给出有效配置时保持上游默认档。
	level, ok := doubaoEffortLevel(req.Config)
	if !ok {
		return pluginapi.PayloadResponse{Body: req.Body}, nil
	}

	// 3. 写入三处上游私有字段与对应形态的宿主可提取字段。
	applyDoubaoEffortFields(doc, shape, level)

	raw, err := json.Marshal(doc)
	if err != nil {
		return pluginapi.PayloadResponse{}, fmt.Errorf("编码思考应用结果失败：%w", err)
	}
	return pluginapi.PayloadResponse{Body: raw}, nil
}

// thinkingShape 是请求体的思考字段布局形态。
type thinkingShape int

const (
	// thinkingShapeOpenAI 是 OpenAI Chat Completions 形态：顶层 reasoning_effort。
	thinkingShapeOpenAI thinkingShape = 1
	// thinkingShapeClaude 是 Anthropic Messages 形态：thinking 与 output_config.effort。
	thinkingShapeClaude thinkingShape = 2
	// thinkingShapeResponses 是 OpenAI Responses 形态：reasoning.effort。
	thinkingShapeResponses thinkingShape = 3
)

// detectThinkingShape 按请求体内容识别思考字段布局。
//
// 判据顺序固定：Claude 靠 thinking / output_config 这类 Anthropic 专有键；
// Responses 靠 reasoning 对象；剩下的按 OpenAI 顶层 reasoning_effort 处理。
// 纯 OpenAI 形态没有 reasoning 对象也没有 Anthropic 键，落在兜底分支。
// [参数] doc: 已解析的请求体。
// [返回] 形态。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，请求形态识别。
func detectThinkingShape(doc map[string]any) thinkingShape {
	if _, ok := doc["thinking"]; ok {
		return thinkingShapeClaude
	}
	if _, ok := doc["output_config"]; ok {
		return thinkingShapeClaude
	}
	if _, ok := doc["reasoning"]; ok {
		return thinkingShapeResponses
	}
	return thinkingShapeOpenAI
}

// doubaoEffortLevel 把宿主思考配置换算成豆包上游私有档位。
//
// 宿主档位名与豆包数字档位的对应关系由 catalogEffortLevelFrom 给出
// （minimal 2 / low 3 / medium 4 / high 5 / xhigh 6 / max 7）。
//
// none 档不能映射成数字：豆包上游没有「关闭思考」的档位，强行映射会让
// 关闭思考的请求变成最低档思考，与用户意图相反。此时返回 false 表示不干预请求。
//
// auto 档同样不干预：豆包上游的默认档由工作模式菜单决定，
// 插件擅自指定会覆盖上游的自动选择逻辑。
//
// budget 档按宿主换算表落到离散档位：宿主已把预算归一到标准档位区间，
// 这里直接按上限落档，避免引入宿主与插件两套换算表。
// [参数] cfg: 宿主归一后的思考配置。
// [返回] 豆包私有档位与是否应当写入。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，档位换算。
func doubaoEffortLevel(cfg pluginapi.ThinkingConfig) (int, bool) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	switch mode {
	case "none", "auto":
		// 1. 关闭思考与自动思考都交给上游，插件不写私有档位。
		return 0, false
	case "level":
		level := effortLevelFromCLI(cfg.Level)
		if level <= 0 {
			return 0, false
		}
		return level, true
	case "budget":
		// 2. 预算档按宿主标准区间落到离散档位：1-512 minimal / 513-1024 low /
		//    1025-8192 medium / 8193-24576 high / 24577-32768 xhigh / 32769+ max。
		switch {
		case cfg.Budget <= 512:
			return effortLevelFromCLI("minimal"), true
		case cfg.Budget <= 1024:
			return effortLevelFromCLI("low"), true
		case cfg.Budget <= 8192:
			return effortLevelFromCLI("medium"), true
		case cfg.Budget <= 24576:
			return effortLevelFromCLI("high"), true
		case cfg.Budget <= 32768:
			return effortLevelFromCLI("xhigh"), true
		default:
			return effortLevelFromCLI("max"), true
		}
	default:
		return 0, false
	}
}

// applyDoubaoEffortFields 把豆包私有档位写进宿主可提取的原生字段。
//
// 这里只写宿主能读到的字段：宿主 usage reporter 读的是思考应用后的请求载荷，
// 缺了它 token-usage-tracker 展示不出档位。
//
// 这里不写豆包上游的私有字段：上游三处字段只存在于插件自建的工作模式请求体，
// 而宿主下发给本函数的是客户端形态请求体，根本没有 option 段。
// 上游私有档位由 buildWorkOption 从生成模式统一写入，不在本函数重复。
// [参数] doc: 已解析的请求体；shape: 请求形态；level: 豆包私有档位。
// [返回] 无。
// 最近修改时间：2026-12-14 02:55:00；改动原因：删除不可达的 option 分支，上游私有字段统一由 buildWorkOption 写入。
func applyDoubaoEffortFields(doc map[string]any, shape thinkingShape, level int) {
	// 1. 宿主可提取字段：按形态写各自的原生位置。
	switch shape {
	case thinkingShapeClaude:
		outputConfig, ok := doc["output_config"].(map[string]any)
		if !ok {
			outputConfig = map[string]any{}
			doc["output_config"] = outputConfig
		}
		outputConfig["effort"] = doubaoEffortName(level)
	case thinkingShapeResponses:
		reasoning, ok := doc["reasoning"].(map[string]any)
		if !ok {
			reasoning = map[string]any{}
			doc["reasoning"] = reasoning
		}
		reasoning["effort"] = doubaoEffortName(level)
	default:
		doc["reasoning_effort"] = doubaoEffortName(level)
	}
}

// doubaoEffortName 把豆包私有档位翻译成宿主认识的档位名。
//
// 宿主只认名字不认数字：token-usage-tracker 展示的就是这个名字。
// 档位在 catalogEffortName 里有定义就直接用；没有定义时按区间兜底，
// 保证不会出现「上游写了数字、宿主读到空档位」。
// [参数] level: 豆包私有档位。
// [返回] 宿主档位名。
// 最近修改时间：2026-12-13 22:30:00；改动原因：新增，档位名翻译。
func doubaoEffortName(level int) string {
	if name := effortNameCLI(level); name != "" {
		return name
	}
	switch {
	case level <= 2:
		return "minimal"
	case level <= 3:
		return "low"
	case level <= 4:
		return "medium"
	case level <= 5:
		return "high"
	case level <= 6:
		return "xhigh"
	default:
		return "max"
	}
}

// handleThinkingApply 处理宿主的思考应用请求。
// [参数] request: 宿主下发的 JSON 请求体。
// [返回] 含改写后请求体的信封 JSON 与错误。
// 最近修改时间：2027-01-01 20:20:00；改动原因：从已删除旧思考 RPC 模块迁入包装入口。
func handleThinkingApply(request []byte) ([]byte, error) {
	var req pluginapi.ThinkingApplyRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("解析思考应用请求失败：%w", err)
	}

	resp, err := (&thinkingApplier{}).ApplyThinking(nil, req)
	if err != nil {
		return nil, err
	}
	return okEnvelope(resp)
}

// effortLevelFromCLI 把档位名或数字解析回档位值。
// [参数] value: 客户端传入的档位（如 medium 或 5）。
// [返回] 档位值；无法解析时返回 0。
// 最近修改时间：2027-01-01 20:20:00；改动原因：从已删除旧模型目录模块迁入档位反查。
func effortLevelFromCLI(value string) int {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "minimal":
		return 2
	case "low":
		return 3
	case "medium":
		return 4
	case "high":
		return 5
	case "xhigh", "extra-high", "extra high":
		return 6
	case "max":
		return 7
	}
	if parsed, errParse := strconv.Atoi(strings.TrimSpace(value)); errParse == nil && parsed > 0 {
		return parsed
	}
	return 0
}

// effortNameCLI 把档位数字翻译成宿主认识的档位名。
// [参数] level: 档位数值。
// [返回] 档位名；未定义映射时返回空串。
// 最近修改时间：2027-01-01 20:20:00；改动原因：从已删除旧模型目录模块迁入档位名称映射。
func effortNameCLI(level int) string {
	switch level {
	case 2:
		return "minimal"
	case 3:
		return "low"
	case 4:
		return "medium"
	case 5:
		return "high"
	case 6:
		return "xhigh"
	case 7:
		return "max"
	default:
		return ""
	}
}
