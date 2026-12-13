package plugin

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 本文件实现宿主调度插件能力：按账号积分余额决定路由优先级。
//
// 需求（用户原话）：「其实我们希望的是积分高的优先被路由使用。」
//
// 演进（2026-12-13 用户原话）：「积分高的优先使用，并不是其他账号就不使用了，
// 而是积分高的优先使用，这样改积分前 3 高的优先使用，不要堆积一个账号使用。」
// 「那我们改成按照积分高到底轮询使用呢？」
//
// 生产根因（2026-12-13 实测取证）：宿主内建 round-robin 只在「最高可用
// priority 档」内轮询。生产 9 个 minimax 账号的 priority 被手工分成
// 50/30/20/0 四档，最高档欠费降级后流量长期压在 30 档的两个号上
// （success 4671 / 1859），priority=0 的健康号 success 仅 0~3 次，
// 几乎从未被使用。这不是「积分优先」的语义，而是 priority 分层把账号挡在了
// 候选集外——宿主把候选集按 priority 降序分层，只把最高档交给选择器。
//
// 解决路径：本插件接管宿主 Scheduler 能力，并声明 SchedulerAcrossPriorities，
// 让宿主把「全部 priority 档」的候选一次性交下来，由本插件按积分统一排序。
// 排序后不再只取最高积分那一个，而是把整个可用池交给「按积分从高到低」的
// 加权轮询：积分越高权重越大、被选中次数越多，但没有任何账号被排除，
// 于是「积分高的优先」与「不堆积在一个账号」两个诉求同时成立。
//
// 为什么走宿主 Scheduler 接口而不是把积分写回凭据的 priority：
//   - 写回 priority 会覆盖用户手工设置的值，而积分是每小时变化的快照，
//     写回等于用陈旧数据固化路由决策，还会和用户的手工调整互相打架。
//   - 宿主 Scheduler 能拿到本次请求的完整候选集，按积分排序后返回候选 ID，
//     语义就是「这一票该给谁」，不会污染凭据文件。
//
// 积分来源：面板额度快照（data/minimax-panel.json 落盘 sidecar，键是宿主
// auth_index），由后台刷新任务每小时更新。快照缺失一律按「积分未知」处理，
// 不伪造 0 积分（见 panel_snapshot.go 的既有约定）。
//
// 候选 ID ↔ 积分的映射：宿主下发的候选 ID 是 auth.ID，也就是凭据文件里的
// id 字段（minimax-oauth-xxx）；积分快照的键是宿主运行时 auth_index。两者
// 不同，但宿主 auth 列表（host.auth.list）同时给出 ID 与 AuthIndex，可据此
// 建立映射。

// schedulerIndexGuard 保护加权轮询状态，避免并发选号时游标跳变。
//
// current 是平滑加权轮询的权重镜像：每个候选累积收到的权重，
// 选出最小者后减去池权重总和。它依赖候选池的顺序与规模，
// 池变化时由 pickSchedulerWeighted 重建。
var schedulerIndexGuard = struct {
	sync.Mutex
	index   int
	current []int64
	poolKey string
}{}

