//go:build stand

package storage

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

type standNightRun struct {
	Name    string
	Removed []string
}

type standNightCounts struct {
	Runs, Dates, Removed, Scored, Paired, BandChanges, LostOnRetained    int
	LostSleepOnly, LostVitalsOnly, LostBoth, UnexplainedLoss, Eligible90 int
	StaleHR, StaleHRV, StaleUsed, StaleReadinessUsed, RemovedScored      int
}

// TestStandNightSensitivity applies missingness to the selected night observations,
// not the raw receipts. It deliberately does not simulate morning delivery.
func TestStandNightSensitivity(t *testing.T) {
	var cfg struct {
		Socket, Start, End                                                       string
		GatesOnly, IllnessVariants, IllnessSparse, IllnessSeven, IllnessModerate bool
		Port                                                                     uint16
		Runs                                                                     []standNightRun
	}
	raw := os.Getenv("STAND_NIGHT_CONFIG")
	if raw == "" {
		t.Skip("run via scripts/stand/replay/diagnose.py")
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || !filepath.IsAbs(cfg.Socket) || cfg.Port == 0 || len(cfg.Runs) == 0 || cfg.Runs[0].Name != "full" {
		t.Fatal("invalid stand config")
	}
	a, e := time.Parse(time.DateOnly, cfg.Start)
	b, f := time.Parse(time.DateOnly, cfg.End)
	if e != nil || f != nil || b.Before(a) || b.Sub(a) > 3660*24*time.Hour {
		t.Fatal("invalid stand dates")
	}
	timeout := 5 * time.Minute
	if cfg.IllnessVariants {
		timeout = 11 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	pc, err := pgxpool.ParseConfig("user=postgres dbname=aistack sslmode=disable")
	if err != nil {
		t.Fatal("stand config")
	}
	c := pc.ConnConfig
	c.Host, c.Port, c.Fallbacks = cfg.Socket, cfg.Port, nil
	c.RuntimeParams = map[string]string{"default_transaction_read_only": "on", "search_path": "pg_catalog,health", "timezone": "Europe/Belgrade"}
	pc.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal("stand pool")
	}
	defer pool.Close()
	var ok bool
	err = pool.QueryRow(ctx, `select inet_server_addr() is null and current_setting('transaction_read_only')='on'
 and count(*)=1 and bool_and(is_admin and schema_name='health' and password_hash='stand-disabled-no-login') from health_registry.users`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("local read-only stand marker required")
	}
	db := &DB{pool: pool}
	checkStandReceipts(t, ctx, pool, cfg.Start, cfg.End)
	checkStandActivity(t, ctx, db, cfg.End)
	report, err := db.ComputeStressValidationReport(ctx, "Europe/Belgrade", cfg.End, 30)
	if err != nil || report.Channel3Sleep.OnsetLatencyR != nil || report.Channel3Sleep.AgreementVotes > 2 {
		t.Fatal("stand stress pairs failed")
	}
	t.Logf("stress window: %d load dates, %d with sleep observations", report.Days, report.Channel3Sleep.N)
	from := subtractDays(cfg.Start, readinessHistoryWindowDays)
	_, _, sleep, err := db.readinessSourceMaps(ctx, from, cfg.End)
	if err != nil {
		t.Fatal("stand source maps failed")
	}
	nightStart := subtractDays(cfg.Start, 89)
	nights, err := db.readinessNights(ctx, nightStart, cfg.End)
	if err != nil {
		t.Fatal("stand night series failed")
	}
	var dates []string
	for d := a; !d.After(b); d = d.AddDate(0, 0, 1) {
		dates = append(dates, d.Format(time.DateOnly))
	}
	if !cfg.GatesOnly {
		checkStandWorkouts(t, ctx, db, dates)
	}
	ls := health.GetStrings("en")
	available := map[string]string{}
	rs, err := pool.Query(ctx, `select distinct on(date) date,bank,drain_delta,restore_delta,formula_version,flags,components from energy_snapshots where date between $1 and $2 and not (flags && array['missing_sleep_input',$3]::text[]) order by date,ts_bucket desc`, cfg.Start, cfg.End, energySnapshotStaleFlag)
	if err != nil {
		t.Fatal("stand energy dates")
	}
	snapshots := map[string]LatestEnergySnapshot{}
	defer rs.Close()
	for rs.Next() {
		var d string
		var snap LatestEnergySnapshot
		if rs.Scan(&d, &snap.Bank, &snap.DrainDelta, &snap.RestoreDelta, &snap.FormulaVersion, &snap.Flags, &snap.Components) != nil {
			t.Fatal("stand energy scan")
		}
		snapshots[d] = snap
	}
	rs.Close()
	if rs.Err() != nil {
		t.Fatal("stand energy read")
	}
	for d, snap := range snapshots {
		display, err := db.energySnapshotDisplay(&snap)
		if err != nil || display.Capacity == nil {
			t.Fatal("stand snapshot basis")
		}
		bank := &health.EnergyBank{Capacity: *display.Capacity, MorningLevel: display.MorningLevel, SnapshotComponents: snap.Components, Flags: snap.Flags, HRVZAbsent: true}
		if err := db.applySnapshotGuidanceSQL(ctx, &health.BriefingResponse{EnergyBank: bank}, health.DefaultMorningVerdictBands(), ls); err != nil || bank.ActionVerdict == "" {
			t.Fatal("stand snapshot guidance")
		}
		available[d] = bank.ActionVerdict
	}
	base := map[string]readinessMacroRow{}
	readyControl := map[string]bool{}
	controlVitals := map[string]health.EnergyNightVitals{}
	gates := map[string]*standGates{}
	var advice []standAdvice
	controlTwo := map[string]*float64{}
	illness := newStandIllness(t, ctx, db, dates, &NightSeries{From: nightStart, To: cfg.End, nights: nights})
	totals := map[string]*standNightCounts{}
	if cfg.IllnessVariants {
		illness.compareVariants(t, ctx, db, cfg.Runs, dates, nights, cfg.IllnessSparse, cfg.IllnessSeven, cfg.IllnessModerate)
		return
	}
	// As in the briefing, look for a dated v8 score before the first
	// evaluation day. Never borrow a score from a different formula.
	var preceding []string
	for i := 30; i > 0; i-- {
		preceding = append(preceding, subtractDays(cfg.Start, i))
	}
	prior, err := db.StandHistory(ctx, preceding)
	if err != nil {
		t.Fatal("K3 history lookup")
	}
	seed := ""
	for _, d := range preceding {
		if _, ok := prior[d]; ok {
			seed = d
		}
	}
	t.Logf("K3 prior scores=%d", len(prior))
	for _, run := range cfg.Runs {
		group, _, _ := strings.Cut(run.Name, "-")
		if totals[group] == nil {
			totals[group] = &standNightCounts{}
		}
		stat := totals[group]
		stat.Runs++
		if gates[group] == nil {
			gates[group] = &standGates{}
		}
		gate := gates[group]
		last := seed
		var previousZ *float64
		held := ""
		ns := &NightSeries{From: nightStart, To: cfg.End, nights: maps.Clone(nights)}
		sm := maps.Clone(sleep)
		masked := map[string]bool{}
		for _, d := range run.Removed {
			delete(ns.nights, d)
			delete(sm, d)
			masked[d] = true
		}
		if run.Name == "T8" {
			standChangeDevice(ns, dates)
		}
		inputs := readinessHistoryInputs(dates, sm, ns.nights)
		rows, err := db.readReadinessMacroRows(ctx, "history", inputs, "", "")
		if err != nil || len(rows) != len(dates) {
			t.Fatalf("stand score query failed (%T, %d rows)", err, len(rows))
		}
		if run.Name == "full" {
			checkReadinessVariants(t, ctx, db, inputs, rows, sm)
		}
		for i, r := range rows {
			d := r.Date
			if d != dates[i] {
				t.Fatal("stand score dates out of order")
			}
			stat.Dates++
			if run.Name == "full" {
				base[d] = r
			}
			if masked[d] {
				stat.Removed++
				if r.Raw != nil {
					stat.RemovedScored++
				}
			}
			if r.Raw != nil {
				stat.Scored++
			}
			ref := base[d]
			if !masked[d] && ref.Raw != nil && r.Raw == nil {
				stat.LostOnRetained++
				present := len(r.ComponentsPresent)
				if r.RHRContribution == nil && standCanExtend(ns, d, health.NightChannelHR) {
					present++
				}
				if r.HRVContribution == nil && standCanExtend(ns, d, health.NightChannelHRV) {
					present++
				}
				if present >= 2 {
					stat.Eligible90++
				}
				lostSleep := ref.SleepContribution != nil && r.SleepContribution == nil
				lostVitals := (ref.HRVContribution != nil && r.HRVContribution == nil) || (ref.RHRContribution != nil && r.RHRContribution == nil)
				switch {
				case !((r.Status == "insufficient_components" && len(r.ComponentsPresent) == 1) ||
					(r.Status == "no_components" && len(r.ComponentsPresent) == 0)):
					stat.UnexplainedLoss++
				case lostSleep && lostVitals:
					stat.LostBoth++
				case lostSleep:
					stat.LostSleepOnly++
				case lostVitals:
					stat.LostVitalsOnly++
				default:
					stat.UnexplainedLoss++
				}
			}
			if ref.Band != nil && r.Band != nil {
				stat.Paired++
				if *ref.Band != *r.Band {
					stat.BandChanges++
				}
			}
			hr, hv := ns.Baseline(d, health.NightChannelHR), ns.Baseline(d, health.NightChannelHRV)
			en := health.BuildEnergyNightVitals(ns.Observation(d, health.NightChannelHRV), hv, ns.Observation(d, health.NightChannelHR), hr)
			if run.Name == "full" {
				controlVitals[d] = en
			}
			if r.Raw != nil {
				last = d
			}
			illness.observe(t, ctx, db, ns, d, gate, run.Name == "full", masked[d])
			gate.record(controlVitals[d], en, masked[d], last, d)
			if run.Name == "full" && last != "" {
				readyControl[d] = true
			}
			if readyControl[d] && last == "" {
				gate.ReadinessLost++
			}
			// Probe history availability separately from measuring tonight.
			// Only the reference cohort is needed on a removed date. Never use
			// this probe for scoring or for obtaining a z value.
			ready := hr.Usability() == "" || hv.Usability() == ""
			if masked[d] && nights[d] != nil {
				ns.nights[d] = nights[d]
				ready = ns.Baseline(d, health.NightChannelHR).Usability() == "" || ns.Baseline(d, health.NightChannelHRV).Usability() == ""
				delete(ns.nights, d)
			}
			if ready {
				gate.ReadyBase++
			}
			if available[d] != "" && !masked[d] {
				held = d
			}
			if group == "T7" && masked[d] {
				gate.GapDays++
				if held != "" && held < d && !masked[held] {
					gate.GapEnergy++
				}
				if last != "" && last < d && !masked[last] {
					gate.GapReadiness++
				}
			}
			if held != "" {
				gate.Answer++
				bank := health.EnergyBank{ValueDate: held, ActionVerdict: available[held]}
				if held != d {
					bank.Flags = []string{"missing_sleep_input"}
				}
				bank.ExpireHeldVerdict(d, ls)
				if bank.ActionVerdict != health.InsufficientData {
					gate.InDate++
					if held != d {
						gate.Held++
						if available[d] != "" && available[d] != bank.ActionVerdict {
							gate.HeldDifferent++
						}
					}
					if day, _ := time.Parse(time.DateOnly, d); day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
						gate.Weekdays++
					}
				}
				if held <= subtractDays(d, 3) && bank.ActionVerdict != health.InsufficientData {
					t.Fatal("unexpired held energy")
				}
			}
			if !masked[d] {
				support := sm[d] > 0 && sm[d] < 6.5
				if z := hr.ZToday(health.NightEstimatorMedianMAD); hr.Usability() == "" && z != nil && *z >= 1 {
					support = true
				}
				var consecutive *float64
				if previousZ != nil && en.HRVZ != nil && hv.Cohort == ns.Baseline(subtractDays(d, 1), health.NightChannelHRV).Cohort {
					z := max(*previousZ, *en.HRVZ)
					consecutive = &z
				}
				if run.Name == "full" {
					controlTwo[d] = consecutive
				}
				advice = append(advice, standAdvice{group, d, controlVitals[d].HRVZ, en.HRVZ, consecutive, support})
				if group == "T1" || group == "T2" || group == "T4" {
					advice = append(advice, standAdvice{group + "-two", d, controlTwo[d], consecutive, consecutive, support})
				}
			}
			previousZ = en.HRVZ
			if hr.Usability() == health.NightBaselineStale {
				stat.StaleHR++
				if en.RHRZ != nil || en.RHRBase != nil {
					stat.StaleUsed++
				}
				if r.RHRZ != nil {
					stat.StaleReadinessUsed++
				}
			}
			if hv.Usability() == health.NightBaselineStale {
				stat.StaleHRV++
				if en.HRVZ != nil {
					stat.StaleUsed++
				}
				if r.HRVZToday != nil {
					stat.StaleReadinessUsed++
				}
			}
		}
	}
	checkAdvice(t, ctx, db, advice)
	for _, g := range slices.Sorted(maps.Keys(gates)) {
		v := gates[g]
		t.Logf("gates %s %+v", g, *v)
		// These are raw control diagnostics. The paired policy is gated by --illness-moderate.
		if g == "T1" || g == "T2" || g == "T4" {
			limit := 2
			if g == "T1" {
				limit = 1
			}
			t.Logf("control %s K1_illness=%t K2_near=%t", g, v.NewModerate+v.NewHigh+v.SupportFar+v.MissingSignal == 0, v.Measured > 0 && v.SupportNear*100 <= limit*v.Measured)
		}
		if g == "T1" || g == "T2" || g == "T3" || g == "T4" || g == "T7" {
			ref, runs := gates["full"], totals[g].Runs
			active, base, minimum := v.InDate, ref.InDate*runs, 75
			if g == "T1" {
				minimum = 95
			}
			if g == "T3" {
				active, base, minimum = v.Weekdays, ref.Weekdays*runs, 90
			}
			pass := base > 0 && active*100 >= minimum*base
			if g == "T1" {
				pass = pass && v.Answer*100 >= 90*v.Days && v.DatedReadiness*100 >= 90*v.Days && ref.ReadyBase > 0 && v.ReadyBase*100 >= 90*ref.ReadyBase*runs
			}
			if g == "T7" {
				pass = v.GapDays == 21*runs && v.GapDays == v.GapEnergy && v.GapDays == v.GapReadiness
			}
			t.Logf("K3 %s fullReadiness=%d lost=%d", g, ref.DatedReadiness*runs, v.ReadinessLost)
			t.Logf("K3 %s pass=%t energy=%d readiness=%d days=%d active=%d/%d baseline=%d/%d gap=%d/%d/%d", g, pass, v.Answer, v.DatedReadiness, v.Days, active, base, v.ReadyBase, ref.ReadyBase*runs, v.GapDays, v.GapEnergy, v.GapReadiness)
			if !pass {
				t.Errorf("K3 coverage failed for %s", g)
			}
		}
		if v.MissingSignal > 0 {
			t.Error("unexpected signal on absent night")
		}
	}
	out, _ := json.Marshal(totals)
	t.Log(string(out))
	for group, stat := range totals {
		if stat.UnexplainedLoss > 0 {
			t.Errorf("%s: unexplained loss of readiness", group)
		}
		if stat.StaleUsed+stat.StaleReadinessUsed+stat.RemovedScored != 0 {
			t.Errorf("%s: stale input or score on an omitted night", group)
		}
	}
	if totals["full"].Scored == 0 {
		t.Fatal("no baseline scores")
	}
}

