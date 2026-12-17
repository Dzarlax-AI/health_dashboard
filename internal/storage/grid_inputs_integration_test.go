package storage

import (
	"context"
	"encoding/json"
	"testing"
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
			gridExec(t, db, `truncate metric_points, hourly_metrics, minute_metrics`)
			if after := brief(); after != before {
				t.Fatalf("briefing changed without raw tables:\n before %s\n after  %s", before, after)
			}
		})
	}
}