// handleSchedulerPick 响应宿主的 scheduler.pick 请求。
//
// 规则：
//  1. 只在宿主下发的候选集内取号，返回的 AuthID 必须是候选原样的 ID，
//     宿主会逐字校验（schedulerCandidateExists）。
//  2. 有积分的候选按积分从高到低排；积分相同保持候选集原有顺序。
//  3. 全部候选都没有积分时交回宿主内建调度器（Handled=false）。
//  4. 部分候选没有积分时，它们排在有积分的候选之后，同样参与轮询，
//     不会因为缺数据而被永久排除。
//  5. 选出时不是「只取最高积分那一个」，而是把整个可用池交给加权轮询：
//     权重按积分从高到低递减，积分最高的账号被选中次数最多，但池内每个账号
//     都有机会承流——这是「积分高的优先」与「不要堆积一个账号」同时成立的口径。
//
// [参数] raw：宿主调度请求载荷。
// [返回] 调度响应信封与错误。
// 最近修改时间：2026-12-13 02:20:00；改动原因：改为全池按积分降序加权轮询，
// 修复生产上流量堆积在单个账号的问题。
func (m *Manager) handleSchedulerPick(raw []byte) ([]byte, error) {
	// 1. 解析宿主下发的调度请求。
	var req pluginapi.SchedulerPickRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			// 请求体解析不了时交回宿主内建调度器，不要中断请求链路。
			return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false}), nil
		}
	}

	// 2. 过滤出本 provider 且未禁用的候选。
	var candidates []pluginapi.SchedulerAuthCandidate
	for _, candidate := range req.Candidates {
		if !isOwnProvider(candidate.Provider) {
			continue
		}
		if schedulerCandidateDisabled(candidate) {
			continue
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false}), nil
	}

	// 3. 建立候选 ID 到积分的映射。宿主 auth 列表里的 ID 与候选 ID 同源。
	credits := m.creditByAuthID(context.Background())

	// 4. 按积分排序：有积分的在前（积分从高到低），无积分的在后。
	thresholds := currentCreditThresholds(m)
	ranked := rankSchedulerCandidates(candidates, credits, thresholds)
	if len(ranked) == 0 {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false}), nil
	}
	// 全部候选积分都未知时，本插件没有排序依据，交回宿主内建调度器，
	// 避免在无数据时用自己的候选顺序覆盖宿主的跨 provider failover。
	known := 0
	for _, item := range ranked {
		if item.hasCredit {
			known++
		}
	}
	if known == 0 {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false}), nil
	}

	// 5. 保活档整体让位：正常档候选存在时，保活档不参与本次挑选。
	//
	// 用过滤而非排序：宿主会校验返回的 ID 必须在候选集内，但本插件返回的是
	// 精确 ID，排序并不能阻止保活号被加权轮询选中；而过滤后保活档只在
	// 正常档全空时才承流，这才是「积分低的号优先级最低」的确定语义。
	//
	// 这一步必须发生在加权轮询之前：加权轮询用池内候选顺序维护权重镜像
	// （schedulerIndexGuard.current），中途删候选会让镜像与候选错位。
	//
	// 未知积分的候选归入未知档：缺数据不等于没钱，误降级会让健康号被
	// 无谓地排到最后（2026-12-13 生产实测有账号积分未取到）。
	ranked = filterPreserveTierCandidates(ranked)
	if len(ranked) == 0 {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false}), nil
	}

	// 6. 全池加权轮询：积分越高权重越大，但没有任何账号被排除。
	picked := pickSchedulerWeighted(ranked)
	if picked == "" {
		return okEnvelope(pluginapi.SchedulerPickResponse{Handled: false}), nil
	}

	return okEnvelope(pluginapi.SchedulerPickResponse{
		Handled: true,
		AuthID:  picked,
	}), nil
}

