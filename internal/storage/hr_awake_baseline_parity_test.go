package storage

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// legacyHRAwakeBaselineSQL is the EXISTS semi-join that hrAwakeBaselineSQL
// replaced, on the current estimator (5-minute bucket medians, science audit
// 4.D). The semi-join reads each point once, so it also pins the per-point
// deduplication of overlapping windows. Kept here only to prove output identity.
var legacyHRAwakeBaselineSQL = `
	WITH windows AS (
	    SELECT lo, hi FROM unnest($1::text[], $2::text[]) AS w(lo, hi)
	), ts_samples AS (
	    SELECT p.date::timestamptz AS ts, p.qty, p.date AS clock
	      FROM metric_points p
	     WHERE p.metric_name = 'heart_rate'
	       AND p.quality = 'ok'
	       AND p.date >= (SELECT min(lo) FROM windows)
	       AND p.date <  (SELECT max(hi) FROM windows)
	       AND EXISTS (SELECT FROM windows w WHERE p.date >= w.lo AND p.date < w.hi)
	       AND pg_input_is_valid(p.date, 'timestamp with time zone')
	), minute_cells AS (
	    SELECT date_trunc('minute', ts) AS minute,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY qty) AS minute_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM ts_samples
	     GROUP BY 1
	), five_min AS (
	    SELECT date_trunc('hour', minute) AS hour_bucket,
	           date_trunc('hour', minute)
	               + (FLOOR(EXTRACT(MINUTE FROM minute) / 5) * INTERVAL '5 minutes') AS bucket5,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY minute_value) AS bucket_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM minute_cells
	     GROUP BY 1, 2
	)
	SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS value,
	       MAX(clock COLLATE "C") AS clock
	  FROM five_min
	 GROUP BY hour_bucket
	HAVING COUNT(*) >= ` + strconv.Itoa(MinBucketsPerHour)

func hrAwakeRows(t *testing.T, conn *pgxpool.Conn, sql string, lo, hi []string) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), sql, lo, hi)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v *float64
		var clock string
		if err := rows.Scan(&v, &clock); err != nil {
			t.Fatal(err)
		}
		value := "NULL"
		if v != nil {
			value = strconv.FormatFloat(*v, 'g', -1, 64)
		}
		out = append(out, fmt.Sprintf("%s|%s", clock, value))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// The LATERAL per-window probe must return exactly the rows of the EXISTS
