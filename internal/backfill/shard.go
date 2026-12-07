package backfill

import (
	"fmt"

	"gotask/internal/model"
)

// ShardTask 是队列里的一个分片消息，也是台账的登记对象。
//
// 唯一身份是二元组 (BatchID, ShardKey)：
//   - BatchID 是回填批次号（一次回填动作的稳定身份，如 BF-20261207-FULL），
//     队列消费者必须按批次号回查台账，才能发现重复投递 / 重复算过；
//   - ShardKey 是分片在键空间里的稳定标识：业务键版由业务坐标确定性派生
//     （同一段数据在任意批次得到同一 ShardKey），行号版是位置区间串。
//
// Members 是该分片在本内存骨架中的成员记录；真实系统里消息只带边界/桶号，
// worker 用同一套纯函数回查数据源（可复算），Members 仅用于确定性回放与测试。
type ShardTask struct {
	BatchID  string   // 回填批次号
	ShardKey string   // 分片键（批次内唯一；业务键版跨批次稳定）
	ShardID  int      // 桶号或片序号，仅用于展示/日志
	Kind     string   // "biz"（业务键版）或 "row"（行号版）
	Range    *Range   // 行号版的位置闭区间；业务键版为 nil
	Members  []Record // 分片成员（回放载荷）
}

// Batch 号常量：标准事故轨迹的两轮回填。
const (
	BatchFull1 = "BF-20261207-FULL" // 首轮全量回填（T1 快照 400 条）
	BatchIncr2 = "BF-20261208-INCR" // 次日增量/补窗回填（T2 快照 500 条）
)

// BizBuckets 是业务键版切分的桶数（随业务增长可扩容；桶号只做均摊，
// 不参与记录身份，扩桶时按 KeySpec 重新映射即可复算）。
const BizBuckets = 8

// RowShardTasks 用现状行号切法把有序快照 [0,len(ordered)) 按 chunk 切段，
// 产出批次 batchID 的分片。每个分片的键是位置区间串——它不含任何业务字段，
// 因此两个批次的区间即使数值相同，也无法说明指向同一段业务数据。
func RowShardTasks(batchID string, ordered []Record, chunk int) ([]ShardTask, error) {
	p, err := NewPlan(len(ordered), chunk)
	if err != nil {
		return nil, err
	}
	ranges := p.Chunks()
	tasks := make([]ShardTask, 0, len(ranges))
	for i, rng := range ranges {
		members, err := recordsInRange(ordered, rng)
		if err != nil {
			return nil, err
		}
		r := rng
		tasks = append(tasks, ShardTask{
			BatchID:  batchID,
			ShardKey: RowRangeKey(rng),
			ShardID:  i,
			Kind:     "row",
			Range:    &r,
			Members:  members,
		})
	}
	return tasks, nil
}

// RowWindowTasks 按显式位置区间切一段窗口（用于复现事故中第二轮的重叠窗口）。
// 区间按 ordered 快照的行号解释；越界返回参数错误。
func RowWindowTasks(batchID string, ordered []Record, ranges []Range) ([]ShardTask, error) {
	tasks := make([]ShardTask, 0, len(ranges))
	for i, rng := range ranges {
		if rng.From < 0 || rng.To < rng.From || rng.To >= len(ordered) {
			return nil, fmt.Errorf("%w: 行号区间 %v 超出快照长度 %d",
				model.ErrBadOption, rng, len(ordered))
		}
		members := append([]Record(nil), ordered[rng.From:rng.To+1]...)
		r := rng
		tasks = append(tasks, ShardTask{
			BatchID:  batchID,
			ShardKey: RowRangeKey(rng),
			ShardID:  i,
			Kind:     "row",
			Range:    &r,
			Members:  members,
		})
	}
	return tasks, nil
}

// recordsInRange 返回有序快照中闭区间 rng 对应的记录副本。
func recordsInRange(ordered []Record, rng Range) ([]Record, error) {
	if rng.From < 0 || rng.To < rng.From || rng.To >= len(ordered) {
		return nil, fmt.Errorf("%w: 行号区间 %v 超出快照长度 %d",
			model.ErrBadOption, rng, len(ordered))
	}
	return append([]Record(nil), ordered[rng.From:rng.To+1]...), nil
}

// BizShardTasks 用 KeySpec 的确定性哈希把 scope 记录分到 buckets 个桶，
// 每个非空桶产出一个队列分片。分片键只由规格指纹与桶号决定，
// 与批次号无关：同一条业务记录在 B1/B2、在任意重算中都落入同一 ShardKey。
//
// 桶内成员顺序按输入顺序稳定保留；输出按桶号升序，保证任务列表可复现。
func BizShardTasks(batchID string, scope []Record, spec KeySpec, buckets int) ([]ShardTask, error) {
	if buckets <= 0 {
		return nil, fmt.Errorf("%w: 分片桶数必须为正", model.ErrBadOption)
	}
	groups := make(map[int][]Record, buckets)
	for _, r := range scope {
		b, err := spec.Bucket(r, buckets)
		if err != nil {
			return nil, err
		}
		groups[b] = append(groups[b], r)
	}
	tasks := make([]ShardTask, 0, buckets)
	for b := 0; b < buckets; b++ {
		members := groups[b]
		if len(members) == 0 {
			continue // 空桶不产片；桶号 b 仍是稳定坐标
		}
		tasks = append(tasks, ShardTask{
			BatchID:  batchID,
			ShardKey: fmt.Sprintf("gotask-bizshard:%s:k%d:b%02d", spec.Code(), buckets, b),
			ShardID:  b,
			Kind:     "biz",
			Members:  append([]Record(nil), members...),
		})
	}
	return tasks, nil
}

// KeySet 返回任务集合覆盖的完整业务键集合（按 BizKey.String）。
func KeySet(tasks []ShardTask) map[string]BizKey {
	out := make(map[string]BizKey)
	for _, t := range tasks {
		for _, r := range t.Members {
			k := KeyOf(r)
			out[k.String()] = k
		}
	}
	return out
}

// OverlapKeys 返回两组分片任务在完整业务键空间上的交集键串。
// 这是「边界重叠了多少同一段数据」的直接度量——与切分方式无关，
// 只看每条业务记录的稳定身份。
func OverlapKeys(a, b []ShardTask) []string {
	sa := KeySet(a)
	var out []string
	for ks := range KeySet(b) {
		if _, ok := sa[ks]; ok {
			out = append(out, ks)
		}
	}
	// 排序保证输出确定性（报告/JSON/测试可逐位复现）。
	sortStrings(out)
	return out
}

// UnionKeys 返回两组任务覆盖的并集键串（有序）。
func UnionKeys(a, b []ShardTask) []string {
	m := KeySet(a)
	for ks := range KeySet(b) {
		m[ks] = BizKey{}
	}
	out := make([]string, 0, len(m))
	for ks := range m {
		out = append(out, ks)
	}
	sortStrings(out)
	return out
}

// sortStrings 是小工具，避免在每个文件引入 sort 又只用一次。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}