// filterPreserveTierCandidates 实现保活档整体让位。
//
// 规则：
//   - 正常档候选存在时，只保留正常档与未知档，保活档整体让位；
//   - 正常档为空时，保活档兜底承流（否则池会被清空导致无可用账号）；
//   - 未知档既不触发剔除也不被剔除：缺数据不等于没钱，且已知 42 分
//     仍优于完全没数据，因此未知档排在保活档之后。
//
// 为什么用过滤而不是给保活档压低权重：权重只是「被选中的概率低」，
// 而用户要的是「积分低的号明确排在后面」——过滤才是确定语义，权重
// 只能做到概率层面。workbuddy-provider 的同类实现也是过滤口径。
//
// [参数] ranked：按积分降序排好的候选列表。
// [返回] 让位后的候选列表；入参不被修改。
// 最近修改时间：2026-12-14 00:10:00；改动原因：新增，保活档真实降权。
func filterPreserveTierCandidates(ranked []schedulerRankedCandidate) []schedulerRankedCandidate {
	if len(ranked) == 0 {
		return ranked
	}
	// 1. 正常档：已知积分且不低于保活线。
	normal := make([]schedulerRankedCandidate, 0, len(ranked))
	// 2. 保活档：已知积分但低于保活线——正常档存在时整体让位。
	preserve := make([]schedulerRankedCandidate, 0, len(ranked))
	// 3. 未知档：没有积分读数。它既不触发剔除，也不被剔除：
	//    缺数据不等于没钱，误剔除会让健康号无流量；
	//    已知 42 分仍优于完全没数据，因此未知档排在保活档之后。
	unknown := make([]schedulerRankedCandidate, 0, len(ranked))
	// 4. 耗尽档：已知积分低于硬禁用线。确定没有额度，不该承流，
	//    直接剔除（宿主正常情况下已经过滤过，这里是防御层）。
	for _, item := range ranked {
		switch item.tier {
		case schedulerTierPreserve:
			preserve = append(preserve, item)
		case schedulerTierUnknown:
			unknown = append(unknown, item)
		case schedulerTierDepleted:
			// 丢弃：确定没额度。
		default:
			normal = append(normal, item)
		}
	}
	if len(normal) > 0 {
		// 正常档存在：保活档让位，未知档保留（未被排除）。
		out := make([]schedulerRankedCandidate, 0, len(normal)+len(unknown))
		out = append(out, normal...)
		out = append(out, unknown...)
		return out
	}
	if len(preserve) > 0 {
		// 正常档为空：保活档兜底承流，避免把池清空。
		out := make([]schedulerRankedCandidate, 0, len(preserve)+len(unknown))
		out = append(out, preserve...)
		out = append(out, unknown...)
		return out
	}
	// 只有未知档：全部保留。
	return unknown
}

// pickSchedulerWeighted 在按积分降序排好的候选池上做加权轮询，返回选中的
// 候选 ID。
//
// 权重口径：权重 = 积分 + 加权基数（池级基数，取池内最大积分的一成）。
// 基数与积分同阶但恒小于积分量级，因此「积分高的权重更高」这个单调关系
// 不会被翻转；同时它给低积分账号留出一条稳定的承流通道——
// 「积分高的优先」不等于「积分低的禁用」。
//
// 积分未知的账号按基数的十分之一参与：缺数据不应导致账号被排除，
// 但也不该让它跟已知积分的账号抢流量（快照每小时刷新，unknown 多见于
// 新增账号或刷新失败期）。
//
// 为什么不是「取最高积分组」：那会让全部流量压在积分最高的单个账号上，
// 生产实测正是这个形态（success 4671 / 1859 两个号吃掉几乎全部流量，
// 其余健康账号 success 0~3 次）。
//
// 平滑性：采用「当前累积权重最大者胜出」的平滑加权轮询（Nginx 式），
// 胜出者的累积权重减去池权重总和，等价于把它排到队尾。相比按权重随机
// 抽样，它在短窗口内的分布更均匀，且不引入随机数，测试可断言。
//
// [参数] ranked：按积分降序排好的候选列表。
// [返回] 选中的候选 ID；池为空时返回空串。
// 最近修改时间：2026-12-13 02:30:00；改动原因：修正加权轮询方向并重设权重基数。
func pickSchedulerWeighted(ranked []schedulerRankedCandidate) string {
	if len(ranked) == 0 {
		return ""
	}

	// 1. 计算池级加权基数与各候选权重。
	base := schedulerWeightBase(ranked)
	weights := make([]int64, len(ranked))
	var total int64
	for i, item := range ranked {
		w := schedulerCandidateWeight(item, base)
		weights[i] = w
		total += w
	}
	if total <= 0 {
		// 权重全为 0（理论上不会发生：未知积分也有下限权重）时退化为等量轮询。
		for i := range weights {
			weights[i] = 1
			total++
		}
	}

	// 2. 平滑加权轮询：累加权重后由累积权重最大者胜出，胜出后减去池权重总和。
	schedulerIndexGuard.Lock()
	defer schedulerIndexGuard.Unlock()
	if schedulerIndexGuard.poolKey != schedulerPoolKey(ranked) {
		// 候选池的账号集合变了（账号增删），重建权重镜像，避免旧权重错配账号。
		schedulerIndexGuard.current = make([]int64, len(ranked))
		schedulerIndexGuard.poolKey = schedulerPoolKey(ranked)
	}
	best := -1
	for i := range ranked {
		schedulerIndexGuard.current[i] += weights[i]
		// 严格大于才替换：权重相同时保持候选集原有顺序。
		if best < 0 || schedulerIndexGuard.current[i] > schedulerIndexGuard.current[best] {
			best = i
		}
	}
	schedulerIndexGuard.current[best] -= total
	schedulerIndexGuard.index++
	return ranked[best].candidate.ID
}

