// Command bizaudit 用 Go 侧 internal/bizday 口径复算 artifacts 中的逐轮标签，
// 并与 artifacts/result.json 的汇总数字对账。
//
// 它是 artifacts/tools/oracle_check.py 的 Go 同构核对：两边各自独立实现
// （Python 只用标准库 zoneinfo，Go 用 internal/bizday），口径同为
// 租户本地墙钟 [cutoff, 次日 cutoff)、半开、等号归新业务日。
//
// 用法：
//
//	go run ./cmd/bizaudit -root .
//	go run ./cmd/bizaudit -root . -dump artifacts/results/mismatch.csv
package main

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gotask/internal/bizday"
)

type row struct {
	Tenant      string `json:"tenant"`
	Period      string `json:"period"`
	Round       string `json:"round"`
	BusinessDay string `json:"business_day"`
	NaturalDay  string `json:"natural_day"`
	UTCDay      string `json:"utc_day"`
}

type report struct {
	Totals struct {
		Rounds               int     `json:"rounds"`
		MismatchRounds       int     `json:"mismatch_rounds"`
		MismatchSharePct     float64 `json:"mismatch_share_pct"`
		UTCDayMismatchRounds int     `json:"utc_day_mismatch_rounds"`
	} `json:"totals"`
	ByTenant []struct {
		Tenant         string  `json:"tenant"`
		Timezone       string  `json:"timezone"`
		Cutoff         string  `json:"cutoff"`
		Rounds         int     `json:"rounds"`
		MismatchRounds int     `json:"mismatch_rounds"`
		MismatchShare  float64 `json:"mismatch_share_pct"`
	} `json:"by_tenant"`
	Reload struct {
		ChangedTenant   string `json:"changed_tenant"`
		ChangedRounds   int    `json:"changed_rounds"`
		UnchangedRounds int    `json:"unchanged_rounds"`
	} `json:"reload"`
}

type mismatchRecord struct {
	Tenant      string
	RoundUTC    string
	Local       string
	Timezone    string
	Cutoff      string
	BusinessDay string
	NaturalDay  string
}

func main() {
	root := flag.String("root", ".", "仓库根目录（artifacts 的父目录）")
	cfgPath := flag.String("config", "artifacts/config/bizday.v1.json", "业务日配置快照路径（相对 root）")
	v2Path := flag.String("config-v2", "artifacts/config/bizday.v2.json", "第二版配置快照路径（用于热加载差异核对，不存在则跳过）")
	roundsPath := flag.String("rounds", "artifacts/results/rounds.jsonl", "逐轮标签 jsonl 路径（相对 root）")
	resultPath := flag.String("result", "artifacts/result.json", "Go 侧汇总结果路径（相对 root）")
	dumpPath := flag.String("dump", "", "若设置，把业务日/自然日错配明细导出为 CSV 到该路径")
	flag.Parse()

	if err := run(*root, *cfgPath, *v2Path, *roundsPath, *resultPath, *dumpPath); err != nil {
		fmt.Fprintln(os.Stderr, "bizaudit 失败:", err)
		os.Exit(1)
	}
}

