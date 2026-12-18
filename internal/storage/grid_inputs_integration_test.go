package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"health-receiver/internal/health"
)

// Stage 6v, acceptance 2: once the grid pass has written its rows, the
// briefing reads no raw table. Clearing metric_points, hourly_metrics and
// minute_metrics leaves the briefing of the newest observed date unchanged,
// both when that date is today and when it is a past date.
func TestBriefingSurvivesClearedRawTables(t *testing.T) {
	for _, tc := range []struct {
		name string
		back int // days between the newest observed date and today
	}{{"today", 0}, {"past day", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup, today := gridReadSetup(t)
			defer cleanup()
			ctx := context.Background()
			last := gridDay(today, tc.back)
			seedV5Fixture(t, db, last, 40, 0)
			const days = `with days as (select d::date as day, (d::date - $1::date) as i from generate_series($1::date, $2::date, interval '1 day') d)`
			gridExec(t, db, days+`, rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
				insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
				select m.metric, day::text||' '||m.clock||' +0000', m.source, m.units, m.qty + (i % 4) * 0.1, 'live', 'ok', rec.id
				from days cross join rec cross join (values
					('night_sleep_total','06:00:00','Apple Watch','hr',7.0),
					('nap_total','15:00:00','Apple Watch','hr',0.5),
					('wrist_temperature','04:00:00','Apple Watch','degC',35.6),
					('active_energy','12:00:00','Apple Watch','kcal',220.0),
					('step_count','12:00:00','iPhone','count',4000.0)) m(metric,clock,source,units,qty)
				where m.metric <> 'nap_total' or i % 3 = 0`, gridDay(last, 39), last)
			gridExec(t, db, `insert into hourly_metrics(metric_name,hour,source,avg_val) values
				('sleep_total',$1,'Apple Watch',6.9), ('sleep_deep',$1,'Apple Watch',1.1), ('sleep_rem',$1,'Apple Watch',1.4),
				('sleep_core',$1,'Apple Watch',4.4), ('sleep_total',$1,'Ring',6.5),
				('active_energy',$2,'Apple Watch',220), ('step_count',$2,'iPhone',4000)`,
				last+" 02:00", last+" 12:00")
			// The night's stages and the points the monitor reads.
			gridExec(t, db, days+`, rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
				insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
				select m.metric, (day + m.back)::text||' '||m.clock||' +0000', 'Apple Watch', m.units, m.qty + m.step * (i % 4), 'live', 'ok', rec.id
				from days cross join rec cross join (values
					('respiratory_rate',0,'01:00:00','count/min',14.3,0.1), ('respiratory_rate',0,'03:00:00','count/min',15.1,0.1),
					('blood_oxygen_saturation',0,'02:00:00','%',96.0,0.5),
					('sleep_core',-1,'23:00:00','hr',3.5,0), ('sleep_deep',0,'02:30:00','hr',1.5,0),
					('sleep_rem',0,'04:00:00','hr',2.0,0)) m(metric,back,clock,units,qty,step)`, gridDay(last, 39), last)
			monitorLive := monitorReads(t, db, last)
			if err := db.rebuildGridRange(ctx, gridDay(today, 40), today); err != nil {
				t.Fatal(err)
			}
			if in, err := db.readStoredInputs(ctx, last); err != nil || in == nil {
				t.Fatalf("no stored inputs for %s: %v", last, err)
			}
			brief := func() string {
				t.Helper()
				b, err := db.GetHealthBriefing("ru")
				if err != nil {
					t.Fatal(err)
				}
				if b.Date != last {
					t.Fatalf("briefing date %q, want %s", b.Date, last)
				}
				if b.Sleep == nil || len(b.Sleep.Sources) != 2 {
					t.Fatalf("sleep sources not shown: %+v", b.Sleep)
				}
				if b.ReadinessExplanation != nil {
					b.ReadinessExplanation.AsOf = ""
				}
				out, _ := json.Marshal(b)
				return string(out)
			}
			before := brief()
			if stored := monitorReads(t, db, last); stored != monitorLive {
				t.Fatalf("stored monitor reads differ:\n live   %s\n stored %s", monitorLive, stored)
			}
			gridExec(t, db, `truncate metric_points, hourly_metrics, minute_metrics`)
			if after := brief(); after != before {
				t.Fatalf("briefing changed without raw tables:\n before %s\n after  %s", before, after)
			}
			if after := monitorReads(t, db, last); after != monitorLive {
				t.Fatalf("monitor reads changed without raw tables:\n before %s\n after  %s", monitorLive, after)
			}
		})
	}
}

