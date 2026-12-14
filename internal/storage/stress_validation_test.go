package storage

import (
	"testing"
	"time"
)

func TestStressValidationDateRangeUsesInclusiveWindow(t *testing.T) {
	asOf := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	from, to := stressValidationDateRange(asOf, 30)
	if from != "2026-05-02" || to != "2026-05-31" {
		t.Fatalf("30-day range = %s..%s, want 2026-05-02..2026-05-31", from, to)
	}

	from, to = stressValidationDateRange(asOf, 7)
	if from != "2026-05-25" || to != "2026-05-31" {
		t.Fatalf("7-day range = %s..%s, want 2026-05-25..2026-05-31", from, to)
	}
}

func TestStressSleepDistinctVotes(t *testing.T) {
	var pairs []validationPair
	for i := 1; i <= 25; i++ {
		load, awake, total := float64(i), float64(i)/30, 8.0
		pairs = append(pairs, validationPair{Load: &load, SleepAwake: &awake, SleepTotal: &total})
	}
	r := computeSleepChannel(pairs)
	if r.AgreementVotes != 1 || r.AwakeR == nil || r.OnsetLatencyR != nil {
		t.Fatalf("awake counted twice: %+v", r)
	}
	for i := range pairs {
		deep := 2.0 - *pairs[i].SleepAwake
		pairs[i].SleepDeep = &deep
	}
	if r := computeSleepChannel(pairs); r.AgreementVotes != 2 {
		t.Fatalf("distinct signals: %+v", r)
	}
	if r := computeSleepChannel([]validationPair{{Load: pairs[0].Load}}); r.N != 0 {
		t.Fatal("missing sleep counted as evidence")
	}
}

func TestStressValidationFollowingNight(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	_, err := db.pool.Exec(ctx, `
 insert into daily_scores(date,sustained_hr_load,sleep_awake,sleep_total,sleep_deep) values
 ('2036-12-31',1,1,6,1),('2037-01-01',2,2,8,3);
 with receipt as (insert into health_records(payload) values('{}') returning id)
 insert into metric_points(health_record_id,metric_name,date,qty,source)
 select id,'heart_rate_variability',d,v,'test' from receipt cross join (values
 ('2036-12-31 22:59:00',200),('2036-12-31 23:00:00',20),('2037-01-01 08:59:00',40),
 ('2037-01-01 09:00:00',250),('2037-01-01 23:01:00',100)) points(d,v)`)
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.fetchValidationPairs(ctx, "2036-12-31", "2037-01-01")
	if err != nil || len(p) != 2 {
		t.Fatalf("pairs=%d err=%v", len(p), err)
	}
	first := p[0]
	if first.SleepAwake == nil || *first.SleepAwake != 2 || first.SleepTotal == nil || *first.SleepTotal != 8 || first.SleepDeep == nil || *first.SleepDeep != 3 || first.HRVNext == nil || *first.HRVNext != 30 {
		t.Fatal("load did not match following night")
	}
	if p[1].SleepTotal != nil || p[1].SleepAwake != nil || p[1].SleepDeep != nil || p[1].HRVNext == nil || *p[1].HRVNext != 100 {
		t.Fatal("missing night or HRV crossed a date boundary")
	}
}
