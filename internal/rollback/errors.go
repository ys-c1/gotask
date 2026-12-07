package rollback

import "errors"

// 本包错误。
//
// 回滚点的失败模式只有四类：没有点、点不全、跨事务、点后漂移。工程上把它们
// 都做成显式错误，而不是在回滚时静默跳过——静默跳过正是事故里「数据直接丢了」
// 却没人发现的原因。
var (
	// ErrMissingPoint 回滚目标没有回滚点，或批次未登记。
	ErrMissingPoint = errors.New("该批数据没有回滚点")
	// ErrBadPoint 回滚点登记非法（无批次号、无记录主键、晚于提交时刻）。
	ErrBadPoint = errors.New("回滚点登记非法")
	// ErrUnsequenced 同一提交内多行的落点序号不严格递增，回滚顺序不可复现。
	ErrUnsequenced = errors.New("批内落点序号不严格递增")
	// ErrCrossTx 批次跨越事务边界，不能整体退回，只能按事务分段退回。
	ErrCrossTx = errors.New("批次跨事务，不能整体回滚")
	// ErrDrift 落点后数据被改过，按原点退回会覆盖落点之后的写入。
	ErrDrift = errors.New("落点后数据发生漂移")
)