// standCanExtend checks eligibility only. Keep v8 freshness and the minimum
// of seven dates, stopping at the first observed cohort boundary.
func standCanExtend(ns *NightSeries, d, channel string) bool {
	today := ns.Observation(d, channel)
	if today == nil || today.Value <= 0 || today.Source == "" || today.Epoch == "" || today.Method == "" {
		return false
	}
	n, fresh := 0, 0
	for age := 1; age < 90; age++ {
		o := ns.Observation(subtractDays(d, age), channel)
		if o == nil {
			continue
		}
		if o.Cohort() != today.Cohort() {
			return false
		}
		if age < 7 || o.Value <= 0 {
			continue
		}
		n++
		if age <= health.NightBaselineFreshFirstDay {
			fresh++
		}
		if n == 7 {
			return age >= readinessHistoryWindowDays && fresh >= health.NightBaselineFreshMinNights
		}
	}
	return false
}

// Replay the last captured morning input no later than the first non-preview
// report. This checks the archived evaluator, not which packet was displayed.
func checkStandReceipts(t *testing.T, ctx context.Context, pool *pgxpool.Pool, start, end string) {
	t.Helper()
	const archive = `with mornings as (
   select distinct on(local_date) local_date,prepared_at from report_history
   where kind='morning' and not is_preview and local_date between $1 and $2
   order by local_date,revision,prepared_at
 ), selected as (
   select m.local_date, r.formula_version,r.inputs->'effective' as input,r.result
   from mornings m left join lateral (
     select formula_version,inputs,result from hdbt_decision_inputs
     where metric='readiness' and decision_key='morning/'||m.local_date and captured_at<=m.prepared_at
       and inputs->>'reader'='morning' and inputs->'effective'->>'Date'=m.local_date
     order by captured_at desc,input_hash limit 1
   ) r on true
 )
 select coalesce(formula_version,0),count(*),jsonb_agg(input order by local_date),
 jsonb_object_agg(local_date,result) from selected group by 1 order by 1`
	type batch struct {
		version, n      int
		inputs, results json.RawMessage
	}
	var batches []batch
	rows, err := pool.Query(ctx, archive, start, end)
	if err != nil {
		t.Fatal("stand receipt availability query failed")
	}
	for rows.Next() {
		var b batch
		if rows.Scan(&b.version, &b.n, &b.inputs, &b.results) != nil {
			rows.Close()
			t.Fatal("stand receipt scan failed")
		}
		batches = append(batches, b)
	}
	rows.Close()
	if rows.Err() != nil {
		t.Fatal("stand receipt read failed")
	}
	for _, b := range batches {
		var model string
		result := readinessResultJSON
		switch b.version {
		case 0:
			t.Logf("mornings without matching earlier receipt: %d", b.n)
			continue
		case 3:
			result = `jsonb_build_object('RawScore',s.raw_score,'DisplayScore',s.display_score,
      'Confidence',coalesce(s.confidence,''),'CapReason',coalesce(s.cap_reason,''))`
			raw, _, found := strings.Cut(readinessScoresSQL, "), headlines as (")
			if !found {
				t.Fatal("missing legacy input CTE")
			}
			model = raw + `), inputs as (select *,''::text as headline from raw_inputs),
     eligibility as (` + dbtmetrics.ReadinessEffectiveEligibilitySQL("inputs") + `),
     hrv_scores as (` + dbtmetrics.ReadinessHRVMathSQL("eligibility") + `),
     captures as (select *, weighted_z as hrv_weighted_z,component_weight as hrv_weight,skip_reason as hrv_reason from hrv_scores),
     scores as (` + dbtmetrics.ReadinessScoreSQL("captures") + `)`
		case 4:
			model = readinessScoresSQL
		case 5:
			model = readinessNightScoresSQL(dbtmetrics.ReadinessHeadlineV5SQL, dbtmetrics.ReadinessScoreV5SQL)
		case 6:
			model = readinessScoresV6SQL
		case 7:
			model = readinessScoresV7SQL
		case 8:
			model = readinessScoresV8SQL
		default:
			t.Fatalf("unsupported archived formula %d", b.version)
		}
		var matched int
		err = pool.QueryRow(ctx, model+` select count(distinct s.target_date) from scores s
    where `+result+` = ($3::jsonb -> s.target_date)`, b.inputs, "morning", b.results).Scan(&matched)
		if err != nil {
			t.Fatalf("stand archived formula %d failed (%T)", b.version, err)
		}
		t.Logf("archived readiness v%d exact results: %d/%d", b.version, matched, b.n)
		if matched != b.n {
			t.Errorf("archived receipt mismatch v%d", b.version)
		}
	}
}

