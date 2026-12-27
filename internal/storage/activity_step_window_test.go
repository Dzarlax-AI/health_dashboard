package storage

import (
	"testing"
	"time"
)

func TestStepActivityComparisonThroughObservedHour(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	_, err := db.pool.Exec(ctx, `
 insert into hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
 select 'step_count',to_char(d,'YYYY-MM-DD')||hh,'Apple Watch',v,v,v,1
 from generate_series(date '2036-12-28',date '2037-01-09',interval '1 day') d
 cross join (values (' 08:00',100),(' 10:00',100),(' 18:00',800)) t(hh,v)
 where (d::date <> date '2037-01-09' or hh=' 08:00')
 and (d::date <> date '2037-01-08' or hh=' 18:00')`)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2037, 1, 9, 12, 0, 0, 0, time.UTC)
	got, hour, err := db.StepActivityComparisonWindow(ctx, day)
	if hour != "08" {
		t.Fatalf("unexpected hour %q", hour)
	}
	if err != nil || got == nil || got.Value != 100 || got.PctOfUsual != 100 || got.BaselineDays != 11 || got.BaselineAvg != 100 || got.Date != "2037-01-09" {
		t.Fatalf("partial comparison: %+v %v", got, err)
	}
	got, err = db.StepActivityComparison(ctx, day.AddDate(0, 0, 1))
	if err != nil || got == nil || got.BaselineDays != 12 || got.BaselineAvg != 1000 || got.Date != "2037-01-09" {
		t.Fatalf("previous day: %+v %v", got, err)
	}
}
