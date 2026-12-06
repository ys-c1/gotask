package lock

import (
	"fmt"

	"gotask/internal/model"
)

// Bounds 划出租期可用区间 [min, max]（单位与时钟一致）。
// min = renewEvery + maxPause：续期最坏迟到 maxPause，租期短于此会被误抢。
// max = maxRecover：可容忍的崩溃恢复耗时，租期长于此崩溃后等待过久。
func Bounds(renewEvery, maxPause, maxRecover int) (min, max int, err error) {
	if renewEvery <= 0 || maxPause < 0 || maxRecover <= 0 {
		return 0, 0, model.ErrBadOption
	}
	min = renewEvery + maxPause
	if min > maxRecover {
		return 0, 0, fmt.Errorf("%w: 租期区间为空，下界 %d 超过可容忍恢复耗时 %d",
			model.ErrBadOption, min, maxRecover)
	}
	return min, maxRecover, nil
}

// Check 核对租期 lease 落在区间的表现：
// falsePreempt 为真表示续期可能晚于到期，会被误抢；
// recoverWait 是崩溃恢复耗时，即租期本身——崩溃后要等租期到期才有人接手。
func Check(lease, renewEvery, maxPause int) (falsePreempt bool, recoverWait int) {
	return lease < renewEvery+maxPause, lease
}