// Compare identical step observations with and without earlier days' later
// hours. The cutoffs describe completed wall-hour buckets, not arrival times.
func checkStandActivity(t *testing.T, ctx context.Context, db *DB, end string) {
	t.Helper()
	from := subtractDays(end, 118)
	hours, err := db.MetricDataForContractContext(ctx, "step_count", from, end+" 23:59:59", "hour", "SUM", false)
	if err != nil {
		t.Fatal("stand activity chart failed")
	}
	for _, hour := range []string{"08", "12", "18"} {
		var paired, raised, lowered, unchanged int
		for d := subtractDays(end, 29); d <= end; d = addDaysText(d, 1) {
			lower := subtractDays(d, 89)
			var observed []DataPoint
			byDay := map[string]float64{}
			for _, p := range hours {
				if len(p.Date) < 13 {
					t.Fatal("invalid hourly bucket")
				}
				day := p.Date[:10]
				if day < lower || day > d || day == d && p.Date[11:13] > hour {
					continue
				}
				observed = append(observed, p)
				byDay[day] += p.Qty
			}
			if _, ok := byDay[d]; !ok {
				continue
			}
			var daily []DataPoint
			for day, v := range byDay {
				daily = append(daily, DataPoint{Date: day, Qty: v})
			}
			old, err := db.ActivityVsUsual(ctx, daily)
			if err != nil {
				t.Fatal("stand daily comparison failed")
			}
			aligned, err := db.activityComparison(ctx, observed, d)
			if err != nil {
				t.Fatal("stand aligned comparison failed")
			}
			if old == nil || aligned == nil {
				continue
			}
			if old.Value != aligned.Value || old.Date != aligned.Date {
				t.Fatal("activity numerator changed")
			}
			paired++
			switch {
			case aligned.PctOfUsual > old.PctOfUsual:
				raised++
			case aligned.PctOfUsual < old.PctOfUsual:
				lowered++
			default:
				unchanged++
			}
		}
		t.Logf("steps through %s: paired=%d higher=%d lower=%d unchanged=%d", hour, paired, raised, lowered, unchanged)
	}
}

