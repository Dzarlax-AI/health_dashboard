package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// schemaFingerprint is a content fingerprint of every table of the current
// schema (row count and a hash of the row texts), so a test can prove a read
// wrote nothing: an insert, update or delete in any table changes it.
func schemaFingerprint(t *testing.T, db *DB) map[string]string {
	t.Helper()
	ctx := t.Context()
	rows, err := db.pool.Query(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY table_name`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(tables))
	for _, table := range tables {
		var count int
		var hash string
		q := fmt.Sprintf(`SELECT count(*), coalesce(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM %s x`, pgx.Identifier{table}.Sanitize())
		if err := db.pool.QueryRow(ctx, q).Scan(&count, &hash); err != nil {
			t.Fatalf("fingerprint %s: %v", table, err)
		}
		out[table] = fmt.Sprintf("%d/%s", count, hash)
	}
	return out
}

func changedTables(before, after map[string]string) []string {
	var changed []string
	for table, fp := range after {
		if before[table] != fp {
			changed = append(changed, table)
		}
	}
	slices.Sort(changed)
	return changed
}

// seedTodayBriefing makes the profile's today the newest observed day with a
// plausible night and 45 days of history, and leaves the readiness cache cold
// (no scored day yet).
func seedTodayBriefing(t *testing.T, db *DB) string {
	t.Helper()
	ctx := t.Context()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	seedV5Fixture(t, db, today, 45, 0)
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val) VALUES('step_count',$1,'synthetic',10,1,10,10)`, today+" 08"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET readiness = NULL, score_version = NULL`); err != nil {
		t.Fatal(err)
	}
	return today
}

func waitForReadinessSave(t *testing.T, db *DB) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := db.pool.QueryRow(t.Context(), `SELECT count(*) FROM daily_scores WHERE readiness IS NOT NULL`).Scan(&n); err == nil && n > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the released readiness history never saved its scores")
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The screen-path briefing returns what the released briefing returns, and a
// failed read of the newest observed day is an error there while the released
// briefing answers "No health data yet".
func TestScreenBriefingMatchesReleasedAndFailsOnReadError(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()

	// An empty database is the empty briefing on both paths.
	for name, read := range map[string]func(string) (*health.BriefingResponse, error){"released": db.GetHealthBriefing, "screen": db.GetHealthBriefingForScreen} {
		b, err := read("en")
		if err != nil || b == nil || b.Greeting != "Welcome! No health data yet." {
			t.Fatalf("%s on an empty database: %+v, %v", name, b, err)
		}
	}

	seedTodayBriefing(t, db)
	screen, err := db.GetHealthBriefingForScreen("en")
	if err != nil || screen == nil || screen.DailyDecision == nil {
		t.Fatalf("screen briefing: %+v, %v", screen, err)
	}
	released, err := db.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, screen) != mustJSON(t, released) {
		t.Fatalf("screen briefing differs from the released one:\n%s\n%s", mustJSON(t, screen), mustJSON(t, released))
	}

	if _, err := db.pool.Exec(ctx, `ALTER TABLE hourly_metrics RENAME TO hourly_metrics_gone`); err != nil {
		t.Fatal(err)
	}
	defer db.pool.Exec(context.Background(), `ALTER TABLE hourly_metrics_gone RENAME TO hourly_metrics`)
	if b, err := db.GetHealthBriefing("en"); err != nil || b == nil || b.Greeting != "Welcome! No health data yet." {
		t.Fatalf("the released briefing keeps answering the empty briefing: %+v, %v", b, err)
	}
	if b, err := db.GetHealthBriefingForScreen("en"); err == nil {
		t.Fatalf("the screen briefing must report a failed read, got %+v", b)
	}
}

// A day without sleep whose rolling bank differs from the published snapshot:
// the resolver gives the published value with its own date, touches nothing,
// and the released briefing path applies the same numbers.
func TestResolvePublishedEnergyHeldDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	ins := func(ts, date string, bank, drain, restore int, flags string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
			VALUES ($1, $2, $3, $4, $5, 5, $6::text[], '{"sleep_total_h": 7.5}')`, ts, date, bank, drain, restore, flags); err != nil {
			t.Fatal(err)
		}
	}
	ins("2026-12-05 21:00+00", "2026-12-05", 64, 30, 20, "{}")
	ins("2026-12-06 21:00+00", "2026-12-06", 52, 0, 0, "{missing_sleep_input}")
	ins("2026-12-07 09:00+00", "2026-12-07", 47, 0, 0, "{missing_sleep_input}")
	held := func() *health.BriefingResponse {
		return &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{
			Current: 47, Capacity: 47, Flags: []string{"missing_sleep_input"}, ActionVerdict: "rest", VerdictReason: "rolling"}}
	}

	resp := held()
	got, err := db.ResolvePublishedEnergy(ctx, resp, "en")
	if err != nil || got == nil {
		t.Fatalf("resolve: %+v, %v", got, err)
	}
	want, err := db.evaluateEnergyDisplay(ctx, 64, 30, false)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Held || got.ValueDate != "2026-12-05" || got.Value != *want.Display || got.Value == 47 ||
		got.Capacity != *want.Capacity || got.DrainSoFar != *want.Drain ||
		got.RestoreDelta == nil || *got.RestoreDelta != 20 || got.Components["sleep_total_h"] != 7.5 ||
		got.ActionVerdict == "" || got.ActionVerdict == "rest" && got.VerdictReason == "rolling" {
		t.Fatalf("held value is not the one published for 2026-12-05: %+v", got)
	}
	if b := resp.EnergyBank; b.Current != 47 || b.ValueDate != "" || b.ActionVerdict != "rest" || b.VerdictReason != "rolling" {
		t.Fatalf("the resolver changed the briefing: %+v", b)
	}

	// The released briefing applies exactly the resolved value.
	applied := held()
	if err := db.ApplyHeldEnergyValue(ctx, applied, "en"); err != nil {
		t.Fatal(err)
	}
	b := applied.EnergyBank
	if b.ValueDate != got.ValueDate || b.Current != got.Value || b.Capacity != got.Capacity || b.DrainSoFar != got.DrainSoFar ||
		b.ActionVerdict != got.ActionVerdict || b.VerdictReason != got.VerdictReason || b.DisplayBand != got.DisplayBand ||
		mustJSON(t, b.SnapshotComponents) != mustJSON(t, got.Components) || *b.RestoreDelta != *got.RestoreDelta {
		t.Fatalf("applied bank %+v differs from the resolved value %+v", b, got)
	}

	// A bank that is not held resolves to itself, dated with the briefing day.
	plain := &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{Current: 47, Capacity: 60, DrainSoFar: 13}}
	own, err := db.ResolvePublishedEnergy(ctx, plain, "en")
	if err != nil || own == nil || own.Held || own.ValueDate != "2026-12-07" || own.Value != 47 || own.Capacity != 60 || own.DrainSoFar != 13 {
		t.Fatalf("not held: %+v, %v", own, err)
	}
	if none, err := db.ResolvePublishedEnergy(ctx, &health.BriefingResponse{Date: "2026-12-07"}, "en"); err != nil || none != nil {
		t.Fatalf("no bank resolves to nothing: %+v, %v", none, err)
	}
}

