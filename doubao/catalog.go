package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// 本文件把上游工作模式菜单的原始条目收敛成一份可缓存的稳定目录。
//
// 与 work_model_discovery.go 的分工：那边负责「发请求 + 解析 + 缓存」，
// 这边只做纯函数式的归一（ID 契约、日期后缀、推理档位名、可用性），
// 不碰网络，便于用固定夹具做形状测试。
//
// 为什么需要这一层：菜单里的 model_item_key 会带日期后缀
// （person-deepseek-v4-1-flash-261017），直接拿来当对外模型名会让客户端
// 每次上游改版都换一次模型 ID；而历史别名（auto、doubao-2.1-pro）已经被
// 客户端持久化成 API 契约，不能跟着菜单漂移。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，阶段 2 服务端菜单驱动目录。

const (
	// catalogFailureTTL 是菜单拉取失败后的负缓存时长。
	//
	// 失败不缓存会让宿主的模型列表轮询每次都打一遍上游；缓存太久又会让学生在
	// 账号恢复后迟迟看不到模型，45 秒是「一次轮询周期内不重试、下次一定重试」的折中。
	catalogFailureTTL = 45 * time.Second

	// catalogReasoningAuto 是「上游默认推理档位」的取值：菜单没给档位表时用它。
	catalogReasoningAuto = "4"
)

// catalogDateSuffix 匹配模型键末尾的日期后缀：20260101 或 261017 两种形态。
var catalogDateSuffix = regexp.MustCompile(`-(?:20\d{6}|\d{6})$`)

// catalogIDAliases 把上游模型键映射到既有的对外 API 契约。
//
// 这些值是客户端已经持久化的模型名，改名等于破坏性变更，因此必须固定。
// 左边是 normalizeCatalogKey 归一后的键（小写、去 person- 前缀、去日期后缀），
// 覆盖上游曾出现的三种写法。
var catalogIDAliases = map[string]string{
	"9":                       "auto",
	"5":                       "doubao-2.1-pro",
	"seed-lite-7b":            "doubao-2.1-lite",
	"deepseek-v4-1-flash":     "deepseek-v4-flash",
	"deepseek-v4-pro-ga":      "deepseek-v4-pro",
	"kimi-k3":                 "kimi-k3",
	"kimi-k3-1-pro":           "kimi-k3.1-pro",
	"kimi-k3-1-pro-highspeed": "kimi-k3.1-pro-fast",
	"glm-5-3":                 "glm-5.3",
	"glm-5-3-flash":           "glm-5.3-flash",
	"glm-5-4":                 "glm-5.4",
	"qwen3-8-max":             "qwen3.8-max",
	"qwen3-8-flash":           "qwen3.8-flash",
	"qwen4-max":               "qwen4-max",
	"mimo-v2-6-pro":           "mimo-v2.6-pro",
	"mimo-v2-6-flash":         "mimo-v2.6-flash",
}

// catalogFlexString 兼容上游同一字段的两种 JSON 形态：字符串与数字。
//
// 上游 item_id / model_item_key 在菜单里既出现过 "31"（字符串），也出现过 31
// （数字）；声明成 string 时数字形态会让整个 json.Unmarshal 失败，进而把
// 整份菜单判为解析失败（2026-12-12 生产实测：item_id 为数字，目录刷新全挂）。
// [参数] 无（自定义 UnmarshalJSON 接收原始字节）。
// [返回] 解码后的文本；null 视为空串。
// 最近修改时间：2026-12-12 19:45:00；改动原因：新增，兼容 item_id 数字形态。
type catalogFlexString string

// UnmarshalJSON 把字符串或数字统一解码为文本。
// [参数] raw: 原始 JSON 片段。
// [返回] 解码错误；null 与空串都收敛为空文本。
// 最近修改时间：2026-12-12 19:45:00；改动原因：新增，数字形态不再中断整份菜单解析。
func (f *catalogFlexString) UnmarshalJSON(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	// 1. null 与空值统一按空串处理，避免下游到处判空指针。
	if trimmed == "" || trimmed == "null" {
		*f = ""
		return nil
	}
	// 2. 先按字符串解，覆盖 "31" 这类正常形态。
	var text string
	if errText := json.Unmarshal(raw, &text); errText == nil {
		*f = catalogFlexString(strings.TrimSpace(text))
		return nil
	}
	// 3. 再按数字解，覆盖 31 这类数字形态；json.Number 保留原始字面量。
	var number json.Number
	if errNumber := json.Unmarshal(raw, &number); errNumber == nil {
		*f = catalogFlexString(number.String())
		return nil
	}
	return fmt.Errorf("无法解析为字符串或数字：%s", trimmed)
}