// checkStandWorkouts measures confounding, not illness or causality. Count
// each local date once even with duplicate sessions or midnight crossings.
func checkStandWorkouts(t *testing.T, ctx context.Context, db *DB, dates []string) {
	t.Helper()
	loc := db.reportTZLocationContext(ctx)
	var recorded, usable, normal, strong, overlap, normalWorkout, windows, changed int
	loads := map[string]illnessLoad{}
	workouts := map[string]bool{}
	levels := map[string]int{}
	var workoutChanges, signatureDays, signatureChanges, combinedChanges int
	previousSignature := false
	classify := func(in health.IllnessEvidenceInput) string {
		result, err := db.classifyIllness(ctx, in)
		if err != nil || result == nil {
			t.Fatal("stand classifier failed")
		}
		return result.Confidence
	}
	for _, day := range dates {
		start, err := time.ParseInLocation(time.DateOnly, day, loc)
		if err != nil {
			t.Fatal("invalid local day")
		}
		var present bool
		if err := db.pool.QueryRow(ctx, `select exists(select 1 from workouts where start_time<$2 and end_time>$1 and end_time>start_time)`, start, start.AddDate(0, 0, 1)).Scan(&present); err != nil {
			t.Fatal("stand workout query failed")
		}
		workouts[day] = present
		if present {
			recorded++
		}
		loads[day] = db.illnessLoadForDate(ctx, day, loc)
		rows := db.illnessLoadRows(ctx, day, loads, autonomicPatternWindowDays)
		db.attachIllnessLoadHistory(ctx, day, rows)
		out, err := db.evaluateIllnessEvidence(ctx, day, nil, rows, nil)
		if err != nil || out.load == nil {
			t.Fatal("stand load evaluation failed")
		}
		if out.load.Status == "ok" {
			usable++
			if out.load.ActivityContext == "normal" {
				normal++
				if present {
					normalWorkout++
				}
				if out.load.LoadStrongThreshold != nil && loads[day].value >= *out.load.LoadStrongThreshold {
					strong++
					if present {
						overlap++
					}
				}
			}
		}
		if len(rows) != autonomicPatternWindowDays {
			continue
		}
		windows++
		// Counterfactual only: withhold the normal-activity qualification on
		// workout days, leaving all load measurements and thresholds intact.
		for i := range rows {
			if workouts[rows[i].Day] {
				rows[i].Steps = nil
				rows[i].Cal = nil
			}
		}
		alt, err := db.evaluateIllnessEvidence(ctx, day, nil, rows, nil)
		if err != nil || alt.autonomicDays > out.autonomicDays {
			t.Fatal("stand workout comparison failed")
		}
		if alt.autonomicDays < out.autonomicDays {
			changed++
		}
		in, err := db.BuildIllnessEvidenceInputContext(ctx, day, nil)
		if err != nil || in.AutonomicPatternDays != out.autonomicDays {
			t.Fatal("stand evidence mismatch")
		}
		original := classify(in)
		levels[original]++
		candidate := in
		candidate.AutonomicPatternDays = alt.autonomicDays
		if present && in.SustainedHRLoad != nil && in.SustainedHRLoad.Status == "ok" {
			load := *in.SustainedHRLoad
			load.ActivityContext = "high"
			candidate.SustainedHRLoad = &load
		}
		if classify(candidate) != original {
			workoutChanges++
		}
		signature := slices.Contains(in.StressFlags, "illness_signature")
		if signature {
			signatureDays++
		}
		// Evaluate consecutive calendar days only, retaining all independent evidence.
		if windows > 1 && signature && !previousSignature {
			in.StressFlags = slices.DeleteFunc(slices.Clone(in.StressFlags), func(flag string) bool { return flag == "illness_signature" })
			candidate.StressFlags = in.StressFlags
			if classify(in) != original {
				signatureChanges++
			}
		}
		previousSignature = signature
		if classify(candidate) != original {
			combinedChanges++
		}
	}
	t.Logf("illness without check-ins: levels=%v workoutChanges=%d signatureDays=%d signatureChanges=%d combinedChanges=%d", levels, workoutChanges, signatureDays, signatureChanges, combinedChanges)

	t.Logf("workouts: dates=%d recorded=%d usable=%d normal=%d normalWithWorkout=%d strongNormal=%d strongNormalWithWorkout=%d windows=%d windowsWithFewerStrongDays=%d", len(dates), recorded, usable, normal, normalWorkout, strong, overlap, windows, changed)
}