// The value of a held day is read from the snapshot that qualified: a valid
// morning row is not replaced by a stale evening row of the same date.
func TestHeldEnergyValueIgnoresStaleSnapshotOfTheSameDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	ins := func(ts, date string, bank int, flags string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
			VALUES ($1, $2, $3, 10, 20, 5, $4::text[], '{}')`, ts, date, bank, flags); err != nil {
			t.Fatal(err)
		}
	}
	ins("2026-12-05 08:00+00", "2026-12-05", 64, "{}")
	ins("2026-12-05 21:00+00", "2026-12-05", 11, "{energy_stale}")
	ins("2026-12-07 09:00+00", "2026-12-07", 47, "{missing_sleep_input}")
	latest, err := db.latestEnergyValue(ctx, "2026-12-07")
	if err != nil || latest == nil || latest.Date != "2026-12-05" || latest.Value != 64 {
		t.Fatalf("dated fallback: %+v, %v", latest, err)
	}
	resp := &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{Current: 47, Capacity: 47, Flags: []string{"missing_sleep_input"}}}
	got, err := db.ResolvePublishedEnergy(ctx, resp, "en")
	if err != nil || got == nil || !got.Held || got.ValueDate != "2026-12-05" {
		t.Fatalf("held value: %+v, %v", got, err)
	}
	want, err := db.evaluateEnergyDisplay(ctx, 64, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Value != *want.Display {
		t.Fatalf("held value %d is not the valid morning snapshot's %d (the stale evening one is 11)", got.Value, *want.Display)
	}
	// The released briefing serves the same value: the morning snapshot's bank
	// 64 (shown as want), not the stale evening one's 11. This is a deliberate
	// bug fix on both paths.
	released := &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{Current: 47, Capacity: 47, Flags: []string{"missing_sleep_input"}}}
	if err := db.ApplyHeldEnergyValue(ctx, released, "en"); err != nil || released.EnergyBank.Current != *want.Display || released.EnergyBank.ValueDate != "2026-12-05" {
		t.Fatalf("released held value: %+v, %v (want %d)", released.EnergyBank, err, *want.Display)
	}
}

// The screen path returns a failed read of the verdict bands; the released
// briefing falls back to the default bands.
func TestResolvePublishedEnergyReportsVerdictBandsError(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
		VALUES ('2026-12-05 21:00+00', '2026-12-05', 64, 30, 20, 5, '{}', '{}')`); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSettings(map[string]string{"energy.alpha_factor": "1.2"}); err != nil {
		t.Fatal(err)
	}
	// A setting whose time cannot be read makes the band calibration cutoff fail.
	if _, err := db.pool.Exec(ctx, `UPDATE settings SET updated_at = 'not a time' WHERE key = 'energy.alpha_factor'`); err != nil {
		t.Fatal(err)
	}
	held := func() *health.BriefingResponse {
		return &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{Current: 47, Capacity: 47, Flags: []string{"missing_sleep_input"}}}
	}
	if got, err := db.ResolvePublishedEnergy(ctx, held(), "en"); err == nil {
		t.Fatalf("the screen path must report the band error, got %+v", got)
	}
	released := held()
	if err := db.ApplyHeldEnergyValue(ctx, released, "en"); err != nil || released.EnergyBank.ValueDate != "2026-12-05" {
		t.Fatalf("the released briefing keeps its fallback: %+v, %v", released.EnergyBank, err)
	}
	strict := held()
	if err := db.ApplyPublishedEnergyStrict(ctx, strict, "en"); err == nil || strict.EnergyBank.ValueDate != "" {
		t.Fatalf("the strict apply must fail and leave the bank alone: %+v, %v", strict.EnergyBank, err)
	}
}

