package freeguard

import "errors"

// ErrFreeRevoked 表示请求的目标模型「曾经被确认零倍率、现在已不免费」。
//
// 刻意做成哨兵错误：调用方可以用 errors.Is 判断，进而决定是返回 409
// 还是 4xx —— 这是配置问题，不是上游故障，不该触发换号重试。
var ErrFreeRevoked = errors.New("免费模型已失效")
