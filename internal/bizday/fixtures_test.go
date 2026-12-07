package bizday

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 本测试是 artifacts/tools/oracle_check.py 的 Go 侧对账：
// 不读 Python 的任何结果，只用本包 DayAt 复算 artifacts 里的逐轮标签，
// 并与 artifacts/result.json 的汇总数字逐条对齐。
// 若 artifacts/ 不在（例如只拷贝了代码的环境）则跳过。

type fixtureRow struct {
	Tenant      string `json:"tenant"`
	Period      string `json:"period"`
	Round       string `json:"round"`
	BusinessDay string `json:"business_day"`
	NaturalDay  string `json:"natural_day"`
	UTCDay      string `json:"utc_day"`
}

type fixtureResult struct {
	Totals struct {
		Rounds               int     `json:"rounds"`
		MismatchRounds       int     `json:"mismatch_rounds"`
		MismatchSharePct     float64 `json:"mismatch_share_pct"`
		UTCDayMismatchRounds int     `json:"utc_day_mismatch_rounds"`
	} `json:"totals"`
	ByTenant []struct {
		Tenant         string `json:"tenant"`
		Rounds         int    `json:"rounds"`
		MismatchRounds int    `json:"mismatch_rounds"`
	} `json:"by_tenant"`
	Reload struct {
		FromVersion     int    `json:"from_version"`
		ToVersion       int    `json:"to_version"`
		ChangedTenant   string `json:"changed_tenant"`
		ChangedRounds   int    `json:"changed_rounds"`
		UnchangedRounds int    `json:"unchanged_rounds"`
		Examples        []struct {
			Tenant   string `json:"tenant"`
			RoundUTC string `json:"round_utc"`
			Before   string `json:"before"`
			After    string `json:"after"`
		} `json:"examples"`
	} `json:"reload"`
	DstBoundaries []struct {
		Tenant      string `json:"tenant"`
		Timezone    string `json:"timezone"`
		Cutoff      string `json:"cutoff"`
		BusinessDay string `json:"business_day"`
		StartLocal  string `json:"start_local"`
		EndLocal    string `json:"end_local"`
		LengthSec   int    `json:"length_sec"`
		Note        string `json:"note"`
	} `json:"dst_boundaries"`
}

func artifactsRoot(t *testing.T) string {
	t.Helper()
	// 测试工作目录是包目录 internal/bizday。
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "artifacts", "results", "rounds.jsonl")); err != nil {
		t.Skipf("artifacts 证据目录不存在，跳过对账测试: %v", err)
	}
	return root
}

func loadFixtureConfig(t *testing.T, root, name string) *Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "artifacts", "config", name))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		t.Fatalf("解析 %s: %v", name, err)
	}
	return cfg
}

