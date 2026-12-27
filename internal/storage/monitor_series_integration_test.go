package storage

import (
	"reflect"
	"testing"
)

func TestMonitorSeriesReadsTheMonitorsOwnBasis(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	if _, err := tx.Exec(ctx, `
		delete from daily_scores where date in ('2033-03-01','2033-03-02','2033-03-03');
		delete from completed_sleep_episode where wake_date in ('2033-03-01','2033-03-02','2033-03-03');
		delete from completed_night_sleep where wake_date in ('2033-03-01','2033-03-02','2033-03-03');
		insert into daily_scores(date,rhr_avg,hrv_avg) values ('2033-03-01',60.5,40),('2033-03-02',NULL,0),('2033-03-03',62,45);
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'heart_rate', to_char(ts,'YYYY-MM-DD HH24:MI:SS')||' +0000', 'watch', 'count/min', 55, 'live', 'ok', r.id
		from receipt r cross join generate_series(timestamp '2033-02-28 23:05', timestamp '2033-03-01 05:55', interval '5 minutes') ts
		union all
		select 'heart_rate_variability', '2033-03-01 0'||h||':00:00 +0000', 'watch', 'ms', 48, 'live', 'ok', r.id
		from receipt r cross join generate_series(1,4) h;
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2033-03-01',7,'watch','e','h1','complete','plausible','provisional','ineligible',now(),'v1','2033-02-28 12:00:00+00','2033-03-01 12:00:00+00'),
		       ('2033-03-02',7,'watch','e','h2','complete','plausible','provisional','ineligible',now(),'v1','2033-03-01 12:00:00+00','2033-03-02 12:00:00+00');
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		values ('m1','2033-03-01','2033-02-28 23:00:00+00','2033-03-01 06:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('m2','2033-03-02','2033-03-01 23:00:00+00','2033-03-02 06:00:00+00','watch','e','h','g','complete','plausible',now());
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('respiratory_rate','2033-03-01 02:00:00 +0000','watch','br',14,'live','ok'),
			('respiratory_rate','2033-03-01 04:00:00 +0000','watch','br',17,'live','ok'),
			('respiratory_rate','2033-03-01 13:00:00 +0000','watch','br',40,'live','ok'),
			('blood_oxygen_saturation','2033-03-01 03:00:00 +0000','watch','%',96,'live','ok'),
			('blood_oxygen_saturation','2033-03-01 05:00:00 +0000','watch','%',94,'live','ok'),
			('wrist_temperature','2033-03-01 01:00:00 +0000','watch','degC',35.5,'live','ok'),
			('wrist_temperature','2033-03-01 05:00:00 +0000','watch','degC',35.75,'live','ok'),
			-- Apple stamps the night's sample at the start of the sleep period,
			-- before the main episode (23:00): it still belongs to wake date 03-02.
			('wrist_temperature','2033-03-01 21:00:00 +0000','watch','degC',36.25,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		key  string
		want []MonitorSeriesPoint
	}{
		// Overnight mean of the main-sleep window only: the 13:00 reading is left out.
		{"respiratory_rate", []MonitorSeriesPoint{{"2033-03-01", 15.5}}},
		{"spo2", []MonitorSeriesPoint{{"2033-03-01", 95}}},
		// The last sample of the night's noon-to-noon window, even one stamped
		// before the main episode starts.
		{"wrist_temp", []MonitorSeriesPoint{{"2033-03-01", 35.75}, {"2033-03-02", 36.25}}},
		// The night's values, not the daily_scores ones; a night without readings
		// has no point, never 0.
		{"resting_hr", []MonitorSeriesPoint{{"2033-03-01", 55}}},
		{"hrv", []MonitorSeriesPoint{{"2033-03-01", 48}}},
	}
	for _, c := range cases {
		got, err := unit.MonitorSeries(ctx, c.key, "2033-03-01", "2033-03-03")
		if err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.key, got, c.want)
		}
	}
	// Someone without any night value is shown the day's own ones; one night value anywhere
	// and the two metrics never share a chart.
	if _, err := tx.Exec(ctx, `delete from grid_device_nights`); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]MonitorSeriesPoint{{{"2033-03-03", 62}}, nil} {
		got, err := unit.MonitorSeries(ctx, "resting_hr", "2033-03-02", "2033-03-03")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("nights without a value: got %+v, want %+v (%v)", got, want, err)
		}
		if _, err := tx.Exec(ctx, `insert into grid_device_nights(date,channel,source,epoch,window_source,value,n,quality,provisional,rule_version,computed_at)
			values ('2033-01-01','hr','watch','e','watch',55,80,'staged',false,1,now()) on conflict do nothing`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := unit.MonitorSeries(ctx, "sleep_duration", "2033-03-01", "2033-03-03"); err == nil {
		t.Error("unknown key must fail")
	}
}