// schedulerWeightBase 返回池级加权基数。
//
// 取池内最大积分的一成（向下取整，至少为 1）。它与积分同阶但更小，
// 保证高积分账号明显多拿流量，同时低积分账号仍有稳定的承流份额。
//
// [参数] ranked：按积分降序排好的候选列表。
// [返回] 加权基数（恒为正整数）。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增。
func schedulerWeightBase(ranked []schedulerRankedCandidate) int64 {
	maxCredit := 0.0
	for _, item := range ranked {
		if item.hasCredit && item.credit > maxCredit {
			maxCredit = item.credit
		}
	}
	base := int64(maxCredit / 10)
	if base < 1 {
		base = 1
	}
	return base
}

// schedulerCandidateWeight 计算单个候选的轮询权重。
//
// 已知积分：积分 + 基数。未知积分：基数的十分之一（不足 1 时取 1）。
// 未知账号的权重恒小于任何已知积分账号，因此「积分高的优先」的
// 单调关系不被破坏。
//
// 积分为 0 的账号按最小权重 1 参与：宿主侧已用 isAuthBlockedForModel
// 把欠费账号（Unavailable / Quota.Exceeded 且未到恢复时间）挡在候选集外，
// 这里再压一层是防御——积分为 0 意味着没有可用额度，让它偶尔承流没有意义，
// 但保留正权重可避免它在恢复瞬间被硬排除导致的无谓抖动。
//
// [参数] item：候选及其积分；base：池级加权基数。
// [返回] 该候选的轮询权重（恒为正整数）。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增。
func schedulerCandidateWeight(item schedulerRankedCandidate, base int64) int64 {
	if !item.hasCredit {
		unknown := base / 10
		if unknown < 1 {
			unknown = 1
		}
		return unknown
	}
	if item.credit <= 0 {
		// 积分已耗尽：按最小权重参与，不与有额度的账号抢流量。
		return 1
	}
	weight := int64(item.credit) + base
	if weight < 1 {
		weight = 1
	}
	return weight
}

// schedulerPoolKey 计算候选池的账号集合指纹，用于判断权重镜像是否失效。
// [参数] ranked：候选列表。
// [返回] 由账号 ID 拼成的指纹字符串。
// 最近修改时间：2026-12-13 02:30:00；改动原因：新增。
func schedulerPoolKey(ranked []schedulerRankedCandidate) string {
	var builder strings.Builder
	for _, item := range ranked {
		builder.WriteString(item.candidate.ID)
		builder.WriteByte('\n')
	}
	return builder.String()
}

