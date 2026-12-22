package storage

import (
	"context"
	"testing"
)

func TestOxygenLowLevelComparesADeviceWithItself(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	day := "2026-05-20"
	insert := func(date, source string, n, low int, value float64) {
		t.Helper()
		gridExec(t, db, `with receipt as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
			insert into metric_points(metric_name,units,date,qty,source,quality,health_record_id)
			select 'blood_oxygen_saturation','%',$1||' '||lpad((i/2)::text,2,'0')||':'||case when i%2=0 then '00' else '30' end||':00 +0000',
			       case when i < $4::int then $5::float8 else 96 end,$2,'ok',receipt.id from receipt, generate_series(0,$3::int-1) i`, date, source, n, low, value)
	}
	level := func() string {
		t.Helper()
		got, err := db.oxygenLowLevel(ctx, day)
		if err != nil || got == nil {
			t.Fatalf("level: %v %v", got, err)
		}
		return *got
	}
	insert(day, "Apple Watch", 20, 2, 93)
	if got := level(); got != "" {
		t.Fatalf("no history says nothing, got %q", got)
	}
	for i := 1; i <= 10; i++ {
		insert(subtractDays(day, i), "Apple Watch", 20, 2, 93)
	}
	if got := level(); got != "" {
		t.Fatalf("the usual two low readings are no sign, got %q", got)
	}
	gridExec(t, db, `delete from metric_points where substring(date,1,10)=$1`, day)
	insert(day, "Apple Watch", 20, 6, 93)
	if got := level(); got != "mild" {
		t.Fatalf("three times the usual share: %q", got)
	}
	gridExec(t, db, `delete from metric_points where substring(date,1,10)=$1`, day)
	insert(day, "Apple Watch", 20, 3, 91)
	insert(day, "RingConn", 20, 20, 93) // a new device has no usual share yet
	if got := level(); got != "strong" {
		t.Fatalf("three readings under 92: %q", got)
	}
	in, err := db.buildIllnessEvidenceInput(ctx, day, nil, nil)
	if err != nil || in.SpO2LowLevel == nil || *in.SpO2LowLevel != "strong" {
		t.Fatalf("illness evidence: %+v %v", in.SpO2LowLevel, err)
	}
	if doc := in.SignalsDoc(); doc.Cluster == nil || doc.Cluster.Level == nil {
		t.Fatalf("signals doc lost the level: %+v", doc.Cluster)
	}
}
