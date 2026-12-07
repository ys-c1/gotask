package main

import (
	"fmt"

	"gotask/internal/eventqueue"
	"gotask/internal/replay"
)

func main() {
	s := replay.DefaultScenario()
	fmt.Printf("场景：总单元=%d 分片=%d 每片=%d 崩溃点=第%d单元（已完成%d，占%.1f%%），每单元%dms\n",
		s.Total, s.Shards(), s.Chunk, s.CrashAt, s.Completed(), float64(s.Completed())*100/float64(s.Total), s.UnitMS)

	fmt.Println("\n== 有落地 vs 无落地 ==")
	for _, r := range s.Compare() {
		fmt.Printf("%-32s 第二轮=%5d 重复=%5d 重复/两轮实际=%6.2f%% 重复/两轮名义=%6.2f%% 耗时=%6dms 行数=%d\n",
			r.Name, r.SecondWork, r.Duplicate, r.DuplicateRatio*100, r.TwoPassShare*100, r.DurationMS, r.Rows)
	}

	fmt.Println("\n== 少存一个字段的代价（相对完整字段集）==")
	var base int
	for i, r := range s.Ablation() {
		if i == 0 {
			base = r.SecondWork
		}
		fmt.Printf("%-24s 第二轮=%5d 多跑=%5d 多耗时=%6dms 重复占比=%6.2f%% 行数=%3d %s\n",
			r.Name, r.SecondWork, r.SecondWork-base, r.DurationMS, r.DuplicateRatio*100, r.Rows, r.Note)
	}

	fmt.Println("\n== 崩溃点敏感度 ==")
	for _, r := range s.Sensitivity([]float64{0.3, 0.4, 0.5, 0.6, 0.7, 0.75}) {
		fmt.Printf("%-10s 重复/两轮名义=%6.2f%% 重复/两轮实际=%6.2f%% 第二轮=%5d 重复=%5d  %s\n", r.Name, r.TwoPassShare*100, r.DuplicateRatio*100, r.SecondWork, r.Duplicate, r.Note)
	}

	fmt.Println("\n== 反复重启（每次最多推进 2950 单元，最多试 4 次，共 10000 单元）==")
	show := func(name string, w, d, done int, finished bool) {
		state := "未跑完，进度停住"
		if finished {
			state = "已跑完"
		}
		fmt.Printf("%-10s 实际处理=%6d 重复=%5d 最终进度=%5d %s\n", name, w, d, done, state)
	}
	noneW, noneD, noneDone, noneFin := s.Chronic(2950, 4, replay.Fields{})
	shardW, shardD, shardDone, shardFin := s.Chronic(2950, 4, replay.Fields{Schema: true, Batch: true, Shard: true, State: true, Data: true, Attempts: true, UpdatedAt: true})
	fullW, fullD, fullDone, fullFin := s.Chronic(2950, 4, replay.FullFields())
	show("无落地", noneW, noneD, noneDone, noneFin)
	show("按分片", shardW, shardD, shardDone, shardFin)
	show("分片+游标", fullW, fullD, fullDone, fullFin)

	fmt.Println("\n== 按批次清理 ==")
	c := replay.CleanupDemo(12, 20)
	fmt.Printf("12 个批次 × 20 分片：清理前 %d 行；删 1 个批次后 %d 行；按时间只留 2 个批次后 %d 行\n",
		c.RowsBefore, c.RowsOne, c.RowsOld)

	fmt.Println("\n== 版本识别 ==")
	for _, v := range replay.VersionMatrix() {
		fmt.Printf("写入 %-3s 读到 %-3s → %-12s 载入=%d 跳过=%d → %s\n", v.Written, v.Reader, v.State, v.Records, v.Skipped, v.Action)
	}

	fmt.Println("\n== 事件按业务时间重排 ==")
	q := eventqueue.New()
	// 到达顺序：业务时间 30(到达最晚)、10、20
	for _, it := range []eventqueue.Item{
		{Key: "e3", Topic: "order.paid", BizTime: 30, ArrivedAt: 100, Priority: 0},
		{Key: "e1", Topic: "order.paid", BizTime: 10, ArrivedAt: 101, Priority: 0},
		{Key: "e2", Topic: "order.paid", BizTime: 20, ArrivedAt: 102, Priority: 5},
	} {
		if _, err := q.Push(it); err != nil {
			fmt.Println("入队失败:", err)
		}
	}
	for _, it := range q.Sorted() {
		fmt.Printf("出队 %s 业务时间=%d 优先级=%d 到达=%d 迟到=%d\n", it.Key, it.BizTime, it.Priority, it.ArrivedAt, q.Late(it))
	}
}