// schedulerRankedCandidate 是一个候选连同它的积分分组序号。
type schedulerRankedCandidate struct {
	candidate pluginapi.SchedulerAuthCandidate
	// group 是积分分组序号：分组按积分从高到低编号，同积分为同一组。
	group int
	// credit 是解析出的积分；hasCredit 为 false 表示积分未知。
	credit    float64
	hasCredit bool
	// tier 是该候选的调度档位，决定让位次序。
	//
	// 次序是「正常档 > 保活档 > 未知档」：
	//   - 正常档：已知积分且不低于保活线；
	//   - 保活档：已知积分但低于保活线（用户「低于 100 提前降权」的落点）；
	//   - 未知档：没有积分读数。
	//
	// 未知档排在保活档之后：已知 42 分仍优于完全没数据——缺数据的账号
	// 可能是健康号，也可能是刚耗尽的号，而保活档是确定知道余额不足。
	// 这与既有口径「已知积分优先于未知」一致。
	tier schedulerTier
}

// schedulerTier 是调度档位。
type schedulerTier int

const (
	// schedulerTierNormal 正常档：已知积分且不低于保活线。
	schedulerTierNormal schedulerTier = iota
	// schedulerTierPreserve 保活档：已知积分但低于保活线。
	schedulerTierPreserve
	// schedulerTierUnknown 未知档：没有积分读数。
	schedulerTierUnknown
	// schedulerTierDepleted 耗尽档：已知积分低于硬禁用线。
	//
	// 它与未知档必须分开：未知档可能是健康号（只是没取到读数），
	// 耗尽档是确定知道没有额度，不该承流。
	schedulerTierDepleted
)

// rankSchedulerCandidates 按积分把候选排成若干组，组序号越小积分越高。
//
// 无积分的候选统一排在最后，并归入同一组参与轮询。
//
// 同时按生效阈值给每个候选打上积分档位：保活档（积分介于硬禁用线与保活线
// 之间）在正常档候选存在时整体让位。积分未知的候选归入未知档——缺数据
// 不等于没钱，误降级会让健康号被无谓地排到最后。
//
// [参数] candidates：宿主下发的候选；credits：候选 ID 到积分的映射；thresholds：生效阈值。
// [返回] 排好序的候选列表。
// 最近修改时间：2026-12-14 00:12:00；改动原因：新增档位标注，保活档降权。
func rankSchedulerCandidates(candidates []pluginapi.SchedulerAuthCandidate, credits map[string]float64, thresholds creditThresholds) []schedulerRankedCandidate {
	ranked := make([]schedulerRankedCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		item := schedulerRankedCandidate{candidate: candidate, tier: schedulerTierUnknown}
		if credit, ok := credits[strings.TrimSpace(candidate.ID)]; ok {
			item.credit = credit
			item.hasCredit = true
			// 硬禁用线以下的账号不该出现在候选集里（宿主已按欠费过滤）；
			// 万一出现，归入耗尽档：确定没有额度，不该承流。
			if creditTierFor(strconv.FormatFloat(credit, 'f', -1, 64), thresholds) == creditTierDisabled {
				item.tier = schedulerTierDepleted
			} else if credit < thresholds.preserve {
				item.tier = schedulerTierPreserve
			} else {
				item.tier = schedulerTierNormal
			}
		}
		ranked = append(ranked, item)
	}

	// 按积分从高到低排序；同分保持候选集原有顺序，保证轮询顺序稳定。
	sortSchedulerRanked(ranked)

	// 给相同积分的候选编同一个组号，组号按积分降序递增。
	group := 0
	for i := range ranked {
		if i > 0 && (ranked[i].hasCredit != ranked[i-1].hasCredit || ranked[i].credit != ranked[i-1].credit) {
			group++
		}
		ranked[i].group = group
	}
	return ranked
}

// sortSchedulerRanked 按积分降序排序候选。
// [参数] ranked：待排序的候选列表，函数内就地排序。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func sortSchedulerRanked(ranked []schedulerRankedCandidate) {
	// 用插入排序保持稳定：候选集通常只有个位数，插入排序足够且不引入额外依赖。
	for i := 1; i < len(ranked); i++ {
		current := ranked[i]
		j := i - 1
		// 当前项积分严格高于前项时前插；相等不动，保持候选集原有顺序。
		for j >= 0 && schedulerCreditHigher(current, ranked[j]) {
			ranked[j+1] = ranked[j]
			j--
		}
		ranked[j+1] = current
	}
}

