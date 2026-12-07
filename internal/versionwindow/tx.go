package versionwindow

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Snapshot 是一次成功提交后对读端可见的完整数据快照。
// Records 在发布后视为不可变；读端拿到指针即可无锁读取。
type Snapshot struct {
	Seq         int64     `json:"seq"`
	Header      Header    `json:"header"`
	Records     []Record  `json:"records"`
	PublishedAt time.Time `json:"published_at"`
}

// RollbackEvent 记录一次读事务回滚（谁、为什么、 staging 了多少条）。
type RollbackEvent struct {
	TxID          int64     `json:"tx_id"`
	Reason        string    `json:"reason"`
	StagedRecords int       `json:"staged_records"`
	At            time.Time `json:"at"`
}

// Store 是带事务与快照切换的内存数据仓。并发读端通过 Current 拿到的永远是
// 某个**已完整提交**的快照；失败事务的 staging 不会进入 Current，因此不会
// 出现“半新半旧继续跑”。
type Store struct {
	mu      sync.RWMutex
	current *Snapshot
	seq     int64
	txSeq   int64
	rolls   []RollbackEvent
}

// NewStore 创建空仓。
func NewStore() *Store { return &Store{} }

// Current 返回当前已发布快照（可能为 nil，表示尚未提交过任何完整数据）。
// 返回的快照不可变，调用方不应修改其 Records。
func (s *Store) Current() *Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

// RollbackCount 返回回滚事件数。
func (s *Store) RollbackCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.rolls)
}

// RollbackEvents 返回回滚事件副本。
func (s *Store) RollbackEvents() []RollbackEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]RollbackEvent, len(s.rolls))
	copy(out, s.rolls)
	return out
}

// BeginTx 开启一个读事务。
func (s *Store) BeginTx() *ReadTx {
	s.mu.Lock()
	s.txSeq++
	id := s.txSeq
	s.mu.Unlock()
	return &ReadTx{store: s, id: id}
}

// ReadTx 是一次“读到一半”的事务：所有记录先进入私有 staging，
// 全部校验通过后 Commit 才原子切换快照；任何中途失败都必须 Rollback。
type ReadTx struct {
	store    *Store
	id       int64
	header   Header
	records  []Record
	readDone bool // ReadStream 已完整读完并通过全部校验
	state    int  // 0=进行中 1=已提交 2=已回滚
}

// TxID 返回事务编号。
func (tx *ReadTx) TxID() int64 { return tx.id }

// StagedCount 返回当前已暂存条数（失败时用于回滚对账）。
func (tx *ReadTx) StagedCount() int { return len(tx.records) }

// ReadStream 流式读取 GTDW：先读并校验文件头，再逐条读取/校验记录 CRC，
// 最后核对载荷 CRC。读到一半截断、记录 CRC 错或载荷 CRC 错都会返回错误，
// 且已读记录只留在 tx 私有 staging 中，对其他读端不可见。
func (tx *ReadTx) ReadStream(r io.Reader) error {
	if tx.state != 0 {
		return ErrTxFinished
	}
	headerBytes := make([]byte, HeaderSize)
	if _, err := io.ReadFull(r, headerBytes); err != nil {
		return fmt.Errorf("事务 %d 读文件头中断: %w", tx.id, err)
	}
	h, err := ReadHeader(headerBytes)
	if err != nil {
		return fmt.Errorf("事务 %d 文件头校验失败: %w", tx.id, err)
	}
	tx.header = h

	recs := make([]Record, 0, h.RecordCount)
	payloadCRC := crc32.NewIEEE()
	rb := make([]byte, RecordSize)
	for i := 0; i < int(h.RecordCount); i++ {
		if _, err := io.ReadFull(r, rb); err != nil {
			return fmt.Errorf("事务 %d 读到第 %d/%d 条时中断（%v）",
				tx.id, i+1, h.RecordCount, err)
		}
		rec, err := DecodeRecord(rb)
		if err != nil {
			return fmt.Errorf("事务 %d 第 %d 条记录校验失败: %w", tx.id, i+1, err)
		}
		_, _ = payloadCRC.Write(rb)
		recs = append(recs, rec)
		// 实时把已暂存记录挂到事务上：即使随后失败，StagedCount/回滚事件
		// 也能反映“读到一半”的规模；这些记录在 Commit 前对 Store 读端不可见。
		tx.records = recs
	}
	if got := payloadCRC.Sum32(); got != h.PayloadCRC {
		return fmt.Errorf("事务 %d %w: 存储=%08x 重算=%08x",
			tx.id, ErrPayloadCRC, h.PayloadCRC, got)
	}
	tx.readDone = true
	return nil
}

// Commit 把 staging 原子发布为新快照（单次指针切换）。
func (tx *ReadTx) Commit() (*Snapshot, error) {
	if tx.state != 0 {
		return nil, ErrTxFinished
	}
	if !tx.readDone {
		return nil, ErrTxNotReady
	}
	if len(tx.records) != int(tx.header.RecordCount) {
		return nil, fmt.Errorf("事务 %d 暂存条数 %d 与头声明 %d 不符，拒绝提交",
			tx.id, len(tx.records), tx.header.RecordCount)
	}
	tx.state = 1
	snap := &Snapshot{
		Seq:         0, // 由 Store 在锁内编号
		Header:      tx.header,
		Records:     tx.records,
		PublishedAt: time.Now(),
	}
	s := tx.store
	s.mu.Lock()
	s.seq++
	snap.Seq = s.seq
	s.current = snap
	s.mu.Unlock()
	return snap, nil
}

// Rollback 丢弃 staging 并登记回滚事件；回滚后仓内 Current 仍是上一个完整快照。
func (tx *ReadTx) Rollback(reason string) RollbackEvent {
	ev := RollbackEvent{
		TxID:          tx.id,
		Reason:        reason,
		StagedRecords: len(tx.records),
		At:            time.Now(),
	}
	if tx.state == 0 {
		tx.state = 2
	}
	tx.records = nil
	s := tx.store
	s.mu.Lock()
	s.rolls = append(s.rolls, ev)
	s.mu.Unlock()
	return ev
}

// PublishBytes 是便捷封装：开事务→从字节读取→成功提交；失败自动回滚。
// 返回发布后的快照；失败时 Store 保持原快照不变。
func PublishBytes(s *Store, data []byte) (*Snapshot, error) {
	tx := s.BeginTx()
	if err := tx.ReadStream(bytes.NewReader(data)); err != nil {
		tx.Rollback(err.Error())
		return nil, err
	}
	return tx.Commit()
}

// AtomicWriteFile 在同一目录写临时文件、同步后原子 rename 到 path。
// write 返回错误（例如写到一半失败）时清理临时文件，目标路径保持原样，
// 绝不留下半新半旧的目标文件。
func AtomicWriteFile(path string, write func(w *os.File) error) (err error) {
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()

	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("同步临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("原子切换失败: %w", err)
	}
	renamed = true
	syncDirBestEffort(dir)
	return nil
}

func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