// One sparse history served both ways: a gap, a stored NULL, a genuine zero and
// two rows 20 days apart with days=14.
func TestEnergyHistoryRowAndCalendarModes(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	rows := []struct {
		date    string
		eod     any
		verdict any
	}{
		{day(21), 60, "moderate"},       // 20 days before the next row
		{day(3), nil, "rest"},           // stored NULL end-of-day value
		{day(2), 0, "rest"},             // genuine zero
		{day(1), 45, "active_recovery"}, // newest
		{day(5), 33, nil},               // no verdict: never qualifies
	}
	for _, r := range rows {
		if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date, energy_capacity, energy_eod_current, energy_drain, energy_verdict)
			VALUES ($1, 80, $2, 20, $3)`, r.date, r.eod, r.verdict); err != nil {
			t.Fatal(err)
		}
	}
	before := schemaFingerprint(t, db)

	// Row-count mode: today's selection and serialization, a NULL is a 0.
	got, err := db.GetEnergyHistory(14)
	if err != nil {
		t.Fatal(err)
	}
	wantRows := fmt.Sprintf(`[{"date":%q,"capacity":80,"current_eod":60,"drain":20,"verdict":"moderate"},`+
		`{"date":%q,"capacity":80,"current_eod":0,"drain":20,"verdict":"rest"},`+
		`{"date":%q,"capacity":80,"current_eod":0,"drain":20,"verdict":"rest"},`+
		`{"date":%q,"capacity":80,"current_eod":45,"drain":20,"verdict":"active_recovery"}]`, day(21), day(3), day(2), day(1))
	if mustJSON(t, got) != wantRows {
		t.Fatalf("row mode changed:\n%s\n%s", mustJSON(t, got), wantRows)
	}
	if got, _ := db.GetEnergyHistory(2); len(got) != 2 || got[0].Date != day(2) || got[1].Date != day(1) {
		t.Fatalf("row mode is the last N rows: %+v", got)
	}

	// Calendar mode reads the grid. Grid days: day(3) has an EOD but no hours
	// (no capacity, no drain), day(2) a genuine zero EOD, day(1) a full day;
	// day(4) has no grid row at all, and day(5)'s daily_scores row is ignored.
	for h := 0; h < 24; h++ {
		var fl []string
		bank := 90
		if h < 6 {
			fl = []string{"sleep_pending"}
		} else {
			bank = 80 - (h - 6)
		}
		gridHour(t, db, day(1), h, bank, float64(h), nil, nil, nil, fl)
	}
	gridDaily(t, db, day(1), 45, nil, nil, nil, nil)
	gridDaily(t, db, day(2), 0, nil, nil, nil, nil)
	gridDaily(t, db, day(3), 52, nil, nil, nil, nil)
	// The grid pass stores the verdicts the history reads (grid rule 5).
	if err := db.rebuildGridVerdict(ctx, day(13), day(0)); err != nil {
		t.Fatal(err)
	}
	before = schemaFingerprint(t, db)
	from, to := db.EnergyHistoryWindowFor(ctx, 14)
	if from != day(13) || to != day(0) {
		t.Fatalf("window %s..%s", from, to)
	}
	window, err := db.EnergyHistoryCalendar(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	// Past verdicts come from the grid, not daily_scores: day(3) and day(2) have
	// no grid morning (no hours), so no verdict; day(1)'s morning 80 + 6 = 86
	// against the default bands (one day of history) is moderate.
	wantWindow := fmt.Sprintf(`[{"date":%q,"capacity":null,"current_eod":52,"drain":null,"verdict":""},`+
		`{"date":%q,"capacity":null,"current_eod":0,"drain":null,"verdict":""},`+
		`{"date":%q,"capacity":86,"current_eod":45,"drain":23,"verdict":"moderate"}]`, day(3), day(2), day(1))
	if mustJSON(t, window) != wantWindow {
		t.Fatalf("calendar mode:\n%s\n%s", mustJSON(t, window), wantWindow)
	}
	// Released serialization: a day without capacity or drain is omitted.
	pts, err := db.EnergyHistoryGridPoints(ctx, 14)
	wantPts := fmt.Sprintf(`[{"date":%q,"capacity":86,"current_eod":45,"drain":23,"verdict":"moderate"}]`, day(1))
	if err != nil || mustJSON(t, pts) != wantPts {
		t.Fatalf("grid points: %s, %v\n%s", mustJSON(t, pts), err, wantPts)
	}
	// A shorter window is calendar-based: days=2 reaches day(1) only.
	if pts, _ := db.EnergyHistoryGridPoints(ctx, 1); len(pts) != 0 {
		t.Fatalf("days=1 is today only: %+v", pts)
	}
	// A past verdict does not depend on daily_scores.
	if _, err := db.pool.Exec(ctx, `DELETE FROM daily_scores WHERE date = $1`, day(1)); err != nil {
		t.Fatal(err)
	}
	before = schemaFingerprint(t, db)
	if pts, _ := db.EnergyHistoryGridPoints(ctx, 14); len(pts) != 1 || pts[0].Verdict != "moderate" {
		t.Fatalf("grid verdict without daily_scores: %+v", pts)
	}
	// A held night (missing_sleep_input on the morning hour) is not a
	// measurement: no capacity, no verdict, and the released series omits it.
	if _, err := db.pool.Exec(ctx, `update grid_hourly_composites set flags = array['missing_sleep_input'] where date = $1 and local_hour = 6`, day(1)); err != nil {
		t.Fatal(err)
	}
	if err := db.rebuildGridVerdict(ctx, day(13), day(0)); err != nil {
		t.Fatal(err)
	}
	before = schemaFingerprint(t, db)
	if cal, _ := db.EnergyHistoryCalendar(ctx, from, to); len(cal) != 3 || cal[2].Capacity != nil || cal[2].Verdict != "" {
		t.Fatalf("held night calendar: %+v", cal)
	}
	if pts, _ := db.EnergyHistoryGridPoints(ctx, 14); len(pts) != 0 {
		t.Fatalf("held night verdict: %+v", pts)
	}
	// A history read writes nothing: verdicts and illness are stored by the
	// grid pass.
	if other := changedTables(before, schemaFingerprint(t, db)); len(other) != 0 {
		t.Fatalf("energy history reads wrote to %v", other)
	}
}

// A cold readiness history starts its background save with the bands already
// filled (the goroutine used to read the slice while the caller wrote Band into
// it: run with -race), and the persisted scores are the served ones.
func TestColdReadinessHistorySavesServedScores(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedTodayBriefing(t, db)
	points, _, err := db.GetReadinessHistoryWithProvenance(t.Context(), 30)
	if err != nil || len(points) == 0 {
		t.Fatalf("history: %d points, %v", len(points), err)
	}
	waitForReadinessSave(t, db)
	time.Sleep(500 * time.Millisecond) // the save writes every date
	for _, p := range points {
		var stored *int
		if err := db.pool.QueryRow(t.Context(), `SELECT readiness FROM daily_scores WHERE date = $1`, p.Date).Scan(&stored); err != nil || stored == nil || *stored != p.Score {
			t.Fatalf("date %s: served %d, stored %v, %v", p.Date, p.Score, stored, err)
		}
	}
}