func run(root, cfgRel, v2Rel, roundsRel, resultRel, dump string) error {
	cfg, err := bizday.ParseConfig(mustRead(filepath.Join(root, cfgRel)))
	if err != nil {
		return fmt.Errorf("加载配置 %s: %w", cfgRel, err)
	}
	var want report
	if err := json.Unmarshal(mustRead(filepath.Join(root, resultRel)), &want); err != nil {
		return fmt.Errorf("解析 %s: %w", resultRel, err)
	}
	rows, err := readRows(filepath.Join(root, roundsRel))
	if err != nil {
		return err
	}

	var failures []string
	check := func(ok bool, msg string) {
		if ok {
			fmt.Println("PASS", msg)
		} else {
			fmt.Println("FAIL", msg)
			failures = append(failures, msg)
		}
	}

	mismatch := 0
	utcMismatch := 0
	perTenant := map[string]int{}
	perTenantRounds := map[string]int{}
	var mismatches []mismatchRecord

	for i, r := range rows {
		ts, err := time.Parse(time.RFC3339, r.Round)
		if err != nil {
			return fmt.Errorf("第 %d 行时间 %q: %w", i+1, r.Round, err)
		}
		rule, err := cfg.Rule(r.Tenant)
		if err != nil {
			return fmt.Errorf("第 %d 行租户 %s: %w", i+1, r.Tenant, err)
		}
		biz := bizday.DayAt(ts, rule)
		nat := bizday.NaturalDayAt(ts, rule.Location)
		utc := ts.UTC().Format(bizday.DateLayout)

		if biz != r.BusinessDay {
			failures = append(failures, fmt.Sprintf("%s %s 业务日 %s != 复算 %s", r.Tenant, r.Round, r.BusinessDay, biz))
		}
		if nat != r.NaturalDay {
			failures = append(failures, fmt.Sprintf("%s %s 自然日 %s != 复算 %s", r.Tenant, r.Round, r.NaturalDay, nat))
		}
		if utc != r.UTCDay {
			failures = append(failures, fmt.Sprintf("%s %s UTC 日 %s != 字段 %s", r.Tenant, r.Round, utc, r.UTCDay))
		}
		perTenantRounds[r.Tenant]++
		if biz != nat {
			mismatch++
			perTenant[r.Tenant]++
			mismatches = append(mismatches, mismatchRecord{
				Tenant:      r.Tenant,
				RoundUTC:    r.Round,
				Local:       ts.In(rule.Location).Format("2006-01-02T15:04:05-07:00"),
				Timezone:    rule.Timezone,
				Cutoff:      rule.Cutoff,
				BusinessDay: biz,
				NaturalDay:  nat,
			})
		}
		if utc != biz {
			utcMismatch++
		}
	}

	share := math.Round(float64(mismatch)*10000/float64(len(rows))) / 100
	check(len(rows) == want.Totals.Rounds, fmt.Sprintf("轮次 %d vs result.json %d", len(rows), want.Totals.Rounds))
	check(mismatch == want.Totals.MismatchRounds, fmt.Sprintf("归属错误 %d 条 vs result.json %d", mismatch, want.Totals.MismatchRounds))
	check(share == want.Totals.MismatchSharePct, fmt.Sprintf("错误占比 %.2f%% vs result.json %.2f%%", share, want.Totals.MismatchSharePct))
	check(utcMismatch == want.Totals.UTCDayMismatchRounds, fmt.Sprintf("UTC 自然日错误 %d vs result.json %d", utcMismatch, want.Totals.UTCDayMismatchRounds))
	check(len(failures) == 0, "逐条标签与配置口径一致")
	for _, e := range failures {
		if strings.HasPrefix(e, "PASS ") || strings.HasPrefix(e, "FAIL ") {
			continue
		}
		if len(failures) <= 10 {
			fmt.Println("  " + e)
		}
	}

	fmt.Println()
	fmt.Printf("%-14s %-18s %-7s %6s %8s %9s\n", "tenant", "timezone", "cutoff", "rounds", "errors", "share")
	tenants := make([]string, 0, len(want.ByTenant))
	wantByTenant := map[string]struct {
		rounds, mis int
		tz, cut     string
	}{}
	for _, t := range want.ByTenant {
		tenants = append(tenants, t.Tenant)
		wantByTenant[t.Tenant] = struct {
			rounds, mis int
			tz, cut     string
		}{t.Rounds, t.MismatchRounds, t.Timezone, t.Cutoff}
	}
	sort.Strings(tenants)
	tenantOK := true
	for _, name := range tenants {
		w := wantByTenant[name]
		gotMis := perTenant[name]
		gotRounds := perTenantRounds[name]
		mark := "OK"
		if gotMis != w.mis || gotRounds != w.rounds {
			mark = "MISMATCH"
			tenantOK = false
		}
		shareT := math.Round(float64(gotMis)*10000/float64(gotRounds)) / 100
		fmt.Printf("%-14s %-18s %-7s %6d %8d %8.2f%%  %s\n", name, w.tz, w.cut, gotRounds, gotMis, shareT, mark)
	}
	check(tenantOK, "逐租户错误条数与 result.json 一致")

	// v1→v2 热加载差异核对（配置中心改口径不发版的证据）。
	if v2data, err := os.ReadFile(filepath.Join(root, v2Rel)); err == nil {
		cfg2, err := bizday.ParseConfig(v2data)
		if err != nil {
			return fmt.Errorf("加载 v2 配置 %s: %w", v2Rel, err)
		}
		changed := 0
		changedTenants := map[string]int{}
		for _, r := range rows {
			ts, _ := time.Parse(time.RFC3339, r.Round)
			r1, err := cfg.Rule(r.Tenant)
			if err != nil {
				return err
			}
			r2, err := cfg2.Rule(r.Tenant)
			if err != nil {
				return err
			}
			if bizday.DayAt(ts, r1) != bizday.DayAt(ts, r2) {
				changed++
				changedTenants[r.Tenant]++
			}
		}
		check(changed == want.Reload.ChangedRounds,
			fmt.Sprintf("配置 v1→v2 改口径影响 %d 轮 vs result.json reload.changed_rounds=%d（租户分布 %v）",
				changed, want.Reload.ChangedRounds, changedTenants))
		check(len(rows)-changed == want.Reload.UnchangedRounds,
			fmt.Sprintf("v2 未变更 %d 轮 vs %d", len(rows)-changed, want.Reload.UnchangedRounds))
	} else if !os.IsNotExist(err) {
		return err
	}

	if dump != "" {
		if err := writeMismatchCSV(dump, mismatches); err != nil {
			return fmt.Errorf("导出 CSV: %w", err)
		}
		fmt.Printf("\n已导出 %d 条归属错误明细 -> %s\n", len(mismatches), dump)
	}

	fmt.Printf("\nsummary rows=%d mismatch=%d share=%.2f%% utc_mismatch=%d\n", len(rows), mismatch, share, utcMismatch)
	if len(failures) > 0 || !tenantOK {
		return fmt.Errorf("对账存在不一致，见上方 FAIL")
	}
	return nil
}

func readRows(path string) ([]row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	var rows []row
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r row
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("%s 行解析: %w", path, err)
		}
		rows = append(rows, r)
	}
	return rows, sc.Err()
}

func writeMismatchCSV(path string, recs []mismatchRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{"tenant", "round_utc", "local_time", "timezone", "cutoff", "business_day", "natural_day"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, m := range recs {
		if err := w.Write([]string{m.Tenant, m.RoundUTC, m.Local, m.Timezone, m.Cutoff, m.BusinessDay, m.NaturalDay}); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func mustRead(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取文件失败:", path, err)
		os.Exit(1)
	}
	return data
}
