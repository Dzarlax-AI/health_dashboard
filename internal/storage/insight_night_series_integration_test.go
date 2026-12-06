package storage

import "testing"

func TestNightWindowMetricPointsUsesTheMainSleepEpisode(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	// Both nights carry the real noon-to-noon covered interval. The window must
	// come from the main sleep episode, not from that coverage interval.
	if _, err := tx.Exec(ctx, `
		delete from completed_sleep_episode where wake_date in ('2031-03-01','2031-03-02','2031-03-03','2031-07-01','2031-08-01');
		delete from completed_night_sleep where wake_date in ('2031-03-01','2031-03-02','2031-03-03','2031-07-01','2031-08-01');
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2031-03-01',7,'watch','e','h1','complete','plausible','final','eligible',now(),'v1','2031-02-28 12:00:00+00','2031-03-01 12:00:00+00'),
		       ('2031-03-02',7,'watch','e','h2','complete','plausible','final','ineligible',now(),'v1','2031-03-01 12:00:00+00','2031-03-02 12:00:00+00'),
		       ('2031-03-03',7,'watch','e','h3','complete','plausible','final','eligible',now(),'v1','2031-03-02 12:00:00+00','2031-03-03 12:00:00+00'),
		       ('2031-07-01',8,'watch','e','h4','complete','plausible','final','eligible',now(),'v1','2031-06-30 19:00:00+00','2031-07-01 19:00:00+00'),
		       ('2031-08-01',8,'watch','e','h5','complete','plausible','final','eligible',now(),'v1','2031-07-31 19:00:00+00','2031-08-01 19:00:00+00');
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		values ('ep1','2031-03-01','2031-02-28 23:00:00+00','2031-03-01 06:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('nap1','2031-03-01','2031-03-01 13:00:00+00','2031-03-01 13:30:00+00','watch','e','h','g','complete','plausible',now()),
		       ('ep2','2031-03-02','2031-03-01 23:00:00+00','2031-03-02 06:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('stale5','2031-08-01','2031-08-01 06:00:00+00','2031-08-01 14:00:00+00','watch','old-epoch','h','g','complete','plausible',now()),
		       ('ep4','2031-07-01','2031-07-01 06:00:00+00','2031-07-01 14:00:00+00','watch','e','h','g','complete','plausible',now());
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('respiratory_rate','2031-02-28 16:00:00 +0000','watch','br',30,'live','ok'),
			('respiratory_rate','2031-02-28 23:00:00 +0000','watch','br',14,'live','ok'),
			('respiratory_rate','2031-03-01 03:00:00 +0000','watch','br',16,'live','ok'),
			('respiratory_rate','2031-03-01 04:00:00 +0100','watch','br',16,'live','ok'),
			('respiratory_rate','2031-03-01 03:00:00 +0000','phone','br',16,'live','ok'),
			('respiratory_rate','2031-03-01 03:30:00 +0000','watch','br',NULL,'live','ok'),
			('respiratory_rate','2031-03-01 03:00:00 +0100','phone','br',99,'live','suspect'),
			('respiratory_rate','2031-03-01 06:00:00 +0000','watch','br',98,'live','ok'),
			('respiratory_rate','2031-03-01 13:10:00 +0000','watch','br',31,'live','ok'),
			('blood_oxygen_saturation','2031-03-01 01:00:00 +0000','watch','%',96,'live','ok'),
			('blood_oxygen_saturation','2031-03-01 05:30:00 +0200','watch','%',94,'live','ok'),
			('respiratory_rate','2031-03-02 03:00:00 +0000','watch','br',20,'live','ok'),
			('respiratory_rate','2031-03-03 03:00:00 +0000','watch','br',20,'live','ok'),
			('respiratory_rate','2031-07-02 00:30:00 +1400','watch','br',15,'live','ok'),
			('respiratory_rate','2031-06-30 23:30:00 -0700','watch','br',17,'live','ok'),
			('respiratory_rate','2031-07-01 14:00:00 +0000','watch','br',77,'live','ok'),
			('respiratory_rate','2031-08-01 09:00:00 +0000','watch','br',55,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	got, err := unit.NightWindowMetricPoints(ctx, "2031-03-01", "2031-08-01", InsightNightRespiratoryRate, InsightNightSpO2)
	if err != nil {
		t.Fatal(err)
	}
	// Daytime readings inside the noon-to-noon coverage (16:00, the nap), the
	// episode end (06:00), suspect points, ineligible nights and nights without
	// an episode are excluded, as are NULL quantities; the episode start is
	// included. The +0000 and +0100 renderings of one watch observation count once
	// (the 16 br/min of the phone at the same instant is a distinct source). The +1400 and
	// -0700 points are inside the July night although their written calendar
	// date falls outside [wake-1, wake].
	want := []NightMetricPoint{
		{"2031-03-01", InsightNightSpO2, 96},
		{"2031-03-01", InsightNightSpO2, 94},
		{"2031-03-01", InsightNightRespiratoryRate, 14},
		{"2031-03-01", InsightNightRespiratoryRate, 16},
		{"2031-03-01", InsightNightRespiratoryRate, 16},
		{"2031-07-01", InsightNightRespiratoryRate, 17},
		{"2031-07-01", InsightNightRespiratoryRate, 15},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestNightWindowObservedAcceptsProvisionalCompletePlausibleNights(t *testing.T) {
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
		delete from completed_sleep_episode where wake_date in ('2032-03-01','2032-03-02','2032-03-03');
		delete from completed_night_sleep where wake_date in ('2032-03-01','2032-03-02','2032-03-03');
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2032-03-01',7,'watch','e','h1','complete','plausible','provisional','ineligible',now(),'v1','2032-02-29 12:00:00+00','2032-03-01 12:00:00+00'),
		       ('2032-03-02',7,'watch','e','h2','partial','plausible','provisional','ineligible',now(),'v1','2032-03-01 12:00:00+00','2032-03-02 12:00:00+00'),
		       ('2032-03-03',3,'watch','e','h3','complete','implausible','provisional','ineligible',now(),'v1','2032-03-02 12:00:00+00','2032-03-03 12:00:00+00');
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		values ('p1','2032-03-01','2032-02-29 23:00:00+00','2032-03-01 06:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('p2','2032-03-02','2032-03-01 23:00:00+00','2032-03-02 06:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('p3','2032-03-03','2032-03-02 23:00:00+00','2032-03-03 06:00:00+00','watch','e','h','g','complete','plausible',now());
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('respiratory_rate','2032-03-01 02:00:00 +0000','watch','br',15,'live','ok'),
			('respiratory_rate','2032-03-02 02:00:00 +0000','watch','br',16,'live','ok'),
			('respiratory_rate','2032-03-03 02:00:00 +0000','watch','br',17,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	strict, err := unit.NightWindowMetricPoints(ctx, "2032-03-01", "2032-03-03", InsightNightRespiratoryRate)
	if err != nil || len(strict) != 0 {
		t.Fatalf("strict (claim-eligible) reader must not see provisional nights: %+v %v", strict, err)
	}
	observed, err := unit.NightWindowObservedMetricPoints(ctx, "2032-03-01", "2032-03-03", InsightNightRespiratoryRate)
	if err != nil || len(observed) != 1 || observed[0].WakeDate != "2032-03-01" || observed[0].Value != 15 {
		t.Fatalf("only the complete plausible provisional night is observed: %+v %v", observed, err)
	}
}
