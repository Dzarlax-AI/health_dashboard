package storage

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// seedSustainedParityFixture extends the overnight-baseline fixture (heart rate
// from several sources with quality flags, sparse and empty days, staged sleep,
// DST days) with the channels the stress signals read: overnight HRV,
// respiratory rate and wrist temperature (some days short, some suspect) and
// the overnight HR baseline column.
// sustainedFixtureDense adds prod-like overnight HRV (40) and respiratory (90)
// samples per day; only the SQL-size measurement turns it on.
var sustainedFixtureDense bool

func seedSustainedParityFixture(t *testing.T, db *DB, loc *time.Location, from, to string, nightStepMin, dayStepMin int) {
	t.Helper()
	seedBaselineParityFixture(t, db, loc, from, to, nightStepMin, dayStepMin)
	ctx := context.Background()
	fromT, _ := time.ParseInLocation(isoDate, from, loc)
	toT, _ := time.ParseInLocation(isoDate, to, loc)
	receipt := insertTestRawRecord(t, db, "sustained-range-fixture")
	var names, dates, sources, qualities, units []string
	var qtys []float64
	add := func(metric, unit string, at time.Time, qty float64, quality string) {
		names, units = append(names, metric), append(units, unit)
		dates, qtys = append(dates, at.In(loc).Format(baselineFixtureLayout)), append(qtys, qty)
		sources, qualities = append(sources, "Apple Watch"), append(qualities, quality)
	}
	i := 0
	var busyDays, illDays []string
	for d := fromT; !d.After(toT); d = d.AddDate(0, 0, 1) {
		if i%10 == 6 {
			busyDays = append(busyDays, d.Format(isoDate))
		}
		if i%20 == 15 {
			illDays = append(illDays, d.Format(isoDate))
		}
		clock := func(h, m int) time.Time { return time.Date(d.Year(), d.Month(), d.Day(), h, m, 0, 0, loc) }
		if i%9 != 4 {
			for k, h := range []int{2, 4, 6} {
				q := "ok"
				if i%13 == 5 && k == 1 {
					q = "suspect"
				}
				v := 30 + float64((i*5+k*11)%40) + 0.3
				switch {
				case i%20 == 15:
					v = 12.5 + float64(k) // illness-like drop
				case i%10 == 6:
					v = 95 + float64(k) // rebound-like surge
				}
				add("heart_rate_variability", "ms", clock(h, 7*k), v, q)
			}
			add("heart_rate_variability", "ms", clock(12, 0), 90, "ok") // outside the overnight hours
			add("heart_rate_variability", "ms", clock(23, 30), 41.7, "ok")
		}
		if sustainedFixtureDense {
			for e := 0; e < 40; e++ {
				add("heart_rate_variability", "ms", clock(0, 0).Add(time.Duration(e)*11*time.Minute+30*time.Second), 28+float64((i+e*7)%35)+0.1, "ok")
			}
			for e := 0; e < 90; e++ {
				add("respiratory_rate", "br", clock(0, 10).Add(time.Duration(e)*5*time.Minute+30*time.Second), 12+float64((i+e*3)%12)/3, "ok")
			}
		}
		if i%7 != 3 {
			resp := 13 + float64((i*3)%9)/4
			if i%20 == 15 {
				resp += 6
			}
			add("respiratory_rate", "br", clock(3, 0), resp, "ok")
			add("respiratory_rate", "br", clock(5, 0), 13.5+float64((i*7)%9)/5, "ok")
		}
		if i%3 != 0 {
			temp := 35.2 + float64((i*13)%17)/20
			if i%20 == 15 {
				temp += 2
			}
			add("wrist_temperature", "degC", clock(4, 0), temp, "ok")
		}
		i++
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		SELECT $1, u.n, u.un, u.d, u.q, u.s, u.ql
		  FROM unnest($2::text[], $3::text[], $4::text[], $5::float8[], $6::text[], $7::text[]) AS u(n, un, d, q, s, ql)
		ON CONFLICT DO NOTHING`, receipt, names, units, dates, qtys, sources, qualities); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		UPDATE daily_scores SET baseline_hr_overnight = 50 + (extract(day from date::date)::int % 11) * 0.7
		 WHERE extract(day from date::date)::int % 6 <> 2`); err != nil {
		t.Fatal(err)
	}
	// Busy days run 25 bpm above normal for the whole day; ill days also carry a
	// high overnight heart rate.
	if _, err := db.pool.Exec(ctx, `
		UPDATE metric_points SET qty = qty + 25
		 WHERE metric_name = 'heart_rate' AND source = 'Apple Watch' AND SUBSTRING(date, 1, 10) = ANY($1::text[])`, busyDays); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET baseline_hr_overnight = 75 WHERE date = ANY($1::text[])`, illDays); err != nil {
		t.Fatal(err)
	}
}

// resetSustainedOutputs gives two thirds of the rows a sentinel (so "never
// overwrite with NULL" is observable), clears flags and receipts.
func resetSustainedOutputs(t testing.TB, db *DB) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `
		UPDATE daily_scores SET sustained_hr_load = CASE WHEN extract(day from date::date)::int % 3 <> 0 THEN 7.25 END,
		       stress_flags = CASE WHEN extract(day from date::date)::int % 5 = 0 THEN ARRAY['old_flag'] END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM hdbt_decision_inputs`); err != nil {
		t.Fatal(err)
	}
}

// sustainedReceipts lists every receipt except the wall-clock captured_at.
func sustainedReceipts(t testing.TB, db *DB) []string {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `
		SELECT concat_ws('|',metric,decision_key,input_hash,formula_version,inputs::text,result::text)
		  FROM hdbt_decision_inputs ORDER BY metric,decision_key,input_hash`)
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

func perDateSustainedRange(t testing.TB, ctx context.Context, db *DB, from, to string, loc *time.Location) {
	t.Helper()
	for d := from; d <= to; {
		if _, err := db.upsertSustainedHRLoadForDateContext(ctx, d, loc); err != nil {
			t.Fatalf("per-date %s: %v", d, err)
		}
		next, err := addDay(d)
		if err != nil {
			t.Fatal(err)
		}
		d = next
	}
}

func compareSustained(t *testing.T, label string, wantRows, gotRows, wantReceipts, gotReceipts []string) {
	t.Helper()
	compareBaselineSnapshots(t, label+" daily_scores", wantRows, gotRows)
	compareBaselineSnapshots(t, label+" receipts", wantReceipts, gotReceipts)
}

func TestSustainedRangeWriterMatchesPerDate(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	// 2024 contains both Belgrade DST changes (03-31 spring, 10-27 autumn).
	const from, to = "2024-01-01", "2024-12-31"
	seedSustainedParityFixture(t, db, loc, from, to, 3, 12)
	padFrom, padTo := "2023-12-20", "2025-01-10" // spans both fixture edges

	for _, capture := range []bool{false, true} {
		t.Run(fmt.Sprintf("capture=%v", capture), func(t *testing.T) {
			if _, err := db.pool.Exec(ctx, `DELETE FROM settings WHERE key IN ($1,'energy.z_threshold')`, SettingDecisionCapture); err != nil {
				t.Fatal(err)
			}
			if capture {
				enableCapture(t, db)
				if _, err := db.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES ('energy.z_threshold','0.35')`); err != nil {
					t.Fatal(err)
				}
			}
			resetSustainedOutputs(t, db)
			initial := baselineSnapshot(t, db)
			perDateSustainedRange(t, ctx, db, padFrom, padTo, loc)
			want, wantReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)
			changed := 0
			for i := range want {
				if want[i] != initial[i] {
					changed++
				}
			}
			var gated, loaded, flagged int
			if err := db.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE sustained_hr_load IS NULL),
				count(*) FILTER (WHERE sustained_hr_load IS NOT NULL AND sustained_hr_load <> 7.25),
				count(*) FILTER (WHERE cardinality(stress_flags) > 0) FROM daily_scores`).Scan(&gated, &loaded, &flagged); err != nil {
				t.Fatal(err)
			}
			t.Logf("per-date: %d rows changed, %d NULL loads, %d measured loads, %d flagged, %d receipts", changed, gated, loaded, flagged, len(wantReceipts))
			flagRows, err := db.pool.Query(ctx, `SELECT f, count(*) FROM daily_scores, unnest(stress_flags) f GROUP BY f ORDER BY f`)
			if err != nil {
				t.Fatal(err)
			}
			flagCounts := map[string]int{}
			for flagRows.Next() {
				var f string
				var c int
				if err := flagRows.Scan(&f, &c); err != nil {
					t.Fatal(err)
				}
				flagCounts[f] = c
			}
			flagRows.Close()
			t.Logf("flags: %v", flagCounts)
			if changed < 150 || gated < 10 || loaded < 10 {
				t.Fatalf("fixture too weak: changed=%d null=%d measured=%d", changed, gated, loaded)
			}
			if capture && len(wantReceipts) < 500 {
				t.Fatalf("fixture produced %d receipts", len(wantReceipts))
			}

			run := func(label string, chunk int, rangeFrom, rangeTo string, body func()) {
				t.Helper()
				old := sustainedRangeChunkDates
				sustainedRangeChunkDates = chunk
				defer func() { sustainedRangeChunkDates = old }()
				before := sustainedRangeFallbacks.Load()
				resetSustainedOutputs(t, db)
				body()
				if n := sustainedRangeFallbacks.Load() - before; n != 0 {
					t.Fatalf("%s: %d chunks fell back to the per-date path", label, n)
				}
				compareSustained(t, label, want, baselineSnapshot(t, db), wantReceipts, sustainedReceipts(t, db))
			}
			run("full range, one chunk", 1024, padFrom, padTo, func() {
				if err := db.upsertSustainedHRLoadRangeContext(ctx, padFrom, padTo, loc); err != nil {
					t.Fatal(err)
				}
			})
			run("chunks of 7", 7, padFrom, padTo, func() {
				if err := db.upsertSustainedHRLoadRangeContext(ctx, padFrom, padTo, loc); err != nil {
					t.Fatal(err)
				}
			})
			run("two ranges across DST", 1024, padFrom, padTo, func() {
				for _, r := range [][2]string{{padFrom, "2024-03-30"}, {"2024-03-31", "2024-10-27"}, {"2024-10-28", padTo}} {
					if err := db.upsertSustainedHRLoadRangeContext(ctx, r[0], r[1], loc); err != nil {
						t.Fatal(err)
					}
				}
			})
			run("inside a caller transaction (savepoint)", 50, padFrom, padTo, func() {
				if err := db.runCacheTransaction(ctx, func(unit *DB) error {
					return unit.upsertSustainedHRLoadRangeContext(ctx, padFrom, padTo, loc)
				}); err != nil {
					t.Fatal(err)
				}
			})
			if !testing.Short() {
				run("chunks of 1 around both DST changes", 1, padFrom, padTo, func() {
					for _, r := range [][2]string{{"2024-03-28", "2024-04-02"}, {"2024-10-24", "2024-10-30"}} {
						// Only these dates are rewritten; the rest keep the reset sentinels
						// and must match the per-date result for the same subset below.
						if err := db.upsertSustainedHRLoadRangeContext(ctx, r[0], r[1], loc); err != nil {
							t.Fatal(err)
						}
					}
					// complete the remaining dates in chunks of 1 too
					for _, r := range [][2]string{{padFrom, "2024-03-27"}, {"2024-04-03", "2024-10-23"}, {"2024-10-31", padTo}} {
						if err := db.upsertSustainedHRLoadRangeContext(ctx, r[0], r[1], loc); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
		})
	}
}

// A confirmed chunk rollback replays through the per-date writer. The trigger
// rejects any statement that updates more than one row, which only the batched
// write does.
func TestSustainedRangeWriterFallsBackOnConfirmedRollback(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	loc, _ := time.LoadLocation("Europe/Belgrade")
	const from, to = "2024-03-01", "2024-04-20"
	seedSustainedParityFixture(t, db, loc, from, to, 3, 60)
	enableCapture(t, db)

	resetSustainedOutputs(t, db)
	perDateSustainedRange(t, ctx, db, from, to, loc)
	want, wantReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)
	resetSustainedOutputs(t, db)

	if _, err := db.pool.Exec(ctx, `
		CREATE FUNCTION reject_batched_sustained() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF (SELECT count(*) FROM nt) > 1 THEN RAISE EXCEPTION 'batched sustained write rejected'; END IF;
		  RETURN NULL;
		END $$;
		CREATE TRIGGER reject_batched_sustained AFTER UPDATE ON daily_scores
		  REFERENCING NEW TABLE AS nt FOR EACH STATEMENT EXECUTE FUNCTION reject_batched_sustained()`); err != nil {
		t.Fatal(err)
	}
	defer db.pool.Exec(context.Background(), `DROP TRIGGER reject_batched_sustained ON daily_scores; DROP FUNCTION reject_batched_sustained()`)

	old := sustainedRangeChunkDates
	sustainedRangeChunkDates = 20
	defer func() { sustainedRangeChunkDates = old }()
	before := sustainedRangeFallbacks.Load()
	if err := db.upsertSustainedHRLoadRangeContext(ctx, from, to, loc); err != nil {
		t.Fatal(err)
	}
	if sustainedRangeFallbacks.Load() == before {
		t.Fatal("expected the batched chunk to fall back")
	}
	compareSustained(t, "fallback", want, baselineSnapshot(t, db), wantReceipts, sustainedReceipts(t, db))

	// Same through a caller transaction: the failed chunk's savepoint is rolled
	// back, including the baseline receipts it had already written.
	_, _ = db.pool.Exec(ctx, `ALTER TABLE daily_scores DISABLE TRIGGER reject_batched_sustained`)
	resetSustainedOutputs(t, db)
	_, _ = db.pool.Exec(ctx, `ALTER TABLE daily_scores ENABLE TRIGGER reject_batched_sustained`)
	if err := db.runCacheTransaction(ctx, func(unit *DB) error {
		return unit.upsertSustainedHRLoadRangeContext(ctx, from, to, loc)
	}); err != nil {
		t.Fatal(err)
	}
	compareSustained(t, "fallback in caller transaction", want, baselineSnapshot(t, db), wantReceipts, sustainedReceipts(t, db))
}

// --- measurement -----------------------------------------------------------

// TestSustainedRangeWriterMeasure compares statement counts and wall time on a
// ~2.5 year fixture. Opt-in: HEALTH_BENCH_SUSTAINED=1 (per-date is slow).
func TestSustainedRangeWriterMeasure(t *testing.T) {
	if os.Getenv("HEALTH_BENCH_SUSTAINED") != "1" {
		t.Skip("set HEALTH_BENCH_SUSTAINED=1")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	loc, _ := time.LoadLocation("Europe/Belgrade")
	from, to := "2024-01-01", "2026-06-30"
	seedSustainedParityFixture(t, db, loc, from, to, 10, 5)
	var points int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM metric_points`).Scan(&points); err != nil {
		t.Fatal(err)
	}
	analyzeFixtureTables(t, ctx, db)

	oldC := &baselineStmtCounter{}
	oldDB := &DB{pool: &baselineCountPool{storagePool: db.pool, c: oldC}}
	resetSustainedOutputs(t, db)
	start := time.Now()
	dates := 0
	for d := from; d <= to; dates++ {
		if err := oldDB.runCacheTransaction(ctx, func(unit *DB) error {
			_, err := unit.upsertSustainedHRLoadForDateContext(ctx, d, loc)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		d, _ = addDay(d)
	}
	oldWall := time.Since(start)
	want, wantReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)

	newC := &baselineStmtCounter{}
	newDB := &DB{pool: &baselineCountPool{storagePool: db.pool, c: newC}}
	resetSustainedOutputs(t, db)
	start = time.Now()
	if err := newDB.upsertSustainedHRLoadRangeContext(ctx, from, to, loc); err != nil {
		t.Fatal(err)
	}
	newWall := time.Since(start)
	compareSustained(t, "bench parity", want, baselineSnapshot(t, db), wantReceipts, sustainedReceipts(t, db))

	t.Logf("fixture: %d dates, %d metric_points", dates, points)
	t.Logf("per-date: %d statements (+%d transactions), %v", oldC.n.Load(), dates, oldWall)
	t.Logf("range   : %d statements (+%d transactions), %v", newC.n.Load(), (dates+sustainedRangeChunkDates-1)/sustainedRangeChunkDates, newWall)
}

