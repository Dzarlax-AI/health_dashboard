package storage

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const baselineFixtureLayout = "2006-01-02 15:04:05 -0700"

// seedBaselineParityFixture writes a deterministic multi-source fixture for the
// overnight baseline: daily_scores rows (a few days have none), staged sleep from
// two sources (midnight-crossing nights, midnight summary rows that the resolver
// ignores, nights without any sleep so the 03:00-06:00 fallback applies, short
// competing RingConn nights), and heart_rate samples with quality flags, two
// sources on some days, sparse days with one or two samples in the window, days
// with no samples, and samples that sit exactly on window bounds. Local times are
// rendered with the offset in force at that instant, so DST days are real.
func seedBaselineParityFixture(t *testing.T, db *DB, loc *time.Location, from, to string, nightStepMin, dayStepMin int) {
	t.Helper()
	ctx := context.Background()
	fromT, err := time.ParseInLocation(isoDate, from, loc)
	if err != nil {
		t.Fatal(err)
	}
	toT, err := time.ParseInLocation(isoDate, to, loc)
	if err != nil {
		t.Fatal(err)
	}
	receipt := insertTestRawRecord(t, db, "baseline-range-fixture")

	var names, dates, sources, qualities, units []string
	var qtys []float64
	var scoreDates []string
	flush := func() {
		if len(names) == 0 {
			return
		}
		if _, err := db.pool.Exec(ctx, `
			INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
			SELECT $1, u.n, u.un, u.d, u.q, u.s, u.ql
			  FROM unnest($2::text[], $3::text[], $4::text[], $5::float8[], $6::text[], $7::text[]) AS u(n, un, d, q, s, ql)
			ON CONFLICT DO NOTHING`, receipt, names, units, dates, qtys, sources, qualities); err != nil {
			t.Fatalf("seed points: %v", err)
		}
		names, dates, sources, qualities, units, qtys = nil, nil, nil, nil, nil, nil
	}
	add := func(metric, unit string, at time.Time, qty float64, source, quality string) {
		names, units = append(names, metric), append(units, unit)
		dates, qtys = append(dates, at.In(loc).Format(baselineFixtureLayout)), append(qtys, qty)
		sources, qualities = append(sources, source), append(qualities, quality)
		if len(names) >= 100000 {
			flush()
		}
	}
	stages := []string{"sleep_core", "sleep_deep", "sleep_rem", "sleep_core"}
	night := func(source string, start, end time.Time) {
		k := 0
		for s := start; s.Before(end); s = s.Add(90 * time.Minute) {
			e := s.Add(90 * time.Minute)
			if e.After(end) {
				e = end
			}
			add(stages[k%len(stages)], "hr", s, e.Sub(s).Hours(), source, "ok")
			k++
		}
	}

	i := 0
	for d := fromT; !d.After(toT); d = d.AddDate(0, 0, 1) {
		ds := d.Format(isoDate)
		if i%29 != 3 {
			scoreDates = append(scoreDates, ds)
		}
		// d is local midnight; AddDate keeps wall clock across DST.
		clock := func(day time.Time, h, m int) time.Time {
			return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, loc)
		}

		wake := clock(d, 5, 30).Add(time.Duration(i%6) * 30 * time.Minute)
		onset := clock(d.AddDate(0, 0, -1), 23, 0).Add(time.Duration(i%3) * 30 * time.Minute)
		switch {
		case i%17 == 0:
			// no sleep at all: fallback window
		case i%13 == 0:
			night("RingConn", onset, wake)
		default:
			night("Apple Watch", onset, wake)
		}
		if i%5 == 0 {
			night("RingConn", onset.Add(20*time.Minute), wake.Add(15*time.Minute))
		}
		if i%19 == 0 {
			night("Apple Watch", clock(d, 1, 0), clock(d, 1, 30)) // sub-hour wisp
		}
		if i%11 == 0 {
			add("sleep_core", "hr", clock(d, 0, 0), 7.5, "Apple Watch", "ok") // midnight summary
		}
		if i%23 == 11 {
			add("sleep_core", "hr", clock(d, 22, 0), 0.4, "Apple Watch", "suspect")
		}

		if i%23 != 5 {
			end := clock(d, 24, 0)
			stepFor := func(at time.Time) time.Duration {
				if i%31 == 7 {
					return 90 * time.Minute // sparse day: 1-2 samples in the window
				}
				if at.Before(clock(d, 10, 0)) {
					return time.Duration(nightStepMin) * time.Minute
				}
				return time.Duration(dayStepMin) * time.Minute
			}
			k := 0
			for at := clock(d, 0, 0); at.Before(end); at = at.Add(stepFor(at)) {
				v := 48 + float64((i*7+k*13)%400)/13.7
				q := "ok"
				switch {
				case i%7 == 0 && k%9 == 0:
					q = "suspect"
				case i%7 == 1 && k%41 == 0:
					q = "impossible"
				}
				add("heart_rate", "bpm", at, v, "Apple Watch", q)
				if i%9 == 0 && k%4 == 0 {
					add("heart_rate", "bpm", at, v+0.37, "RingConn", "ok")
				}
				k++
			}
			// samples on the exact wake bound and 3h before it
			add("heart_rate", "bpm", wake, 44.123, "Phone", "ok")
			add("heart_rate", "bpm", wake.Add(-3*time.Hour), 45.456, "Phone", "ok")
		}
		i++
	}
	flush()
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date) SELECT unnest($1::text[]) ON CONFLICT DO NOTHING`, scoreDates); err != nil {
		t.Fatalf("seed daily_scores: %v", err)
	}
	// The awake windows of the writers come from the stored nights.
	if err := db.refreshDeviceNights(ctx, from, addDaysText(to, 1)); err != nil {
		t.Fatalf("build nights: %v", err)
	}
}

func baselineSnapshot(t testing.TB, db *DB) []string {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `SELECT d::text FROM daily_scores d ORDER BY date`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// resetBaselineColumn gives two thirds of the rows a sentinel and leaves the rest
// NULL, so "never overwrite with NULL" and "leave untouched" are both observable.
func resetBaselineColumn(t testing.TB, db *DB) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `
		UPDATE daily_scores SET baseline_hr_overnight =
		  CASE WHEN extract(day from date::date)::int % 3 <> 0 THEN 99.5 END`); err != nil {
		t.Fatal(err)
	}
}

func compareBaselineSnapshots(t *testing.T, label string, want, got []string) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("%s: %d rows, want %d", label, len(got), len(want))
	}
	for i := range want {
		if want[i] != got[i] {
			t.Fatalf("%s: row %d differs\n got: %s\nwant: %s", label, i, got[i], want[i])
		}
	}
}

func perDateBaselineRange(t testing.TB, ctx context.Context, db *DB, from, to string, loc *time.Location) {
	t.Helper()
	for d := from; d <= to; {
		if err := db.upsertBaselineHROvernightForDateContext(ctx, d, loc); err != nil {
			t.Fatalf("per-date %s: %v", d, err)
		}
		next, err := addDay(d)
		if err != nil {
			t.Fatal(err)
		}
		d = next
	}
}

func TestBaselineRangeWriterMatchesPerDate(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	// 2024 contains both Belgrade DST changes (03-31 spring, 10-27 autumn).
	const from, to = "2024-01-01", "2024-12-31"
	seedBaselineParityFixture(t, db, loc, from, to, 3, 30)
	padFrom, padTo := "2023-12-20", "2025-01-10" // spans both fixture edges

	for _, preferred := range []string{"", "RingConn"} {
		t.Run("preferred="+preferred, func(t *testing.T) {
			if _, err := db.pool.Exec(ctx, `DELETE FROM settings WHERE key=$1`, PreferredSleepSourceSetting); err != nil {
				t.Fatal(err)
			}
			if preferred != "" {
				if _, err := db.pool.Exec(ctx, `INSERT INTO settings(key,value,updated_at) VALUES($1,$2,NOW()::text)`, PreferredSleepSourceSetting, preferred); err != nil {
					t.Fatal(err)
				}
			}
			resetBaselineColumn(t, db)
			perDateBaselineRange(t, ctx, db, padFrom, padTo, loc)
			want := baselineSnapshot(t, db)

			untouched, changed := 0, 0
			resetBaselineColumn(t, db)
			initial := baselineSnapshot(t, db)
			for i := range want {
				if want[i] == initial[i] {
					untouched++
				} else {
					changed++
				}
			}
			if changed < 150 || untouched < 5 {
				t.Fatalf("fixture too weak: %d rows changed, %d untouched", changed, untouched)
			}

			run := func(label string, chunk int, body func()) {
				t.Helper()
				old := baselineRangeChunkDates
				baselineRangeChunkDates = chunk
				defer func() { baselineRangeChunkDates = old }()
				before := baselineRangeFallbacks.Load()
				resetBaselineColumn(t, db)
				body()
				if n := baselineRangeFallbacks.Load() - before; n != 0 {
					t.Fatalf("%s: %d chunks fell back to the per-date path", label, n)
				}
				compareBaselineSnapshots(t, label, want, baselineSnapshot(t, db))
			}
			run("full range, one chunk", 1024, func() {
				if err := db.upsertBaselineHROvernightRangeContext(ctx, padFrom, padTo, loc); err != nil {
					t.Fatal(err)
				}
			})
			run("chunks of 7", 7, func() {
				if err := db.upsertBaselineHROvernightRangeContext(ctx, padFrom, padTo, loc); err != nil {
					t.Fatal(err)
				}
			})
			run("two ranges across DST", 1024, func() {
				for _, r := range [][2]string{{padFrom, "2024-03-30"}, {"2024-03-31", "2024-10-27"}, {"2024-10-28", padTo}} {
					if err := db.upsertBaselineHROvernightRangeContext(ctx, r[0], r[1], loc); err != nil {
						t.Fatal(err)
					}
				}
			})
			run("inside a caller transaction (savepoint)", 50, func() {
				if err := db.runCacheTransaction(ctx, func(unit *DB) error {
					return unit.upsertBaselineHROvernightRangeContext(ctx, padFrom, padTo, loc)
				}); err != nil {
					t.Fatal(err)
				}
			})
			run("single date range", 1024, func() {
				for d := padFrom; d <= padTo; {
					if err := db.upsertBaselineHROvernightRangeContext(ctx, d, d, loc); err != nil {
						t.Fatal(err)
					}
					d, _ = addDay(d)
				}
			})
		})
	}
}

// A confirmed chunk rollback replays through the per-date writer. The trigger
// rejects any statement that updates more than one row, which only the batched
// write does.
func TestBaselineRangeWriterFallsBackOnConfirmedRollback(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc, _ := time.LoadLocation("Europe/Belgrade")
	const from, to = "2024-03-01", "2024-04-30"
	seedBaselineParityFixture(t, db, loc, from, to, 3, 60)

	resetBaselineColumn(t, db)
	perDateBaselineRange(t, ctx, db, from, to, loc)
	want := baselineSnapshot(t, db)
	resetBaselineColumn(t, db)

	if _, err := db.pool.Exec(ctx, `
		CREATE FUNCTION reject_batched_baseline() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF (SELECT count(*) FROM nt) > 1 THEN RAISE EXCEPTION 'batched baseline write rejected'; END IF;
		  RETURN NULL;
		END $$;
		CREATE TRIGGER reject_batched_baseline AFTER UPDATE ON daily_scores
		  REFERENCING NEW TABLE AS nt FOR EACH STATEMENT EXECUTE FUNCTION reject_batched_baseline()`); err != nil {
		t.Fatal(err)
	}
	defer db.pool.Exec(context.Background(), `DROP TRIGGER reject_batched_baseline ON daily_scores; DROP FUNCTION reject_batched_baseline()`)

	old := baselineRangeChunkDates
	baselineRangeChunkDates = 20
	defer func() { baselineRangeChunkDates = old }()
	before := baselineRangeFallbacks.Load()
	if err := db.upsertBaselineHROvernightRangeContext(ctx, from, to, loc); err != nil {
		t.Fatal(err)
	}
	if baselineRangeFallbacks.Load() == before {
		t.Fatal("expected the batched chunk to fall back")
	}
	compareBaselineSnapshots(t, "fallback", want, baselineSnapshot(t, db))
}

// The repair loop and the full runner both go through the range writer.
func TestRepairHistoricalDependenciesBaselineUsesRangeWriter(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc := time.UTC
	today := time.Now().UTC().Truncate(24 * time.Hour)
	from := today.AddDate(0, 0, -60).Format(isoDate)
	seedBaselineParityFixture(t, db, loc, from, today.Format(isoDate), 5, 60)
	resetBaselineColumn(t, db)
	perDateBaselineRange(t, ctx, db, from, today.Format(isoDate), loc)
	want := baselineSnapshot(t, db)
	resetBaselineColumn(t, db)

	old := baselineMaintenanceChunkDates
	baselineMaintenanceChunkDates = 9
	defer func() { baselineMaintenanceChunkDates = old }()
	before := baselineRangeFallbacks.Load()
	for date := from; date <= today.Format(isoDate); {
		end, err := baselineChunkEnd(date, today.Format(isoDate))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.runCacheTransaction(ctx, func(unit *DB) error {
			return unit.upsertBaselineHROvernightRangeContext(ctx, date, end, loc)
		}); err != nil {
			t.Fatal(err)
		}
		date, _ = addDay(end)
	}
	if baselineRangeFallbacks.Load() != before {
		t.Fatal("unexpected fallback")
	}
	compareBaselineSnapshots(t, "maintenance chunks", want, baselineSnapshot(t, db))
}

// --- measurement -----------------------------------------------------------

type baselineStmtCounter struct{ n atomic.Int64 }

type baselineCountPool struct {
	storagePool
	c *baselineStmtCounter
}

func (p *baselineCountPool) Exec(ctx context.Context, q string, a ...any) (pgconn.CommandTag, error) {
	p.c.n.Add(1)
	return p.storagePool.Exec(ctx, q, a...)
}
func (p *baselineCountPool) Query(ctx context.Context, q string, a ...any) (pgx.Rows, error) {
	p.c.n.Add(1)
	return p.storagePool.Query(ctx, q, a...)
}
func (p *baselineCountPool) QueryRow(ctx context.Context, q string, a ...any) pgx.Row {
	p.c.n.Add(1)
	return p.storagePool.QueryRow(ctx, q, a...)
}
func (p *baselineCountPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &baselineCountTx{Tx: tx, c: p.c}, nil
}

type baselineCountTx struct {
	pgx.Tx
	c *baselineStmtCounter
}

func (x *baselineCountTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &baselineCountTx{Tx: nested, c: x.c}, nil
}
func (x *baselineCountTx) Exec(ctx context.Context, q string, a ...any) (pgconn.CommandTag, error) {
	x.c.n.Add(1)
	return x.Tx.Exec(ctx, q, a...)
}
func (x *baselineCountTx) Query(ctx context.Context, q string, a ...any) (pgx.Rows, error) {
	x.c.n.Add(1)
	return x.Tx.Query(ctx, q, a...)
}
func (x *baselineCountTx) QueryRow(ctx context.Context, q string, a ...any) pgx.Row {
	x.c.n.Add(1)
	return x.Tx.QueryRow(ctx, q, a...)
}

// TestBaselineRangeWriterMeasure compares statement counts and wall time on a
// ~2.5 year fixture. Opt-in: HEALTH_BENCH_BASELINE=1.
func TestBaselineRangeWriterMeasure(t *testing.T) {
	if os.Getenv("HEALTH_BENCH_BASELINE") != "1" {
		t.Skip("set HEALTH_BENCH_BASELINE=1")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	loc, _ := time.LoadLocation("Europe/Belgrade")
	const from, to = "2024-01-01", "2026-06-30"
	seedBaselineParityFixture(t, db, loc, from, to, 1, 1) // per-minute all day
	var points int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM metric_points`).Scan(&points); err != nil {
		t.Fatal(err)
	}
	analyzeFixtureTables(t, ctx, db)

	// Old path as the runner uses it: one transaction per date.
	oldC := &baselineStmtCounter{}
	oldDB := &DB{pool: &baselineCountPool{storagePool: db.pool, c: oldC}}
	resetBaselineColumn(t, db)
	start := time.Now()
	dates := 0
	for d := from; d <= to; dates++ {
		if err := oldDB.runCacheTransaction(ctx, func(unit *DB) error {
			return unit.upsertBaselineHROvernightForDateContext(ctx, d, loc)
		}); err != nil {
			t.Fatal(err)
		}
		d, _ = addDay(d)
	}
	oldWall := time.Since(start)
	want := baselineSnapshot(t, db)

	// New path as the runner uses it: one unit per baselineMaintenanceChunkDates.
	newC := &baselineStmtCounter{}
	newDB := &DB{pool: &baselineCountPool{storagePool: db.pool, c: newC}}
	resetBaselineColumn(t, db)
	units := 0
	start = time.Now()
	for d := from; d <= to; units++ {
		end, _ := baselineChunkEnd(d, to)
		if err := newDB.runCacheTransaction(ctx, func(unit *DB) error {
			return unit.upsertBaselineHROvernightRangeContext(ctx, d, end, loc)
		}); err != nil {
			t.Fatal(err)
		}
		d, _ = addDay(end)
	}
	newWall := time.Since(start)
	compareBaselineSnapshots(t, "bench parity", want, baselineSnapshot(t, db))

	// Same range in one writer call (chunks of 1024, own transactions).
	oneC := &baselineStmtCounter{}
	oneDB := &DB{pool: &baselineCountPool{storagePool: db.pool, c: oneC}}
	resetBaselineColumn(t, db)
	start = time.Now()
	if err := oneDB.upsertBaselineHROvernightRangeContext(ctx, from, to, loc); err != nil {
		t.Fatal(err)
	}
	oneWall := time.Since(start)
	compareBaselineSnapshots(t, "bench parity (1024 chunks)", want, baselineSnapshot(t, db))

	t.Logf("fixture: %d dates, %d metric_points", dates, points)
	t.Logf("per-date  : %d statements (+%d transactions), %v", oldC.n.Load(), dates, oldWall)
	t.Logf("runner(%d): %d statements (+%d transactions), %v", baselineMaintenanceChunkDates, newC.n.Load(), units, newWall)
	t.Logf("range 1024: %d statements, %v", oneC.n.Load(), oneWall)
	_ = fmt.Sprint
}
