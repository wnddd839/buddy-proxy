package freeguard

// Model 是 freeguard 对编目最小依赖的本地镜像。
//
// 不直接 import internal/models 是刻意的：freeguard 会被 gateway 与
// invariant 两边使用，若它反向依赖 models 会形成
// models → freeguard → models 的循环。
//
// 调用方负责把 models.Model 转成这个结构（见 gateway 里的适配函数）。
type Model struct {
	ModelID          string
	CreditMultiplier *float64
}
