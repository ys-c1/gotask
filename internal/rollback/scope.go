package rollback

// Field 描述回滚点必须记录的一个字段。
type Field struct {
	Key      string
	Meaning  string
	Required bool
}

// CapturedFields 是回滚点必须记录的字段集合（权威清单）。
//
// 圈定口径：迁移窗口内由迁移写入或改写的每一行，都必须在写入前落到一个
// 按批次、按事务的回滚点里；迁移前已存在且未被迁移触碰的行不需要落点。
// 插入行 BeforeImage 为 nil，回滚时删除；改写行保存原值，回滚时写回。
func CapturedFields() []Field {
	return []Field{
		{Key: "BatchID", Meaning: "批次号，按批次查询与问题定位的键", Required: true},
		{Key: "TxID", Meaning: "事务边界；一个回滚点只能属于一个事务", Required: true},
		{Key: "PointSeq", Meaning: "批内落点序号，保证回滚按落点逆序执行", Required: true},
		{Key: "RecordID", Meaning: "被改写行的主键，回滚时唯一定位目标行", Required: true},
		{Key: "BeforeImage", Meaning: "改写前的原值；nil 表示插入，回滚时删除", Required: true},
		{Key: "AfterChecksum", Meaning: "迁移写入值的 sha256，用于发现落点后的数据漂移", Required: true},
		{Key: "CapturedAt", Meaning: "落点时刻，必须早于事务提交时刻", Required: true},
	}
}
