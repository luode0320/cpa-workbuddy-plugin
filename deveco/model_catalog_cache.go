package main

// cachedModelSpecs 返回已缓存的最完整一份模型清单。
//
// [参数] 无。
// [返回] []modelSpec 模型清单；没有缓存时为空切片。
// 最近修改时间：2026-12-13 19:35:00；改动原因：新增思考判定所需的缓存读取。
func cachedModelSpecs() []modelSpec {
	specs, ok := widestCachedModels()
	if !ok {
		return nil
	}
	return specs
}