func loadFixtureRows(t *testing.T, root string) []fixtureRow {
	t.Helper()
	f, err := os.Open(filepath.Join(root, "artifacts", "results", "rounds.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	// rounds.jsonl 单行较长（含全部字段），放宽扫描缓冲。
	scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	var rows []fixtureRow
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var r fixtureRow
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("rounds.jsonl 行解析失败: %v", err)
		}
		rows = append(rows, r)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestArtifactReconciliation(t *testing.T) {
	root := artifactsRoot(t)
	cfg := loadFixtureConfig(t, root, "bizday.v1.json")
	resultData, err := os.ReadFile(filepath.Join(root, "artifacts", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want fixtureResult
	if err := json.Unmarshal(resultData, &want); err != nil {
		t.Fatal(err)
	}
	rows := loadFixtureRows(t, root)

	if len(rows) != want.Totals.Rounds {
		t.Fatalf("轮次数 %d vs result.json %d", len(rows), want.Totals.Rounds)
	}

	mismatch := 0
	utcMismatch := 0
	perTenant := map[string]int{}
	perTenantRounds := map[string]int{}
	for i, r := range rows {
		ts, err := time.Parse(time.RFC3339, r.Round)
		if err != nil {
			t.Fatalf("第 %d 行时间解析失败 %q: %v", i+1, r.Round, err)
		}
		rule, err := cfg.Rule(r.Tenant)
		if err != nil {
			t.Fatalf("第 %d 行租户 %s 口径: %v", i+1, r.Tenant, err)
		}
		biz := DayAt(ts, rule)
		nat := NaturalDayAt(ts, rule.Location)
		utc := ts.UTC().Format(DateLayout)

		// Go 实现必须逐条复现 rounds.jsonl 的标签（该文件由参考 Go 工具产出，
		// 且已被 Python 预言机按独立口径验证）。
		if biz != r.BusinessDay {
			t.Errorf("第 %d 行 %s %s: Go 业务日 %s != 标签 %s", i+1, r.Tenant, r.Round, biz, r.BusinessDay)
		}
		if nat != r.NaturalDay {
			t.Errorf("第 %d 行 %s %s: Go 自然日 %s != 标签 %s", i+1, r.Tenant, r.Round, nat, r.NaturalDay)
		}
		if utc != r.UTCDay {
			t.Errorf("第 %d 行 %s %s: UTC 日 %s != 字段 %s", i+1, r.Tenant, r.Round, utc, r.UTCDay)
		}
		if biz != nat {
			mismatch++
			perTenant[r.Tenant]++
		}
		perTenantRounds[r.Tenant]++
		if utc != biz {
			utcMismatch++
		}
	}

	if mismatch != want.Totals.MismatchRounds {
		t.Errorf("业务日/自然日错配 %d 条 vs result.json %d", mismatch, want.Totals.MismatchRounds)
	}
	share := math.Round(float64(mismatch)*10000/float64(len(rows))) / 100
	if share != want.Totals.MismatchSharePct {
		t.Errorf("错配占比 %.2f%% vs result.json %.2f%%", share, want.Totals.MismatchSharePct)
	}
	if utcMismatch != want.Totals.UTCDayMismatchRounds {
		t.Errorf("UTC 日口径错配 %d vs result.json %d", utcMismatch, want.Totals.UTCDayMismatchRounds)
	}
	for _, pt := range want.ByTenant {
		if perTenant[pt.Tenant] != pt.MismatchRounds {
			t.Errorf("租户 %s 错配 Go 复算 %d vs result.json %d", pt.Tenant, perTenant[pt.Tenant], pt.MismatchRounds)
		}
		if perTenantRounds[pt.Tenant] != pt.Rounds {
			t.Errorf("租户 %s 轮次 %d vs result.json %d", pt.Tenant, perTenantRounds[pt.Tenant], pt.Rounds)
		}
	}
	t.Logf("对账通过：rows=%d mismatch=%d share=%.2f%% utc_mismatch=%d", len(rows), mismatch, share, utcMismatch)
}

// TestArtifactV2ReloadDelta 验证配置中心 v1→v2（cn-cloud cutoff 06:00→04:00）
// 只改变 16 条轮次的业务日标签，且与 result.json.reload 完全一致。
func TestArtifactV2ReloadDelta(t *testing.T) {
	root := artifactsRoot(t)
	cfg1 := loadFixtureConfig(t, root, "bizday.v1.json")
	cfg2 := loadFixtureConfig(t, root, "bizday.v2.json")
	resultData, _ := os.ReadFile(filepath.Join(root, "artifacts", "result.json"))
	var want fixtureResult
	if err := json.Unmarshal(resultData, &want); err != nil {
		t.Fatal(err)
	}
	rows := loadFixtureRows(t, root)

	changed := 0
	changedTenants := map[string]int{}
	for _, r := range rows {
		ts, _ := time.Parse(time.RFC3339, r.Round)
		rule1, err := cfg1.Rule(r.Tenant)
		if err != nil {
			t.Fatal(err)
		}
		rule2, err := cfg2.Rule(r.Tenant)
		if err != nil {
			t.Fatal(err)
		}
		b1 := DayAt(ts, rule1)
		b2 := DayAt(ts, rule2)
		if b1 != b2 {
			changed++
			changedTenants[r.Tenant]++
		}
	}
	if changed != want.Reload.ChangedRounds {
		t.Fatalf("v1→v2 标签变更 %d 条 vs result.json %d", changed, want.Reload.ChangedRounds)
	}
	if len(changedTenants) != 1 || changedTenants[want.Reload.ChangedTenant] != changed {
		t.Fatalf("变更租户分布 %v，应只含 %s", changedTenants, want.Reload.ChangedTenant)
	}
	if len(rows)-changed != want.Reload.UnchangedRounds {
		t.Fatalf("未变更 %d vs %d", len(rows)-changed, want.Reload.UnchangedRounds)
	}
	for _, ex := range want.Reload.Examples {
		ts, err := time.Parse(time.RFC3339, ex.RoundUTC)
		if err != nil {
			t.Fatal(err)
		}
		r1, _ := cfg1.Rule(ex.Tenant)
		r2, _ := cfg2.Rule(ex.Tenant)
		if got := DayAt(ts, r1); got != ex.Before {
			t.Errorf("示例 %s %s v1=%s want %s", ex.Tenant, ex.RoundUTC, got, ex.Before)
		}
		if got := DayAt(ts, r2); got != ex.After {
			t.Errorf("示例 %s %s v2=%s want %s", ex.Tenant, ex.RoundUTC, got, ex.After)
		}
	}
}

// TestArtifactDstBoundaries 用 Go DayRange 复算 result.json 的 DST 边界行。
func TestArtifactDstBoundaries(t *testing.T) {
	root := artifactsRoot(t)
	resultData, _ := os.ReadFile(filepath.Join(root, "artifacts", "result.json"))
	var want fixtureResult
	if err := json.Unmarshal(resultData, &want); err != nil {
		t.Fatal(err)
	}
	for _, b := range want.DstBoundaries {
		rule, err := buildRule(b.Tenant, TenantConfig{
			Tenant:   b.Tenant,
			Timezone: b.Timezone,
			Cutoff:   b.Cutoff,
		})
		if err != nil {
			t.Fatalf("dst 行 %s %s: %v", b.BusinessDay, b.Cutoff, err)
		}
		if b.EndLocal == "" {
			// 02:30 缺口钳制用例：只校验起点钳到 03:00+02:00。
			got, err := CutoffInstant(b.BusinessDay, rule)
			if err != nil {
				t.Fatal(err)
			}
			wantStart, err := time.Parse(time.RFC3339, b.StartLocal)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(wantStart) {
				t.Errorf("缺口用例 %s cutoff %s: got %s want %s（%s）",
					b.BusinessDay, b.Cutoff, got, wantStart, b.Note)
			}
			continue
		}
		start, end, err := DayRange(b.BusinessDay, rule)
		if err != nil {
			t.Fatal(err)
		}
		wantStart, _ := time.Parse(time.RFC3339, b.StartLocal)
		wantEnd, _ := time.Parse(time.RFC3339, b.EndLocal)
		if !start.Equal(wantStart) {
			t.Errorf("%s %s start=%s want %s", b.Tenant, b.BusinessDay, start.Format(time.RFC3339), b.StartLocal)
		}
		if !end.Equal(wantEnd) {
			t.Errorf("%s %s end=%s want %s", b.Tenant, b.BusinessDay, end.Format(time.RFC3339), b.EndLocal)
		}
		if got := int(end.Sub(start).Seconds()); got != b.LengthSec {
			t.Errorf("%s %s length=%d want %d", b.Tenant, b.BusinessDay, got, b.LengthSec)
		}
	}
}
