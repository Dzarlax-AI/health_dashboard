package storage

import (
	"testing"
	"time"

	"health-receiver/internal/goldenfix"
)

// Parity of the report freshness (B6, N3): the macro data_freshness_v1 against
// the results of the Go code it replaced (the pre-B6 computeFreshness
// arithmetic), pinned in experiments/dbt_metrics/fixtures/golden/
// data_freshness.json with the clock injected.

const (
	oracleSilenceSleep = 36 * time.Hour
	oracleSilenceWatch = 36 * time.Hour
	oracleSilencePhone = 24 * time.Hour
)

// oracleFreshnessGolden is the expected result of one case: the age of each
// group in nanoseconds (0 when unknown) and whether the group was known.
type oracleFreshnessGolden struct {
	Sleep, Watch, Phone                int64
	SleepKnown, WatchKnown, PhoneKnown bool
}

func insertTestPoint(t *testing.T, db *DB, record int64, metric, date, quality string, qty float64) {
	t.Helper()
	if _, err := db.pool.Exec(t.Context(), `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		VALUES ($1,$2,'u',$3,$4,'test',$5)`, record, metric, date, qty, quality); err != nil {
		t.Fatal(err)
	}
}

func newTestRecord(t *testing.T, db *DB) int64 {
	t.Helper()
	var id int64
	if err := db.pool.QueryRow(t.Context(), `INSERT INTO health_records (content_type, payload) VALUES ('application/json','{}') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDataFreshnessMatchesGolden(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	fmtPlus := func(ts time.Time) string { return ts.Format("2006-01-02 15:04:05 -0700") }
	fmtColon := func(ts time.Time) string { return ts.Format("2006-01-02 15:04:05 -07:00") }
	fmtRFC := func(ts time.Time) string { return ts.UTC().Format(time.RFC3339) }
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, loc)
	// DST: the clock changed on 2026-03-29 (+01 -> +02).
	dstNow := time.Date(2026, 3, 29, 23, 0, 0, 0, loc)

	type pt struct{ metric, date string }
	ago := func(metric string, d time.Duration, f func(time.Time) string) pt {
		return pt{metric, f(now.Add(-d))}
	}
	cases := []struct {
		name string
		now  time.Time
		pts  []pt
	}{
		{"empty history", now, nil},
		{"sleep exactly 36h", now, []pt{ago("sleep_total", 36*time.Hour, fmtPlus)}},
		{"sleep 36h plus 1s", now, []pt{ago("sleep_total", 36*time.Hour+time.Second, fmtPlus)}},
		{"sleep 36h minus 1s", now, []pt{ago("sleep_total", 36*time.Hour-time.Second, fmtColon)}},
		{"phone exactly 24h", now, []pt{ago("step_count", 24*time.Hour, fmtColon)}},
		{"phone 24h plus 1s", now, []pt{ago("step_count", 24*time.Hour+time.Second, fmtPlus)}},
		{"phone 24h minus 1s", now, []pt{ago("step_count", 24*time.Hour-time.Second, fmtRFC)}},
		{"watch from HRV only at 36h", now, []pt{ago("heart_rate_variability", 36*time.Hour, fmtPlus)}},
		{"watch from RHR only at 36h plus 1s", now, []pt{ago("resting_heart_rate", 36*time.Hour+time.Second, fmtPlus)}},
		{"watch fresher of two (RHR fresh)", now, []pt{
			ago("heart_rate_variability", 80*time.Hour, fmtPlus), ago("resting_heart_rate", 3*time.Hour, fmtPlus)}},
		{"watch fresher of two (HRV fresh)", now, []pt{
			ago("heart_rate_variability", 2*time.Hour, fmtColon), ago("resting_heart_rate", 100*time.Hour, fmtPlus)}},
		{"all three silent for days", now, []pt{
			ago("sleep_total", 60*time.Hour, fmtPlus), ago("heart_rate_variability", 75*time.Hour, fmtPlus),
			ago("step_count", 50*time.Hour, fmtPlus)}},
		{"age truncates to whole hours", now, []pt{
			ago("sleep_total", 47*time.Hour+59*time.Minute+59*time.Second, fmtPlus),
			ago("step_count", 48*time.Hour, fmtPlus)}},
		{"sub-hour age", now, []pt{ago("step_count", 20*time.Minute, fmtPlus)}},
		{"future timestamp clamps to zero", now, []pt{ago("step_count", -3*time.Hour, fmtPlus), ago("sleep_total", -time.Second, fmtPlus)}},
		{"RFC 3339 and fractional seconds", now, []pt{
			{"sleep_total", now.Add(-30 * time.Hour).UTC().Format("2006-01-02T15:04:05.250Z")},
			{"step_count", now.Add(-10 * time.Hour).Format("2006-01-02 15:04:05.5 -0700")}}},
		{"one-digit hour and comma fraction", now, []pt{
			{"sleep_total", "2026-12-07 7:00:00 +0100"},
			{"step_count", "2026-12-06 18:00:00,5 +0100"},
			{"heart_rate_variability", "2026-12-05 9:30:15,25 +01:00"}}},
		{"one-digit hour in RFC 3339", now, []pt{{"step_count", "2026-12-07T5:00:00Z"}, {"sleep_total", "2026-12-06T4:30:00,5+01:00"}}},
		{"DST: 24h across the clock change is not stale", dstNow, []pt{
			{"step_count", "2026-03-28 22:00:00 +0100"}, // 21:00Z; now 21:00Z next day
			{"sleep_total", "2026-03-28 10:00:00 +0100"}}},
		{"DST: 24h plus 1s across the clock change is stale", dstNow, []pt{
			{"step_count", "2026-03-28 21:59:59 +0100"}}},
		{"newest text is the maximum even across offsets", now, []pt{
			// lexicographic max is the +0900 text, which is chronologically older
			{"step_count", "2026-12-07 07:30:00 +0100"}, {"step_count", "2026-12-07 07:45:00 +0900"}}},
		{"unparseable newest text leaves the metric unknown", now, []pt{
			{"sleep_total", "2026-12-06 20:00:00 +0100"}, {"sleep_total", "2026-12-07"}}},
		{"impossible calendar day is unknown", now, []pt{{"step_count", "2026-02-30 10:00:00 +0100"}}},
	}
	var golden map[string]oracleFreshnessGolden
	goldenfix.Read(t, "data_freshness.json", &golden)
	if len(golden) != len(cases) {
		t.Fatalf("%d cases but %d golden results", len(cases), len(golden))
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, done := testDB(t)
			defer done()
			record := newTestRecord(t, db)
			for _, p := range c.pts {
				insertTestPoint(t, db, record, p.metric, p.date, "ok", 1)
			}
			want, ok := golden[c.name]
			if !ok {
				t.Fatalf("no golden result for %q", c.name)
			}
			got := db.DataFreshnessContext(t.Context(), c.now)
			check := func(group string, g SourceFreshness, known bool, d, limit time.Duration) {
				t.Helper()
				if g.Known != known {
					t.Fatalf("%s known %v, want %v", group, g.Known, known)
				}
				if g.Stale != (!known || d > limit) {
					t.Fatalf("%s stale %v (age %v, limit %v, known %v)", group, g.Stale, d, limit, known)
				}
				if known && g.AgeHours != int(d/time.Hour) {
					t.Fatalf("%s age %dh, want %dh", group, g.AgeHours, int(d/time.Hour))
				}
				if g.SilenceHours != int(limit/time.Hour) {
					t.Fatalf("%s threshold %dh", group, g.SilenceHours)
				}
			}
			check("sleep", got.Sleep, want.SleepKnown, time.Duration(want.Sleep), oracleSilenceSleep)
			check("watch", got.Watch, want.WatchKnown, time.Duration(want.Watch), oracleSilenceWatch)
			check("phone", got.Phone, want.PhoneKnown, time.Duration(want.Phone), oracleSilencePhone)
		})
	}
}

func TestWatchSilentUsesTheWatchGroup(t *testing.T) {
	db, done := testDB(t)
	defer done()
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	if db.watchSilent(t.Context(), now) {
		t.Fatal("no readings is not evidence of silence")
	}
	record := newTestRecord(t, db)
	insertTestPoint(t, db, record, "heart_rate_variability", now.Add(-36*time.Hour).Format("2006-01-02 15:04:05 -0700"), "ok", 1)
	if db.watchSilent(t.Context(), now) {
		t.Fatal("exactly 36h is not silent")
	}
	if !db.watchSilent(t.Context(), now.Add(time.Second)) {
		t.Fatal("36h plus 1s is silent")
	}
	insertTestPoint(t, db, record, "resting_heart_rate", now.Add(-time.Hour).Format("2006-01-02 15:04:05 -0700"), "ok", 1)
	if db.watchSilent(t.Context(), now.Add(time.Second)) {
		t.Fatal("a fresh resting heart rate keeps the watch on")
	}
}

// weeklyQualityLocation is the fixed report zone of the weekly quality tests;
// the host's time.Local must not decide which calendar day a night belongs to.
var weeklyQualityLocation = time.FixedZone("CET", 3600)

func TestWeeklyQualityMatchesGolden(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 30, 0, 0, weeklyQualityLocation)
	var golden map[string]WeeklyQualityStats
	goldenfix.Read(t, "weekly_quality.json", &golden)
	day := func(back int) string { return now.AddDate(0, 0, -back).Format("2006-01-02") }
	stamp := func(back int, hh string) string { return day(back) + " " + hh + " +0100" }
	type pt struct {
		metric, date, quality string
		qty                   float64
	}
	hrv := func(ago time.Duration) pt {
		return pt{"heart_rate_variability", now.Add(-ago).Format("2006-01-02 15:04:05 -0700"), "ok", 40}
	}
	cases := []struct {
		name string
		days int
		pts  []pt
	}{
		{"empty: every night missed, no watch gap", 7, nil},
		{"counts inside and outside the window", 7, []pt{
			{"heart_rate", stamp(1, "10:00:00"), "impossible", 300}, {"heart_rate", stamp(2, "10:00:00"), "impossible", 301},
			{"step_count", stamp(3, "10:00:00"), "suspect", 99999}, {"heart_rate", stamp(30, "10:00:00"), "impossible", 300},
			{"heart_rate", stamp(4, "10:00:00"), "ok", 60}}},
		{"window edge day counts", 7, []pt{
			{"heart_rate", stamp(7, "00:00:00"), "suspect", 1}, {"heart_rate", stamp(8, "23:59:59"), "suspect", 1}}},
		{"sleep nights: ok, zero qty, wrong quality", 7, []pt{
			{"sleep_total", stamp(1, "06:00:00"), "ok", 7}, {"sleep_total", stamp(2, "06:00:00"), "ok", 0},
			{"sleep_total", stamp(3, "06:00:00"), "suspect", 7}, {"sleep_total", stamp(4, "06:00:00"), "ok", 6},
			{"sleep_total", stamp(4, "23:00:00"), "ok", 1}, {"sleep_total", day(5), "ok", 5}, {"sleep_total", stamp(0, "06:00:00"), "ok", 7}}},
		{"all nights present", 3, []pt{
			{"sleep_total", stamp(1, "06:00:00"), "ok", 7}, {"sleep_total", stamp(2, "06:00:00"), "ok", 7}, {"sleep_total", stamp(3, "06:00:00"), "ok", 7}}},
		{"watch silent exactly 6h", 7, []pt{hrv(6 * time.Hour)}},
		{"watch silent 6h plus 1s", 7, []pt{hrv(6*time.Hour + time.Second)}},
		{"watch silent 6h minus 1s", 7, []pt{hrv(6*time.Hour - time.Second)}},
		{"one-digit hour and comma fraction in the HRV text", 7, []pt{{"heart_rate_variability", day(1) + " 7:05:00,5 +0100", "ok", 40}}},
		{"watch silent 25.5h truncates", 7, []pt{hrv(25*time.Hour + 30*time.Minute)}},
		{"watch silent beyond the window is capped", 7, []pt{hrv(400 * time.Hour)}},
		{"watch silent exactly the window", 7, []pt{hrv(7 * 24 * time.Hour)}},
		{"HRV in the future", 7, []pt{hrv(-5 * time.Hour)}},
		{"one-day window", 1, []pt{hrv(30 * time.Hour), {"sleep_total", stamp(1, "06:00:00"), "ok", 7}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, done := testDB(t)
			defer done()
			record := newTestRecord(t, db)
			for _, p := range c.pts {
				insertTestPoint(t, db, record, p.metric, p.date, p.quality, p.qty)
			}
			want, ok := golden[c.name]
			if !ok {
				t.Fatalf("no golden result for %q", c.name)
			}
			got, err := db.weeklyQualityReportAt(c.days, now)
			if err != nil {
				t.Fatal(err)
			}
			if d := goldenfix.Diff(got, want); d != "" {
				t.Fatalf("macro %+v\ngolden %+v\n%s", got, want, d)
			}
		})
	}
	if len(golden) != len(cases) {
		t.Fatalf("%d cases but %d golden results", len(cases), len(golden))
	}
}

// The macros must not depend on the session DateStyle: under German, DMY the
// expected night days still match the stored YYYY-MM-DD text.
func TestWeeklyQualityIgnoresDateStyle(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	if _, err := unit.pool.Exec(ctx, `SET LOCAL DateStyle = 'German, DMY'`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 9, 30, 0, 0, weeklyQualityLocation)
	record := newTestRecord(t, unit)
	for _, back := range []int{1, 3} {
		insertTestPoint(t, unit, record, "sleep_total", now.AddDate(0, 0, -back).Format("2006-01-02")+" 06:00:00 +0100", "ok", 7)
	}
	insertTestPoint(t, unit, record, "heart_rate_variability", "2026-12-07 7:00:00,5 +0100", "ok", 40)
	var want WeeklyQualityStats
	goldenfix.Read(t, "weekly_quality_datestyle.json", &want)
	got, err := unit.weeklyQualityReportAt(7, now)
	if err != nil {
		t.Fatal(err)
	}
	if d := goldenfix.Diff(got, want); d != "" || len(got.MissedSleepNights) != 5 {
		t.Fatalf("macro %+v\ngolden %+v\n%s", got, want, d)
	}
	if fresh := unit.DataFreshnessContext(ctx, now); !fresh.Watch.Known {
		t.Fatalf("freshness under German DateStyle: %+v", fresh)
	}
}