// schedulerCreditHigher 判断候选 a 的积分是否严格高于候选 b。
// 无积分的候选排在有积分的候选之后；两者都无积分时视为相等，保持原顺序。
// [参数] a：候选 a；b：候选 b。
// [返回] true 表示 a 应排在 b 前面。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func schedulerCreditHigher(a, b schedulerRankedCandidate) bool {
	if a.hasCredit != b.hasCredit {
		return a.hasCredit
	}
	return a.credit > b.credit
}

// schedulerCandidateDisabled 判断宿主下发的候选是否已被宿主标记为禁用。
// [参数] candidate：宿主调度候选。
// [返回] true 表示该候选禁用、不应承载流量。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func schedulerCandidateDisabled(candidate pluginapi.SchedulerAuthCandidate) bool {
	return strings.EqualFold(strings.TrimSpace(candidate.Status), "disabled")
}

// creditByAuthID 汇总各账号的积分余额，按宿主 auth ID 索引。
//
// 积分来自面板额度快照，快照键是宿主 auth_index；宿主 auth 列表同时给出
// ID 与 AuthIndex，据此把积分换算成候选 ID 口径。
// 任何一步读不到都返回空映射，调度器会退回宿主内建调度器。
// [参数] ctx：调用上下文。
// [返回] 候选 ID 到积分余额的映射。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func (m *Manager) creditByAuthID(ctx context.Context) map[string]float64 {
	out := map[string]float64{}
	if m == nil || m.bridge == nil {
		return out
	}
	entries, err := m.bridge.AuthList(ctx)
	if err != nil {
		debugTrace("scheduler credit mapping skipped: auth list failed: %v", err)
		return out
	}

	// 1. 先把磁盘快照灌入内存镜像，保证冷启动后立刻能读到积分。
	ensurePanelCacheLoaded()
	panelCache.mu.Lock()
	snapshots := make(map[string]*quotaSnapshot, len(panelCache.quota))
	for authIndex, snapshot := range panelCache.quota {
		snapshots[authIndex] = snapshot
	}
	panelCache.mu.Unlock()

	for _, entry := range entries {
		authIndex := strings.TrimSpace(entry.AuthIndex)
		authID := strings.TrimSpace(entry.ID)
		if authIndex == "" || authID == "" {
			continue
		}
		snapshot, ok := snapshots[authIndex]
		if !ok || snapshot == nil {
			continue
		}
		// 陈旧快照按未知处理，与 creditSnapshotFor 同一套门槛：
		// 面板快照每小时刷新，超过两轮没刷新说明数据已陈旧。
		// 用陈旧余额排档会让已签到回升的账号仍被判为低档。
		fetched, err := time.Parse(time.RFC3339, strings.TrimSpace(snapshot.FetchedAt))
		if err != nil || time.Since(fetched) > creditSnapshotMaxAge {
			continue
		}
		credit, ok := parseCreditValue(snapshot.Credit)
		if !ok {
			continue
		}
		out[authID] = credit
	}
	return out
}

// parseCreditValue 把积分字段解析成数值。
//
// 只接受纯数字形态（例如 "12097.519"）。带单位或说明文字的形态（例如
// 签到积分 "100 积分"）按未知处理：两种口径的量纲不同，混在一起排序没有
// 意义，按未知处理更安全。
// [参数] raw：积分原始字符串。
// [返回] 积分数值与是否解析成功。
// 最近修改时间：2026-12-12 20:40:00；改动原因：新增。
func parseCreditValue(raw string) (float64, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, false
	}
	if parsed < 0 {
		return 0, false
	}
	return parsed, true
}
