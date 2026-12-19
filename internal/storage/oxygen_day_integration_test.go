package storage

import (
	"testing"
)

func TestOxygenDayReadsAwakeReadingsAndRepeatedLows(t *testing.T) {
	t.Setenv("REPORT_TZ", "Europe/Belgrade")
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	// 06-02: a night in two parts until 05:30 UTC, then a nap at noon.
	// 06-03: no night at all. 06-04: one low reading, 06-05: three below 92.
	if _, err := tx.Exec(ctx, `
		delete from settings where key='timezone';
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2032-06-02',7,'watch','e','h1','complete','plausible','provisional','ineligible',now(),'v1','2032-06-01 10:00:00+00','2032-06-02 10:00:00+00');
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		values ('ox1','2032-06-02','2032-06-01 22:00:00+00','2032-06-02 02:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('ox2','2032-06-02','2032-06-02 02:05:00+00','2032-06-02 05:30:00+00','watch','e','h','g','complete','plausible',now());
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('blood_oxygen_saturation','2032-06-02 03:00:00 +0200','watch','%',93,'live','ok'),
			('blood_oxygen_saturation','2032-06-02 07:29:00 +0200','watch','%',93,'live','ok'),
			('blood_oxygen_saturation','2032-06-02 09:15:00 +0200','watch','%',97,'live','ok'),
			('blood_oxygen_saturation','2032-06-02 14:10:00 +0200','watch','%',95,'live','ok'),
			('blood_oxygen_saturation','2032-06-02 18:00:00 +0200','watch','%',80,'live','suspect'),
			('sleep_core','2032-06-02 14:00:00 +0200','watch','hr',0.5,'live','ok'),
			('blood_oxygen_saturation','2032-06-03 05:00:00 +0200','watch','%',96,'live','ok'),
			('blood_oxygen_saturation','2032-06-04 12:00:00 +0200','watch','%',93,'live','ok'),
			('blood_oxygen_saturation','2032-06-05 12:00:00 +0200','watch','%',91,'live','ok'),
			('blood_oxygen_saturation','2032-06-05 12:05:00 +0200','watch','%',90,'live','ok'),
			('blood_oxygen_saturation','2032-06-05 12:10:00 +0000','watch','%',91,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	seven := 7 * 60
	for _, tc := range []struct {
		name, date, at string
		wake           *int
		value          float64
		low, count     int
	}{
		{"after the night, outside the nap", "2032-06-02", "09:15", nil, 97, 94, 2},
		{"no night and no usual wake time", "2032-06-03", "", nil, 0, 0, 0},
		{"no night, before the usual wake time", "2032-06-03", "", &seven, 0, 0, 0},
		{"one low reading is not repeated", "2032-06-04", "12:00", &seven, 93, 0, 0},
		{"three below 92, the last written in UTC", "2032-06-05", "14:10", &seven, 91, 92, 3},
		{"no readings", "2032-06-06", "", &seven, 0, 0, 0},
	} {
		got, err := unit.OxygenDay(ctx, tc.date, tc.wake)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if (got.Value == nil) != (tc.at == "") || got.Value != nil && (*got.Value != tc.value || got.At.Format("15:04") != tc.at) {
			t.Errorf("%s: value %v at %v", tc.name, got.Value, got.At)
		}
		if (got.LowCount == nil) != (tc.count == 0) || got.LowCount != nil && (*got.LowCount != tc.count || *got.LowThreshold != tc.low) {
			t.Errorf("%s: low %v %v", tc.name, got.LowThreshold, got.LowCount)
		}
	}
}
