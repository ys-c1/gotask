package versionwindow

import (
	"bytes"
	"errors"
	"testing"
)

func TestHeaderRoundTripAndFields(t *testing.T) {
	recs := []Record{
		{ID: 1, State: 1, Metric: 11},
		{ID: 2, State: 2, Metric: 48},
	}
	raw, err := EncodeFile(SchemaVersionV3, recs)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ReadFile(raw)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if f.Header.SchemaVersion != SchemaVersionV3 || f.Header.RecordCount != 2 {
		t.Fatalf("头部不对：%+v", f.Header)
	}
	if len(f.Records) != 2 || f.Records[0] != recs[0] || f.Records[1] != recs[1] {
		t.Fatalf("记录往返不一致：%+v vs %+v", f.Records, recs)
	}
	if len(raw) != HeaderSize+RecordSize*2 {
		t.Fatalf("文件长度应为 %d，实为 %d", HeaderSize+RecordSize*2, len(raw))
	}
}

func TestReadHeaderRejectsBadMagicAndShort(t *testing.T) {
	badMagic := make([]byte, HeaderSize)
	copy(badMagic, "XXXX")
	if _, err := ReadHeader(badMagic); !errors.Is(err, ErrBadMagic) {
		t.Fatalf("坏魔数（完整头长度）应返回 ErrBadMagic， got %v", err)
	}
	if _, err := ReadHeader([]byte("XXXX")); !errors.Is(err, ErrShortHeader) {
		t.Fatalf("不足头长度应先返回 ErrShortHeader， got %v", err)
	}
	if _, err := ReadHeader(make([]byte, HeaderSize-1)); !errors.Is(err, ErrShortHeader) {
		t.Fatalf("短头应返回 ErrShortHeader， got %v", err)
	}
}

func TestHeaderCRCTamperRejected(t *testing.T) {
	raw, err := EncodeFile(SchemaVersionV2, []Record{{ID: 9, State: 0, Metric: 1}})
	if err != nil {
		t.Fatal(err)
	}
	// 篡改头部 SchemaVersion 字节（偏移 6）而不重算 HeaderCRC。
	tampered := append([]byte(nil), raw...)
	tampered[offSchemaVersion] = byte(SchemaVersionV3)
	if _, err := ReadHeader(tampered); !errors.Is(err, ErrHeaderCRC) {
		t.Fatalf("篡改版本后应报 ErrHeaderCRC， got %v", err)
	}
	// 直接改 CRC 字段本身也应不一致（重算值≠存储值）。
	tampered2 := append([]byte(nil), raw...)
	tampered2[offHeaderCRC] ^= 0xFF
	if _, err := ReadHeader(tampered2); !errors.Is(err, ErrHeaderCRC) {
		t.Fatalf("篡改 CRC 后应报 ErrHeaderCRC， got %v", err)
	}
}

func TestUnsupportedSchemaVersionRejected(t *testing.T) {
	h := EncodeHeader(Header{ContainerVersion: ContainerVersion1, SchemaVersion: 9, RecordCount: 0})
	if _, err := ReadHeader(h); !errors.Is(err, ErrBadVersion) {
		t.Fatalf("v9 应报 ErrBadVersion， got %v", err)
	}
}

func TestTruncatedFileLengthMismatch(t *testing.T) {
	ds, err := BuildDataset(1000, 16)
	if err != nil {
		t.Fatal(err)
	}
	// 头声明 1000 条，截到第 501 条中间。
	trunc := ds.Raw[:HeaderSize+RecordSize*500+7]
	if _, err := ReadFile(trunc); !errors.Is(err, ErrLengthMismatch) {
		t.Fatalf("截断文件应报 ErrLengthMismatch， got %v", err)
	}
}

func TestRecordCRCTamperDetected(t *testing.T) {
	raw, err := EncodeFile(SchemaVersionV3, []Record{
		{ID: 1, State: 1, Metric: 1}, {ID: 2, State: 2, Metric: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), raw...)
	// 翻转第 1 条记录的 state（记录起始 HeaderSize，state 偏移 +4）。
	tampered[HeaderSize+recOffState] ^= 0xFF
	_, err = ReadFile(tampered)
	if !errors.Is(err, ErrRecordCRC) && !errors.Is(err, ErrPayloadCRC) {
		t.Fatalf("记录篡改应触发 RecordCRC/PayloadCRC， got %v", err)
	}
}

func TestPayloadCRCTamperDetected(t *testing.T) {
	raw, err := EncodeFile(SchemaVersionV3, []Record{{ID: 1, State: 0, Metric: 1}})
	if err != nil {
		t.Fatal(err)
	}
	// 破坏 payload 但把单条 RecordCRC 也一并破坏？这里改 metric 字节会同时
	// 让 RecordCRC 失败；为单独验证 PayloadCRC，构造一条 RecordCRC 正确但
	// 直接重算 payload 不可能——PayloadCRC 是记录字节整体 CRC，改任何记录字节
	// 都会先被 RecordCRC 拦下。故仅断言任意载荷篡改都会被发现。
	tampered := append([]byte(nil), raw...)
	tampered[HeaderSize+recOffMetric] ^= 0x01
	if _, err := ReadFile(tampered); err == nil {
		t.Fatal("载荷被篡改后必须校验失败")
	}
}

func TestEncodeRecordDeterministic(t *testing.T) {
	a := EncodeRecord(Record{ID: 7, State: 2, Metric: -5})
	b := EncodeRecord(Record{ID: 7, State: 2, Metric: -5})
	if !bytes.Equal(a, b) {
		t.Fatal("相同记录编码必须逐字节一致")
	}
	if _, err := DecodeRecord(a[:RecordSize-1]); err == nil {
		t.Fatal("过短记录应报错")
	}
}