// semi-join: overlapping and duplicate windows, windows crossing both DST
// changes, windows whose bounds use different offset renderings, points
// stored under the "other" offset, non-ok and unparsable points.
func TestHRAwakeBaselineLateralMatchesSemiJoin(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	loc := belgrade(t)

	var points []baselinePoint
	minute := 0
	for _, span := range [][2]string{{"2026-03-27", "2026-04-01"}, {"2026-10-23", "2026-10-28"}} {
		from, _ := time.ParseInLocation(time.DateOnly, span[0], loc)
		until, _ := time.ParseInLocation(time.DateOnly, span[1], loc)
		for at := from; at.Before(until); at = at.Add(2 * time.Minute) {
			minute++
			qty := float64(55 + (minute*7)%41)
			points = append(points, baselinePoint{"heart_rate", at.Format(baselineTestLayout), qty})
			// Every 13th sample is also stored as a different instant rendered
			// with the opposite DST offset, so text order and instant order
			// disagree around the window bounds.
			if minute%13 == 0 {
				_, off := at.Zone()
				alt := time.FixedZone("alt", 3600)
				if off == 3600 {
					alt = time.FixedZone("alt", 7200)
				}
				shifted := time.Date(at.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), 1, 0, alt)
				points = append(points, baselinePoint{"heart_rate", shifted.Format(baselineTestLayout), qty - 3})
			}
		}
	}
	seedBaselinePoints(t, db, points)
	recordID := insertTestRawRecord(t, db, "hr-awake-parity-extra")
	for _, extra := range []struct{ date, quality string }{
		{"2026-03-29 09:10:00 +0200", "suspect"},
		{"2026-03-29 09:12:00 +0200", "impossible"},
		{"2026-03-29 09:99:00 +0200", "ok"}, // in text range, not a timestamp
		{"2026-10-25 02:30:00 +0100", "ok"},
	} {
		if _, err := db.pool.Exec(ctx, `
			INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,quality)
			VALUES ($1,'heart_rate','x',$2,20,'RingConn',$3)`, recordID, extra.date, extra.quality); err != nil {
			t.Fatalf("seed extra: %v", err)
		}
	}

	// 2026-04-05 carries only two special hours. 10:00 has three buckets
	// whose medians are all NULL (a scored hour with a NULL median). 12:00 has
	// MinBucketsPerHour-1 distinct buckets, each sampled twice and covered by
	// duplicate windows, so it must stay unscored in both queries.
	for _, sparse := range []struct {
		date string
		qty  *float64
	}{
		{"2026-04-05 10:01:00 +0200", nil}, {"2026-04-05 10:06:00 +0200", nil}, {"2026-04-05 10:11:00 +0200", nil},
		{"2026-04-05 12:01:00 +0200", ptrFloat(70)}, {"2026-04-05 12:02:00 +0200", ptrFloat(72)},
		{"2026-04-05 12:06:00 +0200", ptrFloat(71)}, {"2026-04-05 12:07:00 +0200", ptrFloat(69)},
	} {
		if _, err := db.pool.Exec(ctx, `
			INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,quality)
			VALUES ($1,'heart_rate','x',$2,$3,'Apple Watch','ok')`, recordID, sparse.date, sparse.qty); err != nil {
			t.Fatalf("seed sparse: %v", err)
		}
	}
	if MinBucketsPerHour != 3 {
		t.Fatalf("sparse fixture assumes MinBucketsPerHour=3, got %d", MinBucketsPerHour)
	}

	cases := []struct {
		name   string
		lo, hi []string
	}{
		{"ordinary days", []string{"2026-03-27 07:30:00 +0100", "2026-03-28 07:00:00 +0100"}, []string{"2026-03-27 23:00:00 +0100", "2026-03-28 23:30:00 +0100"}},
		{"overlapping cross-midnight", []string{"2026-03-27 06:00:00 +0100", "2026-03-28 05:00:00 +0100", "2026-03-28 05:00:00 +0100"}, []string{"2026-03-28 08:00:00 +0100", "2026-03-28 22:00:00 +0100", "2026-03-28 22:00:00 +0100"}},
		{"spring-forward crossing", []string{"2026-03-28 21:00:00 +0100", "2026-03-29 07:00:00 +0200"}, []string{"2026-03-29 10:00:00 +0200", "2026-03-30 01:00:00 +0200"}},
		{"mixed offset renderings", []string{"2026-03-29 08:00:00 +0100", "2026-10-25 01:00:00 +0200", "2026-10-25 01:30:00 +0100"}, []string{"2026-03-29 12:00:00 +0200", "2026-10-25 03:00:00 +0100", "2026-10-25 12:00:00 +0200"}},
		{"fall-back crossing", []string{"2026-10-24 20:00:00 +0200", "2026-10-25 06:00:00 +0100"}, []string{"2026-10-25 04:00:00 +0100", "2026-10-26 00:30:00 +0100"}},
		{"empty and inverted windows", []string{"2026-03-30 10:00:00 +0200", "2026-03-30 12:00:00 +0200", "2026-03-31 08:00:00 +0200"}, []string{"2026-03-30 10:00:00 +0200", "2026-03-30 11:00:00 +0200", "2026-03-31 20:00:00 +0200"}},
		{"no windows", []string{}, []string{}},
		{"null minima and sparse duplicated hour", []string{"2026-04-05 09:00:00 +0200", "2026-04-05 11:30:00 +0200", "2026-04-05 11:45:00 +0200", "2026-04-05 12:00:00 +0200"}, []string{"2026-04-05 11:00:00 +0200", "2026-04-05 13:00:00 +0200", "2026-04-05 12:30:00 +0200", "2026-04-05 12:10:00 +0200"}},
	}
	// date_trunc buckets follow the session TimeZone; pin one connection so
	// both queries run under the same setting.
	conn, err := db.pool.(*pgxpool.Pool).Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), "RESET TimeZone")
		conn.Release()
	}()
	for _, tz := range []string{"Europe/Belgrade", "UTC"} {
		if _, err := conn.Exec(ctx, "SELECT set_config('TimeZone', $1, false)", tz); err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			t.Run(tz+"/"+tc.name, func(t *testing.T) {
				want := hrAwakeRows(t, conn, legacyHRAwakeBaselineSQL, tc.lo, tc.hi)
				got := hrAwakeRows(t, conn, hrAwakeBaselineSQL, tc.lo, tc.hi)
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("LATERAL rows differ from semi-join:\n got  %v\n want %v", got, want)
				}
				if len(tc.lo) > 0 && tc.name != "empty and inverted windows" && len(want) == 0 {
					t.Fatalf("fixture produced no scored hours")
				}
				if tc.name == "null minima and sparse duplicated hour" {
					if len(want) != 1 || !strings.HasSuffix(want[0], "|NULL") || !strings.HasPrefix(want[0], "2026-04-05 10:") {
						t.Fatalf("want only the NULL-median 10:00 hour scored, got %v", want)
					}
				}
			})
		}
	}
}
