package storage

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"health-receiver/internal/health"
)

// countingPool counts statements and records how often the hourly stress
// series SQL (one execution per recomputed load) ran.
// The illness load dates are read concurrently on a pool, so the counters are
// guarded.
type countingPool struct {
	storagePool
	mu      sync.Mutex
	queries int
	series  int
}

func (c *countingPool) note(sql string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries++
	if sql == hourlyStressSeriesSQL {
		c.series++
	}
}
func (c *countingPool) Exec(ctx context.Context, sql string, a ...any) (pgconn.CommandTag, error) {
	c.note(sql)
	return c.storagePool.Exec(ctx, sql, a...)
}
func (c *countingPool) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	c.note(sql)
	return c.storagePool.Query(ctx, sql, a...)
}
func (c *countingPool) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	c.note(sql)
	return c.storagePool.QueryRow(ctx, sql, a...)
}

// Item 2: a stored illness_signature must not outlive its baselines.
func TestStoredIllnessSignatureRequiresFreshChannelBaselines(t *testing.T) {
	for _, stale := range []bool{false, true} {
		stale := stale
		name := "fresh"
		if stale {
			name = "stale"
		}
		t.Run(name, func(t *testing.T) {
			db, cleanup := testDB(t)
			t.Cleanup(cleanup)
			const date = "2026-03-20"
			seedSignatureChannels(t, db, date, stale)
			ctx := context.Background()
			// Today's shift: HRV down, wrist temperature and respiration up.
			if _, err := db.pool.Exec(ctx, `UPDATE metric_points SET qty = CASE metric_name
			WHEN 'wrist_temperature' THEN 36 ELSE 16 END
			WHERE date LIKE $1 AND metric_name IN ('wrist_temperature','respiratory_rate')`, date+"%"); err != nil {
				t.Fatal(err)
			}
			setNight(t, db, date, 52, 30) // HRV down against the constant 40 ms baseline
			ensureDailyRow(t, db, date)
			res, err := db.UpsertSustainedHRLoadForDate(date, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			written := false
			for _, f := range res.Flags {
				written = written || f == "illness_signature"
			}
			if !written {
				t.Fatalf("stale=%v: writer did not produce the stored flag: %v", stale, res.Flags)
			}
			in, err := db.BuildIllnessEvidenceInput(date, nil)
			if err != nil {
				t.Fatal(err)
			}
			has := false
			for _, f := range in.StressFlags {
				has = has || f == "illness_signature"
			}
			got, err := db.classifyIllness(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if stale && (has || got.Confidence == health.IllnessConfidenceHigh || got.Confidence == health.IllnessConfidenceModerate) {
				t.Fatalf("stale baselines: flag=%v confidence=%s", has, got.Confidence)
			}
			if !stale && (!has || got.Confidence == health.IllnessConfidenceNone) {
				t.Fatalf("fresh control: flag=%v confidence=%s", has, got.Confidence)
			}
		})
	}
}

// Item 3: the age bound applies to short baselines too.
func TestIllnessLoadShortStaleBaselineIsNotOK(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedAwakeHRForLoad(t, db, daysRange("2026-01-18", 4), []string{loadDay}, 69, 8) // ages 18..15 days
	bl, ok := db.PersonalBaseline(loadDay, ChannelHRAwake, 30, time.UTC)
	if !ok || bl.State != CalibrationWarmup || bl.SampleCount < 3 || bl.SampleCount >= 7 || bl.NewestAge <= baselineStaleAge {
		t.Fatalf("fixture must be a short stale warmup baseline: ok=%v %+v", ok, bl)
	}
	seedLoadRow(t, db, loadDay)
	if got := db.sustainedHRLoadEvidence(loadDay); got.Status != "stale" {
		t.Fatalf("status = %s, want stale", got.Status)
	}
	if got := channelEvidenceFromBaseline(PersonalBaselineResult{Median: 60, MADSD: 3, SampleCount: 4, NewestAge: 15 * 24 * time.Hour, State: CalibrationWarmup}, 70, "m", "u"); got.Status != "stale" {
		t.Fatalf("channel status = %s, want stale", got.Status)
	}
}

// Item 4: every covered hour has a single sample, so the coverage gate passes
// but no hour is usable. Unmeasured, not 0.
func TestUnusableHoursAreUnmeasuredNotZero(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), nil, 0, 0)
	var recordID int64
	if err := db.pool.QueryRow(ctx, `SELECT min(id) FROM health_records`).Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,date,source,qty,quality)
		SELECT $1,'heart_rate',$2||' '||lpad(h::text,2,'0')||':00:00 +0000','A',69,'ok' FROM generate_series(8,15) h`, recordID, loadDay); err != nil {
		t.Fatal(err)
	}
	in, err := db.stressLoadInputsContext(ctx, loadDay, time.UTC)
	if err != nil || in.gated != "" {
		t.Fatalf("fixture must pass the coverage gate: gated=%q err=%v", in.gated, err)
	}
	ensureDailyRow(t, db, loadDay)
	res, err := db.UpsertSustainedHRLoadForDate(loadDay, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var stored *float64
	if err := db.pool.QueryRow(ctx, `SELECT sustained_hr_load FROM daily_scores WHERE date=$1`, loadDay).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	flagged := false
	for _, f := range res.Flags {
		flagged = flagged || f == "stale_stress"
	}
	if stored != nil || !flagged || !res.Gated {
		t.Fatalf("stored=%v flags=%v gated=%v, want NULL + stale_stress", stored, res.Flags, res.Gated)
	}
	// Reader: even a legacy row with a non-NULL load and no flag is not ok.
	seedLoadRow(t, db, loadDay)
	if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET stress_flags='{}' WHERE date=$1`, loadDay); err != nil {
		t.Fatal(err)
	}
	if got := db.sustainedHRLoadEvidence(loadDay); got.Status != "stale" {
		t.Fatalf("evidence status = %s, want stale", got.Status)
	}
}

