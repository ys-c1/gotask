package bizday

import (
	"testing"
	"time"
)

func mustRule(t *testing.T, tenant, tz, cutoff string) Rule {
	t.Helper()
	tc := TenantConfig{Tenant: tenant, Timezone: tz, Cutoff: cutoff}
	r, err := buildRule(tenant, tc)
	if err != nil {
		t.Fatalf("buildRule(%s,%s,%s): %v", tenant, tz, cutoff, err)
	}
	return r
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return ts
}

func TestParseCutoff(t *testing.T) {
	cases := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"00:00", 0, false},
		{"06:00", 360, false},
		{"07:30", 450, false},
		{"23:59", 1439, false},
		{" 05:00 ", 300, false},
		{"24:00", 0, true},
		{"06:60", 0, true},
		{"abc", 0, true},
		{"06", 0, true},
		{"06:00:00", 0, true},
	}
	for _, c := range cases {
		got, err := ParseCutoff(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseCutoff(%q) 应报错", c.in)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("ParseCutoff(%q) = %d,%v； want %d,nil", c.in, got, err, c.want)
		}
	}
}

// TestDayAtCutoffBoundary 锁定半开区间边界语义：恰好 cutoff 归新业务日。
func TestDayAtCutoffBoundary(t *testing.T) {
	// cn-cloud v1 口径：Asia/Shanghai cutoff 06:00（UTC+8，无 DST）。
	r := mustRule(t, "cn-cloud", "Asia/Shanghai", "06:00")
	cases := []struct {
		roundUTC string
		wantBiz  string
		wantNat  string
		note     string
	}{
		// 2026-11-27T17:00Z = 本地 11-28 01:00，早于 cutoff：
		// 自然日已翻到 11-28，业务日仍归 11-27（事故样例，408 条之一）。
		{"2026-11-27T17:00:00Z", "2026-11-27", "2026-11-28", "cutoff 前、自然日已翻篇"},
		{"2026-11-27T21:59:59Z", "2026-11-27", "2026-11-28", "差一秒到 cutoff"},
		// 恰好 06:00 本地 = 22:00 UTC：等号归新业务日 11-28。
		{"2026-11-27T22:00:00Z", "2026-11-28", "2026-11-28", "恰好 cutoff 归新日"},
		{"2026-11-27T22:00:01Z", "2026-11-28", "2026-11-28", "cutoff 之后"},
		// 本地 00:00（UTC 16:00）仍在旧业务日内。
		{"2026-11-27T16:00:00Z", "2026-11-27", "2026-11-28", "本地零点、cutoff 前"},
	}
	for _, c := range cases {
		got := DayAt(mustTime(t, c.roundUTC), r)
		nat := NaturalDayAt(mustTime(t, c.roundUTC), r.Location)
		if got != c.wantBiz || nat != c.wantNat {
			t.Errorf("%s (%s): biz=%s nat=%s；want biz=%s nat=%s", c.roundUTC, c.note, got, nat, c.wantBiz, c.wantNat)
		}
	}
}

// TestDayAtCrossBorderTenants 核对各跨境租户在证据窗口内的代表归属。
func TestDayAtCrossBorderTenants(t *testing.T) {
	cases := []struct {
		tenant, tz, cutoff, roundUTC, wantBiz string
	}{
		// us-store：America/New_York cutoff 07:00（12 月为 EST UTC-5）。
		// 2026-12-03T12:00Z = 本地 07:00 恰好 cutoff -> 业务日 12-03。
		{"us-store", "America/New_York", "07:00", "2026-12-03T12:00:00Z", "2026-12-03"},
		// 2026-12-03T11:00Z = 本地 06:00 < 07:00 -> 业务日 12-02。
		{"us-store", "America/New_York", "07:00", "2026-12-03T11:00:00Z", "2026-12-02"},
		// forwarder：Asia/Kolkata UTC+5:30 cutoff 05:00；
		// 2026-11-26T23:30Z = 本地 11-27 05:00 恰好 cutoff -> 业务日 11-27。
		{"forwarder", "Asia/Kolkata", "05:00", "2026-11-26T23:30:00Z", "2026-11-27"},
		// 2026-11-26T22:30Z = 本地 11-27 04:30 < 05:00 -> 业务日 11-26。
		{"forwarder", "Asia/Kolkata", "05:00", "2026-11-26T22:30:00Z", "2026-11-26"},
		// supply-hub：UTC cutoff 04:00；03:59 归前一天，04:00 归当天。
		{"supply-hub", "UTC", "04:00", "2026-11-27T03:59:00Z", "2026-11-26"},
		{"supply-hub", "UTC", "04:00", "2026-11-27T04:00:00Z", "2026-11-27"},
		// jp-retail：Asia/Tokyo UTC+9 cutoff 05:00；2026-11-26T20:00Z = 本地 11-27 05:00。
		{"jp-retail", "Asia/Tokyo", "05:00", "2026-11-26T20:00:00Z", "2026-11-27"},
		// eu-store：Europe/Berlin cutoff 03:00；11 月 CET UTC+1，02:00Z = 本地 03:00。
		{"eu-store", "Europe/Berlin", "03:00", "2026-11-27T02:00:00Z", "2026-11-27"},
		{"eu-store", "Europe/Berlin", "03:00", "2026-11-27T01:00:00Z", "2026-11-26"},
		// latam：America/Sao_Paulo cutoff 06:00；11 月 UTC-3，09:00Z = 本地 06:00。
		{"latam", "America/Sao_Paulo", "06:00", "2026-11-27T09:00:00Z", "2026-11-27"},
	}
	for _, c := range cases {
		r := mustRule(t, c.tenant, c.tz, c.cutoff)
		if got := DayAt(mustTime(t, c.roundUTC), r); got != c.wantBiz {
			t.Errorf("%s %s cutoff %s @%s: biz=%s want %s", c.tenant, c.tz, c.cutoff, c.roundUTC, got, c.wantBiz)
		}
	}
}