// checkReadinessVariants modifies the embedded v8 query only on the stand.
// Every replacement is pinned to an expected number of occurrences.
func checkReadinessVariants(t *testing.T, ctx context.Context, db *DB, inputs []readinessScoreInput, ref []readinessMacroRow, sleep map[string]float64) {
	t.Helper()
	raw, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal("stand input encoding failed")
	}
	var docs []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &docs); err != nil {
		t.Fatal("stand receipt decoding failed")
	}
	for i, in := range inputs {
		if _, ok := sleep[in.Date]; !ok {
			continue
		}
		nights := make([]*float64, 30)
		for age := range nights {
			if value, ok := sleep[subtractDays(in.Date, age)]; ok {
				nights[age] = &value
			}
		}
		docs[i]["Sleep"], err = json.Marshal(nights)
		if err != nil {
			t.Fatal("invalid stand sleep")
		}
	}
	dated, err := json.Marshal(docs)
	if err != nil {
		t.Fatal("invalid stand calendar payload")
	}
	var low, high, clipBelow, clipAbove, n int
	var rho *float64
	err = db.pool.QueryRow(ctx, readinessScoresV8SQL+`select count(*),count(*) filter(where band='low'),count(*) filter(where band='optimal'),
	count(*) filter(where sleep_z_raw<sleep_z_min),count(*) filter(where sleep_z_raw>sleep_z_max),
	corr(sleep_contribution,hrv_contribution) from scores where raw_score is not null`, json.RawMessage(raw), "history").Scan(&n, &low, &high, &clipBelow, &clipAbove, &rho)
	if err != nil || rho == nil {
		t.Fatal("readiness distribution unavailable")
	}
	t.Logf("readiness distribution n=%d low=%d optimal=%d clippedBelow=%d clippedAbove=%d correlation=%.3f", n, low, high, clipBelow, clipAbove, *rho)
	for _, name := range []string{"control", "calendar", "mad", "calendar+mad", "equal", "uncapped"} {
		sql := readinessScoresV8SQL
		replace := func(old, new string, n int) {
			if strings.Count(sql, old) != n {
				t.Fatalf("stand v8 expression changed: %s", old)
			}
			sql = strings.ReplaceAll(sql, old, new)
		}
		payload := raw
		switch name {
		case "equal":
			replace("70+15*numerator/denominator", "70+15*(coalesce(hrv_blended_z,0)+coalesce(rhr_z,0)+coalesce(sleep_z,0))/n_components", 1)
		case "uncapped":
			replace("1.0::float8 as sleep_z_max", "'Infinity'::float8 as sleep_z_max", 1)
		}
		if strings.Contains(name, "calendar") {
			payload = dated
			replace("count(*) as n,max(v)", "count(v) as n,max(v)", 1)
			replace("count(*) filter(where pos>7)", "count(v) filter(where pos>7)", 1)
			replace("sleep_n>=9", "sleep_n>=9 and sleep_baseline_n>=2 and sleep_prior6 is not null", 3)
		}
		if strings.Contains(name, "mad") {
			replace("night_stats as (", `centers as (
         select case_id,ch,device,epoch,method,
           percentile_cont(0.5) within group(order by v) as center_v,
           percentile_cont(0.5) within group(order by lv) as center_lv
         from night_rows where d between d0-29 and d0-7 group by 1,2,3,4,5
        ), night_stats as (`, 1)
			replace("group by t.case_id, t.ch", `left join centers m on m.case_id=t.case_id and m.ch=t.ch and m.device is not distinct from t.device and m.epoch is not distinct from t.epoch and m.method is not distinct from t.method
        group by t.case_id, t.ch`, 1)
			for _, v := range []string{"v", "lv"} {
				replace("avg(r."+v+") filter (where r.d <= r.d0 - 7)", "max(m.center_"+v+")", 1)
				replace("stddev_pop(r."+v+") filter (where r.d <= r.d0 - 7)", "1.4826*percentile_cont(0.5) within group(order by abs(r."+v+"-m.center_"+v+")) filter (where r.d <= r.d0 - 7)", 1)
			}
		}
		rows, err := db.pool.Query(ctx, sql+"select target_date,raw_score,band from scores order by target_date", json.RawMessage(payload), "history")
		if err != nil {
			t.Fatalf("stand %s query failed (%T)", name, err)
		}
		var n, paired, changed, bands, lost, gained int
		for rows.Next() {
			var date string
			var score *int
			var band *string
			if rows.Scan(&date, &score, &band) != nil || n >= len(ref) || ref[n].Date != date {
				rows.Close()
				t.Fatal("stand variant row mismatch")
			}
			r := ref[n]
			n++
			switch {
			case score != nil && r.Raw != nil:
				paired++
				if *score != *r.Raw {
					changed++
				}
				if band == nil || r.Band == nil || *band != *r.Band {
					bands++
				}
			case score == nil && r.Raw != nil:
				lost++
			case score != nil && r.Raw == nil:
				gained++
			}
		}
		rows.Close()
		if rows.Err() != nil || n != len(ref) || (name == "control" && changed+bands+lost+gained > 0) {
			t.Fatal("invalid variant comparison")
		}
		t.Logf("readiness %s: paired=%d changed=%d bands=%d lost=%d gained=%d", name, paired, changed, bands, lost, gained)
	}
}

