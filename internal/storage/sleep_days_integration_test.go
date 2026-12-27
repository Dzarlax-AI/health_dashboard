package storage

import (
	"math"
	"slices"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// The sleep of a day comes from the one device its night is read from: the night as
// the device nights count it, every other sleep of that device as a nap, each moment
// once. The total the phone sent and the other device's stages never mix in.
func TestSleepDaysFollowTheLeadingDevice(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := t.Context()
	seedV5Fixture(t, db, today, 12, 0)
	gridExec(t, db, `insert into settings(key,value) values('timezone','UTC') on conflict (key) do update set value=excluded.value`)
	from := gridDay(today, 11)
	const point = `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id) select p.*, (select min(id) from health_records) from (`
	night := func(d string) {
		gridExec(t, db, `delete from metric_points where source='Apple Watch' and metric_name like 'sleep_%'
			and date between (($1::date-1)::text||' 12') and ($1||' 12')`, d)
	}
	stages := func(d, source, rows string) {
		t.Helper()
		gridExec(t, db, point+`select m, ($1::date+shift)::text||' '||at||' +0000', $2::text, 'hr', h, 'live', 'ok' from (values `+rows+`) v(m,shift,at,h)) p`, d, source)
	}
	// A nap, a sliver of sleep after it, and stages that overlap each other and time awake.
	napped := gridDay(today, 4)
	night(napped)
	stages(napped, "Apple Watch", `('sleep_deep',-1,'23:00:01',1.0),('sleep_core',-1,'23:30:01',3.5),('sleep_awake',0,'02:00:01',0.5),
		('sleep_rem',0,'03:00:01',3.0),('sleep_unspecified',0,'15:00:00',1.5),('sleep_core',0,'20:00:00',0.02)`)
	// The phone's own total and a ring's nap of that day are not the watch's.
	stages(napped, "Apple Watch", `('sleep_total',0,'00:00:00',3.0)`)
	stages(napped, "RingConn", `('sleep_unspecified',0,'17:00:00',2.0)`)
	// Without stages the row says what was sent, and the times stay unknown.
	bare := gridDay(today, 6)
	night(bare)
	stages(bare, "Apple Watch", `('sleep_total',0,'00:00:00',8)`) // an hour and a half of it was a nap
	gridExec(t, db, point+`values ('night_sleep_total', $1||' 07:00:00 +0000', 'Apple Watch', 'hr', 6.5, 'live', 'ok')) p`, bare)
	gridExec(t, db, `delete from night_sleep_coverage_commitments where wake_date=$1 and source='Apple Watch'`, bare)
	gridExec(t, db, `insert into night_sleep_coverage_commitments(wake_date,source,metric_date,source_epoch,capture_completeness,coverage_generation,covered_interval_start,covered_interval_end,observed_at,input_hash)
		values ($1,'Apple Watch',$1||' 07:00:00 +0000','e','complete','g',$1::date-interval '12 hours',$1::date+interval '12 hours',$1::date+interval '12 hours','bare')`, bare)

	if err := db.refreshDeviceNights(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	days, err := db.sleepDays(ctx, from, today)
	if err != nil {
		t.Fatal(err)
	}
	if d := days[bare]; d.Method != "sent" || d.Night != 6.5 || d.Nap != 1.5 || d.Total != 8 || d.WakeAt != nil || d.SleepAt != nil {
		t.Fatalf("a night without stages: %+v", d)
	}
	var sent float64
	if err := db.pool.QueryRow(ctx, `select sent_hours from grid_device_nights where channel='sleep' and source='Apple Watch' and date=$1`, bare).Scan(&sent); err != nil || sent != 6.5 {
		t.Fatalf("readiness reads %v for a night of 6.5 hours: %v", sent, err)
	}
	ptrOf := func(v float64) *float64 { return &v }
	near := func(v *float64, want float64) bool { return v != nil && math.Abs(*v-want) < 0.001 }
	d := days[napped]
	// 23:00-06:00 less half an hour awake; deep wins 23:00-00:00, core has the rest up to 03:00.
	if d.Source != "Apple Watch" || !near(&d.Night, 6.5) || !near(&d.Nap, 1.5) || !near(&d.Total, 8) ||
		!near(d.Deep, 1) || !near(d.REM, 3) || !near(d.Core, 2.5) || !near(d.Unspecified, 1.5) || !near(d.Awake, 0.5) {
		t.Fatalf("day with a nap: %+v", d)
	}
	var off int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_sleep_days g join grid_device_nights n on n.date=g.date and n.source=g.source and n.channel='sleep'
		where g.method='stages' and g.night_hours <> n.value or g.method='stages' and abs(coalesce(deep_hours,0)+coalesce(rem_hours,0)+coalesce(core_hours,0)+coalesce(unspecified_hours,0)-total_hours) > 0.002`).Scan(&off); err != nil {
		t.Fatal(err)
	}
	if off != 0 {
		t.Fatalf("%d of %d days disagree with their night", off, len(days))
	}

	// A night broken by an hour and a half is one night; its evening half is part of the
	// next day, never a nap of the day it began on.
	broken, eve := gridDay(today, 2), gridDay(today, 3)
	night(broken)
	stages(broken, "Apple Watch", `('sleep_core',-1,'21:00:01',1.5),('sleep_core',0,'00:00:01',6.0)`)
	if err := db.refreshRecentDeviceNights(ctx, broken); err != nil {
		t.Fatal(err)
	}
	if days, err = db.sleepDays(ctx, eve, broken); err != nil || days[eve].Nap != 0 || days[broken].Night != 7.5 || days[broken].Method != "stages" {
		t.Fatalf("evening half of a broken night: %+v %v", days, err)
	}
	// Falling asleep before midnight looks like a nap until the night arrives; then the
	// day before is written again.
	gridExec(t, db, `update grid_sleep_days set nap_hours=1, total_hours=total_hours+1 where date=$1`, napped)
	if err := db.refreshRecentDeviceNights(ctx, eve); err != nil {
		t.Fatal(err)
	}
	if days, err = db.sleepDays(ctx, napped, napped); err != nil || !near(ptrOf(days[napped].Nap), 1.5) {
		t.Fatalf("the day before a new night kept its old row: %+v %v", days, err)
	}

	// Every reader of sleep hours serves that row; the bare night keeps what was sent.
	gridExec(t, db, `insert into daily_scores(date,sleep_total,sleep_deep,sleep_awake,calories) values ($1,3,3,0.1,400),($2,6.5,null,null,400)
		on conflict (date) do update set sleep_total=excluded.sleep_total, sleep_deep=excluded.sleep_deep, sleep_awake=excluded.sleep_awake, calories=excluded.calories`, napped, bare)
	inputs, err := db.loadDailyEnergyInputs(ctx, from, today)
	if err != nil {
		t.Fatal(err)
	}
	if in := inputs[napped]; !near(in.SleepTotal, 8) || !near(in.SleepDeep, 1) || !near(in.SleepAwake, 0.5) || !near(in.ActiveKcal, 400) {
		t.Fatalf("energy inputs: %+v", in)
	}
	if in := inputs[bare]; !near(in.SleepTotal, 8) || in.SleepDeep != nil {
		t.Fatalf("energy inputs without stages: %+v", in)
	}
	for metric, want := range map[string]float64{"sleep_total": 8, "sleep_rem": 3, "nap_total": 1.5, "night_sleep_total": 6.5} {
		points, err := db.MetricDataForContractContext(ctx, metric, napped, napped+" 23:59:59", "day", "SUM", false)
		if err != nil || len(points) != 1 || !near(&points[0].Qty, want) {
			t.Fatalf("%s series: %+v %v", metric, points, err)
		}
	}
	// The whole history (no start) serves the same day; an extremum stays one of the observations.
	all, err := db.MetricDataForContractContext(ctx, "sleep_total", "", napped+" 23:59:59", "day", "SUM", false)
	if err != nil || len(all) == 0 || all[len(all)-1].Date != napped || !near(&all[len(all)-1].Qty, 8) {
		t.Fatalf("whole history: %+v %v", all, err)
	}
	extremum, err := db.MetricDataForContractContext(ctx, "sleep_total", napped, napped+" 23:59:59", "day", "MAX", false)
	if err != nil || (len(extremum) == 1 && near(&extremum[0].Max, 8)) {
		t.Fatalf("observation extremum: %+v %v", extremum, err)
	}
	sources, err := db.SleepNightSources(ctx, napped, napped+" 23:59:59")
	if err != nil || sources[napped].Source != "Apple Watch" || !near(sources[napped].Core, 2.5) {
		t.Fatalf("night source: %+v %v", sources[napped], err)
	}
}

// A stage a night did not have is zero for a device that records it, and unknown for one
// that never did; only the zero lets the quality of the night be judged.
func TestSleepDayTellsAnAbsentStageFromAnUnknownOne(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := t.Context()
	seedV5Fixture(t, db, today, 12, 0)
	gridExec(t, db, `insert into settings(key,value) values('timezone','UTC') on conflict (key) do update set value=excluded.value`)
	day := gridDay(today, 4)
	stages := func(rows string) {
		gridExec(t, db, `delete from metric_points where metric_name like 'sleep_%' and date between (($1::date-1)::text||' 12') and ($1||' 12')`, day)
		gridExec(t, db, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
			select m, ($1::date+shift)::text||' '||at||' +0000', 'Apple Watch', 'hr', h, 'live', 'ok', (select min(id) from health_records) from (values `+rows+`) v(m,shift,at,h)`, day)
	}
	read := func() sleepDay {
		t.Helper()
		if err := db.refreshDeviceNights(ctx, gridDay(today, 11), today); err != nil {
			t.Fatal(err)
		}
		days, err := db.sleepDays(ctx, day, day)
		if err != nil {
			t.Fatal(err)
		}
		return days[day]
	}
	const noDeep = `('sleep_core',-1,'23:00:01',4.0),('sleep_awake',0,'03:00:01',0.5),('sleep_rem',0,'03:30:01',2.0)`
	gridExec(t, db, `delete from metric_points where metric_name='sleep_deep'`)
	stages(noDeep)
	if d := read(); d.Source != "Apple Watch" || d.Deep != nil || d.REM == nil {
		t.Fatalf("a stage the device never told: %+v", d)
	}
	const deepAt = `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		values ('sleep_deep', ($1::date-3)::text||`
	gridExec(t, db, deepAt+`' 00:00:00 +0000', 'Apple Watch', 'hr', 0.5, 'live', 'ok', (select min(id) from health_records))`, day)
	if d := read(); d.Deep != nil {
		t.Fatalf("a day summary is no recorded stage: %+v", d)
	}
	gridExec(t, db, deepAt+`' 01:00:01 +0000', 'Apple Watch', 'hr', 0.5, 'live', 'ok', (select min(id) from health_records))`, day)
	if d := read(); d.Deep == nil || *d.Deep != 0 {
		t.Fatalf("a night without a stage the device tells: %+v", d)
	}
	stages(`('sleep_unspecified',-1,'23:00:01',7.0),('sleep_core',0,'15:00:00',1.0)`)
	if d := read(); d.Deep != nil || d.REM != nil || d.Core == nil {
		t.Fatalf("a night without stages and a staged nap: %+v", d)
	}
}

