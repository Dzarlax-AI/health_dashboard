package storage

import (
	"context"
	"fmt"
	"testing"
)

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
	if err != nil || len(observed) != 2 || observed[0].WakeDate != "2032-03-01" || observed[0].Value != 15 || observed[1].WakeDate != "2032-03-02" || observed[1].Value != 16 {
		t.Fatalf("plausible complete and partial provisional nights are observed, the implausible one is not: %+v %v", observed, err)
	}
}

func TestNightWindowObservedBuildsProvisionalEpisodeFromStagePoints(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	// 04-02: partial plausible, no episodes. Stage points form a short session 21:00-21:30
	// and the main session 23:00-06:00 (gap > 30 min between them).
	// 04-03: partial implausible. 04-04: partial plausible with a stored complete episode
	// narrower than its stage points (the stored window must win).
	if _, err := tx.Exec(ctx, `
		delete from completed_sleep_episode where wake_date in ('2032-04-02','2032-04-03','2032-04-04');
		delete from completed_night_sleep where wake_date in ('2032-04-02','2032-04-03','2032-04-04');
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2032-04-02',7,'watch','e','h1','partial','plausible','provisional','ineligible',now(),'v1','2032-04-01 12:00:00+00','2032-04-02 12:00:00+00'),
		       ('2032-04-03',2,'watch','e','h2','partial','implausible','provisional','ineligible',now(),'v1','2032-04-02 12:00:00+00','2032-04-03 12:00:00+00'),
		       ('2032-04-04',7,'watch','e','h3','partial','plausible','provisional','ineligible',now(),'v1','2032-04-03 12:00:00+00','2032-04-04 12:00:00+00');
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		values ('s4','2032-04-04','2032-04-04 01:00:00+00','2032-04-04 03:00:00+00','watch','e','h','g','complete','plausible',now());
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('sleep_core','2032-04-01 21:00:00 +0000','watch','hr',0.5,'live','ok'),
			('sleep_core','2032-04-01 23:00:00 +0000','watch','hr',3,'live','ok'),
			('sleep_deep','2032-04-02 02:00:00 +0000','watch','hr',2,'live','ok'),
			('sleep_rem','2032-04-02 04:00:00 +0000','watch','hr',2,'live','ok'),
			('sleep_core','2032-04-02 23:00:00 +0000','watch','hr',3,'live','ok'),
			('sleep_core','2032-04-03 23:00:00 +0000','watch','hr',3,'live','ok'),
			('sleep_core','2032-04-03 23:00:00 +0000','other','hr',3,'live','ok'),
			('respiratory_rate','2032-04-01 21:10:00 +0000','watch','br',11,'live','ok'),
			('respiratory_rate','2032-04-02 00:30:00 +0000','watch','br',14,'live','ok'),
			('respiratory_rate','2032-04-02 05:00:00 +0000','watch','br',15,'live','ok'),
			('respiratory_rate','2032-04-02 10:00:00 +0000','watch','br',20,'live','ok'),
			('blood_oxygen_saturation','2032-04-02 03:00:00 +0000','watch','%',96,'live','ok'),
			('blood_oxygen_saturation','2032-04-02 14:00:00 +0000','watch','%',90,'live','ok'),
			('respiratory_rate','2032-04-03 02:00:00 +0000','watch','br',17,'live','ok'),
			('respiratory_rate','2032-04-04 00:30:00 +0000','watch','br',12,'live','ok'),
			('respiratory_rate','2032-04-04 02:00:00 +0000','watch','br',13,'live','ok'),
			('wrist_temperature','2032-04-01 23:30:00 +0000','watch','degC',35.5,'live','ok'),
			('wrist_temperature','2032-04-02 13:00:00 +0000','watch','degC',36.9,'live','ok'),
			('wrist_temperature','2032-04-03 03:00:00 +0000','watch','degC',35.8,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	pts, err := unit.NightWindowObservedMetricPoints(ctx, "2032-04-02", "2032-04-04",
		InsightNightRespiratoryRate, InsightNightSpO2, WristTemperatureMetric)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]float64{}
	for _, p := range pts {
		got[p.WakeDate+"/"+p.Metric] = append(got[p.WakeDate+"/"+p.Metric], p.Value)
	}
	want := map[string][]float64{
		// Main session 23:00-06:00 (04-01 21:00-21:30 is a separate shorter session).
		"2032-04-02/respiratory_rate":        {14, 15},
		"2032-04-02/blood_oxygen_saturation": {96},
		// Covered interval 04-01 12:00 - 04-02 12:00 only.
		"2032-04-02/wrist_temperature": {35.5},
		// Stored episode 01:00-03:00 wins over the stage points.
		"2032-04-04/respiratory_rate": {13},
	}
	if len(got) != len(want) {
		t.Fatalf("points = %+v", got)
	}
	for k, w := range want {
		if fmt.Sprint(got[k]) != fmt.Sprint(w) {
			t.Fatalf("%s = %v, want %v (all %+v)", k, got[k], w, got)
		}
	}
	strict, err := unit.NightWindowMetricPoints(ctx, "2032-04-02", "2032-04-04",
		InsightNightRespiratoryRate, InsightNightSpO2, WristTemperatureMetric)
	if err != nil || len(strict) != 0 {
		t.Fatalf("claim-eligible path must still reject partial nights: %+v %v", strict, err)
	}
}

// The watch owns a complete night, but the app sent the ring's episode: the night
// is read from the watch's stages, and SpO2 comes from the watch alone.
func TestNightWindowReadsTheOwnerWhenEpisodesAreAnotherSources(t *testing.T) {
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
		delete from completed_sleep_episode where wake_date = '2032-06-02';
		delete from completed_night_sleep where wake_date = '2032-06-02';
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2032-06-02',7,'Apple Watch','e','h1','complete','plausible','final','eligible',now(),'v1','2032-06-01 12:00:00+00','2032-06-02 12:00:00+00');
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		values ('r1','2032-06-02','2032-06-01 22:00:00+00','2032-06-02 08:00:00+00','RingConn','e','h','g','complete','plausible',now());
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('sleep_core','2032-06-01 23:00:00 +0000','Apple Watch','hr',4,'live','ok'),
			('sleep_deep','2032-06-02 03:00:00 +0000','Apple Watch','hr',3,'live','ok'),
			('sleep_core','2032-06-01 22:00:00 +0000','RingConn','hr',10,'live','ok'),
			('respiratory_rate','2032-06-01 22:30:00 +0000','Apple Watch','br',11,'live','ok'),
			('respiratory_rate','2032-06-02 01:00:00 +0000','Apple Watch','br',14,'live','ok'),
			('blood_oxygen_saturation','2032-06-02 01:00:00 +0000','Apple Watch','%',95,'live','ok'),
			('blood_oxygen_saturation','2032-06-02 02:00:00 +0000','RingConn','%',98,'live','ok'),
			('blood_oxygen_saturation','2032-06-02 04:00:00 +0000','RingConn','%',99,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	pts, err := unit.NightWindowObservedMetricPoints(ctx, "2032-06-02", "2032-06-02", InsightNightRespiratoryRate, InsightNightSpO2)
	if err != nil {
		t.Fatal(err)
	}
	want := []NightMetricPoint{{"2032-06-02", InsightNightSpO2, 95}, {"2032-06-02", InsightNightRespiratoryRate, 14}}
	if fmt.Sprint(pts) != fmt.Sprint(want) {
		t.Fatalf("points = %+v, want %+v", pts, want)
	}
	if pts, err = unit.NightWindowMetricPoints(ctx, "2032-06-02", "2032-06-02", InsightNightRespiratoryRate, InsightNightSpO2); err != nil || fmt.Sprint(pts) != fmt.Sprint(want) {
		t.Fatalf("finalized points = %+v, %v", pts, err)
	}
	// An unfinished episode of the other source is no reason to read the stages.
	if _, err := tx.Exec(ctx, `update completed_sleep_episode set capture_state='partial' where wake_date='2032-06-02'`); err != nil {
		t.Fatal(err)
	}
	if pts, err = unit.NightWindowObservedMetricPoints(ctx, "2032-06-02", "2032-06-02", InsightNightRespiratoryRate); err != nil || len(pts) != 0 {
		t.Fatalf("partial foreign episode: %+v, %v", pts, err)
	}
}

// A night is stored in parts split by short awakenings. The window is the whole
// session, not its longest part; a part more than 30 minutes away is another
// session, even when it is the longest single part.
func TestNightWindowJoinsThePartsOfTheNight(t *testing.T) {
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
		delete from completed_sleep_episode where wake_date in ('2032-05-02','2032-05-03');
		delete from completed_night_sleep where wake_date in ('2032-05-02','2032-05-03');
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2032-05-02',7,'watch','e','h1','complete','plausible','final','eligible',now(),'v1','2032-05-01 12:00:00+00','2032-05-02 12:00:00+00'),
		       ('2032-05-03',7,'watch','e','h2','complete','plausible','final','eligible',now(),'v1','2032-05-02 12:00:00+00','2032-05-03 12:00:00+00');
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		values -- 05-02: 23:00-06:30 in four parts; the last gap is exactly 30 minutes, the nap is 31 minutes away.
		       ('a1','2032-05-02','2032-05-01 23:00:00+00','2032-05-02 00:30:00+00','watch','e','h','g','complete','plausible',now()),
		       ('a2','2032-05-02','2032-05-02 00:31:00+00','2032-05-02 03:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('a3','2032-05-02','2032-05-02 03:05:00+00','2032-05-02 05:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('a4','2032-05-02','2032-05-02 05:30:00+00','2032-05-02 06:30:00+00','watch','e','h','g','complete','plausible',now()),
		       ('a5','2032-05-02','2032-05-02 07:01:00+00','2032-05-02 08:00:00+00','watch','e','h','g','complete','plausible',now()),
		       -- 05-03: the longest single part (19:00-21:30) is an evening sleep, the night is longer in two parts.
		       ('b0','2032-05-03','2032-05-02 19:00:00+00','2032-05-02 21:30:00+00','watch','e','h','g','complete','plausible',now()),
		       ('b1','2032-05-03','2032-05-03 00:00:00+00','2032-05-03 02:00:00+00','watch','e','h','g','complete','plausible',now()),
		       ('b2','2032-05-03','2032-05-03 02:02:00+00','2032-05-03 04:00:00+00','watch','e','h','g','complete','plausible',now());
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('blood_oxygen_saturation','2032-05-01 22:59:00 +0000','watch','%',90,'live','ok'),
			('blood_oxygen_saturation','2032-05-01 23:00:00 +0000','watch','%',95,'live','ok'),
			('blood_oxygen_saturation','2032-05-02 01:00:00 +0000','watch','%',96,'live','ok'),
			('blood_oxygen_saturation','2032-05-02 03:02:00 +0000','watch','%',97,'live','ok'),
			('blood_oxygen_saturation','2032-05-02 06:29:00 +0000','watch','%',98,'live','ok'),
			('blood_oxygen_saturation','2032-05-02 06:30:00 +0000','watch','%',91,'live','ok'),
			('blood_oxygen_saturation','2032-05-02 07:30:00 +0000','watch','%',92,'live','ok'),
			('blood_oxygen_saturation','2032-05-02 20:00:00 +0000','watch','%',93,'live','ok'),
			('blood_oxygen_saturation','2032-05-03 00:30:00 +0000','watch','%',96,'live','ok'),
			('blood_oxygen_saturation','2032-05-03 03:30:00 +0000','watch','%',97,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	want := []NightMetricPoint{
		{"2032-05-02", InsightNightSpO2, 95}, {"2032-05-02", InsightNightSpO2, 96},
		{"2032-05-02", InsightNightSpO2, 97}, {"2032-05-02", InsightNightSpO2, 98},
		{"2032-05-03", InsightNightSpO2, 96}, {"2032-05-03", InsightNightSpO2, 97},
	}
	for name, read := range map[string]func(context.Context, string, string, ...string) ([]NightMetricPoint, error){
		"finalized": unit.NightWindowMetricPoints, "observed": unit.NightWindowObservedMetricPoints,
	} {
		got, err := read(ctx, "2032-05-02", "2032-05-03", InsightNightSpO2)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}
