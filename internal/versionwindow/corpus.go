package versionwindow

import (
	"fmt"
	"os"
	"path/filepath"
)

// 语料标定常量。题面只给出锚点“解析错位占比一成六”和定性的 v2/v3 字段分歧，
// 没有给记录数与码值分布。这里按线上查验同口径重建一份**确定性**语料：
// 默认 N=1000，每 100 条中有 ConflictPerHundred=16 条落在 v2/v3 语义对调的
// 状态码 {1,2} 上，因此冲突记录恰为 160 条，双解码器实跑错位率 = 160/1000
// = 16.0%，与题面锚点逐位对齐。其余 840 条使用两版语义一致的码值 {0,3}。
//
// 这不是“把 16% 写死进结果”：错位条数由 ParseV2/ParseV3 对真实 GTDW 字节
// 逐条解码、比较规范含义后计算，测试对该计算结果做断言。
const (
	// DefaultCorpusSize 是标准查验语料条数。
	DefaultCorpusSize = 1000
	// DefaultConflictPerHundred 是每百条中跨语义断点的记录数（一成六）。
	DefaultConflictPerHundred = 16
	// DefaultSeed 保留给需要随机化的扩展字段；本语料的关键结构由下标规则决定，
	// 不依赖随机数，因此任何人重跑都得到逐字节相同的文件。
	DefaultSeed int64 = 20261208

	// CorpusFileName 是写出的标准数据文件名（文件头 schema=v3）。
	CorpusFileName = "orders-v3.gtdw"
)

// Dataset 是一份确定性查验数据。
type Dataset struct {
	N                  int
	ConflictPerHundred int
	ConflictCount      int // 落在语义对调码上的记录数
	Records            []Record
	Raw                []byte // 编码后的完整 GTDW 文件字节（头=v3）
}

// BuildDataset 生成标准语料并编码为头版本 v3 的 GTDW 字节。
// conflictPerHundred 取 0..100；n 必须为正。
func BuildDataset(n, conflictPerHundred int) (*Dataset, error) {
	if n <= 0 {
		return nil, fmt.Errorf("versionwindow: 语料条数必须为正，得到 %d", n)
	}
	if conflictPerHundred < 0 || conflictPerHundred > 100 {
		return nil, fmt.Errorf("versionwindow: conflictPerHundred 必须在 [0,100]，得到 %d",
			conflictPerHundred)
	}
	records := make([]Record, 0, n)
	conflict := 0
	for i := 0; i < n; i++ {
		isConflict := i%100 < conflictPerHundred
		var state byte
		if isConflict {
			conflict++
			// 冲突码在 {1,2} 间按下标交替：raw=1 与 raw=2 各占一半，
			// 两种码在 v2/v3 表下都恰好对调含义。
			if i%2 == 0 {
				state = 1
			} else {
				state = 2
			}
		} else {
			// 一致码 {0=待处理, 3=已失败}，两版含义相同。
			if i%2 == 0 {
				state = 0
			} else {
				state = 3
			}
		}
		records = append(records, Record{
			ID:     uint32(i + 1),
			State:  state,
			Metric: int32((i*37 + 11) % 1000), // 稳定的确定性计数，两版都按同一单位解释
		})
	}
	raw, err := EncodeFile(SchemaVersionV3, records)
	if err != nil {
		return nil, fmt.Errorf("编码语料失败: %w", err)
	}
	return &Dataset{
		N:                  n,
		ConflictPerHundred: conflictPerHundred,
		ConflictCount:      conflict,
		Records:            records,
		Raw:                raw,
	}, nil
}

// WriteDatasetFile 把语料以原子方式写入 dir/CorpusFileName，返回最终路径。
func WriteDatasetFile(dir string, ds *Dataset) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, CorpusFileName)
	if err := AtomicWriteFile(path, func(w *os.File) error {
		_, err := w.Write(ds.Raw)
		return err
	}); err != nil {
		return "", fmt.Errorf("写语料文件失败: %w", err)
	}
	return path, nil
}
