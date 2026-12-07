package main

import (
	"fmt"

	"gotask/internal/migration"
)

// runMigrationDemo 并排运行两版迁移仿真，打印半迁移占比与标记核对结果。
func runMigrationDemo() {
	const (
		seed   = 20261208
		trials = 800
		n      = 200
	)
	q := migration.CalibrateQ(seed, trials, n, 0.21)
	bad := migration.Simulate(seed, trials, n, q, false)
	good := migration.Simulate(seed, trials, n, q, true)

	fmt.Println("== 数据迁移两版对照（同种子、同崩溃概率、同行数，读者在每个重启点读全量）==")
	fmt.Printf("行数/批=%d 实验数=%d 标定每轮崩溃概率 q=%.4f\n\n", n, trials, q)

	fmt.Println("【无切换点版】")
	fmt.Printf("  半迁移实验占比   : %.2f%%（观测口径 21%%）\n", bad.HalfRate*100)
	fmt.Printf("  重启点半迁移条数合计: %d 行次（每批 200 行全落在无判定点口径内）\n", bad.TotalHalfRows)
	fmt.Printf("  读者跨版本混读   : %d 行次，其中读到半成品 v2 %d 行次\n\n", bad.TotalMixedRead, bad.UnsafeReadsV2)

	fmt.Println("【有原子切换点版】")
	fmt.Printf("  半迁移实验占比   : %.2f%%（物理中间态同量级，但对读者不可见）\n", good.HalfRate*100)
	fmt.Printf("  重启点半迁移条数合计: %d 行次\n", good.TotalHalfRows)
	fmt.Printf("  读者跨版本混读   : %d 行次\n", good.TotalMixedRead)
	fmt.Printf("  安全回退 v1 读取 : %d 行次\n", good.AllReadV1)
	fmt.Printf("  标记与数据对不上 : %d 次\n\n", good.MarkerFaults)

	fmt.Println("【切换点必须落地的标记集合（七个字段，同一事务提交）】")
	for _, m := range migration.RequiredMarkers {
		fmt.Printf("  - %s\n", m)
	}

	// 单案核对：第 40 个事务崩溃后，标记缺失时的半迁移条数。
	db := migration.NewDB(n)
	migration.MigrateOnce(db, n, true, 40, "mig-001", 1)
	v1, v2 := migration.HalfMigratedRows(db)
	fmt.Println("\n【标记缺失核对（第 40 个回填事务崩溃后重启）】")
	fmt.Printf("  物理半迁移: v1 残留 %d 行 + v2 新写 %d 行 = %d 行（一批共 %d 行）\n", v1, v2, v1+v2, n)
	migration.MarkerMissing(db)
	ver, err := migration.ReadVersion(db, n, true)
	fmt.Printf("  抹掉标记后读者路由: %s, err=%v（安全回退 v1，混读 0 行）\n", ver, err)
}