// Each date counts once even when both Energy inputs cross their gates.
// A newly available input has no paired z and is reported separately.
type standGates struct {
	ReadinessLost                                                                              int
	GapDays, GapEnergy, GapReadiness                                                           int
	SignalDays, RetainedLost, ConfirmedBoth                                                    int
	High, LostHigh, HRAdded, HRVAdded, NewNear, NewFar, NewOther, NewOnMissing, Measured       int
	NewModerate, NewHigh, LostCap, Caps, SupportNear, SupportFar, SupportLost, SupportUnpaired int
	Answer, InDate, Weekdays, ReadyBase, Held, HeldDifferent                                   int
	Days, DatedReadiness, UsableVitals, PairedDays, Near, Far, Unpaired, Lost, MissingSignal   int
}

func (g *standGates) record(ref, now health.EnergyNightVitals, removed bool, last, day string) {
	g.Days++
	if last != "" {
		g.DatedReadiness++
	}
	if now.RHRZ != nil || now.HRVZ != nil {
		g.UsableVitals++
	}
	if removed {
		if now.RHRZ != nil || now.HRVZ != nil {
			g.MissingSignal++
		}
		return
	}
	paired, near, far, unpaired, lost := false, false, false, false, false
	compare := func(a, b *float64, sign float64) {
		if a != nil && b != nil {
			paired = true
		}
		before := a != nil && *a*sign >= 1
		after := b != nil && *b*sign >= 1
		if before && !after {
			lost = true
		}
		if !before && after {
			switch {
			case a == nil:
				unpaired = true
			case *a*sign >= 0.75:
				near = true
			default:
				far = true
			}
		}
	}
	compare(ref.RHRZ, now.RHRZ, 1)
	compare(ref.HRVZ, now.HRVZ, -1)
	if paired {
		g.PairedDays++
	}
	if far {
		g.Far++
	} else if near {
		g.Near++
	}
	if unpaired {
		g.Unpaired++
	}
	if lost {
		g.Lost++
	}
}

// Hold recorded capacity fixed to isolate the effect of HRV on the
// morning verdict. No illness flags or calibrated bands are inferred.
type standAdvice struct {
	Group, Date                string
	Before, After, Consecutive *float64
	Support                    bool
}