// Item 1: a v1 receipt for the same date and inputs must not suppress the v2
// receipt (the journal keeps the first receipt per version and inputs).
func TestStressReceiptV2NotSuppressedByV1(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const day = "2026-02-06" // gated: no data
	ensureDailyRow(t, db, day)
	if _, err := db.UpsertSustainedHRLoadForDate(day, time.UTC); err != nil {
		t.Fatal(err)
	}
	// Rewrite the captured receipt as the legacy v1 receipt (load 0).
	if _, err := db.pool.Exec(ctx, `UPDATE hdbt_decision_inputs SET formula_version=1,
		input_hash=encode(sha256(convert_to(jsonb_build_array(1,inputs)::text,'UTF8')),'hex'),
		result=jsonb_set(result,'{load}','0') WHERE metric='stress_signals' AND decision_key=$1`, day); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertSustainedHRLoadForDate(day, time.UTC); err != nil {
		t.Fatal(err)
	}
	var v1, v2 int
	var v2Load *float64
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE formula_version=1), count(*) FILTER (WHERE formula_version=4),
		max((result->>'load')::float8) FILTER (WHERE formula_version=4)
		FROM hdbt_decision_inputs WHERE metric='stress_signals' AND decision_key=$1`, day).Scan(&v1, &v2, &v2Load); err != nil {
		t.Fatal(err)
	}
	if v1 != 1 || v2 != 1 || v2Load != nil {
		t.Fatalf("v1=%d v2=%d v2 load=%v, want 1/1/NULL", v1, v2, v2Load)
	}
}

// Item 5: the capture carries the REAL-rounded stored load; the v2 replay
// expression reproduces it exactly from the captured series.
func TestStressReceiptFractionalLoadReplaysAtRealPrecision(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), []string{loadDay}, 68.9, 8)
	ensureDailyRow(t, db, loadDay)
	setZThreshold(t, db, "0.5")
	if _, err := db.UpsertSustainedHRLoadForDate(loadDay, time.UTC); err != nil {
		t.Fatal(err)
	}
	var captured, replayRaw, replayV2 float64
	err := db.pool.QueryRow(ctx, `WITH j AS (SELECT inputs,result FROM hdbt_decision_inputs
		WHERE metric='stress_signals' AND decision_key=$1 AND formula_version=4),
	i AS (SELECT array(SELECT z::float8 FROM j, jsonb_array_elements_text(j.inputs->'hour_z') WITH ORDINALITY h(z,n) ORDER BY n) AS hour_z,
	        (j.inputs->>'z_threshold')::float8 AS threshold FROM j)
	-- Stress formula 4: the sum over the scored (finite) hours times 15 / their number.
	SELECT (j.result->>'load')::float8,
	       (SELECT sum(z-i.threshold) FROM unnest(i.hour_z) z WHERE z>i.threshold AND z<'Infinity'::float8)
	         * (15.0::float8 / (SELECT count(*) FROM unnest(i.hour_z) z WHERE z>'-Infinity'::float8 AND z<'Infinity'::float8)),
	       ((SELECT sum(z-i.threshold) FROM unnest(i.hour_z) z WHERE z>i.threshold AND z<'Infinity'::float8)
	         * (15.0::float8 / (SELECT count(*) FROM unnest(i.hour_z) z WHERE z>'-Infinity'::float8 AND z<'Infinity'::float8)))::real::text::float8
	FROM j, i`, loadDay).Scan(&captured, &replayRaw, &replayV2)
	if err != nil {
		t.Fatal(err)
	}
	if captured == replayRaw || math.Abs(captured-replayRaw) > 1e-5 {
		t.Fatalf("fixture must be a fractional load that REAL rounds: captured=%v raw=%v", captured, replayRaw)
	}
	if captured != replayV2 {
		t.Fatalf("v2 replay %v != capture %v", replayV2, captured)
	}
}

// Item 7: batched wake windows equal the per-date resolver, in three statements.
func TestWakeTimesBatchEqualsPerDate(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	var recordID int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (payload) VALUES ('{}') RETURNING id`).Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	// Nights on most days, a gap (imputed) on every 5th.
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,units,metric_name,date,source,qty,quality)
		SELECT $1::bigint, 'hr', m.metric, ($2::date + n)::text || m.clock || ' +0000', 'W', m.qty, 'ok'
		FROM generate_series(0,34) n
		CROSS JOIN (VALUES ('sleep_core',' 23:30:00',3.0),('sleep_deep',' 02:30:00',1.5),('sleep_rem',' 04:00:00',2.0)) m(metric,clock,qty)
		WHERE n % 7 NOT IN (3,4)
		UNION ALL -- a late night, 03:15 to 09:45, on one of the empty days
		SELECT $1::bigint, 'hr', 'sleep_core', ($2::date + n)::text || ' 03:15:00 +0000', 'W', 6.5, 'ok'
		FROM generate_series(0,34) n WHERE n % 7 = 4`, recordID, "2026-01-01"); err != nil {
		t.Fatal(err)
	}
	if err := db.refreshDeviceNights(ctx, "2026-01-01", "2026-02-06"); err != nil {
		t.Fatal(err)
	}
	var dates []time.Time
	for i := 0; i < 30; i++ {
		d, _ := time.ParseInLocation(isoDate, "2026-01-04", time.UTC)
		dates = append(dates, d.AddDate(0, 0, i))
	}
	cp := &countingPool{storagePool: db.pool}
	orig := db.pool
	db.pool = cp
	batch, err := db.WakeTimesForDatesContext(ctx, dates, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	db.pool = orig
	if cp.queries > 4 {
		t.Fatalf("batched resolver used %d statements, want <= 4", cp.queries)
	}
	imputed, late := 0, 0
	for i, d := range dates {
		w, o, imp, _, err := db.WakeTimeForDateContext(ctx, d.Format(isoDate), time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		if batch[i].WakeHour != w || batch[i].OnsetHour != o || batch[i].Imputed != imp {
			t.Fatalf("%s: batch %+v != single (%v,%v,%v)", d.Format(isoDate), batch[i], w, o, imp)
		}
		if imp {
			imputed++
		}
		if !imp && w == 9.75 {
			late++
		}
	}
	if late == 0 {
		t.Fatal("no day woke up from the late night")
	}
	if imputed == 0 || imputed == len(dates) {
		t.Fatalf("fixture must mix real and imputed days, imputed=%d", imputed)
	}
}

// Item 7: one evidence build recomputes each measured date once (4, not 5),
// and the caller's context cancels the work.
func TestIllnessEvidenceReusesLoadsAndHonoursContext(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	days := daysRange("2026-02-02", 4)
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), days, 69, 8)
	for _, d := range daysRange("2026-01-01", 36) {
		if _, err := db.pool.Exec(context.Background(), `INSERT INTO daily_scores (date, steps, calories, sustained_hr_load)
			VALUES ($1, 4000, 2100, 1.0) ON CONFLICT (date) DO UPDATE SET steps=4000, calories=2100, sustained_hr_load=1.0`, d); err != nil {
			t.Fatal(err)
		}
	}
	cp := &countingPool{storagePool: db.pool}
	orig := db.pool
	db.pool = cp
	defer func() { db.pool = orig }()
	counted := db
	in, err := counted.BuildIllnessEvidenceInputContext(context.Background(), "2026-02-05", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cp.series != 4 {
		t.Fatalf("hourly series recomputed %d times, want 4 (today reused)", cp.series)
	}
	if in.AutonomicPatternDays != 4 || in.SustainedHRLoad.Status != "ok" {
		t.Fatalf("evidence changed: days=%d load=%+v", in.AutonomicPatternDays, in.SustainedHRLoad)
	}
	t.Logf("statements for one evidence build over a 4-day fixture: %d", cp.queries)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	got, err := counted.BuildIllnessEvidenceInputContext(ctx, "2026-02-05", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled build error = %v, want context.Canceled", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("cancelled context did not stop the load recomputation promptly")
	}
	if (got.SustainedHRLoad != nil && got.SustainedHRLoad.Status == "ok") || got.AutonomicPatternDays != 0 {
		t.Fatalf("cancelled build produced load evidence: %+v days=%d", got.SustainedHRLoad, got.AutonomicPatternDays)
	}
	if _, err := counted.classifyIllness(context.Background(), got); err != nil { // a partial build must still classify
		t.Fatal(err)
	}
	if _, err := counted.stressLoadInputsContext(ctx, "2026-02-05", time.UTC); !errors.Is(err, context.Canceled) {
		t.Fatalf("stressLoadInputsContext err = %v, want context.Canceled", err)
	}
}

// Round 3: a caller's context must bound the whole evidence build, including
// the timezone, channel, activity and history reads. A second connection holds
// ACCESS EXCLUSIVE locks on the tables the build reads, so every query blocks
// until the caller's context ends.
func TestIllnessEvidenceBuildCancelsWhileBlockedOnLock(t *testing.T) {
	db, cleanup := testDB(t)
	t.Cleanup(cleanup)
	ctx := context.Background()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `LOCK TABLE settings, daily_scores, metric_points, health_records IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	callerCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		db.BuildIllnessEvidenceInputContext(callerCtx, "2026-02-05", nil)
	}()
	select {
	case <-done:
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("build returned after %v, want prompt return once ctx expired", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("evidence build still blocked on a lock 5s after its context expired")
	}

	// Already-cancelled context: no step may wait on the lock at all.
	dead, kill := context.WithCancel(ctx)
	kill()
	start = time.Now()
	db.BuildIllnessEvidenceInputContext(dead, "2026-02-05", nil)
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("cancelled build took %v", d)
	}
}

