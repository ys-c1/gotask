// Package versionwindow 解决“同一份数据被多个并行任务按不同结构版本解析”的
// 版本窗口约束与事务回滚问题。
//
// 场景（题面）：两个任务并行读同一份数据，一个按结构版本 v2 解析，一个按 v3
// 解析；共享字段 state 的编码含义在 v2→v3 之间发生了语义对调（v2 的
// 1=Running/2=Succeeded 在 v3 中变成 1=Succeeded/2=Running）。版本窗口没有约束
// 时，v2 读端会把冲突码记录静默解成相反含义，确定性语料上的解析错位占比为
// 16%（160/1000）。
//
// 本包提供四件可执行、可测试的东西：
//
//   - GTDW 数据文件格式：版本号写在**文件头** Header.SchemaVersion（权威），
//     带 HeaderCRC32 与 PayloadCRC32，记录定长且每条带 RecordCRC；
//   - v2/v3 两套字段语义表与真实解码器，以及按文件头分派的权威解码；
//   - 按文件头 + 语义断点图推导的版本窗口跨度区间，以及跨度两端
//     （锁窗紧端 w=0 / 不锁宽端 w=1）并行度与错位条数的差值核对；
//   - 读到一半失败即可回滚的读事务 SnapshotStore/ReadTx 与原子文件写入，
//     任何时刻并发读端只能看到完整的旧快照或完整的新快照，不会看到半新半旧。
//
// 版本号顺序复用 internal/dataversion.Version（主版本代际），不另造比较规则。
package versionwindow

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// 格式常量。
const (
	// Magic 是 GTDW（Gotask Data Window）容器魔数。
	Magic = "GTDW"

	// ContainerVersion1 是容器头格式版本（头部布局本身的版本）。
	ContainerVersion1 uint16 = 1

	// SchemaVersionV2 / SchemaVersionV3 是载荷结构版本，也是题面的两个解析版本。
	SchemaVersionV2 uint16 = 2
	SchemaVersionV3 uint16 = 3

	// HeaderSize 是固定文件头字节数（含保留区）。
	HeaderSize = 32
	// RecordSize 是定长记录字节数。
	RecordSize = 16

	// header 字段偏移（小端）。
	offContainerVersion = 4
	offSchemaVersion    = 6
	offFlags            = 8
	offRecordCount      = 10
	offHeaderCRC        = 14
	offPayloadCRC       = 18
	headerCRCCoverLen   = HeaderSize // HeaderCRC 覆盖整个头（计算时 CRC 字段本身清零）

	// record 字段偏移。
	recOffID     = 0
	recOffState  = 4
	recOffMetric = 6
	recOffRecCRC = 10
	recCRCCover  = 10 // RecordCRC 覆盖记录前 10 字节（ID/State/Reserved/Metric）
)

// 哨兵错误，调用方用 errors.Is 判定。
var (
	// ErrBadMagic 文件魔数不对，不是 GTDW 数据文件。
	ErrBadMagic = errors.New("versionwindow: 文件魔数不是 GTDW")
	// ErrShortHeader 文件不足一个完整文件头。
	ErrShortHeader = errors.New("versionwindow: 文件头截断")
	// ErrHeaderCRC 文件头校验和不匹配（头部被篡改或损坏）。
	ErrHeaderCRC = errors.New("versionwindow: 文件头 CRC 不匹配")
	// ErrPayloadCRC 记录区校验和不匹配（载荷损坏/被改）。
	ErrPayloadCRC = errors.New("versionwindow: 记录区 CRC 不匹配")
	// ErrRecordCRC 单条记录校验和不匹配。
	ErrRecordCRC = errors.New("versionwindow: 记录 CRC 不匹配")
	// ErrLengthMismatch 文件长度与头声明的记录数不一致（典型为读到一半被截断）。
	ErrLengthMismatch = errors.New("versionwindow: 文件长度与记录数不符")
	// ErrBadVersion 头部结构版本不受支持。
	ErrBadVersion = errors.New("versionwindow: 不支持的结构版本")
	// ErrUnknownState 状态码在该版本语义表中没有定义。
	ErrUnknownState = errors.New("versionwindow: 未知状态码")
	// ErrTxCommittedOrRolledBack 事务已结束，不能再读或提交。
	ErrTxFinished = errors.New("versionwindow: 事务已提交或回滚")
	// ErrTxNotReady 事务尚未完整读完并校验通过，不能提交。
	ErrTxNotReady = errors.New("versionwindow: 事务读取未完成，不能提交")
)

