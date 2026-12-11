// Command stage4_compare is the stage 4 before/after stand: it evaluates, with the code of the checkout it is
// built in, readiness, illness suspicion, the stress-signal inputs and the Energy verdict for every wake date
// of the last N days, and writes one per-date CSV. It needs the stand_export.go wrappers in internal/storage
// (identical in both checkouts) and a read-only connection. Run it once per checkout and compare the CSVs
// with the aggregate script; the CSVs hold personal values and must not be committed.
package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"health-receiver/internal/storage"
)

func f(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'g', 8, 64)
}

func main() {
	dsn := flag.String("dsn", "", "postgres DSN (use default_transaction_read_only=on)")
	schema := flag.String("schema", "health", "tenant schema")
	out := flag.String("out", "", "output CSV path")
	days := flag.Int("days", 365, "number of wake dates")
	workers := flag.Int("workers", 4, "parallel per-date workers")
	flag.Parse()
	if *dsn == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "--dsn and --out are required")
		os.Exit(2)
	}
	if *workers < 1 {
		fmt.Fprintln(os.Stderr, "--workers must be greater than zero")
		os.Exit(2)
	}
	ctx := context.Background()
	db, err := storage.NewWithSchema(ctx, *dsn, *schema)
	must(err)
	defer db.Close()

	pcfg, err := pgxpool.ParseConfig(*dsn)
	must(err)
	pcfg.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{*schema}.Sanitize()
	pg, err := pgxpool.NewWithConfig(ctx, pcfg)
	must(err)
	defer pg.Close()
	var last string
	must(pg.QueryRow(ctx, `select max(substring(date::text,1,10)) from daily_scores`).Scan(&last))
	lastT, _ := time.Parse("2006-01-02", last)
	day := func(t time.Time, n int) string { return t.AddDate(0, 0, n).Format("2006-01-02") }
	dates := make([]string, *days)
	for i := range dates {
		dates[i] = day(lastT, -(*days - 1 - i))
	}
	from := dates[0]

	type rec struct {
		hrObs, hrvObs, hrBase, hrvBase, dailyRHR, dailyHRV string
		rScore, rBand, rConf, rZ                           string
		sRHR, sDrop, sFlags, sGated                        string
		iConf, iRHR, iHRV                                  string
		eVerdict, eZ, eAbs, eRHRZ, eScore                  string
		eCur, eCap, eSnap, eSnapBank                       string
	}
	rec_ := make(map[string]*rec, len(dates))
	for _, d := range dates {
		rec_[d] = &rec{}
	}

	// coverage: night series and daily series
	nights, err := db.StandNights(ctx, day(lastT, -(*days-1)-34), last)
	must(err)
	cnt := func(d, ch string) int {
		own, ok := nights[d]
		if !ok {
			return 0
		}
		cohort := own.HRCohort
		if ch == "hrv" {
			cohort = own.HRVCohort
		}
		n := 0
		dt, _ := time.Parse("2006-01-02", d)
		for k := 7; k <= 29; k++ {
			o, ok := nights[day(dt, -k)]
			if !ok {
				continue
			}
			if ch == "hr" && o.HR != nil && o.HRCohort == cohort {
				n++
			}
			if ch == "hrv" && o.HRV != nil && o.HRVCohort == cohort {
				n++
			}
		}
		return n
	}
	for _, d := range dates {
		r := rec_[d]
		if n, ok := nights[d]; ok {
			if n.HR != nil {
				r.hrObs = "1"
				r.hrBase = strconv.Itoa(cnt(d, "hr"))
			}
			if n.HRV != nil {
				r.hrvObs = "1"
				r.hrvBase = strconv.Itoa(cnt(d, "hrv"))
			}
		}
	}
	rows, err := pg.Query(ctx, `select substring(date::text,1,10), rhr_avg::float8, hrv_avg::float8 from daily_scores where substring(date::text,1,10) >= $1`, from)
	must(err)
	for rows.Next() {
		var d string
		var a, b *float64
		must(rows.Scan(&d, &a, &b))
		if r := rec_[d]; r != nil {
			r.dailyRHR, r.dailyHRV = f(a), f(b)
		}
	}
	must(rows.Err())
	rows.Close()

	// readiness
	rr, err := db.StandReadiness(ctx, from, last)
	must(err)
	for _, x := range rr {
		if r := rec_[x.Date]; r != nil {
			if x.Raw != nil {
				r.rScore = strconv.Itoa(*x.Raw)
			}
			r.rBand, r.rConf, r.rZ = x.Band, x.Confidence, f(x.HRVZToday)
		}
	}
	fmt.Fprintln(os.Stderr, "readiness done")

	// stress
	for i := 0; i < len(dates); i += 128 {
		j := min(i+128, len(dates))
		sr, err := db.StandStress(ctx, dates[i:j])
		must(err)
		for _, x := range sr {
			r := rec_[x.Date]
			r.sRHR, r.sDrop = f(x.RHR), f(x.Drop)
			fl := ""
			for _, s := range x.Flags {
				fl += s + ";"
			}
			r.sFlags = fl
			r.sGated = strconv.FormatBool(x.Gated)
		}
	}
	fmt.Fprintln(os.Stderr, "stress done")

	// illness + energy per date
	var wg sync.WaitGroup
	var mu sync.Mutex
	ch := make(chan string)
	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range ch {
				ill, ierr := db.IllnessSuspicionForDate(d, nil)
				en, eerr := db.StandEnergy(ctx, d)
				mu.Lock()
				r := rec_[d]
				if ierr != nil {
					r.iConf = "ERR"
					fmt.Fprintln(os.Stderr, "illness error:", ierr)
				} else if ill != nil {
					r.iConf = ill.Confidence
					for _, s := range ill.Signals {
						st := s.Status + "/" + s.Strength
						switch s.Metric {
						case "resting_heart_rate", "rhr":
							r.iRHR = st
						case "heart_rate_variability", "hrv":
							r.iHRV = st
						}
					}
				}
				if eerr != nil {
					r.eVerdict = "ERR"
					fmt.Fprintln(os.Stderr, "energy error:", eerr)
				} else if en.Ok {
					r.eVerdict, r.eZ, r.eAbs, r.eRHRZ = en.Verdict, strconv.FormatFloat(en.HRVZ, 'g', 8, 64), strconv.FormatBool(en.HRVZAbs), f(en.RHRZ)
					r.eScore = strconv.Itoa(en.Readines)
					r.eCur, r.eCap, r.eSnap, r.eSnapBank = strconv.Itoa(en.Current), strconv.Itoa(en.Capacity), strconv.FormatBool(en.Snapshot), strconv.Itoa(en.SnapshotBank)
				}
				mu.Unlock()
			}
		}()
	}
	for _, d := range dates {
		ch <- d
	}
	close(ch)
	wg.Wait()

	if b, err := db.ComputeUserVerdictBands(ctx); err == nil {
		fmt.Fprintf(os.Stderr, "verdict bands: mode=%s rest<=%d recovery<=%d push>=%d used_days=%d\n", b.CalibrationMode, b.Rest, b.Recovery, b.PushHard, b.UsedDays)
	}

	fh, err := os.Create(*out)
	must(err)
	defer fh.Close()
	w := csv.NewWriter(fh)
	w.Write([]string{"i", "hr_obs", "hrv_obs", "hr_base_n", "hrv_base_n", "daily_rhr", "daily_hrv", "r_score", "r_band", "r_conf", "r_hrvz",
		"s_rhr", "s_drop", "s_flags", "s_gated", "i_conf", "i_rhr", "i_hrv", "e_verdict", "e_hrvz", "e_hrvz_absent", "e_rhrz", "e_readiness", "e_current", "e_capacity", "e_snapshot", "e_snapshot_bank"})
	for i, d := range dates {
		r := rec_[d]
		w.Write([]string{strconv.Itoa(i), r.hrObs, r.hrvObs, r.hrBase, r.hrvBase, r.dailyRHR, r.dailyHRV, r.rScore, r.rBand, r.rConf, r.rZ,
			r.sRHR, r.sDrop, r.sFlags, r.sGated, r.iConf, r.iRHR, r.iHRV, r.eVerdict, r.eZ, r.eAbs, r.eRHRZ, r.eScore, r.eCur, r.eCap, r.eSnap, r.eSnapBank})
	}
	w.Flush()
	must(w.Error())
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
