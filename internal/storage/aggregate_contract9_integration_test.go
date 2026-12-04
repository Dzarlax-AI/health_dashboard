package storage

import (
	"testing"
	"time"
)

// Aggregate contract 9 fixtures (review findings #7 and #8). Synthetic data only.

type contract9Point struct {
	metric, date, source, origin string
	qty                          float64
	receipt                      int64
}

func contract9Receipt(t *testing.T, db *DB, contentType string) int64 {
	t.Helper()
	id, err := db.InsertRaw(Record{ContentType: contentType, Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func contract9Insert(t *testing.T, db *DB, points []contract9Point) {
	t.Helper()
	for _, p := range points {
		units := "hr"
		if p.metric == "step_count" {
			units = "count"
		}
		if _, err := db.pool.Exec(t.Context(), `INSERT INTO metric_points
			(health_record_id,metric_name,units,date,qty,source,origin) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			p.receipt, p.metric, units, p.date, p.qty, p.source, p.origin); err != nil {
			t.Fatal(err)
		}
	}
}

// contract9Daily checks the live writer, the bounded maintenance writer and the
// daily chart reader agree on one value.
func contract9Daily(t *testing.T, db *DB, day, column, metric string, want float64) {
	t.Helper()
	check := func(writer string) {
		t.Helper()
		var got *float64
		if err := db.pool.QueryRow(t.Context(), `SELECT `+column+`::float8 FROM daily_scores WHERE date=$1`, day).Scan(&got); err != nil {
			t.Fatalf("%s: %v", writer, err)
		}
		if got == nil || *got != want {
			t.Fatalf("%s: %s on %s = %v, want %v", writer, column, day, got, want)
		}
	}
	if err := db.UpsertRecentCache([]string{day}, false); err != nil {
		t.Fatal(err)
	}
	check("live")
	if _, err := db.pool.Exec(t.Context(), `DELETE FROM daily_scores WHERE date=$1`, day); err != nil {
		t.Fatal(err)
	}
	if err := db.RebuildHistoricalCacheDate(t.Context(), day); err != nil {
		t.Fatal(err)
	}
	check("maintenance")
	for _, legacy := range []bool{false, true} {
		rows, err := db.MetricDataForContract(metric, day, day+" 23:59:59", "day", "SUM", legacy)
		if err != nil || len(rows) != 1 || rows[0].Qty != want {
			t.Fatalf("chart legacy=%v: %v %v, want %v", legacy, rows, err, want)
		}
	}
}

// Finding #7: an Apple Health archive interval that starts at exactly
// 00:00:00 is a fragment, not the device's day summary. Before contract 9 it
// suppressed every other fragment of the night for that metric and source.
func TestSleepArchiveMidnightFragmentIsNotSummary(t *testing.T) {
	for _, tc := range []struct{ name, origin, content string }{
		{"xml_origin", "apple_health_xml", "application/json"},
		{"pre_origin_import_receipt", "live", "apple-health-import"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			receipt := contract9Receipt(t, db, tc.content)
			const day = "2026-03-10"
			var points []contract9Point
			for _, metric := range []string{"sleep_core", "sleep_total"} {
				points = append(points,
					contract9Point{metric, day + " 00:00:00 +0100", "Apple Watch", tc.origin, 0.5, receipt},
					contract9Point{metric, day + " 01:30:00 +0100", "Apple Watch", tc.origin, 2, receipt},
					contract9Point{metric, day + " 04:00:00 +0100", "Apple Watch", tc.origin, 1.5, receipt})
			}
			contract9Insert(t, db, points)
			contract9Daily(t, db, day, "sleep_total", "sleep_total", 4)
			contract9Daily(t, db, day, "sleep_core", "sleep_core", 4)
		})
	}
}

// A live midnight summary keeps precedence over same-day fragments, including
// archive fragments of the same source.
func TestSleepLiveMidnightSummaryStillWins(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	live := contract9Receipt(t, db, "application/json")
	archive := contract9Receipt(t, db, "apple-health-import")
	const day = "2026-03-11"
	contract9Insert(t, db, []contract9Point{
		{"sleep_total", day + " 00:00:00 +0100", "Apple Watch", "live", 7, live},
		{"sleep_total", day + " 01:00:00 +0100", "Apple Watch", "live", 2, live},
		{"sleep_total", day + " 00:00:00 +0200", "Apple Watch", "apple_health_xml", 3, archive},
	})
	contract9Daily(t, db, day, "sleep_total", "sleep_total", 7)
}

// A live midnight summary that lands on the key of an archive fragment
// replaces the fragment's qty. Before the fix, the recent-RingConn inflation
// guard kept 1.5 h while relabelling the row live, and contract 9 then read
// that fragment as the summary. A live zero at the same key (a partial sync
// whose window missed the sleep block) must leave the fragment untouched: qty,
// receipt and provenance stay, so the night keeps all of its fragments.
func TestSleepLiveSummaryReplacesArchiveFragmentAtSameKey(t *testing.T) {
	for _, tc := range []struct{ name, origin, content string }{
		{"xml_origin", "apple_health_xml", "application/json"},
		{"import_receipt_only", "live", "apple-health-import"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			archive := contract9Receipt(t, db, tc.content)
			day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
			key := day + " 00:00:00 +0100"
			if _, err := db.pool.Exec(t.Context(), `UPDATE health_records SET received_at=now()-interval '10 days' WHERE id=$1`, archive); err != nil {
				t.Fatal(err)
			}
			contract9Insert(t, db, []contract9Point{
				{"sleep_total", key, "RingConn", tc.origin, 1.5, archive},
				{"sleep_total", day + " 01:30:00 +0100", "RingConn", tc.origin, 3, archive},
				{"sleep_total", day + " 05:00:00 +0100", "RingConn", tc.origin, 2.5, archive},
			})
			if _, err := db.pool.Exec(t.Context(), `UPDATE metric_points SET source_snapshot_at=now()-interval '10 days', received_at=now()-interval '10 days'`); err != nil {
				t.Fatal(err)
			}
			row := func() (qty float64, origin string, receipt int64) {
				t.Helper()
				if err := db.pool.QueryRow(t.Context(), `SELECT qty::float8,origin,health_record_id FROM metric_points
					WHERE metric_name='sleep_total' AND date=$1 AND source='RingConn'`, key).Scan(&qty, &origin, &receipt); err != nil {
					t.Fatal(err)
				}
				return
			}
			live := func(qty float64) {
				t.Helper()
				id := contract9Receipt(t, db, "application/json")
				if err := db.InsertPoints(id, []MetricPoint{{MetricName: "sleep_total", Units: "hr", Date: key, Source: "RingConn", Qty: qty}}); err != nil {
					t.Fatal(err)
				}
			}
			live(0)
			if qty, origin, receipt := row(); qty != 1.5 || origin != tc.origin || receipt != archive {
				t.Fatalf("after live zero: qty=%v origin=%s receipt=%d, want archive fragment 1.5 %s %d kept", qty, origin, receipt, tc.origin, archive)
			}
			contract9Daily(t, db, day, "sleep_total", "sleep_total", 7)
			live(7)
			if qty, origin, _ := row(); qty != 7 || origin != "live" {
				t.Fatalf("after live summary: qty=%v origin=%s, want live 7", qty, origin)
			}
			contract9Daily(t, db, day, "sleep_total", "sleep_total", 7)
		})
	}
}

// Finding #8: a live Watch hour and an archive rendering of the same physical
// hour under another offset (export-time DST) used to count twice, both across
// sources and across grains of one source.
func TestStepOffsetSpellingsOfOnePhysicalHourCountOnce(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	live := contract9Receipt(t, db, "application/json; metrics-contract=2")
	archive := contract9Receipt(t, db, "apple-health-import")
	const day = "2026-03-15"
	contract9Insert(t, db, []contract9Point{
		// 09:00Z: Watch hour total versus iPhone archive samples rendered at +0200.
		{"step_count", day + " 10:00:00 +0100", "Apple Watch", "live", 500, live},
		{"step_count", day + " 11:10:00 +0200", "iPhone", "apple_health_xml", 300, archive},
		{"step_count", day + " 11:40:00 +0200", "iPhone", "apple_health_xml", 100, archive},
		// 11:00Z: the same Watch measured both as an hour total and as archive samples.
		{"step_count", day + " 12:00:00 +0100", "Apple Watch", "live", 250, live},
		{"step_count", day + " 13:20:00 +0200", "Apple Watch", "apple_health_xml", 200, archive},
		// 14:00Z: a distinct hour that only the iPhone archive observed still counts.
		{"step_count", day + " 16:05:00 +0200", "iPhone", "apple_health_xml", 40, archive},
	})
	contract9Daily(t, db, day, "steps", "step_count", 790)
	// The hour chart keeps one label per physical hour (the winning source's).
	rows, err := db.MetricDataForContract("step_count", day, day+" 23:59:59", "hour", "SUM", false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, row := range rows {
		got[row.Date] = row.Qty
	}
	want := map[string]float64{day + " 10:00": 500, day + " 12:00": 250, day + " 16:00": 40}
	if len(got) != len(want) {
		t.Fatalf("hour chart %v, want %v", got, want)
	}
	for hour, qty := range want {
		if got[hour] != qty {
			t.Fatalf("hour chart %v, want %v", got, want)
		}
	}
}

// Distinct observations of one source and grain stored under two offset
// spellings of the same physical hour are added, not reduced to one spelling.
// Renderings of a single observation (same source, grain, qty and instant)
// still count once.
func TestStepSameSourceSpellingsSumDistinctObservationsOnly(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	archive := contract9Receipt(t, db, "apple-health-import")
	const day = "2026-03-17"
	contract9Insert(t, db, []contract9Point{
		// Both in 09:00-10:00Z: two different samples.
		{"step_count", day + " 10:10:00 +0100", "Apple Watch", "apple_health_xml", 100, archive},
		{"step_count", day + " 11:40:00 +0200", "Apple Watch", "apple_health_xml", 200, archive},
		// 12:30Z rendered twice: one sample.
		{"step_count", day + " 13:30:00 +0100", "Apple Watch", "apple_health_xml", 70, archive},
		{"step_count", day + " 14:30:00 +0200", "Apple Watch", "apple_health_xml", 70, archive},
	})
	contract9Daily(t, db, day, "steps", "step_count", 370)
	rows, err := db.MetricDataForContract("step_count", day, day+" 23:59:59", "hour", "SUM", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Date != day+" 10:00" || rows[0].Qty != 300 || rows[1].Date != day+" 13:00" || rows[1].Qty != 70 {
		t.Fatalf("hour chart %+v, want 10:00=300 and 13:00=70", rows)
	}
}

// A clock-change repeat of a wall hour has two instants and still counts twice.
// Spellings whose labels fall on different dates remain separate (documented
// residual of contract 9), so every single-date reader agrees with ranged ones.
func TestStepPhysicalHourKeepsDistinctInstantsAndLabelDates(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	live := contract9Receipt(t, db, "application/json; metrics-contract=2")
	archive := contract9Receipt(t, db, "apple-health-import")
	contract9Insert(t, db, []contract9Point{
		{"step_count", "2026-10-25 02:00:00 +0200", "Apple Watch", "live", 12, live},
		{"step_count", "2026-10-25 02:00:00 +0100", "Apple Watch", "live", 12, live},
		// 2026-03-15 23:00Z labelled on two different dates.
		{"step_count", "2026-03-16 00:00:00 +0100", "Apple Watch", "live", 30, live},
		{"step_count", "2026-03-15 23:10:00 +0000", "iPhone", "apple_health_xml", 20, archive},
	})
	contract9Daily(t, db, "2026-10-25", "steps", "step_count", 24)
	contract9Daily(t, db, "2026-03-16", "steps", "step_count", 30)
	contract9Daily(t, db, "2026-03-15", "steps", "step_count", 20)
}
