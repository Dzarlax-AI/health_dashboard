package storage

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"sort"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// Parity of insight_day/2 (V30-2): the sleep need and the typical wake time
// that dbt calculates from the raw receipt inputs (macros insight_sleep_need_v1
// and insight_typical_wake_v1, executed here exactly as the dbt model embeds
// them) against the Go implementation they replace. The Go code below is the
// oracle: the verbatim /1 collection logic of CollectInsightDayInputs and
// typicalWakeMinutes (still live for the wake status). The full /2
// model is built by dbt in CI; here the typed result is assembled from the
// macro output the model publishes.

// floatTol is the explicit tolerance for float parity (the macros do the same
// float8 arithmetic, so the observed difference is 0).
const floatTol = 1e-9

// oracleSleepNeed is the pre-V30-2 Go sleep need, copied from
// CollectInsightDayInputs (cohort of the latest night, median of >= 7 final
// available nights of D-30..D-1, goal first).
func oracleSleepNeed(rows []insightNightRow, today string, goal *float64) (*float64, string) {
	day, _ := time.Parse(time.DateOnly, today)
	seen := map[string]bool{}
	type baselineNight struct {
		date, source, epoch, algorithm, finalization string
		hours                                        float64
	}
	var baseline []baselineNight
	var cohort *baselineNight
	for _, r := range rows {
		date, status, source, epoch, algorithm, finalization, minutes := r.date, r.status, r.source, r.epoch, r.algorithm, r.finalization, r.minutes
		if seen[date] || minutes == nil || (status != "available" && status != "insufficient_history") {
			continue
		}
		seen[date] = true
		night := baselineNight{date, source, epoch, algorithm, finalization, float64(*minutes) / 60}
		if cohort == nil || date >= cohort.date {
			cohort = &night
		}
		if status == "available" && finalization == "final" && date >= day.AddDate(0, 0, -30).Format(time.DateOnly) && date < today {
			baseline = append(baseline, night)
		}
	}
	var durations []float64
	for _, n := range baseline {
		if cohort != nil && n.source == cohort.source && n.epoch == cohort.epoch && n.algorithm == cohort.algorithm {
			durations = append(durations, n.hours)
		}
	}
	if goal != nil && *goal > 0 {
		hours := *goal
		return &hours, "goal"
	}
	if len(durations) >= 7 {
		sort.Float64s(durations)
		median := durations[len(durations)/2]
		if len(durations)%2 == 0 {
			median = (durations[len(durations)/2-1] + durations[len(durations)/2]) / 2
		}
		median = insight.Round3(median)
		return &median, "usual"
	}
	return nil, ""
}

type needOut struct {
	need  *float64
	basis string
	n     int
	from  string
	to    string
}