// Header 是数据文件头。SchemaVersion 是数据结构版本的**权威来源**：
// 版本窗口判定必须读它，不能只信任务自己声明的解析版本。
type Header struct {
	ContainerVersion uint16
	SchemaVersion    uint16
	Flags            uint16
	RecordCount      uint32
	HeaderCRC        uint32
	PayloadCRC       uint32
}

// Record 是一条定长数据记录。State 是 v2/v3 语义发生分歧的共享字段；
// Metric 在两个版本中含义与单位一致（确定性计数），用于证明错位确实来自
// State 语义而不是整条记录移位。
type Record struct {
	ID     uint32
	State  byte
	Metric int32
}

// EncodeHeader 把文件头序列化为 32 字节，并计算 HeaderCRC（CRC 字段先置零）。
// PayloadCRC 必须由调用方根据记录区算好填入。
func EncodeHeader(h Header) []byte {
	buf := make([]byte, HeaderSize)
	copy(buf[0:4], Magic)
	binary.LittleEndian.PutUint16(buf[offContainerVersion:], h.ContainerVersion)
	binary.LittleEndian.PutUint16(buf[offSchemaVersion:], h.SchemaVersion)
	binary.LittleEndian.PutUint16(buf[offFlags:], h.Flags)
	binary.LittleEndian.PutUint32(buf[offRecordCount:], h.RecordCount)
	binary.LittleEndian.PutUint32(buf[offPayloadCRC:], h.PayloadCRC)
	// offHeaderCRC 处保持 0，保留区也为 0。
	crc := crc32.ChecksumIEEE(buf[:headerCRCCoverLen])
	binary.LittleEndian.PutUint32(buf[offHeaderCRC:], crc)
	return buf
}

// ReadHeader 只从字节流开头解析并校验文件头，不读记录区。
// 它是“按数据文件头判断版本窗口”的唯一权威入口。
func ReadHeader(data []byte) (Header, error) {
	var h Header
	if len(data) < HeaderSize {
		return h, fmt.Errorf("%w: 仅有 %d 字节，需要 %d", ErrShortHeader, len(data), HeaderSize)
	}
	if string(data[0:4]) != Magic {
		return h, fmt.Errorf("%w: 实际为 %q", ErrBadMagic, string(data[0:4]))
	}
	h.ContainerVersion = binary.LittleEndian.Uint16(data[offContainerVersion:])
	h.SchemaVersion = binary.LittleEndian.Uint16(data[offSchemaVersion:])
	h.Flags = binary.LittleEndian.Uint16(data[offFlags:])
	h.RecordCount = binary.LittleEndian.Uint32(data[offRecordCount:])
	h.HeaderCRC = binary.LittleEndian.Uint32(data[offHeaderCRC:])
	h.PayloadCRC = binary.LittleEndian.Uint32(data[offPayloadCRC:])

	probe := make([]byte, HeaderSize)
	copy(probe, data[:HeaderSize])
	binary.LittleEndian.PutUint32(probe[offHeaderCRC:], 0)
	want := crc32.ChecksumIEEE(probe)
	if want != h.HeaderCRC {
		return h, fmt.Errorf("%w: 存储=%08x 重算=%08x", ErrHeaderCRC, h.HeaderCRC, want)
	}
	if h.ContainerVersion != ContainerVersion1 {
		return h, fmt.Errorf("%w: 容器版本 %d", ErrBadVersion, h.ContainerVersion)
	}
	switch h.SchemaVersion {
	case SchemaVersionV2, SchemaVersionV3:
	default:
		return h, fmt.Errorf("%w: 结构版本 v%d", ErrBadVersion, h.SchemaVersion)
	}
	return h, nil
}