// monitorReads is everything the health monitor, the metric screens of the night
// vitals and the sleep phase fact of the night of date read, as one text: the
// insight_day receipt, the night series with its baselines, the monitor series,
// the recorded episode and the phase fact.
func monitorReads(t *testing.T, db *DB, date string) string {
	t.Helper()
	ctx := context.Background()
	today := db.TodayContext(ctx)
	in, err := db.CollectInsightDayInputs(ctx, &health.BriefingResponse{Date: today, DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Series["hrv"]) < 30 || len(in.NightPoints["respiratory_rate"]) < 60 || len(in.NightPoints["spo2"]) < 30 || len(in.Series["wrist_temp"]) < 30 {
		t.Fatalf("receipt lost its night values: %d hrv, %d resp", len(in.Series["hrv"]), len(in.NightPoints["respiratory_rate"]))
	}
	in.PulseToday = false // daily_scores, written by the fixture after the first read
	out := []any{in}
	series, err := db.StoredNightSeriesContext(ctx, gridDay(today, 40), today)
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range []string{health.NightChannelHR, health.NightChannelHRV} {
		b := series.Baseline(date, channel)
		if b.Usability() != "" {
			t.Fatalf("%s baseline not usable: %+v", channel, b)
		}
		out = append(out, series.Observation(date, channel), b, b.ZToday(health.NightEstimatorMeanSD))
	}
	for _, key := range []string{"respiratory_rate", "spo2", "wrist_temp"} {
		p, err := db.MonitorSeries(ctx, key, gridDay(today, 13), today)
		if err != nil || len(p) < 12 {
			t.Fatalf("monitor series %s: %d points, %v", key, len(p), err)
		}
		out = append(out, p)
	}
	night, n, err := db.morningReportNight(ctx, date, date)
	if err != nil || n == nil {
		t.Fatalf("no night %s: %v", date, err)
	}
	episode, status, err := db.recordedMorningSleepEpisode(ctx, *n)
	if err != nil || episode == nil {
		t.Fatalf("no episode (%s): %v", status, err)
	}
	night.Episode = episode
	fact, ok := db.sleepPhaseReference(ctx, night, db.reportTZLocation())
	if !ok {
		t.Fatal("no sleep phase fact")
	}
	b, err := json.Marshal(append(out, episode, status, fact, fact.StoryGap))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Part 2 of work E: the inputs step reads the fresh values of a whole range at
// once. Each date's row must equal freshDayFromRaw of that date bit for bit:
// AVG with its count, the preferred-source sums (sleep cross-validation and
// the midnight-summary dedup included), steps, a zero-step date and a date
// without any point.
func TestGridFreshRangeMatchesPerDateRead(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	from, last := gridDay(today, 9), gridDay(today, 1)
	const days = `with days as (select d::date as day, (d::date - $1::date) as i from generate_series($1::date, $2::date, interval '1 day') d)`
	gridExec(t, db, days+`, rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select m.metric, day::text||' '||m.clock||' +0000', m.source, m.units, m.qty * (1 + (i % 5) * 0.137), 'live', 'ok', rec.id
		from days cross join rec cross join (values
			('heart_rate_variability','03:00:00','Apple Watch','ms',41.3),
			('heart_rate_variability','04:00:00','Apple Watch','ms',47.9),
			('resting_heart_rate','07:00:00','Apple Watch','count/min',54.1),
			('respiratory_rate','03:30:00','Apple Watch','count/min',14.7),
			('blood_oxygen_saturation','02:00:00','Apple Watch','%',96.3),
			('vo2_max','10:00:00','Apple Watch','ml/kg/min',44.2),
			('sleep_total','00:00:00','Apple Watch','hr',6.91),
			('sleep_total','02:10:00','Apple Watch','hr',0.77),
			('sleep_total','00:00:00','RingConn','hr',7.33),
			('sleep_deep','00:00:00','Apple Watch','hr',1.13),
			('sleep_rem','00:00:00','Apple Watch','hr',1.41),
			('sleep_core','00:00:00','Apple Watch','hr',4.37),
			('sleep_awake','00:00:00','Apple Watch','hr',0.31),
			('sleep_unspecified','01:00:00','iPhone','hr',0.53),
			('sleep_unspecified','01:20:00','iPhone','hr',0.29),
			('active_energy','12:00:00','Apple Watch','kcal',221.7),
			('active_energy','13:00:00','Apple Watch','kcal',97.3),
			('active_energy','12:00:00','iPhone','kcal',301.1),
			('apple_exercise_time','12:00:00','Apple Watch','min',23.0),
			('step_count','12:00:00','iPhone','count',4012.0)) m(metric,clock,source,units,qty)
		where i <> 4 and (m.metric <> 'step_count' or i <> 6)`, from, last)
	// A zero-step date: the hour is observed with no steps.
	gridExec(t, db, `insert into hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count) values ('step_count',$1,'iPhone',0,0,0,1)`, gridDay(today, 3)+" 12")
	got, err := db.readFreshRange(ctx, from, last)
	if err != nil {
		t.Fatal(err)
	}
	str := func(r *dayRow) string {
		if r == nil {
			return "nil"
		}
		b, _ := json.Marshal(freshDayToJSON(r))
		return fmt.Sprintf("%s n=%d/%d/%d/%d", b, r.hrvN, r.rhrN, r.respN, r.spo2N)
	}
	seen := 0
	for d := from; d <= last; d = gridDay(d, -1) {
		want := db.freshDayFromRaw(d)
		if want != nil {
			seen++
		}
		if a, b := str(got[d]), str(want); a != b {
			t.Fatalf("%s:\n range %s\n date  %s", d, a, b)
		}
	}
	if seen < 8 || got[gridDay(today, 5)] != nil {
		t.Fatalf("fixture lost its shape: %d dates with values, empty date %v", seen, got[gridDay(today, 5)])
	}
}