func checkAdvice(t *testing.T, ctx context.Context, db *DB, advice []standAdvice) {
	raw, err := json.Marshal(advice)
	if err != nil {
		t.Fatal("advice encoding")
	}
	b := health.DefaultMorningVerdictBands()
	sql := `with cases as (
 select x.*,d.energy_capacity,row_number() over() as id
 from jsonb_to_recordset($1::jsonb) x("Group" text,"Date" text,"Before" float8,"After" float8,"Consecutive" float8,"Support" boolean)
 join daily_scores d on d.date=x."Date" where d.energy_capacity is not null
 ), selected as (
 select "Group" as profile,id as capture_id,v.mode,0 latest_days,0 compatible_days,0 used_days,v.z as hrv_z,
 energy_capacity as morning_capacity,$2::float8[] thresholds,'{}'::text[] flags,''::text confidence,''::text pattern
 from cases cross join lateral (values ('before',"Before"),('after',"After"),('bank',null::float8),('two',"Consecutive")) v(mode,z)
 ), actions as (` + dbtmetrics.EnergyGuidanceV2SQL("selected") + `),
 live as (` + dbtmetrics.EnergyMorningGuidanceSQL("selected") + `),
 paired as (
 select profile,capture_id,
 max(verdict) filter(where mode='before') as prior,
 max(verdict) filter(where mode='after') as masked,
 max(verdict) filter(where mode='bank') as bank,
 max(verdict) filter(where mode='two') as twice
 from actions group by 1,2
 ), current_pairs as (
 select capture_id, count(distinct verdict) as variants, count(verdict) as observations
 from live where mode in ('before','after') group by 1
 )
 select profile,count(*),count(*) filter(where prior<>masked),
 count(*) filter(where prior<>'rest' and masked='rest'),
 count(*) filter(where prior='rest' and masked<>'rest'),
 count(*) filter(where prior<>'rest' and masked='rest' and c."Before"> -0.75),
 count(*) filter(where masked<>bank),
 count(*) filter(where masked<>bank and c."Support"),
 count(*) filter(where twice<>bank),
 count(*) filter(where variants<>1 or observations<>2)
 from paired join cases c on c.id=capture_id join current_pairs using(capture_id)
 group by 1 order by 1`
	rows, err := db.pool.Query(ctx, sql, json.RawMessage(raw), []float64{float64(b.Rest), float64(b.Recovery), float64(b.PushHard)})
	if err != nil {
		t.Fatalf("advice query failed (%T)", err)
	}
	defer rows.Close()
	for rows.Next() {
		var group string
		var n, changed, newRest, lostRest, far, alone, supported, twice, liveChanges int
		if rows.Scan(&group, &n, &changed, &newRest, &lostRest, &far, &alone, &supported, &twice, &liveChanges) != nil {
			t.Fatal("advice scan")
		}
		t.Logf("advice %s pairs=%d changed=%d newRest=%d lostRest=%d far=%d alone=%d supported=%d twice=%d liveChanges=%d", group, n, changed, newRest, lostRest, far, alone, supported, twice, liveChanges)
		if liveChanges != 0 {
			t.Error("standalone HRV changed live advice")
		}
	}
	if rows.Err() != nil {
		t.Fatal("advice read")
	}
}

func TestStandGateBoundaries(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	g := standGates{}
	previous := health.EnergyNightVitals{RHRZ: f(0.75), HRVZ: f(-0.75)}
	crossed := health.EnergyNightVitals{RHRZ: f(1), HRVZ: f(-1)}
	g.record(previous, crossed, false, "", "")
	if g.Near != 1 || g.Far != 0 || g.PairedDays != 1 {
		t.Fatal("both boundaries must count once")
	}
	previous.HRVZ = f(-0.749)
	g.record(previous, crossed, false, "", "")
	if g.Near != 1 || g.Far != 1 {
		t.Fatal("far crossing takes priority")
	}
	g.record(crossed, health.EnergyNightVitals{}, false, "", "")
	if g.Lost != 1 {
		t.Fatal("missing baseline loses the previous flag")
	}
	g.record(health.EnergyNightVitals{}, crossed, true, "", "")
	if g.MissingSignal != 1 || g.Unpaired != 0 {
		t.Fatal("masked date must not enter paired rates")
	}
}

// Hold non-night evidence fixed so any new restriction can be attributed
// to loss of watch HR/HRV or a change in their baselines. Re-evaluate the
// three-day objective pattern and flag freshness on every masked series.
type standIllness struct {
	verifyLive bool
	other      map[string][]illnessChannelRow
	loads      map[string][]illnessLoadRow
	inputs     map[string]health.IllnessEvidenceInput
	reference  map[string]*health.IllnessSuspicion
}

func newStandIllness(t *testing.T, ctx context.Context, db *DB, dates []string, ns *NightSeries) *standIllness {
	p := &standIllness{other: map[string][]illnessChannelRow{}, loads: map[string][]illnessLoadRow{}, inputs: map[string]health.IllnessEvidenceInput{}, reference: map[string]*health.IllnessSuspicion{}}
	loc := db.reportTZLocationContext(ctx)
	loads := map[string]illnessLoad{}
	for i := autonomicPatternWindowDays - 1; i > 0; i-- {
		d := subtractDays(dates[0], i)
		loads[d] = db.illnessLoadForDate(ctx, d, loc)
	}
	for i := illnessObjectiveLookbackDays - 1; i > 0; i-- {
		d := subtractDays(dates[0], i)
		p.other[d] = db.illnessChannelRows(ctx, d, false, false, loc, ns)
	}
	for _, d := range dates {
		p.other[d] = db.illnessChannelRows(ctx, d, true, true, loc, ns)
		loads[d] = db.illnessLoadForDate(ctx, d, loc)
		p.loads[d] = db.illnessLoadRows(ctx, d, loads, autonomicPatternWindowDays)
		db.attachIllnessLoadHistory(ctx, d, p.loads[d])
		p.inputs[d] = health.IllnessEvidenceInput{Date: d, SpO2LowCluster: db.spO2ClusterEvidenceContext(ctx, d), StressFlags: currentStressFlags(db.stressFlagsForDate(ctx, d))}
		if ctx.Err() != nil {
			t.Fatal("stand illness input timeout")
		}
	}
	return p
}