// The day in progress is gated as data_accruing, which depends on the clock; a
// range ending today must still equal the per-date writer.
func TestSustainedRangeWriterTodayAccruing(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	loc := time.UTC
	today := time.Now().UTC().Truncate(24 * time.Hour)
	from := today.AddDate(0, 0, -50).Format(isoDate)
	to := today.AddDate(0, 0, 1).Format(isoDate)
	seedSustainedParityFixture(t, db, loc, from, today.Format(isoDate), 5, 20)
	enableCapture(t, db)
	resetSustainedOutputs(t, db)
	perDateSustainedRange(t, ctx, db, from, to, loc)
	want, wantReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)
	resetSustainedOutputs(t, db)
	before := sustainedRangeFallbacks.Load()
	if err := db.upsertSustainedHRLoadRangeContext(ctx, from, to, loc); err != nil {
		t.Fatal(err)
	}
	if sustainedRangeFallbacks.Load() != before {
		t.Fatal("unexpected fallback")
	}
	compareSustained(t, "today", want, baselineSnapshot(t, db), wantReceipts, sustainedReceipts(t, db))
	var accruing int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM daily_scores WHERE 'data_accruing' = ANY(stress_flags)`).Scan(&accruing); err != nil {
		t.Fatal(err)
	}
	t.Logf("data_accruing rows: %d", accruing)
}

// A baseline of only a few covered hours is the warmup state (flag
// calibration_warmup); the range writer must classify and flag it identically.
func TestSustainedRangeWriterWarmupBaseline(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	loc, _ := time.LoadLocation("Europe/Belgrade")
	seedSustainedParityFixture(t, db, loc, "2024-01-01", "2024-01-12", 3, 12)
	if _, err := db.pool.Exec(ctx, `DELETE FROM metric_points WHERE metric_name='heart_rate'
		AND SUBSTRING(date,1,10)='2024-01-01' AND SUBSTRING(date,12,2) >= '06'`); err != nil {
		t.Fatal(err)
	}
	enableCapture(t, db)
	resetSustainedOutputs(t, db)
	perDateSustainedRange(t, ctx, db, "2023-12-30", "2024-01-14", loc)
	want, wantReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)
	var warm int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM daily_scores WHERE 'calibration_warmup' = ANY(stress_flags)`).Scan(&warm); err != nil {
		t.Fatal(err)
	}
	if warm == 0 {
		bl, ok, err := db.PersonalBaselineContext(ctx, "2024-01-02", ChannelHRAwake, 30, loc)
		t.Logf("baseline %+v %v %v", bl, ok, err)
		rows, _ := db.pool.Query(ctx, `SELECT date, sustained_hr_load, stress_flags::text FROM daily_scores ORDER BY date LIMIT 6`)
		for rows.Next() {
			var d, f string
			var l *float64
			_ = rows.Scan(&d, &l, &f)
			t.Logf("%s %v %s", d, l, f)
		}
		t.Fatal("fixture produced no warmup baseline")
	}
	resetSustainedOutputs(t, db)
	before := sustainedRangeFallbacks.Load()
	if err := db.upsertSustainedHRLoadRangeContext(ctx, "2023-12-30", "2024-01-14", loc); err != nil {
		t.Fatal(err)
	}
	if sustainedRangeFallbacks.Load() != before {
		t.Fatal("unexpected fallback")
	}
	compareSustained(t, "warmup", want, baselineSnapshot(t, db), wantReceipts, sustainedReceipts(t, db))
}

