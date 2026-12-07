package bizday

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const v1Config = `{
  "version": 1,
  "updated_at": "2026-11-19T16:00:00Z",
  "default": { "tenant": "default", "timezone": "Asia/Shanghai", "cutoff": "06:00" },
  "tenants": {
    "cn-cloud": { "tenant": "cn-cloud", "timezone": "Asia/Shanghai", "cutoff": "06:00" }
  }
}`

const v2Config = `{
  "version": 2,
  "updated_at": "2026-12-04T01:00:00Z",
  "default": { "tenant": "default", "timezone": "Asia/Shanghai", "cutoff": "06:00" },
  "tenants": {
    "cn-cloud": { "tenant": "cn-cloud", "timezone": "Asia/Shanghai", "cutoff": "04:00" }
  }
}`

func TestCenterReplaceAndSubscribe(t *testing.T) {
	cfg1, err := ParseConfig([]byte(v1Config))
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewCenter(cfg1)
	if err != nil {
		t.Fatal(err)
	}
	if c.Current().Version != 1 {
		t.Fatal("首版快照应为 v1")
	}

	got := make(chan *ReloadResult, 1)
	c.Subscribe(func(prev, next *Config, d *ReloadResult) {
		if prev.Version != 1 || next.Version != 2 {
			t.Errorf("回调版本不对: %d -> %d", prev.Version, next.Version)
		}
		got <- d
	})

	cfg2, err := ParseConfig([]byte(v2Config))
	if err != nil {
		t.Fatal(err)
	}
	diff, err := c.Replace(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if !diff.Changed || diff.ToVersion != 2 || len(diff.ChangedTenants) != 1 ||
		diff.ChangedTenants[0] != "cn-cloud" {
		t.Fatalf("差异结果不对: %+v", diff)
	}
	select {
	case d := <-got:
		if d.ToVersion != 2 {
			t.Fatal("未收到变更回调")
		}
	case <-time.After(time.Second):
		t.Fatal("订阅回调未触发")
	}

	// 热切换后读路径立即用新口径：2026-11-27T20:00Z = 上海 11-28 04:00，
	// v1 cutoff 06:00 归业务日 11-27；v2 cutoff 04:00 等号已过，归 11-28。
	round := mustTime(t, "2026-11-27T20:00:00Z")
	r2, err := c.Rule("cn-cloud")
	if err != nil {
		t.Fatal(err)
	}
	if got := DayAt(round, r2); got != "2026-11-28" {
		t.Fatalf("v2 口径下应为 2026-11-28，实得 %s", got)
	}

	// 语义不变的 Replace 不触发回调、不报变更。
	before := c.Current()
	diffSame, err := c.Replace(before)
	if err != nil || diffSame.Changed {
		t.Fatalf("同版快照不应判为变更: %+v err=%v", diffSame, err)
	}
	select {
	case <-got:
		t.Fatal("语义未变不应触发订阅")
	case <-time.After(50 * time.Millisecond):
	}
}

// TestCenterRejectBadConfigKeepsOld 坏配置必须被拒绝，当前快照继续服务旧口径。
func TestCenterRejectBadConfigKeepsOld(t *testing.T) {
	cfg1, _ := ParseConfig([]byte(v1Config))
	c, _ := NewCenter(cfg1)
	bad := &Config{Version: 9, Default: TenantConfig{Timezone: "UTC", Cutoff: "99:99"}}
	if _, err := c.Replace(bad); err == nil {
		t.Fatal("非法配置 Replace 应失败")
	}
	if c.Current().Version != 1 {
		t.Fatal("坏配置上线后旧快照被替换")
	}
	r, err := c.Rule("cn-cloud")
	if err != nil || r.CutoffMin != 360 {
		t.Fatalf("旧口径应继续生效: %+v err=%v", r, err)
	}
}

// TestFileCenterReload 模拟配置中心改快照文件：Reload 热生效，无需重启/发版。
func TestFileCenterReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bizday.json")
	if err := os.WriteFile(path, []byte(v1Config), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := NewFileCenter(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if d, err := c.Reload(ctx); err != nil || d.ToVersion != 1 {
		t.Fatalf("首次 Reload: %+v %v", d, err)
	}
	if err := os.WriteFile(path, []byte(v2Config), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := c.Reload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Changed || d.ToVersion != 2 || len(d.ChangedTenants) != 1 {
		t.Fatalf("文件变更 Reload 差异不对: %+v", d)
	}
	r, _ := c.Rule("cn-cloud")
	if r.Cutoff != "04:00" {
		t.Fatalf("文件热加载后 cutoff 应为 04:00，实得 %s", r.Cutoff)
	}

	// 文件写成坏 JSON：Reload 报错且保留 v2。
	if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reload(ctx); err == nil {
		t.Fatal("坏文件 Reload 应报错")
	}
	if c.Current().Version != 2 {
		t.Fatal("加载失败后应保留上一版 v2 快照")
	}
}

// TestCenterWatchPollsFile 验证 Watch 轮询能感知文件变化（短间隔）。
func TestCenterWatchPollsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bizday.json")
	if err := os.WriteFile(path, []byte(v1Config), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := NewFileCenter(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go c.Watch(ctx, 20*time.Millisecond, func(e error) { errCh <- e })

	if err := os.WriteFile(path, []byte(v2Config), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.Current().Version == 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("Watch 未在超时内热加载 v2")
}