func (p *standIllness) observe(t *testing.T, ctx context.Context, db *DB, ns *NightSeries, d string, g *standGates, full, removed bool) {
	var rows []illnessChannelRow
	for i := 0; i < illnessObjectiveLookbackDays; i++ {
		day := subtractDays(d, i)
		for _, r := range p.other[day] {
			switch r.Key {
			case "sleep":
				if i > 0 {
					continue
				}
			case "rhr":
				r = nightChannelRow(ns, day, health.NightChannelHR, r.Key, r.Metric, r.Unit)
			case "hrv":
				r = nightChannelRow(ns, day, health.NightChannelHRV, r.Key, r.Metric, r.Unit)
			}
			rows = append(rows, r)
		}
	}
	p.classify(t, ctx, db, d, rows, g, full, removed)
}

func (p *standIllness) classify(t *testing.T, ctx context.Context, db *DB, d string, rows []illnessChannelRow, g *standGates, full, removed bool) standNightResult {
	in := p.inputs[d]
	out, err := db.evaluateIllnessEvidence(ctx, d, rows, p.loads[d], in.StressFlags)
	if err != nil {
		t.Fatal("stand illness evidence")
	}
	in.RespiratoryRate, in.RHR, in.HRV = out.picked["resp"], out.picked["rhr"], out.picked["hrv"]
	in.WristTempDeviation, in.SpO2Average = out.picked["temp"], out.picked["spo2"]
	in.SleepDisruption, in.SustainedHRLoad = out.picked["sleep"], out.load
	in.StressFlags, in.ObjectivePatternDays, in.AutonomicPatternDays = out.flags, out.objectiveDays, out.autonomicDays
	now, err := db.classifyIllness(ctx, in)
	if err != nil || now == nil {
		t.Fatal("stand illness classification")
	}
	if full {
		p.reference[d] = now
		// The classifier omits a normal signal. Retain its z to measure
		// distance to the threshold when a signal appears after masking.
		original := p.inputs[d]
		original.RHR, original.HRV = in.RHR, in.HRV
		p.inputs[d] = original
	}
	ref := p.reference[d]
	capped := func(v string) bool { return v == health.IllnessConfidenceModerate || v == health.IllnessConfidenceHigh }
	if now.Confidence == health.IllnessConfidenceHigh {
		g.High++
	} else if ref.Confidence == health.IllnessConfidenceHigh {
		g.LostHigh++
	}
	if capped(now.Confidence) {
		g.Caps++
	}
	if now.Confidence == health.IllnessConfidenceModerate && !capped(ref.Confidence) {
		g.NewModerate++
	}
	if now.Confidence == health.IllnessConfidenceHigh && ref.Confidence != now.Confidence {
		g.NewHigh++
	}
	if !capped(now.Confidence) && capped(ref.Confidence) {
		g.LostCap++
	}
	flagged := func(result *health.IllnessSuspicion, key string) bool {
		for _, signal := range result.Signals {
			if signal.Kind == "metric" && signal.Metric == key && signal.Status == "ok" && (signal.Strength == "mild" || signal.Strength == "strong") {
				return true
			}
		}
		return false
	}
	near, far, lost, unpaired := false, false, false, false
	flags := 0
	retainedLost := false
	for _, key := range []string{"resting_heart_rate", "heart_rate_variability"} {
		before, after := flagged(ref, key), flagged(now, key)
		if after {
			flags++
		}
		current := in.RHR
		if key == "heart_rate_variability" {
			current = in.HRV
		}
		if before && !after && current != nil && current.Status == "ok" {
			retainedLost = true
		}
		base := p.inputs[d].RHR
		if key == "heart_rate_variability" {
			base = p.inputs[d].HRV
		}
		if removed && after {
			t.Fatal("missing night contributed illness evidence")
		}
		if before && !after {
			lost = true
		}
		if !before && after {
			if key == "resting_heart_rate" {
				g.HRAdded++
			} else {
				g.HRVAdded++
			}
			if base == nil || base.Status != "ok" {
				unpaired = true
				continue
			}
			value := base.ZScore
			if key == "heart_rate_variability" {
				value = -value
			}
			if value >= 0.75 {
				near = true
			} else {
				far = true
			}
		}
	}
	if flags > 0 {
		g.SignalDays++
	}
	if flags == 2 {
		g.ConfirmedBoth++
	}
	if retainedLost {
		g.RetainedLost++
	}
	if !removed && ((in.RHR != nil && in.RHR.Status == "ok") || (in.HRV != nil && in.HRV.Status == "ok")) {
		g.Measured++
	}
	if capped(now.Confidence) && !capped(ref.Confidence) {
		switch {
		case removed:
			g.NewOnMissing++
		case far:
			g.NewFar++
		case near:
			g.NewNear++
		default:
			g.NewOther++
		}
	}
	if far {
		g.SupportFar++
	} else if near {
		g.SupportNear++
	}
	if lost {
		g.SupportLost++
	}
	if unpaired {
		g.SupportUnpaired++
	}
	result := standNightResult{Level: now.Confidence, HR: flagged(now, "resting_heart_rate"), HRV: flagged(now, "heart_rate_variability")}
	if p.verifyLive {
		live, err := db.classifyPair(ctx, in, out.jointDoc(in))
		if err != nil {
			t.Fatalf("live illness evaluation: %T", err)
		}
		result.LiveLevel = live.Confidence
		result.LiveHR = flagged(live, "resting_heart_rate")
		result.LiveHRV = flagged(live, "heart_rate_variability")
	}
	for _, signal := range now.Signals {
		if signal.Contributes && signal.Status == "ok" {
			result.Signals = append(result.Signals, standSignal{signal.Metric, signal.Kind, signal.Category, signal.Strength})
		}
	}
	return result
}
