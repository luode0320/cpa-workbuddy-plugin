package main

// model_specs.go 把上游模型配置转成对外公布的模型规格。
//
// 只有可信分组才广播上游声称的上下文与输出上限，其它分组留 0 表示未知。
//
// 最近修改时间：2026-12-13 23:00:00；改动原因：新增，分组感知的规格生成。

import (
	"strings"
)

// modelSpecTrustedGroup 是唯一允许广播上游声称上下文的内层分组。
const modelSpecTrustedGroup = "mep"

// specFromGroupEntry 按分组把一条上游配置转成内部模型描述。
//
// [参数] group 内层分组名；entry 上游模型配置。
// [返回] modelSpec：内部模型描述。
// 最近修改时间：2026-12-13 23:00:00；改动原因：新增，分组感知的规格生成。
func specFromGroupEntry(group string, entry modelConfigEntry) modelSpec {
	spec := specFromEntry(entry)
	if spec.modelID == "" {
		return spec
	}
	if !groupTrustedForSpecs(group) {
		spec.contextLength = 0
		spec.outputLimit = 0
	}
	return spec
}

// groupTrustedForSpecs 判断该分组的上下文与输出声称值是否可信。
//
// [参数] group 内层分组名。
// [返回] bool：是否可信。
// 最近修改时间：2026-12-13 23:00:00；改动原因：新增，分组可信度判定。
func groupTrustedForSpecs(group string) bool {
	return strings.EqualFold(strings.TrimSpace(group), modelSpecTrustedGroup)
}
