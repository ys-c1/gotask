package versionwindow

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// TestReadTxRollbackOnTruncation 半读截断后回滚：失败事务的 staging 不发布，
// Store 仍指向之前的完整快照。
func TestReadTxRollbackOnTruncation(t *testing.T) {
	ds, err := BuildDataset(1000, 16)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore()
	snap, err := PublishBytes(store, ds.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Records) != 1000 || store.Current().Seq != 1 {
		t.Fatal("初始完整快照发布失败")
	}

	trunc := ds.Raw[:HeaderSize+RecordSize*500+7]
	tx := store.BeginTx()
	if err := tx.ReadStream(bytes.NewReader(trunc)); err == nil {
		t.Fatal("截断读应当失败")
	}
	if tx.StagedCount() != 500 {
		t.Fatalf("截断前应暂存 500 条，实为 %d", tx.StagedCount())
	}
	ev := tx.Rollback("test truncation")
	if ev.StagedRecords != 500 {
		t.Fatalf("回滚事件暂存条数=%d", ev.StagedRecords)
	}
	if store.RollbackCount() != 1 {
		t.Fatalf("应有 1 条回滚事件，实为 %d", store.RollbackCount())
	}
	cur := store.Current()
	if cur.Seq != 1 || len(cur.Records) != 1000 {
		t.Fatalf("回滚后必须仍是 seq=1 的完整 1000 条快照， got seq=%d len=%d", cur.Seq, len(cur.Records))
	}
	if _, err := tx.Commit(); !errors.Is(err, ErrTxFinished) {
		t.Fatalf("已回滚事务提交应返回 ErrTxFinished， got %v", err)
	}
}

// TestReadTxRollbackOnRecordCRC 记录 CRC 损坏时在出错记录处回滚。
func TestReadTxRollbackOnRecordCRC(t *testing.T) {
	ds, _ := BuildDataset(1000, 16)
	store := NewStore()
	if _, err := PublishBytes(store, ds.Raw); err != nil {
		t.Fatal(err)
	}
	bad := corruptRecordState(ds.Raw, 700)
	tx := store.BeginTx()
	err := tx.ReadStream(bytes.NewReader(bad))
	if err == nil {
		t.Fatal("CRC 损坏应当读失败")
	}
	if !errors.Is(err, ErrRecordCRC) {
		t.Fatalf("应包装 ErrRecordCRC， got %v", err)
	}
	if tx.StagedCount() != 700 {
		t.Fatalf("第 700 条失败前应暂存 700 条，实为 %d", tx.StagedCount())
	}
	tx.Rollback("crc")
	if cur := store.Current(); cur.Seq != 1 || len(cur.Records) != 1000 {
		t.Fatal("损坏事务回滚后旧完整快照必须保持")
	}
}

// TestCommitRejectsUnreadTx 从未完整读取的事务不得提交空快照。
func TestCommitRejectsUnreadTx(t *testing.T) {
	store := NewStore()
	tx := store.BeginTx()
	if _, err := tx.Commit(); !errors.Is(err, ErrTxNotReady) {
		t.Fatalf("未读取事务提交应返回 ErrTxNotReady， got %v", err)
	}
	if store.Current() != nil {
		t.Fatal("失败提交不得发布快照")
	}
}

// TestPublishBytesFailureKeepsPreviousSnapshot PublishBytes 失败时自动回滚，
// 仓内保留上一个完整快照。
func TestPublishBytesFailureKeepsPreviousSnapshot(t *testing.T) {
	ds, _ := BuildDataset(300, 16)
	store := NewStore()
	if _, err := PublishBytes(store, ds.Raw); err != nil {
		t.Fatal(err)
	}
	bad := corruptRecordState(ds.Raw, 200)
	if _, err := PublishBytes(store, bad); err == nil {
		t.Fatal("损坏数据 PublishBytes 应失败")
	}
	if store.RollbackCount() != 1 {
		t.Fatalf("失败的 PublishBytes 应登记 1 次回滚， got %d", store.RollbackCount())
	}
	if cur := store.Current(); cur.Seq != 1 || len(cur.Records) != 300 {
		t.Fatal("失败发布后旧快照必须保持完整 300 条")
	}
}

