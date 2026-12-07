package backfill

// SpecAudit 是对候选分片键规格的静态唯一性审计。
type SpecAudit struct {
	SpecName            string
	Fields              []string
	InputRows           int // 被审计的记录条数
	DistinctKeys        int // 候选键投影后的不同键数
	RedundantRows       int // InputRows - DistinctKeys：按该键审计出的冗余/重复条数
	CollisionKeyGroups  int // 投影键下挂了多个不同完整业务身份的键组数
	CollisionIdentities int // 卷入撞键的不同完整业务身份数
}

// AuditSpec 在 records 上按 spec 投影审计键的区分度。
//
// 口径与真实数据库唯一索引一致：候选键相同即视为同一槽位。
// 完整规格下每条记录的投影键就是完整业务键，RedundantRows=0；
// 每删掉一个必含字段，键空间基数塌缩，RedundantRows 单调上升。
func AuditSpec(records []Record, spec KeySpec) SpecAudit {
	ckToFull := make(map[string]map[string]struct{})
	for _, r := range records {
		ck := spec.Project(r)
		fk := KeyString(r)
		g, ok := ckToFull[ck]
		if !ok {
			g = make(map[string]struct{})
			ckToFull[ck] = g
		}
		g[fk] = struct{}{}
	}
	a := SpecAudit{
		SpecName:     spec.Name(),
		Fields:       spec.Fields(),
		InputRows:    len(records),
		DistinctKeys: len(ckToFull),
	}
	a.RedundantRows = a.InputRows - a.DistinctKeys
	for _, fulls := range ckToFull {
		if len(fulls) > 1 {
			a.CollisionKeyGroups++
			a.CollisionIdentities += len(fulls)
		}
	}
	return a
}

// SpecReplay 是把同一有序记录流按候选键做 Upsert 收敛的结果。
type SpecReplay struct {
	SpecName                string
	RowsAfterUpsert         int   // 收敛后槽位数（= distinct 候选键）
	Sum                     int64 // 收敛后各槽 Metric 之和
	SameIdentityOverwrites  int   // 命中同一完整身份的覆盖（真实重跑/重叠，键正确收敛）
	CrossIdentityOverwrites int   // 命中另一完整身份的覆盖（缺字段导致的误并）
	LostIdentities          int   // 被粗键合并掉、最终没有胜出槽位的业务身份数
	DistinctFullIdentity    int   // 输入中不同完整业务身份数
}

// ReplayBySpec 模拟「按候选键建唯一约束 + Upsert」回放记录流：
// 每个候选键槽位记录当前胜出的完整业务身份；后写覆盖前写。
// 它同时给出两类后果：同身份重复被正确收敛（SameIdentityOverwrites），
// 不同身份被残缺键撞在一起互相覆盖（CrossIdentityOverwrites + LostIdentities）。
func ReplayBySpec(records []Record, spec KeySpec) SpecReplay {
	slotFull := make(map[string]string) // 候选键 -> 胜出完整业务键
	sum := make(map[string]int64)
	fullIDs := make(map[string]struct{})
	var same, cross int
	for _, r := range records {
		fk := KeyString(r)
		fullIDs[fk] = struct{}{}
		ck := spec.Project(r)
		if prev, ok := slotFull[ck]; ok {
			if prev == fk {
				same++
			} else {
				cross++
			}
		}
		slotFull[ck] = fk
		sum[ck] = r.Metric // Upsert：同槽覆盖为本次值（标准样本 Metric 恒定为 1）
	}
	var total int64
	for _, v := range sum {
		total += v
	}
	rep := SpecReplay{
		SpecName:                spec.Name(),
		RowsAfterUpsert:         len(slotFull),
		Sum:                     total,
		SameIdentityOverwrites:  same,
		CrossIdentityOverwrites: cross,
		DistinctFullIdentity:    len(fullIDs),
	}
	// 每个完整身份只投影到一个候选键，故胜出身份数 = 槽位数；
	// 其余身份在撞键组中被覆盖丢失。
	rep.LostIdentities = rep.DistinctFullIdentity - rep.RowsAfterUpsert
	if rep.LostIdentities < 0 {
		rep.LostIdentities = 0
	}
	return rep
}

// AblationRow 是字段缺失消融表的一行（审计 + 回放双口径）。
type AblationRow struct {
	Spec                   string   `json:"spec"`
	Fields                 []string `json:"fields"`
	DistinctKeys           int      `json:"distinct_keys"`
	RedundantRows          int      `json:"redundant_rows"`  // 少字段时审计出的重复/撞键条数
	RedundantRatio         float64  `json:"redundant_ratio"` // RedundantRows / N
	CollisionKeyGroups     int      `json:"collision_key_groups"`
	RowsAfterUpsert        int      `json:"rows_after_upsert"`
	SumAfterUpsert         int64    `json:"sum_after_upsert"`
	CrossIdentityOverwrite int      `json:"cross_identity_overwrite"`
	LostIdentities         int      `json:"lost_identities"`
}

// Ablation 在标准 400 条台账上跑「完整键 + 逐字段剔除」四组规格，
// 返回确定性消融表（顺序固定）。
func Ablation(fx *Fixture) []AblationRow {
	specs := []KeySpec{
		FullKeySpec,
		mustLeaveOut(FieldTenant),
		mustLeaveOut(FieldDate),
		mustLeaveOut(FieldBizID),
	}
	rows := make([]AblationRow, 0, len(specs))
	n := len(fx.Base)
	for _, s := range specs {
		aud := AuditSpec(fx.Base, s)
		rep := ReplayBySpec(fx.Base, s)
		rows = append(rows, AblationRow{
			Spec:                   s.Name(),
			Fields:                 s.Fields(),
			DistinctKeys:           aud.DistinctKeys,
			RedundantRows:          aud.RedundantRows,
			RedundantRatio:         float64(aud.RedundantRows) / float64(n),
			CollisionKeyGroups:     aud.CollisionKeyGroups,
			RowsAfterUpsert:        rep.RowsAfterUpsert,
			SumAfterUpsert:         rep.Sum,
			CrossIdentityOverwrite: rep.CrossIdentityOverwrites,
			LostIdentities:         rep.LostIdentities,
		})
	}
	return rows
}

func mustLeaveOut(field string) KeySpec {
	s, err := LeaveOneOut(field)
	if err != nil {
		panic(err) // 字段名都是编译期固定的常量
	}
	return s
}