// runSleepNeed executes the macro on one receipt.
// A receipt carries the usual duration of grid_sleep_days: dbt publishes it as it is, a
// goal goes first, and with fewer than ten nights there is no usual duration whatever the
// history of the receipt says.
func TestInsightSleepNeedPublishesTheStoredUsual(t *testing.T) {
	db, done := testDB(t)
	defer done()
	day, _ := time.Parse(time.DateOnly, "2026-10-26")
	usual, goal := 7.25, 8.0
	for _, c := range []struct {
		name        string
		stored      insight.SleepUsual
		goal, want  *float64
		basis, from string
	}{
		{"stored", insight.SleepUsual{Hours: &usual, Nights: 12}, nil, &usual, "usual", "2026-09-28"},
		{"goal", insight.SleepUsual{Hours: &usual, Nights: 12}, &goal, &goal, "goal", "2026-09-28"},
		{"few nights", insight.SleepUsual{Nights: 9}, nil, nil, "none", "2026-09-28"},
	} {
		in := newReceipt(day.Format(time.DateOnly))
		applyInsightNights(in, nights(in.Date, "w", "1", "available", "final", series(9, 400)), day)
		in.SleepUsual, in.SleepGoalH = &c.stored, c.goal
		got := runSleepNeed(t, db, in)
		if got.basis != c.basis || got.n != c.stored.Nights || got.from != c.from || (got.need == nil) != (c.want == nil) || got.need != nil && *got.need != *c.want {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

func runSleepNeed(t *testing.T, db *DB, in *insight.Inputs) needOut {
	t.Helper()
	raw, err := in.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	var out needOut
	err = db.pool.QueryRow(t.Context(), `select need_h, basis, n, window_from::text, window_to::text from (`+
		dbtmetrics.InsightSleepNeedSQL(`(select 'h'::text as input_hash, $1::jsonb as inputs, $2::date as d)`)+`) x`,
		json.RawMessage(raw), in.Date).Scan(&out.need, &out.basis, &out.n, &out.from, &out.to)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func runTypicalWake(t *testing.T, db *DB, in *insight.Inputs) (*int, int) {
	t.Helper()
	raw, err := in.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	var wake *int
	var n int
	err = db.pool.QueryRow(t.Context(), `select wake_min, n from (`+
		dbtmetrics.InsightTypicalWakeSQL(`(select 'h'::text as input_hash, $1::jsonb as inputs, $2::date as d)`)+`) x`,
		json.RawMessage(raw), in.Date).Scan(&wake, &n)
	if err != nil {
		t.Fatal(err)
	}
	return wake, n
}

func newReceipt(today string) *insight.Inputs {
	return &insight.Inputs{Date: today, PolicyRev: "p", Series: map[string][]insight.Point{}, NightPoints: map[string][]insight.Point{}}
}

func minutesPtr(v int) *int { return &v }

type nightFixture struct {
	name  string
	rows  []insightNightRow
	goal  *float64
	today string
}

// nights builds final available nights of the cohort src/epoch for the offsets
// before today (offset 0 is today's night) with the given minutes.
func nights(today, src, epoch string, status, finalization string, minutes map[int]int) []insightNightRow {
	day, _ := time.Parse(time.DateOnly, today)
	var offs []int
	for off := range minutes {
		offs = append(offs, off)
	}
	sort.Ints(offs)
	var rows []insightNightRow
	for i := len(offs) - 1; i >= 0; i-- { // oldest first, like the query
		off := offs[i]
		rows = append(rows, insightNightRow{date: day.AddDate(0, 0, -off).Format(time.DateOnly), status: status, source: src,
			epoch: epoch, algorithm: "v1", finalization: finalization, minutes: minutesPtr(minutes[off])})
	}
	return rows
}

func concat(parts ...[]insightNightRow) []insightNightRow {
	var out []insightNightRow
	for _, p := range parts {
		out = append(out, p...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].date < out[j].date })
	return out
}

func series(n int, base int) map[int]int { // offsets 1..n
	m := map[int]int{}
	for i := 1; i <= n; i++ {
		m[i] = base + i*7
	}
	return m
}

func TestInsightSleepNeedParityWithGoOracle(t *testing.T) {
	db, done := testDB(t)
	defer done()
	const today = "2026-10-26" // the clocks changed the day before
	goal := 7.5
	cases := []nightFixture{
		{name: "empty history", today: today},
		{name: "6 usable nights", today: today, rows: concat(nights(today, "w", "1", "available", "final", series(6, 400)))},
		{name: "7 usable nights", today: today, rows: concat(nights(today, "w", "1", "available", "final", series(7, 400)))},
		{name: "8 usable nights, even count, mean of the two middle", today: today, rows: concat(nights(today, "w", "1", "available", "final", series(8, 421)))},
		{name: "goal wins over history", today: today, goal: &goal, rows: concat(nights(today, "w", "1", "available", "final", series(9, 400)))},
		{name: "goal without any night", today: today, goal: &goal},
		{name: "7 usable plus night of the day", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(7, 400)), nights(today, "w", "1", "available", "provisional", map[int]int{0: 300}))},
		{name: "7th night is provisional", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(6, 400)), nights(today, "w", "1", "available", "provisional", map[int]int{7: 500}))},
		{name: "7th night lacks history", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(6, 400)), nights(today, "w", "1", "insufficient_history", "final", map[int]int{7: 500}))},
		{name: "source changes on day D", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(10, 400)), nights(today, "phone", "1", "insufficient_history", "provisional", map[int]int{0: 380}))},
		{name: "new source on day D with 7 own nights", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(10, 400)), nights(today, "phone", "1", "available", "final", map[int]int{0: 380, 1: 390, 2: 395, 3: 410, 4: 415, 5: 420, 6: 380, 7: 370, 8: 360}))},
		{name: "epoch changes on day D", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(10, 400)), nights(today, "w", "2", "insufficient_history", "final", map[int]int{0: 380}))},
		{name: "no night on D: the latest night fixes the cohort", today: today, rows: concat(
			nights(today, "phone", "1", "available", "final", map[int]int{1: 400, 2: 410, 3: 405, 4: 395, 5: 420, 6: 430, 7: 415}),
			nights(today, "w", "1", "available", "final", map[int]int{12: 500, 13: 500, 14: 500, 15: 500, 16: 500, 17: 500, 18: 500, 19: 500}))},
		{name: "latest night older than the window start", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", map[int]int{31: 400, 32: 410, 33: 405, 34: 395, 35: 420, 36: 430, 37: 415}))},
		{name: "night on D-30 counts, D-31 does not", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", map[int]int{30: 400, 29: 410, 28: 405, 27: 395, 26: 420, 25: 430, 31: 415}))},
		{name: "two rows for one date: the comparable one counts", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(7, 400)),
			[]insightNightRow{{date: "2026-10-25", status: "insufficient_history", source: "w", epoch: "1", algorithm: "v1", finalization: "final", minutes: minutesPtr(100)}})},
		{name: "row without duration", today: today, rows: concat(
			nights(today, "w", "1", "available", "final", series(7, 400)),
			[]insightNightRow{{date: "2026-10-20", status: "available", source: "w", epoch: "1", algorithm: "v1", finalization: "final"}})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			compareSleepNeed(t, db, c)
		})
	}

	// Random fixtures: any mix of statuses, finalizations, cohorts and gaps.
	rng := rand.New(rand.NewSource(30))
	day, _ := time.Parse(time.DateOnly, today)
	for i := 0; i < 250; i++ {
		var rows []insightNightRow
		for off := 44; off >= 0; off-- {
			if rng.Intn(5) == 0 {
				continue
			}
			for copies := 1 + rng.Intn(2); copies > 0; copies-- {
				status := []string{"available", "available", "available", "insufficient_history", "not_comparable"}[rng.Intn(5)]
				var minutes *int
				if rng.Intn(15) != 0 {
					minutes = minutesPtr(300 + rng.Intn(240))
				}
				rows = append(rows, insightNightRow{date: day.AddDate(0, 0, -off).Format(time.DateOnly), status: status,
					source: []string{"w", "w", "phone"}[rng.Intn(3)], epoch: []string{"1", "1", "2"}[rng.Intn(3)], algorithm: "v1",
					finalization: []string{"final", "final", "provisional"}[rng.Intn(3)], minutes: minutes})
			}
		}
		var g *float64
		if rng.Intn(6) == 0 {
			v := 6 + rng.Float64()*3
			g = &v
		}
		compareSleepNeed(t, db, nightFixture{name: fmt.Sprintf("random %d", i), rows: rows, goal: g, today: today})
	}
}

