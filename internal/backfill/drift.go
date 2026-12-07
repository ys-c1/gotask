package backfill

// DriftStats 量化「只按行号切」在增量场景下的边界漂移，
// 以及业务键分片在顺序变化 / 快照增长下的可复算稳定性。
type DriftStats struct {
	// 插入漂移实验：S1 有 80 条；在位置 40 插入 20 条迟到记录得到 S2（100 条）；
	// 两次都按同一位置窗口 [30,59] 取片。
	WindowLo               int  `json:"window_lo"`
	WindowHi               int  `json:"window_hi"`
	S1WindowRecords        int  `json:"s1_window_records"`         // 30
	S2WindowRecords        int  `json:"s2_window_records"`         // 30
	WindowIntersection     int  `json:"window_intersection"`       // 同一业务键两边都在窗口内：10
	S1WindowDisplaced      int  `json:"s1_window_displaced"`       // S1 窗口中被挤出窗口的旧记录：20
	S2WindowInserted       int  `json:"s2_window_inserted"`        // S2 窗口中新插入的迟到记录：20
	RowWindowMeaningStable bool `json:"row_window_meaning_stable"` // 交集==S1窗口大小才稳定：false

	// 业务键可复算性实验。
	BizOrderIndependent     bool `json:"biz_order_independent"`      // 打乱输入顺序后桶映射不变
	BizStableAcrossGrowth   bool `json:"biz_stable_across_growth"`   // Base 与 Grown 中同一记录桶号一致
	BizRecomputeFromScratch bool `json:"biz_recompute_from_scratch"` // 独立重算的分片任务键集合一致
}

// DriftDemo 运行确定性漂移与可复算核对。
func DriftDemo(fx *Fixture) DriftStats {
	s1 := buildGrid([]string{fixtureTenantA, fixtureTenantB},
		[]string{fixtureDateD1, fixtureDateD2}, 20) // 2*2*20 = 80
	late := buildGrid([]string{fixtureTenantA}, []string{fixtureDateD3}, 20) // 20 条迟到的 12-03
	const insertAt = 40
	s2 := append(append([]Record(nil), s1[:insertAt]...), append(late, s1[insertAt:]...)...)

	win := Range{From: 30, To: 59}
	w1, _ := recordsInRange(s1, win)
	w2, _ := recordsInRange(s2, win)
	set1 := KeySet([]ShardTask{{Members: w1}})
	set2 := KeySet([]ShardTask{{Members: w2}})
	inter := 0
	for ks := range set2 {
		if _, ok := set1[ks]; ok {
			inter++
		}
	}
	st := DriftStats{
		WindowLo:               win.From,
		WindowHi:               win.To,
		S1WindowRecords:        len(w1),
		S2WindowRecords:        len(w2),
		WindowIntersection:     inter,
		S1WindowDisplaced:      len(w1) - inter,
		S2WindowInserted:       len(w2) - inter,
		RowWindowMeaningStable: inter == len(w1),
	}

	// 1) 顺序无关：把 Base 按固定仿射置换重排，记录→桶映射必须逐键相同。
	perm := affinePermuteRecords(fx.Base)
	m1 := bucketMap(fx.Base, FullKeySpec, BizBuckets)
	m2 := bucketMap(perm, FullKeySpec, BizBuckets)
	st.BizOrderIndependent = mapsEqual(m1, m2)

	// 2) 增长稳定：Base 中每条记录在 Grown 里重算桶号必须一致
	//    （Grown 只是在尾部追加，业务坐标不变）。
	mGrown := bucketMap(fx.Grown, FullKeySpec, BizBuckets)
	st.BizStableAcrossGrowth = true
	for k, b := range m1 {
		if mGrown[k] != b {
			st.BizStableAcrossGrowth = false
			break
		}
	}

	// 3) 独立复算：用 BizShardTasks 构造两次，ShardKey 集合一致
	//    （模拟入队方与消费方各自重算）。
	tA, _ := BizShardTasks(BatchFull1, fx.Base, FullKeySpec, BizBuckets)
	tB, _ := BizShardTasks(BatchFull1, fx.Base, FullKeySpec, BizBuckets)
	st.BizRecomputeFromScratch = shardKeySetEqual(tA, tB) && len(tA) > 0

	return st
}

// bucketMap 返回 完整业务键串 -> 桶号 的映射。
func bucketMap(records []Record, spec KeySpec, buckets int) map[string]int {
	out := make(map[string]int, len(records))
	for _, r := range records {
		b, err := spec.Bucket(r, buckets)
		if err != nil {
			panic(err)
		}
		out[KeyString(r)] = b
	}
	return out
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func shardKeySetEqual(a, b []ShardTask) bool {
	if len(a) != len(b) {
		return false
	}
	ma := make(map[string]bool, len(a))
	for _, t := range a {
		ma[t.ShardKey] = true
	}
	for _, t := range b {
		if !ma[t.ShardKey] {
			return false
		}
	}
	return true
}

// affinePermuteRecords 用与数据集大小互素的仿射置换重排记录（确定性、无随机）。
func affinePermuteRecords(records []Record) []Record {
	n := len(records)
	out := make([]Record, n)
	const a, b = 37, 11 // gcd(37, n) 对本台账 n=400：gcd(37,400)=1
	for i := 0; i < n; i++ {
		j := (a*i + b) % n
		out[j] = records[i]
	}
	return out
}