// TestConcurrentReadersNeverSeePartial 在并发读压力下反复尝试失败事务与成功
// 提交，读端看到的快照必须总是完整的（长度 200），且快照记录可重新解码。
func TestConcurrentReadersNeverSeePartial(t *testing.T) {
	ds, _ := BuildDataset(200, 16)
	store := NewStore()
	if _, err := PublishBytes(store, ds.Raw); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var readerFailures int32

	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := store.Current()
				if snap == nil {
					continue
				}
				if len(snap.Records) != 200 {
					t.Errorf("读端看到不完整快照 len=%d seq=%d", len(snap.Records), snap.Seq)
					atomic.AddInt32(&readerFailures, 1)
					return
				}
				for _, r := range snap.Records {
					rb := EncodeRecord(r)
					if _, err := DecodeRecord(rb); err != nil {
						t.Errorf("快照记录 %d 不可解码: %v", r.ID, err)
						atomic.AddInt32(&readerFailures, 1)
						return
					}
				}
				runtime.Gosched()
			}
		}()
	}
	for k := 0; k < 20; k++ {
		if k%2 == 0 {
			if _, err := PublishBytes(store, ds.Raw); err != nil {
				t.Fatal(err)
			}
		} else {
			tx := store.BeginTx()
			var bad []byte
			if k%4 == 1 {
				bad = ds.Raw[:HeaderSize+RecordSize*50+3]
			} else {
				bad = corruptRecordState(ds.Raw, 120)
			}
			if err := tx.ReadStream(bytes.NewReader(bad)); err == nil {
				t.Fatal("注入故障应当失败")
			}
			tx.Rollback("concurrent fault")
		}
	}
	close(stop)
	wg.Wait()
	if readerFailures != 0 {
		t.Fatalf("并发读端发现 %d 次不完整快照", readerFailures)
	}
	if store.RollbackCount() == 0 {
		t.Fatal("应登记回滚事件")
	}
	if cur := store.Current(); len(cur.Records) != 200 {
		t.Fatalf("最终快照必须完整 200 条， got %d", len(cur.Records))
	}
}

// TestAtomicWriteFailurePreservesTarget 写事务中途失败：目标旧文件原样保留，
// 临时文件被清理。
func TestAtomicWriteFailurePreservesTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "data.gtdw")
	old := []byte("complete-old-content\n")
	if err := os.WriteFile(target, old, 0o644); err != nil {
		t.Fatal(err)
	}
	writeErr := AtomicWriteFile(target, func(w *os.File) error {
		_, _ = w.Write([]byte("half-new"))
		return errors.New("mid-write failure")
	})
	if writeErr == nil {
		t.Fatal("中途失败应返回错误")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, old) {
		t.Fatalf("目标文件必须保持旧内容， got %q", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if bytes.Contains([]byte(e.Name()), []byte(".tmp-")) {
			t.Fatalf("残留临时文件：%s", e.Name())
		}
	}
}

// TestAtomicWriteSuccessSwitchesAtomically 成功写入后目标可被完整解析。
func TestAtomicWriteSuccessSwitchesAtomically(t *testing.T) {
	ds, _ := BuildDataset(50, 16)
	dir := t.TempDir()
	target := filepath.Join(dir, "orders.gtdw")
	if err := AtomicWriteFile(target, func(w *os.File) error {
		_, err := w.Write(ds.Raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ReadFile(raw)
	if err != nil {
		t.Fatalf("原子切换后的文件应可完整解析: %v", err)
	}
	if len(f.Records) != 50 {
		t.Fatalf("记录数=%d", len(f.Records))
	}
}