func compareSleepNeed(t *testing.T, db *DB, c nightFixture) {
	t.Helper()
	wantNeed, wantBasis := oracleSleepNeed(c.rows, c.today, c.goal)
	day, _ := time.Parse(time.DateOnly, c.today)
	in := newReceipt(c.today)
	applyInsightNights(in, c.rows, day)
	in.SleepUsual = nil // an older receipt: its usual duration comes from its history
	in.SleepGoalH = c.goal
	got := runSleepNeed(t, db, in)
	wantB := wantBasis
	if wantB == "" {
		wantB = "none"
	}
	if got.basis != wantB {
		t.Fatalf("%s: basis %q, want %q", c.name, got.basis, wantB)
	}
	if (got.need == nil) != (wantNeed == nil) || (wantNeed != nil && math.Abs(*got.need-*wantNeed) > floatTol) {
		t.Fatalf("%s: need %v, want %v", c.name, got.need, wantNeed)
	}
	if want := day.AddDate(0, 0, -30).Format(time.DateOnly); got.from != want || got.to != day.AddDate(0, 0, -1).Format(time.DateOnly) {
		t.Fatalf("%s: window %s..%s", c.name, got.from, got.to)
	}
	if wantB == "usual" && got.n < 7 {
		t.Fatalf("%s: usual from %d nights", c.name, got.n)
	}
	if wantB == "none" && got.n >= 7 {
		t.Fatalf("%s: none although %d comparable nights", c.name, got.n)
	}
}

