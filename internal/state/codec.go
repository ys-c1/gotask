package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
)

// 传输层：Envelope 用 JSON 编码，前端加长度与摘要校验。
// 任何截断都会在解锁/解码阶段失败，返回 ErrCorrupt，而不是 ErrNotFound。

func encodeEnvelope(e Envelope) ([]byte, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("%w: 装箱失败: %v", ErrBadKey, err)
	}
	return raw, nil
}

func decodeEnvelope(raw []byte) (*Envelope, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: 空记录", ErrCorrupt)
	}
	var e Envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("%w: 解码失败: %v", ErrCorrupt, err)
	}
	if e.Version <= 0 {
		return nil, fmt.Errorf("%w: 版本非法", ErrCorrupt)
	}
	return &e, nil
}

// StreamCopy 是带校验的流式拷贝：边收边算 SHA-256，收满声明长度后
// 比对摘要；多收、少收、摘要不符都返回 ErrCorrupt。跨 worker 传输用。
func StreamCopy(dst io.Writer, src io.Reader, wantLen int, wantDigest string) (int, error) {
	if wantLen < 0 {
		return 0, fmt.Errorf("%w: 长度非法", ErrCorrupt)
	}
	buf := make([]byte, 32*1024)
	h := sha256.New()
	written := 0
	for {
		n, err := src.Read(buf)
		if n > 0 {
			written += n
			if written > wantLen {
				return written, fmt.Errorf("%w: 数据超出声明长度", ErrCorrupt)
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return written, werr
			}
			h.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return written, err
		}
	}
	if written != wantLen {
		return written, fmt.Errorf("%w: 截断 %d/%d", ErrCorrupt, written, wantLen)
	}
	if hex.EncodeToString(h.Sum(nil)) != wantDigest {
		return written, fmt.Errorf("%w: 流式摘要不符", ErrCorrupt)
	}
	return written, nil
}
