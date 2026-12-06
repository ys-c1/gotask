package clock

// Point 是一个必须使用统一时间源的判定点。
type Point struct {
	ID   string // 稳定标识
	Func string // 判定函数
	File string // 代码位置
	Why  string // 用本地时间时的误判后果
}

// Points 圈定必须使用统一时间源的判定点集合。
// 这些判定点都把“一个节点写入的时刻”与“另一个节点读取的当前时刻”
// 放在同一比较里，取时源不一致就会产生互相矛盾的判定。
// 遗漏其中任何一个的误判次数见 skew_test.go 的核对。
var Points = []Point{
	{ID: "schedule.missed", Func: "schedule.Missed/Plan", File: "internal/schedule/schedule.go",
		Why: "补跑轮次随取时节点漂移，漏跑或重复跑"},
	{ID: "schedule.next", Func: "schedule.NextAt", File: "internal/schedule/schedule.go",
		Why: "到期触发判定不一致，任务被提前或延后触发"},
	{ID: "event.dedup", Func: "event.Dedup.Seen", File: "internal/event/event.go",
		Why: "去重窗口随节点偏差伸缩，事件被误丢或重复处理"},
	{ID: "event.drop", Func: "event.Drop", File: "internal/event/event.go",
		Why: "过期判定错位，未过期事件被丢弃、过期事件被保留"},
	{ID: "gate.timeout", Func: "gate.Machine.Tick", File: "internal/gate/gate.go",
		Why: "审批超时提前或滞后，闸门状态在节点间不一致"},
	{ID: "quota.pick", Func: "quota.Pick", File: "internal/quota/quota.go",
		Why: "快照时间戳跨节点比较，选错恢复点"},
}

// 不在集合内的取时处及其原因：
//   - retry.Delays / retry.Budget：只算退避间隔与次数，间隔由单调时钟承载，
//     不做跨节点时刻比较；
//   - dag 包：拓扑与补偿不含时间判定；
//   - 日志、指标、展示：用墙上时钟，不参与判定。