func TestInsightTypicalWakeParityWithGoOracle(t *testing.T) {
	db, done := testDB(t)
	defer done()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	const today = "2026-10-28" // the 14-day window spans the clock change of 25 October
	day, _ := time.Parse(time.DateOnly, today)
	save := func(date time.Time, hour, min int) {
		t.Helper()
		saveWakeDay(t, db, date.Format(time.DateOnly), time.Date(date.Year(), date.Month(), date.Day(), hour, min, 0, 0, loc))
	}
	reset := func() {
		if _, err := db.pool.Exec(t.Context(), `delete from grid_sleep_days`); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string) {
		t.Helper()
		wantMin, wantOK, err := typicalWakeMinutes(t.Context(), db.pool, today, 14, loc)
		if err != nil {
			t.Fatal(err)
		}
		in := newReceipt(today)
		in.WakeTimes, err = recordedWakeTimes(t.Context(), db.pool, today, 14, loc)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := runTypicalWake(t, db, in)
		if (got != nil) != wantOK || (wantOK && *got != wantMin) {
			t.Fatalf("%s: dbt %v, Go %d ok=%v", name, got, wantMin, wantOK)
		}
	}
	check("no rows")
	for _, c := range []struct {
		name  string
		count int
	}{{"6 values", 6}, {"7 values (odd, middle)", 7}, {"8 values (even, upper middle)", 8}, {"14 values", 14}} {
		reset()
		for i := 1; i <= c.count; i++ {
			save(day.AddDate(0, 0, -i), 5+i%4, (i*17)%60)
		}
		check(c.name)
	}
	// Even count with two different middle values: the upper one wins.
	reset()
	for i, m := range []int{300, 310, 320, 330, 340, 350, 360, 370} {
		save(day.AddDate(0, 0, -(i+1)), m/60, m%60)
	}
	check("upper middle")
	var got *int
	in := newReceipt(today)
	in.WakeTimes, _ = recordedWakeTimes(t.Context(), db.pool, today, 14, loc)
	if got, _ = runTypicalWake(t, db, in); got == nil || *got != 340 {
		t.Fatalf("upper middle of 300..370 is 340 (5:40 = index 4 of 8), got %v", got)
	}
	// Days outside 14 days and the day itself do not count.
	reset()
	for i := 1; i <= 6; i++ {
		save(day.AddDate(0, 0, -i), 6, i)
	}
	save(day, 6, 30)
	save(day.AddDate(0, 0, -15), 6, 40)
	save(day.AddDate(0, 0, -20), 6, 41)
	check("window edges")

	rng := rand.New(rand.NewSource(14))
	for i := 0; i < 150; i++ {
		reset()
		for off := 0; off <= 20; off++ {
			if rng.Intn(3) == 0 {
				continue
			}
			save(day.AddDate(0, 0, -off), 4+rng.Intn(6), rng.Intn(60))
		}
		check(fmt.Sprintf("random %d", i))
	}
}