// EncodeRecord 把一条记录编码为 16 字节并写入 RecordCRC。
func EncodeRecord(r Record) []byte {
	buf := make([]byte, RecordSize)
	binary.LittleEndian.PutUint32(buf[recOffID:], r.ID)
	buf[recOffState] = r.State
	// recOffReserved=5 保持 0。
	binary.LittleEndian.PutUint32(buf[recOffMetric:], uint32(r.Metric))
	crc := crc32.ChecksumIEEE(buf[:recCRCCover])
	binary.LittleEndian.PutUint32(buf[recOffRecCRC:], crc)
	return buf
}

// DecodeRecord 解析并校验一条 16 字节记录。
func DecodeRecord(b []byte) (Record, error) {
	var r Record
	if len(b) < RecordSize {
		return r, fmt.Errorf("%w: 记录仅 %d 字节", ErrRecordCRC, len(b))
	}
	stored := binary.LittleEndian.Uint32(b[recOffRecCRC:])
	want := crc32.ChecksumIEEE(b[:recCRCCover])
	if stored != want {
		return r, fmt.Errorf("%w: id=%d 存储=%08x 重算=%08x", ErrRecordCRC,
			binary.LittleEndian.Uint32(b[recOffID:]), stored, want)
	}
	r.ID = binary.LittleEndian.Uint32(b[recOffID:])
	r.State = b[recOffState]
	r.Metric = int32(binary.LittleEndian.Uint32(b[recOffMetric:]))
	return r, nil
}

// EncodeFile 把文件头与全部记录序列化为完整 GTDW 文件字节，
// 并计算 PayloadCRC 与 HeaderCRC。
func EncodeFile(schemaVersion uint16, records []Record) ([]byte, error) {
	var payload []byte
	payloadCRC := crc32.NewIEEE()
	for _, r := range records {
		rb := EncodeRecord(r)
		payload = append(payload, rb...)
		_, _ = payloadCRC.Write(rb)
	}
	h := Header{
		ContainerVersion: ContainerVersion1,
		SchemaVersion:    schemaVersion,
		RecordCount:      uint32(len(records)),
		PayloadCRC:       payloadCRC.Sum32(),
	}
	header := EncodeHeader(h)
	out := make([]byte, 0, HeaderSize+len(payload))
	out = append(out, header...)
	out = append(out, payload...)
	return out, nil
}

// File 是解析后的完整数据文件。
type File struct {
	Header  Header
	Records []Record
}

// ReadFile 完整解析一个 GTDW 文件：头校验、长度核对、载荷 CRC、逐条记录 CRC。
// 任何一步失败都返回错误，调用方不得据此发布任何结果（事务回滚的基础）。
func ReadFile(data []byte) (File, error) {
	h, err := ReadHeader(data)
	if err != nil {
		return File{}, err
	}
	wantLen := HeaderSize + int(h.RecordCount)*RecordSize
	if len(data) != wantLen {
		return File{}, fmt.Errorf("%w: 头声明 %d 条 => %d 字节，实际 %d 字节",
			ErrLengthMismatch, h.RecordCount, wantLen, len(data))
	}
	payload := data[HeaderSize:]
	if got := crc32.ChecksumIEEE(payload); got != h.PayloadCRC {
		return File{}, fmt.Errorf("%w: 存储=%08x 重算=%08x", ErrPayloadCRC, h.PayloadCRC, got)
	}
	records := make([]Record, 0, h.RecordCount)
	for i := 0; i < int(h.RecordCount); i++ {
		rb := payload[i*RecordSize : (i+1)*RecordSize]
		r, err := DecodeRecord(rb)
		if err != nil {
			return File{}, fmt.Errorf("第 %d 条记录: %w", i, err)
		}
		records = append(records, r)
	}
	return File{Header: h, Records: records}, nil
}

// ReadHeaderFromReader 从任意 io.Reader 流式读取文件头（事务流式读用）。
func ReadHeaderFromReader(r io.Reader) (Header, []byte, error) {
	headerBytes := make([]byte, HeaderSize)
	if _, err := io.ReadFull(r, headerBytes); err != nil {
		return Header{}, headerBytes, fmt.Errorf("读取文件头失败: %w", err)
	}
	h, err := ReadHeader(headerBytes)
	return h, headerBytes, err
}
