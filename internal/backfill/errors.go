package backfill

import "errors"

// 分片台账 / 队列回查的哨兵错误。调用方用 errors.Is 判定，
// 以便把「重复投递且该批次已完成」当作正常跳过而不是失败。
var (
	// ErrShardAlreadyDone 该 (批次号, 分片键) 已完成；队列重复投递时按批次回查应跳过。
	ErrShardAlreadyDone = errors.New("分片在该批次下已完成")
	// ErrShardInFlight 该分片正被另一个消费者处理（并发投递）。
	ErrShardInFlight = errors.New("分片正在处理中")
	// ErrShardNotFound 台账中查无此分片。
	ErrShardNotFound = errors.New("分片台账无记录")
	// ErrControlStopped 暂停闸门在等待期间被上下文取消（通常是停机/热更流程主动取消）。
	ErrControlStopped = errors.New("回填暂停等待被取消")
)
