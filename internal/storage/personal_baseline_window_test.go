package storage

import (
	"context"
	"math"
	"testing"
	"time"
)

const baselineTestLayout = "2006-01-02 15:04:05 -0700"

func belgrade(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	return loc
}

// Every channel window must sit on local wall-clock boundaries even when the
// window spans a DST change (23h spring-forward day, 25h fall-back day).
func TestChannelWindowsAreDSTCorrect(t *testing.T) {
	loc := belgrade(t)
	day := func(s string) time.Time {
		d, err := time.ParseInLocation(time.DateOnly, s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, tc := range []struct {
		name      string
		channel   BaselineChannel
		anchor    string
		from, end string
		span      time.Duration
	}{
		// Europe/Belgrade springs forward on 2026-03-29 and falls back on 2026-10-25.
		{"hrv spring-forward night", ChannelHRV, "2026-03-29", "2026-03-28 12:00:00 +0100", "2026-03-29 12:00:00 +0200", 23 * time.Hour},
		{"hrv fall-back night", ChannelHRV, "2026-10-25", "2026-10-24 12:00:00 +0200", "2026-10-25 12:00:00 +0100", 25 * time.Hour},
		{"hrv ordinary night", ChannelHRV, "2026-06-15", "2026-06-14 12:00:00 +0200", "2026-06-15 12:00:00 +0200", 24 * time.Hour},
		{"resp spring-forward day", ChannelResp, "2026-03-29", "2026-03-29 00:00:00 +0100", "2026-03-30 00:00:00 +0200", 23 * time.Hour},
		{"temp fall-back day", ChannelTemp, "2026-10-25", "2026-10-25 00:00:00 +0200", "2026-10-26 00:00:00 +0100", 25 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, until := channelTodayWindow(tc.channel, day(tc.anchor), loc)
			if got := from.Format(baselineTestLayout); got != tc.from {
				t.Fatalf("today from = %s, want %s", got, tc.from)
			}
			if got := until.Format(baselineTestLayout); got != tc.end {
				t.Fatalf("today until = %s, want %s", got, tc.end)
			}
			if until.Sub(from) != tc.span {
				t.Fatalf("today span = %s, want %s", until.Sub(from), tc.span)
			}
			// The baseline ends exactly where the observation starts, and starts
			// on the same wall clock windowDays local days earlier.
			bFrom, bUntil := channelBaselineWindow(tc.channel, day(tc.anchor), 30, loc)
			if !bUntil.Equal(from) {
				t.Fatalf("baseline until %s != today from %s", bUntil, from)
			}
			if bFrom.Hour() != from.Hour() || bFrom.Minute() != 0 || bFrom.AddDate(0, 0, 30).Format(baselineTestLayout) != from.Format(baselineTestLayout) {
				t.Fatalf("baseline from %s is not 30 local days before %s", bFrom.Format(baselineTestLayout), from.Format(baselineTestLayout))
			}
		})
	}
	// A 30-day window ending after spring-forward starts at local midnight
	// under the old offset.
	from, until := channelBaselineWindow(ChannelResp, day("2026-04-05"), 30, loc)
	if from.Format(baselineTestLayout) != "2026-03-06 00:00:00 +0100" || until.Format(baselineTestLayout) != "2026-04-05 00:00:00 +0200" {
		t.Fatalf("cross-DST baseline window = %s .. %s", from.Format(baselineTestLayout), until.Format(baselineTestLayout))
	}
}

type baselinePoint struct {
	metric string
	at     string
	qty    float64
}

func seedBaselinePoints(t *testing.T, db *DB, points []baselinePoint) {
	t.Helper()
	recordID := insertTestRawRecord(t, db, "personal-baseline-window")
	metrics := make([]string, len(points))
	dates := make([]string, len(points))
	qtys := make([]float64, len(points))
	for i, p := range points {
		metrics[i], dates[i], qtys[i] = p.metric, p.at, p.qty
	}
	if _, err := db.pool.Exec(context.Background(), `
		INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,quality)
		SELECT $1, m, CASE WHEN m LIKE 'sleep%' THEN 'hr' ELSE 'x' END, d, q, 'Apple Watch', 'ok' FROM unnest($2::text[],$3::text[],$4::float8[]) AS p(m,d,q)`,
		recordID, metrics, dates, qtys); err != nil {
		t.Fatalf("seed metric points: %v", err)
	}
}

// A bimodal synthetic day: ~50 bpm while asleep, an awake base with a
// one-sample postural spike in every 5-minute bucket (two base samples, one
// spike). The awake baseline must equal the distribution of the awake-hour
// medians of 5-minute bucket medians: sleep hours and spikes must not move
// median or MAD.
func TestHRAwakeBaselineUsesAwakeWindowAndFiveMinuteBucketMedians(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	loc := belgrade(t)
	anchor := time.Date(2026, 6, 15, 0, 0, 0, 0, loc)
	base := func(dayIndex, hour int) float64 { return float64(70 + dayIndex%5 + hour%3) }

	var points []baselinePoint
	var hourly []baselinePoint
	var want []float64
	for i := -30; i <= 1; i++ {
		// Main sleep for the night ending on anchor+i: 23:00 → 07:00 local.
		start := time.Date(anchor.Year(), anchor.Month(), anchor.Day()+i-1, 23, 0, 0, 0, loc)
		points = append(points, baselinePoint{"sleep_core", start.Format(baselineTestLayout), 8})
	}
	for i := -30; i <= 0; i++ {
		day := time.Date(anchor.Year(), anchor.Month(), anchor.Day()+i, 0, 0, 0, 0, loc)
		for h := 0; h < 24; h++ {
			asleep := h < 7 || h >= 23
			b := base(i+30, h)
			for bucket := 0; bucket < 12; bucket++ {
				low, high := b, b+40
				if asleep {
					low, high = 50, 50
				}
				at := time.Date(day.Year(), day.Month(), day.Day(), h, bucket*5+1, 0, 0, loc)
				points = append(points,
					baselinePoint{"heart_rate", at.Format(baselineTestLayout), low},
					baselinePoint{"heart_rate", at.Add(2 * time.Minute).Format(baselineTestLayout), high},
					baselinePoint{"heart_rate", at.Add(3 * time.Minute).Format(baselineTestLayout), low})
			}
			avg := 50.0
			if !asleep {
				avg = b + 40.0/3
			}
			hourly = append(hourly, baselinePoint{at: day.Add(time.Duration(h)*time.Hour).Format("2006-01-02 15") + ":00", qty: avg})
			if !asleep && i < 0 {
				want = append(want, b)
			}
		}
	}
	seedBaselinePoints(t, db, points)
	// The hourly aggregate the previous reader used: arithmetic means over
	// every hour of the day, sleep included.
	for _, h := range hourly {
		if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics (metric_name,hour,source,avg_val,sample_count)
			VALUES ('heart_rate',$1,'Apple Watch',$2,24)`, h.at, h.qty); err != nil {
			t.Fatalf("seed hourly: %v", err)
		}
	}

	if err := db.refreshDeviceNights(ctx, "2026-05-14", "2026-06-17"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.PersonalBaselineContext(ctx, anchor.Format(time.DateOnly), ChannelHRAwake, 30, loc)
	if err != nil || !ok {
		t.Fatalf("baseline ok=%t err=%v", ok, err)
	}
	wantMedian, wantSD := computeMedianMADSD(append([]float64(nil), want...))
	wantSD = math.Max(wantSD, SDFloorHR)
	if got.SampleCount != len(want) || got.SampleCount != 30*16 {
		t.Fatalf("sample count = %d, want %d awake hours", got.SampleCount, len(want))
	}
	if math.Abs(got.Median-wantMedian) > 1e-9 || math.Abs(got.MADSD-wantSD) > 1e-9 {
		t.Fatalf("baseline median/sd = %v/%v, want awake-hour %v/%v", got.Median, got.MADSD, wantMedian, wantSD)
	}
	if got.State != CalibrationSteady {
		t.Fatalf("state = %s", got.State)
	}

	// The compared value uses the same estimator and window: today's hour_hr
	// equals its base, never the spike-inflated mean or a sleep hour.
	series, ok, err := db.HourlyHRSeriesForAwakeWindowContext(ctx, anchor.Format(time.DateOnly), loc)
	if err != nil || !ok || len(series) != 16 {
		t.Fatalf("today series len=%d ok=%t err=%v", len(series), ok, err)
	}
	for _, h := range series {
		if h.Median5minMinHR != base(30, h.Hour.Hour()) || !h.CoverageOK {
			t.Fatalf("today hour %s = %v covered=%t", h.Hour, h.Median5minMinHR, h.CoverageOK)
		}
	}
}

// The overnight HRV observation for day D is the night ending on D:
// noon D−1 .. noon D. Its baseline is the 30 preceding nights, so last
// night's 23:30 sample is today's and tonight's 23:30 sample is tomorrow's.
func TestNightHRVWindowIsNoonToNoon(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	loc := belgrade(t)
	anchor := time.Date(2026, 6, 15, 0, 0, 0, 0, loc)
	at := func(dayOffset, hour, minute int) string {
		return time.Date(anchor.Year(), anchor.Month(), anchor.Day()+dayOffset, hour, minute, 0, 0, loc).Format(baselineTestLayout)
	}
	var points []baselinePoint
	var wantBaseline []float64
	for i := -30; i <= -1; i++ {
		v := float64(60 + (i+30)%7)
		points = append(points, baselinePoint{"heart_rate_variability", at(i, 2, 0), v})
		wantBaseline = append(wantBaseline, v)
	}
	points = append(points,
		baselinePoint{"heart_rate_variability", at(-31, 23, 30), 61}, // night ending D−30: baseline
		baselinePoint{"heart_rate_variability", at(-1, 23, 30), 20},  // night ending D: today
		baselinePoint{"heart_rate_variability", at(0, 5, 0), 22},     // night ending D: today
		baselinePoint{"heart_rate_variability", at(0, 14, 0), 70},    // daytime: excluded
		baselinePoint{"heart_rate_variability", at(0, 23, 30), 99},   // night ending D+1: not today
	)
	wantBaseline = append(wantBaseline, 61)
	seedBaselinePoints(t, db, points)

	date := anchor.Format(time.DateOnly)
	today, ok, err := db.todayChannelMedianContext(ctx, date, ChannelHRV, loc)
	if err != nil || !ok || today != 21 {
		t.Fatalf("today HRV = %v ok=%t err=%v, want median(20,22)=21", today, ok, err)
	}
	got, ok, err := db.PersonalBaselineContext(ctx, date, ChannelHRV, 30, loc)
	if err != nil || !ok {
		t.Fatalf("baseline ok=%t err=%v", ok, err)
	}
	wantMedian, wantSD := computeMedianMADSD(wantBaseline)
	if got.SampleCount != len(wantBaseline) || got.Median != wantMedian || math.Abs(got.MADSD-math.Max(wantSD, SDFloorHRV)) > 1e-9 {
		t.Fatalf("baseline = %+v, want n=%d median=%v", got, len(wantBaseline), wantMedian)
	}
	// Staleness is still measured from the anchor's local midnight.
	if got.NewestAge != 22*time.Hour {
		t.Fatalf("newest age = %s, want 22h (D−1 02:00 → D 00:00)", got.NewestAge)
	}
}

// DST-transition fixture: the local-day windows hold on the 23h and 25h days,
// including the repeated 02:00 hour on fall-back day.
func TestBaselineSampleSourceAcrossDST(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	loc := belgrade(t)
	seedBaselinePoints(t, db, []baselinePoint{
		// Spring-forward day 2026-03-29 (23h).
		{"respiratory_rate", "2026-03-28 23:50:00 +0100", 90},
		{"respiratory_rate", "2026-03-29 00:10:00 +0100", 14},
		{"respiratory_rate", "2026-03-29 23:50:00 +0200", 16},
		{"respiratory_rate", "2026-03-30 00:10:00 +0200", 90},
		// Fall-back day 2026-10-25 (25h): 02:30 happens twice.
		{"respiratory_rate", "2026-10-24 23:59:59 +0200", 90},
		{"respiratory_rate", "2026-10-25 02:30:00 +0200", 10},
		{"respiratory_rate", "2026-10-25 02:30:00 +0100", 12},
		{"respiratory_rate", "2026-10-25 23:59:00 +0100", 14},
		{"respiratory_rate", "2026-10-26 00:00:00 +0100", 90},
		// HRV night ending on spring-forward day.
		{"heart_rate_variability", "2026-03-28 23:30:00 +0100", 40},
		{"heart_rate_variability", "2026-03-29 03:30:00 +0200", 44},
		{"heart_rate_variability", "2026-03-29 23:30:00 +0200", 99},
		// Baseline window D=2026-04-05, 7 days: [03-29 00:00 +0100, 04-05 00:00 +0200).
		{"respiratory_rate", "2026-04-01 12:00:00 +0200", 15},
		{"respiratory_rate", "2026-04-04 23:59:00 +0200", 15},
		{"respiratory_rate", "2026-04-05 00:00:00 +0200", 90},
	})
	for _, tc := range []struct {
		date    string
		channel BaselineChannel
		want    float64
	}{
		{"2026-03-29", ChannelResp, 15},
		{"2026-10-25", ChannelResp, 12},
		{"2026-03-29", ChannelHRV, 42},
	} {
		got, ok, err := db.todayChannelMedianContext(ctx, tc.date, tc.channel, loc)
		if err != nil || !ok || got != tc.want {
			t.Fatalf("%s %s today = %v ok=%t err=%v, want %v", tc.date, tc.channel, got, ok, err, tc.want)
		}
	}
	bl, _, err := db.PersonalBaselineContext(ctx, "2026-04-05", ChannelResp, 7, loc)
	if err != nil {
		t.Fatal(err)
	}
	// Inside: 03-29 00:10, 03-29 23:50, 03-30 00:10, 04-01 12:00, 04-04 23:59.
	// Outside: 03-28 23:50 and 04-05 00:00 (the local day boundaries).
	if bl.SampleCount != 5 || bl.Median != 15 {
		t.Fatalf("cross-DST baseline = %+v, want 5 samples median 15", bl)
	}
}
