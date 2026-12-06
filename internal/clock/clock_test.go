package clock

import (
	"testing"
	"time"
)

// newTestSource 造一个单调间隔与墙上时钟都可控的源。
func newTestSource(name string, ref int64) (s *Source, elapsed *time.Duration, wall *time.Time) {
	e := time.Duration(0)
	w := time.Unix(1_700_000_000, 0)
	s = &Source{
		name: name,
		base: ref,
		mono: func() time.Duration { return e },
		wall: func() time.Time { return w },
	}
	return s, &e, &w
}

func TestSyncOnceThenMonotonicOnly(t *testing.T) {
	s, elapsed, wall := newTestSource("ntp-a", 1000)
	if got := s.Now(); got != 1000 {
		t.Fatalf("同步点应为 1000，得 %d", got)
	}
	*elapsed = 5 * time.Second
	if got := s.Now(); got != 1005 {
		t.Fatalf("应随单调时钟推进到 1005，得 %d", got)
	}
	// 墙上时钟跳变一小时：判定时间不受影响，仅展示值变化。
	*wall = wall.Add(time.Hour)
	if got := s.Now(); got != 1005 {
		t.Fatalf("墙上时钟跳变不应影响判定，得 %d", got)
	}
	if !s.Wall().Equal(*wall) {
		t.Fatalf("Wall 应反映展示用墙上时钟")
	}
	// 间隔用单调时钟：Since 与墙上时钟无关。
	if got := s.Since(1000); got != 5 {
		t.Fatalf("Since 应为 5，得 %d", got)
	}
}

func TestSwitchRecordsJump(t *testing.T) {
	s, elapsed, _ := newTestSource("ntp-a", 1000)
	*elapsed = 5 * time.Second

	ns, j := s.Switch("ntp-b", 2000)
	if j.Seq != 1 || j.At != 1005 || j.From != "ntp-a" || j.To != "ntp-b" || j.Skew != 995 {
		t.Fatalf("跳变记录不对：%+v", j)
	}
	if got := ns.Now(); got != 2000 {
		t.Fatalf("新源应从 2000 起，得 %d", got)
	}
	if len(ns.Jumps()) != 1 {
		t.Fatalf("新源应继承一条跳变记录")
	}

	// 新源仍只靠单调时钟推进，再次切换时跳变累计。
	*elapsed = 9 * time.Second
	ns2, j2 := ns.Switch("ntp-c", 1500)
	if j2.Seq != 2 || j2.At != 2004 || j2.Skew != -504 {
		t.Fatalf("第二次跳变记录不对：%+v", j2)
	}
	if len(ns2.Jumps()) != 2 {
		t.Fatalf("应累计两条跳变记录，得 %d", len(ns2.Jumps()))
	}
}
