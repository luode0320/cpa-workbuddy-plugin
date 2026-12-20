package main

// recordFailureScoped 按给定维度记录一次失败。
//
// 维度决定冷却范围：账号级冷却整号，账号乘模型级只冷却该模型。
// 不记账的维度（请求本身错误）直接返回 false。
//
// [参数] authID 账号标识；model 上游模型名，可为空；scope 记账维度。
// [返回] bool 是否已写入冷却。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 账号乘模型失败记录入口。
func recordFailureScoped(authID, model string, scope failureScope) bool {
	if !scope.recordsCooldown() {
		return false
	}
	if scope == failureScopeAuthModel && model != "" {
		recordModelFailure(authID, model)
		return true
	}
	recordAccountFailure(authID, model)
	return true
}

// recordSuccessScoped 记录一次成功，清零该账号的连续失败与冷却。
//
// [参数] authID 账号标识；model 上游模型名，可为空。
// [返回] 无。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 成功清零入口。
func recordSuccessScoped(authID, model string) {
	_ = model
	clearFailures(authID)
}

// accountRoutable 判定账号是否可以被路由选中。
//
// [参数] authID 账号标识；model 上游模型名。
// [返回] bool 是否可路由。
// 最近修改时间：2026-12-20 22:40:00；改动原因：新增 Loomy 路由可用性判定。
func accountRoutable(authID, model string) bool {
	return !isModelCoolingDown(authID, model)
}
