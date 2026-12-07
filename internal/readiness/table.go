// 上游就绪表：调度侧按批次主动查询，替代「重试碰运气」。
package readiness

import (
	"fmt"

	"gotask/internal/model"
)

// Pair 是就绪表里的一条记录：某上游某批次（分区/业务日期）是否已落库。
type Pair struct {
	Source string
	Batch  string
	Ready  bool
}

// Table 是上游就绪表的查询侧视图，由数据落库事务写入，调度器只读。
type Table struct {
	rows map[string]bool
}

// NewTable 从就绪记录建表。
func NewTable(pairs ...Pair) *Table {
	t := &Table{rows: map[string]bool{}}
	for _, p := range pairs {
		t.rows[key(p.Source, p.Batch)] = p.Ready
	}
	return t
}

func key(source, batch string) string { return source + "#" + batch }

// Mark 由上游落库事务调用，登记某批次就绪；重复登记保持幂等。
func (t *Table) Mark(source, batch string) {
	if t.rows == nil {
		t.rows = map[string]bool{}
	}
	t.rows[key(source, batch)] = true
}

// Ready 查单个上游批次是否就绪。
func (t *Table) Ready(source, batch string) bool {
	return t.rows[key(source, batch)]
}

// AllReady 查一个批次的全部上游是否到齐，返回第一个未就绪的上游（全部就绪返回空串）。
func (t *Table) AllReady(sources []string, batch string) (string, bool) {
	for _, s := range sources {
		if !t.Ready(s, batch) {
			return s, false
		}
	}
	return "", true
}

// Wait 在离散时钟上轮询就绪表，到齐即返回；超过 deadline 仍未到齐返回超时错误。
// now 给出当前时刻，step 为轮询间隔，clock 推进时间——调度器显式等待而不是盲目重跑任务。
func (t *Table) Wait(sources []string, batch string, now, deadline, step int, clock func(int) int) error {
	if step <= 0 {
		return fmt.Errorf("%w: 轮询间隔必须为正", model.ErrBadOption)
	}
	for {
		if _, ok := t.AllReady(sources, batch); ok {
			return nil
		}
		if now >= deadline {
			return model.ErrReadyTimeout
		}
		now = clock(step)
		if now > deadline {
			now = deadline
		}
	}
}
