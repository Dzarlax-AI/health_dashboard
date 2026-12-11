package storage

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"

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

// P6: a read-only briefing and readiness history on a cold cache write no row
// and start no background save, and return what the released reads return. The
// released reads keep their effects.
func TestReadOnlyBriefingAndReadinessWriteNothing(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedTodayBriefing(t, db)

	before, startsBefore := schemaFingerprint(t, db), ReadinessSaveStarts()
	history, provenance, err := db.GetReadinessHistoryReadOnly(t.Context(), 30)
	if err != nil || len(history) == 0 {
		t.Fatalf("read-only readiness history: %d points, %v", len(history), err)
	}
	briefing, err := db.GetHealthBriefingReadOnly("en")
	if err != nil || briefing == nil || briefing.DailyDecision == nil {
		t.Fatalf("read-only briefing: %+v, %v", briefing, err)
	}
	time.Sleep(500 * time.Millisecond) // a stray background save would land here
	if got := ReadinessSaveStarts() - startsBefore; got != 0 {
		t.Fatalf("a read-only read started %d background readiness saves", got)
	}
	if changed := changedTables(before, schemaFingerprint(t, db)); len(changed) != 0 {
		t.Fatalf("read-only reads wrote to %v", changed)
	}

	// The released reads give the same values and keep their effects.
	releasedHistory, releasedProvenance, err := db.GetReadinessHistoryWithProvenance(t.Context(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, history) != mustJSON(t, releasedHistory) || provenance != releasedProvenance {
		t.Fatalf("read-only readiness history differs from the released one:\n%s\n%s", mustJSON(t, history), mustJSON(t, releasedHistory))
	}
	if got := ReadinessSaveStarts() - startsBefore; got != 1 {
		t.Fatalf("the released readiness history must still start its save, started %d", got)
	}
	waitForReadinessSave(t, db)
	released, err := db.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, briefing) != mustJSON(t, released) {
		t.Fatalf("read-only briefing differs from the released one:\n%s\n%s", mustJSON(t, briefing), mustJSON(t, released))
	}
	var receipts int
	if err := db.pool.QueryRow(t.Context(), `SELECT count(*) FROM hdbt_decision_inputs`).Scan(&receipts); err != nil || receipts == 0 {
		t.Fatalf("the released briefing must still journal its decisions: %d receipts, %v", receipts, err)
	}
}

// P6: the Today insight read on a fallback revision queues no receipt; the
// released read keeps queuing it (that receipt starts generation) and returns
// the same view.
func TestReadOnlyTodayInsightQueuesNoReceipt(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	today := seedTodayBriefing(t, db)
	now := time.Now()
	morning := MorningClock{Cap: now.Add(-time.Hour)}

	before, startsBefore := schemaFingerprint(t, db), ReadinessSaveStarts()
	snapshot, briefing, err := db.BuildTodayInsightReadOnly(t.Context(), "en", now)
	if err != nil || snapshot == nil || briefing == nil || snapshot.Date != today {
		t.Fatalf("read-only today insight: %+v, %v", snapshot, err)
	}
	view, rev, err := db.InsightDayViewReadOnly(t.Context(), briefing, "en", now, morning)
	if err != nil || view == nil || rev == nil || rev.Source != insight.SourceFallback {
		t.Fatalf("expected a fallback revision, got %+v, %v", rev, err)
	}
	if err := db.ReadOnlyView().EnsureInsightReceipt(t.Context(), briefing); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if ReadinessSaveStarts() != startsBefore {
		t.Fatal("the read-only today insight started a background readiness save")
	}
	if changed := changedTables(before, schemaFingerprint(t, db)); len(changed) != 0 {
		t.Fatalf("read-only today insight wrote to %v", changed)
	}

	releasedView, releasedRev, err := db.InsightDayView(t.Context(), briefing, "en", now, morning)
	if err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, view) != mustJSON(t, releasedView) || rev.Source != releasedRev.Source || rev.InputHash != releasedRev.InputHash {
		t.Fatalf("read-only view differs from the released one:\n%s\n%s", mustJSON(t, view), mustJSON(t, releasedView))
	}
	var receipts int
	if err := db.pool.QueryRow(t.Context(), `SELECT count(*) FROM hdbt_decision_inputs WHERE metric='insight_day'`).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("the released read must queue the insight_day receipt: %d, %v", receipts, err)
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

	before := schemaFingerprint(t, db)
	resp := held()
	got, err := db.ResolvePublishedEnergyReadOnly(ctx, resp, "en")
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
	if changed := changedTables(before, schemaFingerprint(t, db)); len(changed) != 0 {
		t.Fatalf("the resolver wrote to %v", changed)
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
	own, err := db.ResolvePublishedEnergyReadOnly(ctx, plain, "en")
	if err != nil || own == nil || own.Held || own.ValueDate != "2026-12-07" || own.Value != 47 || own.Capacity != 60 || own.DrainSoFar != 13 {
		t.Fatalf("not held: %+v, %v", own, err)
	}
	if none, err := db.ResolvePublishedEnergyReadOnly(ctx, &health.BriefingResponse{Date: "2026-12-07"}, "en"); err != nil || none != nil {
		t.Fatalf("no bank resolves to nothing: %+v, %v", none, err)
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

	// Calendar mode: days=14 is one row; the NULL stays missing, the zero stays 0.
	from, to := db.EnergyHistoryWindowFor(ctx, 14)
	if from != day(13) || to != day(0) {
		t.Fatalf("window %s..%s", from, to)
	}
	window, err := db.EnergyHistoryCalendar(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	wantWindow := fmt.Sprintf(`[{"date":%q,"capacity":80,"current_eod":null,"drain":20,"verdict":"rest"},`+
		`{"date":%q,"capacity":80,"current_eod":0,"drain":20,"verdict":"rest"},`+
		`{"date":%q,"capacity":80,"current_eod":45,"drain":20,"verdict":"active_recovery"}]`, day(3), day(2), day(1))
	if mustJSON(t, window) != wantWindow {
		t.Fatalf("calendar mode:\n%s\n%s", mustJSON(t, window), wantWindow)
	}
	// Two rows 20 days apart with days=14: row mode returns both, calendar one.
	if _, err := db.pool.Exec(ctx, `DELETE FROM daily_scores WHERE date IN ($1,$2)`, day(3), day(2)); err != nil {
		t.Fatal(err)
	}
	before = schemaFingerprint(t, db)
	pair, err := db.GetEnergyHistory(14)
	if err != nil || len(pair) != 2 || pair[0].Date != day(21) || pair[1].Date != day(1) {
		t.Fatalf("row mode must return both rows: %+v, %v", pair, err)
	}
	one, err := db.EnergyHistoryCalendar(ctx, from, to)
	if err != nil || len(one) != 1 || one[0].Date != day(1) {
		t.Fatalf("calendar mode must return the one row of the window: %+v, %v", one, err)
	}
	if changed := changedTables(before, schemaFingerprint(t, db)); len(changed) != 0 {
		t.Fatalf("energy history reads wrote to %v", changed)
	}
}
