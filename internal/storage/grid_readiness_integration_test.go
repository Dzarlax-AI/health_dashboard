package storage

import (
	"context"
	"encoding/json"
	"health-receiver/internal/health"
	"slices"
	"strings"
	"testing"
)

// The grid pass (rule 4) stores, per date, exactly the morning readiness the
// briefing reader scores for that date, flags only today's row provisional,
// and writes the illness signal of today too.
func TestGridReadinessMatchesMorningReader(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	from := gridDay(today, 3)
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	scored := 0
	for back := 3; back >= 0; back-- {
		d := gridDay(today, back)
		data := db.rawMetricsFromDailyScoresAt(d, true)
		if data == nil {
			t.Fatalf("%s: no morning input", d)
		}
		want, err := db.morningReadinessProjection(ctx, data)
		if err != nil {
			t.Fatal(err)
		}
		var raw, display *int16
		var status, confidence, capReason string
		var components []string
		var provisional bool
		var receipt []byte
		var nightHR *float64
		if err := db.pool.QueryRow(ctx, `select raw_score, display_score, status, confidence, cap_reason, components,
			provisional, receipt, night_hr from grid_daily_readiness where date = $1`, d).Scan(
			&raw, &display, &status, &confidence, &capReason, &components, &provisional, &receipt, &nightHR); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		if want.HasScore() {
			scored++
			if raw == nil || display == nil || int(*raw) != want.RawScore || int(*display) != want.DisplayScore {
				t.Fatalf("%s: stored %v/%v, reader %d/%d", d, raw, display, want.RawScore, want.DisplayScore)
			}
		} else if raw != nil || display != nil {
			t.Fatalf("%s: stored a score the reader does not have", d)
		}
		if status != want.Status || confidence != want.Confidence || capReason != want.CapReason ||
			!slices.Equal(components, append([]string{}, want.ComponentsPresent...)) {
			t.Fatalf("%s: stored %q %q %q %v, reader %+v", d, status, confidence, capReason, components, want)
		}
		if provisional != (back == 0) {
			t.Fatalf("%s: provisional = %v", d, provisional)
		}
		if nightHR == nil {
			t.Fatalf("%s: the night heart rate of the date is missing", d)
		}
		var in struct{ Date string }
		if err := json.Unmarshal(receipt, &in); err != nil || in.Date != d {
			t.Fatalf("%s: receipt date %q, %v", d, in.Date, err)
		}
		if _, ok := illnessRow(t, db, d); !ok {
			t.Fatalf("%s: no illness row", d)
		}
	}
	if scored == 0 {
		t.Fatal("no date scored: the comparison is vacuous")
	}
	// Outside the rebuilt range nothing is written.
	var outside int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_daily_readiness where date < $1`, from).Scan(&outside); err != nil || outside != 0 {
		t.Fatalf("rows outside the range = %d, %v", outside, err)
	}
}

// TestGridReadinessBatchMatchesPerDate rebuilds a range long enough for the
// shared night read and load memo, then the same range date by date without
// them, and requires identical readiness and illness rows.
func TestGridReadinessBatchMatchesPerDate(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	from := gridDay(today, 20)
	if daysBetween(from, today) < gridNightBatchMinDays {
		t.Fatal("range too short for the batch path")
	}
	snapshot := func() (string, string) {
		var r, i string
		if err := db.pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws('|', date, raw_score, display_score, status, confidence, cap_reason,
			present_weight, components::text, night_hr, night_hrv, night_hrv_quality, latest_night_hr::text, latest_night_hrv::text,
			receipt::text, provisional), E'\n' order by date), '') from grid_daily_readiness`).Scan(&r); err != nil {
			t.Fatal(err)
		}
		if err := db.pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws('|', date, confidence, pattern, suspicion::text), E'\n' order by date), '')
			from grid_daily_illness`).Scan(&i); err != nil {
			t.Fatal(err)
		}
		return r, i
	}
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	batchR, batchI := snapshot()
	if strings.Count(batchR, "\n") < 20 {
		t.Fatalf("batch pass wrote too few readiness rows:\n%s", batchR)
	}
	gridNightBatchEnabled = false
	defer func() { gridNightBatchEnabled = true }()
	for d := from; d <= today; d = addDaysText(d, 1) {
		if err := db.rebuildGridRange(ctx, d, d); err != nil {
			t.Fatal(err)
		}
	}
	perR, perI := snapshot()
	if batchR != perR {
		t.Fatalf("readiness differs:\nbatch:\n%s\nper date:\n%s", batchR, perR)
	}
	if batchI != perI {
		t.Fatalf("illness differs:\nbatch:\n%s\nper date:\n%s", batchI, perI)
	}
}

// Stage 6a: the briefing takes readiness, its night input and the illness
// signal from the stored rows of its date, equals the computing path on the
// same data, and takes the computing path for a date without a stored row.
func TestBriefingReadsStoredMorning(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	// The briefing frame is the newest hour in hourly_metrics.
	if _, err := db.pool.Exec(ctx, `insert into hourly_metrics(metric_name,hour,source) values('step_count',$1,'fixture')`, today+" 07:00:00"); err != nil {
		t.Fatal(err)
	}
	if err := db.rebuildGridRange(ctx, gridDay(today, 1), today); err != nil {
		t.Fatal(err)
	}
	brief := func(disabled bool) *health.BriefingResponse {
		t.Helper()
		storedMorningReadDisabled = disabled
		defer func() { storedMorningReadDisabled = false }()
		b, err := db.GetHealthBriefing("en")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	computed, stored := brief(true), brief(false)
	if stored.Date != today || stored.ReadinessDisplayScore == 0 {
		t.Fatalf("fixture: date %s score %d", stored.Date, stored.ReadinessDisplayScore)
	}
	if stored.ReadinessRawScore != computed.ReadinessRawScore || stored.ReadinessDisplayScore != computed.ReadinessDisplayScore ||
		stored.ReadinessConfidence != computed.ReadinessConfidence || stored.ReadinessCapReason != computed.ReadinessCapReason {
		t.Fatalf("stored %d/%d %q %q, computed %d/%d %q %q", stored.ReadinessRawScore, stored.ReadinessDisplayScore,
			stored.ReadinessConfidence, stored.ReadinessCapReason, computed.ReadinessRawScore, computed.ReadinessDisplayScore,
			computed.ReadinessConfidence, computed.ReadinessCapReason)
	}
	a, _ := json.Marshal(computed.IllnessSuspicion)
	b, _ := json.Marshal(stored.IllnessSuspicion)
	if string(a) != string(b) {
		t.Fatalf("illness stored %s, computed %s", b, a)
	}
	// The briefing reads the row: a changed stored row shows.
	if _, err := db.pool.Exec(ctx, `update grid_daily_readiness set raw_score = 12, display_score = 12 where date = $1`, today); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `update grid_daily_illness set suspicion = jsonb_set(suspicion, '{signals,0,evidence}', '"stored"') where date = $1`, today); err != nil {
		t.Fatal(err)
	}
	if got := brief(false); got.ReadinessRawScore != 12 || got.IllnessSuspicion == nil || len(got.IllnessSuspicion.Signals) == 0 || got.IllnessSuspicion.Signals[0].Evidence != "stored" {
		t.Fatalf("the briefing did not read the stored rows: %d %+v", got.ReadinessRawScore, got.IllnessSuspicion)
	}
	// Without a stored row the briefing computes.
	if _, err := db.pool.Exec(ctx, `delete from grid_daily_readiness where date = $1`, today); err != nil {
		t.Fatal(err)
	}
	if got := brief(false); got.ReadinessRawScore != computed.ReadinessRawScore {
		t.Fatalf("without a row: %d, computed %d", got.ReadinessRawScore, computed.ReadinessRawScore)
	}
}

// Stage 6в′: the readiness explanation evaluates its 30 history dates from the
// inputs the grid pass stored, equal to the assembly from the source series.
func TestExplanationHistoryFromStoredInputs(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	from, through := gridDay(today, 30), gridDay(today, 1)
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	inputs, ok, err := db.storedReadinessHistoryInputs(ctx, from, through)
	if err != nil || !ok || len(inputs) == 0 {
		t.Fatalf("stored inputs: %d ok=%v err=%v", len(inputs), ok, err)
	}
	stored, err := db.explanationHistory(ctx, from, through, true)
	if err != nil {
		t.Fatal(err)
	}
	computed, err := db.readinessHistoryDecisions(ctx, from, through, true)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(computed)
	b, _ := json.Marshal(stored)
	if len(computed) == 0 || string(a) != string(b) {
		t.Fatalf("history from stored inputs differs:\n computed %s\n stored   %s", a, b)
	}
	// A date without a stored row: the source series answer.
	if _, err := db.pool.Exec(ctx, `delete from grid_daily_readiness where date = $1`, gridDay(today, 5)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.storedReadinessHistoryInputs(ctx, from, through); ok || err != nil {
		t.Fatalf("a missing row must fall back: ok=%v err=%v", ok, err)
	}
	again, err := db.explanationHistory(ctx, from, through, true)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := json.Marshal(again); string(c) != string(a) {
		t.Fatalf("fallback differs")
	}
}

// Stage 6g (grid rule 7): the briefing renders the headline, trends, weekly
// sleep, sleep quality and sections the grid pass stored for its date, equal
// to the computing path; a date without a row, or a past row still marked
// provisional, computes.
func TestBriefingRendersStoredResults(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	if _, err := db.pool.Exec(ctx, `insert into hourly_metrics(metric_name,hour,source) values('step_count',$1,'fixture')`, today+" 07:00:00"); err != nil {
		t.Fatal(err)
	}
	if err := db.rebuildGridRange(ctx, gridDay(today, 1), today); err != nil {
		t.Fatal(err)
	}
	brief := func(disabled bool) *health.BriefingResponse {
		t.Helper()
		storedMorningReadDisabled = disabled
		defer func() { storedMorningReadDisabled = false }()
		b, err := db.GetHealthBriefing("en")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	pick := func(b *health.BriefingResponse) string {
		out, _ := json.Marshal([]any{b.Headline, b.Sections, b.SleepQuality, b.Highlights, b.Overall})
		return string(out)
	}
	computed, stored := brief(true), brief(false)
	if pick(stored) != pick(computed) {
		t.Fatalf("stored results differ:\n computed %s\n stored   %s", pick(computed), pick(stored))
	}
	// The briefing reads the row: a changed stored quality shows.
	if _, err := db.pool.Exec(ctx, `update grid_daily_guidance set sleep_quality = jsonb_set(sleep_quality, '{confidence}', '"stored"') where date = $1`, today); err != nil {
		t.Fatal(err)
	}
	if got := brief(false); got.SleepQuality == nil || got.SleepQuality.Confidence != "stored" {
		t.Fatalf("the briefing did not render the stored row: %+v", got.SleepQuality)
	}
	// A past date's row still marked provisional is not served.
	if b, err := db.readStoredBriefing(ctx, gridDay(today, 1)); err != nil || b == nil {
		t.Fatalf("settled row of yesterday: %v %v", b, err)
	}
	if _, err := db.pool.Exec(ctx, `update grid_daily_guidance set provisional = true where date = $1`, gridDay(today, 1)); err != nil {
		t.Fatal(err)
	}
	if b, err := db.readStoredBriefing(ctx, gridDay(today, 1)); err != nil || b != nil {
		t.Fatalf("a past provisional row was served: %v", err)
	}
	// Without a row the briefing computes.
	if _, err := db.pool.Exec(ctx, `delete from grid_daily_guidance where date = $1`, today); err != nil {
		t.Fatal(err)
	}
	if got := brief(false); pick(got) != pick(computed) {
		t.Fatalf("without a row: %s", pick(got))
	}
}