// The report, the usual-duration comparison and the list of nights name the night of the
// Sleep screen, not the total the phone sent.
func TestReportNightIsTheNightOfTheSleepScreen(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := t.Context()
	first := gridDay(today, 12)
	gridExec(t, db, `delete from completed_night_sleep`)
	gridExec(t, db, `delete from grid_sleep_days`)
	gridExec(t, db, `delete from night_sleep_coverage_commitments`)
	gridExec(t, db, `insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,duration_assessment,
		finalization_state,claim_eligibility,observed_at,finalized_at,algorithm_version)
		select to_char(d,'YYYY-MM-DD'), 9, 'Ring','e','sent','complete','plausible','final','eligible', d, d, 'v' from generate_series($1::date,$2::date,interval '1 day') d`, first, today)
	gridExec(t, db, `insert into night_sleep_coverage_commitments(wake_date,source,metric_date,source_epoch,capture_completeness,coverage_generation,
		covered_interval_start,covered_interval_end,observed_at,input_hash)
		select wake_date,'Watch',wake_date,'watch-epoch','complete','g',observed_at-interval '12 hours',observed_at,observed_at,'c' from completed_night_sleep`)
	gridExec(t, db, `insert into grid_sleep_days(date,source,night_hours,usual_hours,nap_hours,total_hours,provisional,rule_version,computed_at)
		select wake_date,'Watch',case when wake_date=$1 then 6 else 7 end,7,1,8,false,2,observed_at+interval '1 hour' from completed_night_sleep`, today)
	gridExec(t, db, `insert into settings(key,value) values($1,'true') on conflict (key) do update set value='true'`, sleepComparisonSetting)

	sleep, night, err := db.morningReportNight(ctx, first, today)
	if err != nil || night == nil {
		t.Fatalf("night: %+v %v", night, err)
	}
	if night.Source != "Watch" || *sleep.Hours != 6 || night.InputHash == "sent" || sleep.BaselineNights != 12 || sleep.BaselineHours == nil || *sleep.BaselineHours != 7 {
		t.Fatalf("report night: %+v baseline %v", night, sleep.BaselineHours)
	}
	fact, err := db.SleepDurationComparisonContext(ctx, today)
	if err != nil || fact.Source != "Watch" || fact.DurationMinutes == nil || *fact.DurationMinutes != 360 || fact.ReferenceMinutes == nil || *fact.ReferenceMinutes != 420 {
		t.Fatalf("comparison: %+v %v", fact, err)
	}
	nights, err := db.ListCompletedNightSleep(ctx, today, today)
	if err != nil || len(nights) != 1 || nights[0].InputHash != night.InputHash || nights[0].SourceEpoch != "watch-epoch" || !nights[0].IsDefinitiveClaimEligible() {
		t.Fatalf("listed night: %+v %v", nights, err)
	}
	// One night, one number: the charts, the MCP table, the briefing and the insight receipt.
	for metric, want := range map[string]float64{"night_sleep_total": 6, "nap_total": 1, "sleep_total": 8} {
		points, err := db.withSleepDays(ctx, metric, today, today, nil)
		if err != nil || len(points) != 1 || points[0].Qty != want {
			t.Fatalf("chart of %s: %+v %v", metric, points, err)
		}
		if points, err = db.MetricDataForContractContext(ctx, metric, today, today+" 23:59:59", "day", "SUM", false); err != nil || len(points) != 1 || points[0].Qty != want {
			t.Fatalf("metric %s: %+v %v", metric, points, err)
		}
	}
	if table, err := db.GetSleepSummary(today, today); err != nil || len(table) != 1 || table[0].Total != 8 {
		t.Fatalf("sleep table: %+v %v", table, err)
	}
	// The cached hours still hold the total the phone sent.
	gridExec(t, db, `delete from hourly_metrics where metric_name = 'sleep_total'`)
	gridExec(t, db, `insert into hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count) values('sleep_total',$1||' 08:00','Ring',9,9,9,1), ('sleep_total',$2||' 08:00','Ring',9,9,9,1)`, today, gridDay(today, 1))
	latest, err := db.GetLatestMetricValues()
	if at := slices.IndexFunc(latest, func(v LatestValue) bool { return v.Metric == "sleep_total" }); err != nil || at < 0 || latest[at].Value != 8 || latest[at].Date != today {
		t.Fatalf("latest value: %+v %v", latest, err)
	}
	if !slices.ContainsFunc(latest, func(v LatestValue) bool { return v.Metric == "nap_total" && v.Value == 1 }) {
		t.Fatalf("a value only the grid has: %+v", latest)
	}
	if err := db.refreshDashboardSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	dashboard, err := db.GetDashboard()
	if err != nil {
		t.Fatal(err)
	}
	if at := slices.IndexFunc(dashboard.Cards, func(c CardData) bool { return c.Metric == "sleep_total" }); at < 0 || dashboard.Cards[at].Value != 8 || dashboard.Cards[at].Prev != 8 {
		t.Fatalf("dashboard: %+v", dashboard.Cards)
	}
	days, err := db.sleepDays(ctx, today, today)
	if briefing := nightsOfSleepDays([]health.DatedSample{{Date: today, Val: 9}}, days); err != nil || len(briefing) != 1 || briefing[0].Val != 6 {
		t.Fatalf("briefing night: %+v %v", briefing, err)
	}
	receipt, err := db.CollectInsightDayInputs(ctx, &health.BriefingResponse{Date: today, DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate"}})
	if err != nil || receipt == nil || receipt.SleepUsual == nil || receipt.SleepUsual.Hours == nil || *receipt.SleepUsual.Hours != 7 || receipt.SleepUsual.Nights != 12 {
		t.Fatalf("insight receipt: %+v %v", receipt, err)
	}
	// A late correction of a settled night whose period the phone never closed reaches its balance.
	if _, err := db.ReconcileSleepDurationBalance(ctx, gridDay(today, 11), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.runCacheTransaction(ctx, func(unit *DB) error {
		_, err := unit.settleGridDirty(ctx, []string{first}, today)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if dirty, err := db.captureSleepBalanceDirty(ctx); err != nil || dirty[first] == 0 || dirty[gridDay(today, 11)] == 0 {
		t.Fatalf("balance to recompute: %v %v", dirty, err)
	}
	// Personal patterns compare the same night.
	patterns, err := db.ReadPatterns(ctx, PatternSeed{Date: today, Zone: "UTC", Hour: time.Now().Unix(), Scores: "{}", SleepMinutes: 360, Energy: -1})
	if i := slices.IndexFunc(patterns, func(p Pattern) bool { return p.Kind == "sleep" }); err != nil || i < 0 || patterns[i].Current != 360 || patterns[i].Median != 420 {
		t.Fatalf("patterns: %+v %v", patterns, err)
	}
	// The phases of the night are found under the identity the readers share.
	gridExec(t, db, `delete from metric_points where source='Watch'`)
	gridExec(t, db, `insert into health_records(payload) values('{}')`)
	gridExec(t, db, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select m, $1||' '||at||' +0000', 'Watch', 'hr', h, 'live', 'ok', (select min(id) from health_records)
		from (values ('sleep_deep','00:00:01',1.0),('sleep_core','01:00:01',3.0),('sleep_rem','04:00:01',2.0)) v(m,at,h)`, today)
	total, deep, core, rem := 360, 60, 180, 120
	sleep.Episode = &health.MorningSleepEpisode{AsleepMinutes: total, DeepMinutes: &deep, CoreMinutes: &core, REMMinutes: &rem}
	if phase, err := db.computeSleepPhase(ctx, sleep, time.UTC); err != nil || phase == nil || phase.ID == "" {
		t.Fatalf("sleep phases of the night: %+v %v", phase, err)
	}
	// Seconds of difference and a repeated upload keep the identity, a minute changes it.
	identity := night.InputHash
	gridExec(t, db, `update grid_sleep_days set night_hours=6.002, computed_at=computed_at+interval '1 hour' where date=$1`, today)
	gridExec(t, db, `update completed_night_sleep set input_hash='again' where wake_date=$1`, today)
	if _, night, err = db.morningReportNight(ctx, first, today); err != nil || night.InputHash != identity || night.DurationHours != 6.002 {
		t.Fatalf("same night: %+v %v", night, err)
	}
	gridExec(t, db, `update grid_sleep_days set night_hours=6.1 where date=$1`, today)
	if _, night, err = db.morningReportNight(ctx, first, today); err != nil || night.InputHash == identity {
		t.Fatalf("a longer night kept its identity: %+v %v", night, err)
	}
	// A night that arrived after its row was computed is newer than the row.
	gridExec(t, db, `update completed_night_sleep set observed_at=observed_at+interval '3 hours', duration_hours=9.5 where wake_date=$1`, today)
	if _, night, err = db.morningReportNight(ctx, first, today); err != nil || night.DurationHours != 9.5 || night.Source != "Ring" {
		t.Fatalf("newer night: %+v %v", night, err)
	}
}

// A nap does not make the latest night of the briefing longer than the night.
func TestLatestNightLeavesNapsOut(t *testing.T) {
	withNap := 8.0
	data := &health.RawMetrics{NightSleepByDate: []health.DatedSample{{Date: "2026-05-13", Val: 6}, {Date: "2026-05-12", Val: 7}},
		ReadinessEvidence: &health.ReadinessEvidenceInput{SleepDuration: health.ReadinessComponentEvidence{Present: true, Value: &withNap, SourceDate: "2026-05-13"}}}
	var sleep health.SleepAnalysis
	setLatestNight(&sleep, data, "2026-05-13")
	if sleep.LatestTotal == nil || *sleep.LatestTotal != 6 || sleep.LatestDate != "2026-05-13" {
		t.Fatalf("night %+v", sleep)
	}
	data.NightSleepByDate = nil
	setLatestNight(&sleep, data, "2026-05-13")
	if *sleep.LatestTotal != 8 {
		t.Fatalf("a day whose night is unknown: %v", *sleep.LatestTotal)
	}
}