// sustainedSizePool records the approximate size of every statement (SQL plus
// inlined arguments, ~20 bytes per number).
type sustainedSizePool struct {
	storagePool
	max, total, stmts *atomic.Int64
}

func (p *sustainedSizePool) note(q string, a []any) {
	n := int64(len(q))
	for _, v := range a {
		switch x := v.(type) {
		case string:
			n += int64(len(x))
		case []string:
			for _, e := range x {
				n += int64(len(e)) + 3
			}
		case []*string:
			for _, e := range x {
				if e != nil {
					n += int64(len(*e)) + 3
				}
			}
		default:
			if rv := reflect.ValueOf(v); rv.Kind() == reflect.Slice {
				n += int64(rv.Len()) * 20
			}
		}
	}
	p.stmts.Add(1)
	p.total.Add(n)
	for {
		m := p.max.Load()
		if n <= m || p.max.CompareAndSwap(m, n) {
			return
		}
	}
}

func (p *sustainedSizePool) Exec(ctx context.Context, q string, a ...any) (pgconn.CommandTag, error) {
	p.note(q, a)
	return p.storagePool.Exec(ctx, q, a...)
}
func (p *sustainedSizePool) Query(ctx context.Context, q string, a ...any) (pgx.Rows, error) {
	p.note(q, a)
	return p.storagePool.Query(ctx, q, a...)
}
func (p *sustainedSizePool) QueryRow(ctx context.Context, q string, a ...any) pgx.Row {
	p.note(q, a)
	return p.storagePool.QueryRow(ctx, q, a...)
}
func (p *sustainedSizePool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &sustainedSizeTx{Tx: tx, p: p}, nil
}