// String 返回底层文本。
// [参数] 无。
// [返回] 解码后的文本，未解码时为原样值。
// 最近修改时间：2026-12-12 19:45:00；改动原因：新增，调用方无需显式转换。
func (f catalogFlexString) String() string {
	return string(f)
}

// catalogEffortLevel 是菜单里的一档推理强度。
type catalogEffortLevel struct {
	Level int    `json:"level"`
	Name  string `json:"name"`
}

// catalogReasoningConfig 是模型的推理档位配置。
type catalogReasoningConfig struct {
	DefaultLevel int                  `json:"default_level"`
	OptionList   []catalogEffortLevel `json:"option_list"`
}

// catalogRefine 是一条菜单模型收敛后的稳定规格。
type catalogRefine struct {
	// ID 是稳定的对外别名（不含 doubao/ 前缀）。
	ID string
	// Version 是上游模型键里的日期后缀，用于同 ID 冲突时择优。
	Version string
	// EffortLevels 是升序的可用档位。
	EffortLevels []int
	// EffortNames 是档位到名称的映射，供宿主 Thinking 字段使用。
	EffortNames map[int]string
	// DefaultEffort 是菜单声明的默认档位；归一后必然非零。
	DefaultEffort int
	// Available 表示当前账号是否可用（需升级的模型为 false）。
	Available bool
	// ContextWindow 是菜单声明的上下文窗口。
	ContextWindow int64
}

// normalizeCatalogKey 归一模型键，得到可与 catalogIDAliases 对齐的形态。
// [参数] key: 上游 model_item_key 原始值。
// [返回] 小写、去 person- 前缀、去末尾日期后缀的键。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，ID 派生的唯一入口。
func normalizeCatalogKey(key string) string {
	normalized := strings.ToLower(strings.TrimSpace(key))
	if normalized == "" {
		return ""
	}
	// 1. 菜单里历史模型键统一带 person- 前缀，它只是上游内部命名习惯。
	normalized = strings.TrimPrefix(normalized, "person-")
	// 2. 末尾日期后缀是上游改版批次，不属于模型语义。
	return catalogDateSuffix.ReplaceAllString(normalized, "")
}

// catalogKeyVersion 提取模型键里的日期后缀，作为择优依据。
// [参数] key: 上游 model_item_key 原始值。
// [返回] 六位或八位日期串；无后缀时返回空串。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，同 ID 多键时取新版。
func catalogKeyVersion(key string) string {
	match := catalogDateSuffix.FindString(strings.ToLower(strings.TrimSpace(key)))
	return strings.TrimPrefix(match, "-")
}

// stableCatalogModelID 由模型键派生稳定的对外别名。
//
// 三层回退：契约表命中 > 键本身派生的 slug > menu 展示名；都失败时退回
// doubao-<item_id>，保证菜单里出现的新模型一定有名字可用，不必改代码。
// [参数] key: model_item_key；itemID: 菜单 item_id；name: 菜单展示名。
// [返回] 对外别名；无法派生时返回空串。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，新模型免改代码即可命名。
func stableCatalogModelID(key, itemID, name string) string {
	raw := strings.ToLower(strings.TrimSpace(key))
	if raw == "" {
		return ""
	}
	// 1. 契约表优先：既有模型名不能因为菜单改版而变化。
	if id, ok := catalogIDAliases[raw]; ok {
		return id
	}
	if base := normalizeCatalogKey(raw); base != "" {
		if id, ok := catalogIDAliases[base]; ok {
			return id
		}
	}
	// 2. 键派生 slug 再查一次契约表，兼容带前缀/后缀的历史键。
	slug := slugCatalogASCII(normalizeCatalogKey(raw))
	if id, ok := catalogIDAliases[slug]; ok {
		return id
	}
	// 3. 纯数字键（如 "9"）无语义：先试展示名，但展示名压出的 slug 可能只是
	//    一句中文里夹带的英文碎片（如「回退 item_id」→ item-id），拿它当模型名
	//    比数字键更糟。因此展示名派生只接受「整名都是 ASCII」的情形。
	if slug == "" || isCatalogDigits(slug) {
		if asciiOnly(name) {
			slug = slugCatalogASCII(name)
		} else {
			slug = ""
		}
	}
	if slug != "" {
		return slug
	}
	// 4. 回退 item_id：宁可名字难看，也不能让菜单里的模型消失。
	if id := strings.TrimSpace(itemID); id != "" {
		return "doubao-" + id
	}
	return ""
}

