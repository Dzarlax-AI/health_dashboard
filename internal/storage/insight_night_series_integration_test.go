package storage

import "testing"

func TestNightWindowMetricMeansUsesTheMainSleepWindow(t *testing.T) {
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
		delete from completed_night_sleep where wake_date between '2031-03-01' and '2031-03-03';
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		values ('2031-03-01',7,'watch','e','h1','complete','plausible','final','eligible',now(),'v1','2031-02-28 23:00:00+00','2031-03-01 06:00:00+00'),
		       ('2031-03-02',7,'watch','e','h2','complete','plausible','final','ineligible',now(),'v1','2031-03-01 23:00:00+00','2031-03-02 06:00:00+00'),
		       ('2031-03-03',7,'watch','e','h3','complete','plausible','final','eligible',now(),'v1',null,null);
		with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select p.*, r.id from receipt r cross join (values
			('respiratory_rate','2031-02-28 23:30:00 +0000','watch','br',14,'live','ok'),
			('respiratory_rate','2031-03-01 03:00:00 +0000','watch','br',16,'live','ok'),
			('respiratory_rate','2031-03-01 03:00:00 +0100','phone','br',99,'live','suspect'),
			('respiratory_rate','2031-03-01 12:00:00 +0000','watch','br',30,'live','ok'),
			('blood_oxygen_saturation','2031-03-01 01:00:00 +0000','watch','%',96,'live','ok'),
			('blood_oxygen_saturation','2031-03-01 05:30:00 +0200','watch','%',94,'live','ok'),
			('respiratory_rate','2031-03-02 03:00:00 +0000','watch','br',20,'live','ok'),
			('respiratory_rate','2031-03-03 03:00:00 +0000','watch','br',20,'live','ok')
		) p(metric_name,date,source,units,qty,origin,quality)`); err != nil {
		t.Fatal(err)
	}
	got, err := unit.NightWindowMetricMeans(ctx, "2031-03-01", "2031-03-03", InsightNightRespiratoryRate, InsightNightSpO2)
	if err != nil {
		t.Fatal(err)
	}
	// Rows sort by metric: SpO2 first. 96 and 94 are both inside the window
	// (05:30 +0200 is 03:30 UTC); the suspect, out-of-window, ineligible and
	// interval-less readings are all excluded.
	want := []NightMetricMean{
		{"2031-03-01", InsightNightSpO2, 95, 2},
		{"2031-03-01", InsightNightRespiratoryRate, 15, 2},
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