type sustainedSizeTx struct {
	pgx.Tx
	p *sustainedSizePool
}

func (x *sustainedSizeTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &sustainedSizeTx{Tx: nested, p: x.p}, nil
}
func (x *sustainedSizeTx) Exec(ctx context.Context, q string, a ...any) (pgconn.CommandTag, error) {
	x.p.note(q, a)
	return x.Tx.Exec(ctx, q, a...)
}
func (x *sustainedSizeTx) Query(ctx context.Context, q string, a ...any) (pgx.Rows, error) {
	x.p.note(q, a)
	return x.Tx.Query(ctx, q, a...)
}
func (x *sustainedSizeTx) QueryRow(ctx context.Context, q string, a ...any) pgx.Row {
	x.p.note(q, a)
	return x.Tx.QueryRow(ctx, q, a...)
}

// TestSustainedRangeWriterSQLSize reports the largest statement of a capture-on
// chunk at prod-like overnight density. Opt-in: HEALTH_BENCH_SUSTAINED_SIZE=1.
func TestSustainedRangeWriterSQLSize(t *testing.T) {
	if os.Getenv("HEALTH_BENCH_SUSTAINED_SIZE") != "1" {
		t.Skip("set HEALTH_BENCH_SUSTAINED_SIZE=1")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	loc, _ := time.LoadLocation("Europe/Belgrade")
	sustainedFixtureDense = true
	defer func() { sustainedFixtureDense = false }()
	// 2022-01-01..2024-12-31: room for a true 1024-date chunk after the 30-day
	// lookback (2022-02-01 + 1023 days = 2024-11-20).
	seedSustainedParityFixture(t, db, loc, "2022-01-01", "2024-12-31", 10, 5)
	enableCapture(t, db)
	analyzeFixtureTables(t, ctx, db)
	first := time.Date(2022, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, chunk := range []int{128, 1024} {
		old := sustainedRangeChunkDates
		sustainedRangeChunkDates = chunk
		resetSustainedOutputs(t, db)
		to := first.AddDate(0, 0, chunk-1)
		p := &sustainedSizePool{storagePool: db.pool, max: new(atomic.Int64), total: new(atomic.Int64), stmts: new(atomic.Int64)}
		chunksBefore, fallbacksBefore := sustainedRangeChunks.Load(), sustainedRangeFallbacks.Load()
		start := time.Now()
		if err := (&DB{pool: p}).upsertSustainedHRLoadRangeContext(ctx, first.Format(isoDate), to.Format(isoDate), loc); err != nil {
			t.Fatal(err)
		}
		dates := int(to.Sub(first).Hours()/24) + 1
		if dates != chunk {
			t.Fatalf("measured %d dates, want %d", dates, chunk)
		}
		if got := sustainedRangeChunks.Load() - chunksBefore; got != 1 {
			t.Fatalf("committed %d chunks, want exactly 1", got)
		}
		if sustainedRangeFallbacks.Load() != fallbacksBefore {
			t.Fatal("measurement fell back to the per-date writer")
		}
		t.Logf("chunk=%d dates=%d: %d statements, largest ~%.1f MB, total ~%.1f MB (%.0f KB/date), %v", chunk, dates,
			p.stmts.Load(), float64(p.max.Load())/1e6, float64(p.total.Load())/1e6, float64(p.total.Load())/1e3/float64(dates), time.Since(start))
		sustainedRangeChunkDates = old
	}
}