// TestInsightDayV2PublishedFieldsAndBedtimeText checks the typed /2 output as
// the presenter consumes it and the rendered bedtime hint against the Go
// implementation of the receipt fields, and the D8 rule before publication.
func TestInsightDayV2PublishedFieldsAndBedtimeText(t *testing.T) {
	db, done := testDB(t)
	defer done()
	const today = "2026-12-07"
	day, _ := time.Parse(time.DateOnly, today)
	rows := concat(nights(today, "w", "1", "available", "final", series(8, 400)))
	wake := 6*60 + 45
	oracleNeed, oracleBasis := oracleSleepNeed(rows, today, nil)
	if oracleNeed == nil {
		t.Fatal("fixture must give a usual need")
	}

	in := newReceipt(today)
	applyInsightNights(in, rows, day)
	in.SleepUsual = &insight.SleepUsual{Hours: oracleNeed, Nights: 12}
	in.WakeTimes = nil
	for i := 1; i <= 8; i++ {
		in.WakeTimes = append(in.WakeTimes, insight.WakeTime{Date: day.AddDate(0, 0, -i).Format(time.DateOnly), Minutes: wake})
	}
	need := runSleepNeed(t, db, in)
	wakeMin, _ := runTypicalWake(t, db, in)
	typed := &insight.Result{Schema: insight.SchemaFor(2), Version: 2, TypicalWakeMin: wakeMin,
		SleepNeed: &insight.ResultSleepNeed{Hours: need.need, Basis: need.basis, N: need.n},
		Verdict:   insight.ResultVerdict{State: "waiting_sleep", Mode: "moderate", ReasonKey: "verdict.reason.no_night", ActionID: "moderate_activity"}}

	rev := &InsightDayRevision{Inputs: in, Result: typed}
	rev.applyPublishedSleepFields()
	if rev.Inputs.SleepNeedH == nil || math.Abs(*rev.Inputs.SleepNeedH-*oracleNeed) > floatTol || rev.Inputs.SleepNeedBasis != oracleBasis ||
		rev.Inputs.TypicalWakeMin == nil || *rev.Inputs.TypicalWakeMin != wake {
		t.Fatalf("typed output %+v / %v / %q, want need %v wake %d basis %q", rev.Inputs.SleepNeedH, rev.Inputs.TypicalWakeMin, rev.Inputs.SleepNeedBasis, *oracleNeed, wake, oracleBasis)
	}

	render := func(now time.Time, wakeMin *int, need *float64, res *insight.Result) *insight.View {
		return insight.Render(insight.RenderInput{Lang: "en", Now: now, Source: insight.SourceExact, InputHash: "h", Result: res,
			Decision: &health.DailyDecision{ID: "d", Mode: "moderate"}, Readiness: 70, TypicalWakeMin: wakeMin, SleepNeedH: need})
	}
	// Old: the receipt fields Go used to fill; new: the published /2 result.
	oldWake := wake
	hit := 0
	for _, hm := range [][2]int{{0, 10}, {21, 30}, {22, 55}, {23, 5}, {23, 59}, {1, 33}, {3, 0}, {6, 44}, {6, 46}, {9, 0}} {
		now := time.Date(2026, 12, 7, hm[0], hm[1], 0, 0, time.UTC)
		old := render(now, &oldWake, oracleNeed, typed)
		got := render(now, rev.Inputs.TypicalWakeMin, rev.Inputs.SleepNeedH, typed)
		if !reflect.DeepEqual(old, got) {
			t.Fatalf("%s: rendered view differs\nold %+v\nnew %+v", now.Format("15:04"), old.Verdict, got.Verdict)
		}
		if old.Verdict.State == "night" && old.Verdict.Reason != "" {
			hit++
		}
	}
	if hit == 0 {
		t.Fatal("the fixture never reached the bedtime-dependent night text")
	}
	// The published need drives the text: at 00:30 the bedtime (wake 06:45 minus
	// the need of about 7.4 h) has passed, without a need the hint is calm.
	late := render(time.Date(2026, 12, 7, 0, 30, 0, 0, time.UTC), rev.Inputs.TypicalWakeMin, rev.Inputs.SleepNeedH, typed)
	calm := render(time.Date(2026, 12, 7, 0, 30, 0, 0, time.UTC), rev.Inputs.TypicalWakeMin, nil, typed)
	if late.Verdict.Reason == calm.Verdict.Reason {
		t.Fatalf("the published need must drive the late hint: %q", late.Verdict.Reason)
	}

	// D8: before the result is published there is no bedtime at all.
	pending := &InsightDayRevision{Inputs: in}
	in.SleepNeedH, in.TypicalWakeMin, in.SleepNeedBasis = nil, nil, ""
	pending.applyPublishedSleepFields()
	if pending.Inputs.SleepNeedH != nil || pending.Inputs.TypicalWakeMin != nil {
		t.Fatalf("no result, no bedtime inputs: %+v %v", pending.Inputs.SleepNeedH, pending.Inputs.TypicalWakeMin)
	}
	if v := render(time.Date(2026, 12, 7, 0, 30, 0, 0, time.UTC), nil, nil, nil); v.Evening != nil {
		t.Fatalf("fallback revision shows a bedtime: %+v", v.Evening)
	}
	// A /1 result of an earlier release keeps its bedtime inputs from its evening block.
	old := &InsightDayRevision{Inputs: newReceipt(today), Result: &insight.Result{Version: 1,
		Evening: &insight.ResultEvening{WakeMin: 450, BedtimeMin: 1395, SleepNeedH: 8, Basis: "goal"}}}
	old.applyPublishedSleepFields()
	if old.Inputs.TypicalWakeMin == nil || *old.Inputs.TypicalWakeMin != 450 || old.Inputs.SleepNeedH == nil || *old.Inputs.SleepNeedH != 8 {
		t.Fatalf("/1 result must feed the presenter from its evening block: %+v", old.Inputs)
	}
}

// saveWakeDay stores a night of seven hours that ended at wake.
func saveWakeDay(t *testing.T, db *DB, date string, wake time.Time) {
	t.Helper()
	gridExec(t, db, `insert into grid_sleep_days(date,source,method,sleep_at,wake_at,night_hours,nap_hours,total_hours,provisional,over_at,rule_version,computed_at)
		values ($1,'Watch','stages',$2::timestamptz - interval '7 hours',$2,7,0,7,false,$2,3,now())
		on conflict (date) do update set sleep_at=excluded.sleep_at, wake_at=excluded.wake_at`, date, wake)
}