// lockAfterSettingsPool takes an ACCESS EXCLUSIVE lock on settings once the
// first stored-load row has been scanned, i.e. when the build is on a measured
// day and about to recompute its reference load.
type lockAfterSettingsPool struct {
	storagePool
	t      *testing.T
	mu     sync.Mutex // the load dates are read concurrently on a pool
	tx     pgx.Tx
	locked bool
	// onLocked runs once the lock is held; the test starts its cancellation
	// clock there so slow runners cannot shorten the blocked window.
	onLocked func()
}

type lockAfterRow struct {
	pgx.Row
	p *lockAfterSettingsPool
}

func (r lockAfterRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	// Claim under the mutex, but take the lock outside it: concurrent load
	// reads must be able to finish their own statements meanwhile.
	r.p.mu.Lock()
	claimed := !r.p.locked
	r.p.locked = true
	r.p.mu.Unlock()
	if claimed {
		tx, berr := r.p.storagePool.Begin(context.Background())
		if berr != nil {
			r.p.t.Error(berr)
			return err
		}
		r.p.mu.Lock()
		r.p.tx = tx
		r.p.mu.Unlock()
		if _, lerr := tx.Exec(context.Background(), `LOCK TABLE settings IN ACCESS EXCLUSIVE MODE`); lerr != nil {
			r.p.t.Error(lerr)
		}
		if r.p.onLocked != nil {
			r.p.onLocked()
		}
	}
	return err
}