// asciiOnly 判断文本是否只含 ASCII 可打印字符与空格。
//
// 用途：菜单展示名常常是「DeepSeek V4.1 Flash」这类纯拉丁名，可以安全派生；
// 而「豆包 2.1 Pro，速度快」这类混排名压出的 slug 会带上中文句子的英文碎片，
// 拿它当对外模型名会让客户端看到一个语义无关的 ID。
// [参数] value: 待判定文本。
// [返回] 全部字符都在 ASCII 可打印区间（含空格）时返回 true；空串返回 false。
// 最近修改时间：2026-12-12 19:35:00；改动原因：新增，避免混排展示名派生出垃圾 ID。
func asciiOnly(value string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r > 0x7E {
			return false
		}
	}
	return true
}

// slugCatalogASCII 把任意文本压成小写连字符 slug。
// [参数] value: 原始文本。
// [返回] 仅含 a-z0-9 与连字符的 slug；空文本返回空串。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，中文名走不上路径。
func slugCatalogASCII(value string) string {
	var out strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(value) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' {
			out.WriteRune(r)
			lastDash = false
			continue
		}
		// 小数点保留在模型名里（glm-5.3），其余分隔符压成单个连字符。
		if !lastDash && out.Len() > 0 {
			out.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(out.String(), "-")
}

// isCatalogDigits 判断字符串是否全为数字。
// [参数] value: 待判定文本。
// [返回] 全数字且非空时返回 true。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，数字键无语义需二次派生。
func isCatalogDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// catalogEffortConfig 归一推理档位表。
//
// 两种菜单形态都要兼容：新版给完整 option_list，旧版只给 default_level。
// 旧版不能因为「没有档位表」就把默认档位丢掉——那会让请求退回上游默认档，
// 与菜单声明的档位不一致。因此默认档位独立于档位表保留。
// [参数] config: 菜单的 reasoning_effort_config，可为 nil。
// [返回] 升序档位、档位名映射、默认档位；未声明时默认档位返回 0。
// 最近修改时间：2026-12-12 19:20:00；改动原因：旧版菜单只给默认档位，不能丢掉。
func catalogEffortConfig(config *catalogReasoningConfig) ([]int, map[int]string, int) {
	if config == nil {
		return nil, nil, 0
	}
	levels := make([]int, 0, len(config.OptionList))
	names := make(map[int]string, len(config.OptionList))
	for _, option := range config.OptionList {
		if option.Level <= 0 {
			continue
		}
		if _, exists := names[option.Level]; !exists {
			levels = append(levels, option.Level)
		}
		if name := catalogEffortName(option.Level); name != "" {
			names[option.Level] = name
		} else if trimmed := strings.TrimSpace(option.Name); trimmed != "" {
			names[option.Level] = trimmed
		}
	}
	sort.Ints(levels)

	// 1. 声明了档位表时，默认档位必须落在表内，否则丢弃该声明。
	defaultLevel := config.DefaultLevel
	if defaultLevel <= 0 {
		return levels, names, 0
	}
	if len(levels) > 0 && !catalogContainsInt(levels, defaultLevel) {
		return levels, names, levels[0]
	}
	return levels, names, defaultLevel
}

// catalogEffortName 把档位数字翻译成宿主认识的档位名。
// [参数] level: 档位数值。
// [返回] 档位名；未定义映射时返回空串，由调用方回落菜单自带名称。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，宿主 Thinking.Levels 只认名字。
func catalogEffortName(level int) string {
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

// catalogContainsInt 判断整数切片是否包含目标值。
// [参数] values: 待搜索切片；target: 目标值。
// [返回] 命中返回 true。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，档位校验复用。
func catalogContainsInt(values []int, target int) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// catalogThinking 由档位表构造宿主的思考能力声明。
// [参数] levels: 升序档位；names: 档位名映射。
// [返回] 宿主思考声明；无档位时返回 nil，宿主据此不显示思考选项。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，思考档位随菜单变化。
func catalogThinking(levels []int, names map[int]string) *pluginapi.ThinkingSupport {
	if len(levels) == 0 {
		return nil
	}
	out := make([]string, 0, len(levels))
	for _, level := range levels {
		name := strings.TrimSpace(names[level])
		if name == "" {
			name = catalogEffortName(level)
		}
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return &pluginapi.ThinkingSupport{Levels: out}
}

// catalogEffortLevelFrom 把档位名或数字解析回档位值。
// [参数] value: 客户端传入的档位（如 medium 或 5）。
// [返回] 档位值；无法解析时返回 0。
// 最近修改时间：2026-12-12 19:10:00；改动原因：新增，思考档位反查。
func catalogEffortLevelFrom(value string) int {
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