// TestDayRangeDst 对照 artifacts/result.json 的 dst_boundaries：
// 春令时当天业务日 23h、秋令时当天 25h，边界瞬间带正确偏移。
func TestDayRangeDst(t *testing.T) {
	r := mustRule(t, "eu-store", "Europe/Berlin", "03:00")
	cases := []struct {
		day               string
		wantStartUTC      string
		wantEndUTC        string
		wantLengthSeconds int64
	}{
		{"2026-03-28", "2026-03-28T02:00:00Z", "2026-03-29T01:00:00Z", 82800}, // 春跳：23h
		{"2026-03-29", "2026-03-29T01:00:00Z", "2026-03-30T01:00:00Z", 86400}, // 跳变后正常 24h
		{"2026-10-24", "2026-10-24T01:00:00Z", "2026-10-25T02:00:00Z", 90000}, // 秋回：25h
		{"2026-10-25", "2026-10-25T02:00:00Z", "2026-10-26T02:00:00Z", 86400}, // 回退后正常 24h
		// 证据窗口（11 月，CET +01）的普通边界。
		{"2026-11-27", "2026-11-27T02:00:00Z", "2026-11-28T02:00:00Z", 86400},
	}
	for _, c := range cases {
		start, end, err := DayRange(c.day, r)
		if err != nil {
			t.Fatalf("DayRange(%s): %v", c.day, err)
		}
		if !start.Equal(mustTime(t, c.wantStartUTC)) {
			t.Errorf("%s start=%s want %s", c.day, start.UTC().Format(time.RFC3339), c.wantStartUTC)
		}
		if !end.Equal(mustTime(t, c.wantEndUTC)) {
			t.Errorf("%s end=%s want %s", c.day, end.UTC().Format(time.RFC3339), c.wantEndUTC)
		}
		if got := int64(end.Sub(start).Seconds()); got != c.wantLengthSeconds {
			t.Errorf("%s length=%d want %d", c.day, got, c.wantLengthSeconds)
		}
	}
}

// TestCutoffInstantGapClamp 覆盖 cutoff 墙钟不存在的春跳缺口：
// eu-store 若把 cutoff 配成 02:30，2026-03-29 02:00→03:00 跳变使 02:30 不存在，
// 业务日起点钳到缺口后第一个真实墙钟 03:00+02:00（= 01:00Z）。
func TestCutoffInstantGapClamp(t *testing.T) {
	r := mustRule(t, "eu-store", "Europe/Berlin", "02:30")
	got, err := CutoffInstant("2026-03-29", r)
	if err != nil {
		t.Fatal(err)
	}
	want := mustTime(t, "2026-03-29T01:00:00Z") // 03:00+02:00
	if !got.Equal(want) {
		t.Fatalf("缺口钳制起点=%s（本地 %s）want %s", got.UTC().Format(time.RFC3339),
			got.In(r.Location).Format("2006-01-02T15:04:05Z07:00"), want.Format(time.RFC3339))
	}
}

func TestConfigRuleFallbackAndValidation(t *testing.T) {
	cfg := &Config{
		Version: 1,
		Default: TenantConfig{Tenant: "default", Timezone: "Asia/Shanghai", Cutoff: "06:00"},
		Tenants: map[string]TenantConfig{
			"us-store": {Tenant: "us-store", Timezone: "America/New_York", Cutoff: "07:00"},
		},
	}
	if err := Validate(cfg); err != nil {
		t.Fatal(err)
	}
	// 显式租户用自己的口径。
	us, err := cfg.Rule("us-store")
	if err != nil || us.CutoffMin != 420 {
		t.Fatalf("us rule=%+v err=%v", us, err)
	}
	// 未知租户回落 default。
	d, err := cfg.Rule("some-new-cross-border-tenant")
	if err != nil || d.CutoffMin != 360 || d.Timezone != "Asia/Shanghai" {
		t.Fatalf("default fallback rule=%+v err=%v", d, err)
	}
	// 坏时区 / 坏 cutoff 必须在校验阶段拦住。
	bad := &Config{Default: TenantConfig{Timezone: "Mars/Olympus", Cutoff: "06:00"}}
	if Validate(bad) == nil {
		t.Fatal("非法时区应校验失败")
	}
	bad2 := &Config{Default: TenantConfig{Timezone: "UTC", Cutoff: "25:00"}}
	if Validate(bad2) == nil {
		t.Fatal("非法 cutoff 应校验失败")
	}
	if _, err := ParseConfig([]byte("{not-json")); err == nil {
		t.Fatal("坏 JSON 应解析失败")
	}
}