func (p *lockAfterSettingsPool) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	row := p.storagePool.QueryRow(ctx, sql, a...)
	p.mu.Lock()
	locked := p.locked
	p.mu.Unlock()
	if !locked && strings.Contains(sql, "COALESCE(stress_flags") {
		return lockAfterRow{Row: row, p: p}
	}
	return row
}

// Round 4: the measured-load path must reuse the already resolved location
// instead of re-reading settings under its own detached timeout.
func TestIllnessEvidenceBuildDoesNotRereadSettingsOnLoadPath(t *testing.T) {
	db, cleanup := testDB(t)
	t.Cleanup(cleanup)
	days := daysRange("2026-02-02", 4)
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), days, 69, 8)
	for _, d := range daysRange("2026-01-01", 36) {
		if _, err := db.pool.Exec(context.Background(), `INSERT INTO daily_scores (date, steps, calories, sustained_hr_load)
			VALUES ($1, 4000, 2100, 1.0) ON CONFLICT (date) DO UPDATE SET steps=4000, calories=2100, sustained_hr_load=1.0`, d); err != nil {
			t.Fatal(err)
		}
	}
	orig := db.pool
	hp := &lockAfterSettingsPool{storagePool: orig, t: t}
	db.pool = hp
	t.Cleanup(func() {
		db.pool = orig
		if hp.tx != nil {
			_ = hp.tx.Rollback(context.Background())
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lockedAt := make(chan time.Time, 1)
	hp.onLocked = func() {
		lockedAt <- time.Now()
		time.AfterFunc(300*time.Millisecond, cancel)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		db.BuildIllnessEvidenceInputContext(ctx, "2026-02-05", nil)
	}()
	var start time.Time
	select {
	case start = <-lockedAt:
	case <-time.After(30 * time.Second):
		t.Fatal("build never reached the measured-load row")
	}
	select {
	case <-done:
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Fatalf("build returned %v after the lock was taken (cancel at 300ms)", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("build still blocked on the settings lock after its context expired")
	}
	if !hp.locked || hp.tx == nil {
		t.Fatal("settings lock was never taken; test did not exercise the load path")
	}
}
