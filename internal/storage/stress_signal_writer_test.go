package storage

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestStressSignalWriterShadow(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const day = "2026-03-20"
	exec := func(sql string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into health_records (payload) values ('{}');
	insert into daily_scores (date,baseline_hr_overnight)
	select ('2026-03-20'::date-i)::text, case when i=0 then 66 else 60 end from generate_series(0,15)i;
	insert into metric_points(health_record_id,metric_name,date,source,qty,quality)
	select (select min(id) from health_records),'heart_rate',('2026-03-20'::date-i)::text||' 09:'||lpad((m*5)::text,2,'0')||':00 +0000','A',60,'ok'
	from generate_series(1,15)i cross join generate_series(0,2) m;
	insert into metric_points(health_record_id,metric_name,date,source,qty,quality)
	select (select min(id) from health_records),metric,('2026-03-20'::date-i)::text||' 05:00:00 +0000','A',
	case when i=0 then today else baseline end,'ok' from generate_series(0,15)i
	cross join (values ('wrist_temperature',35,36),('respiratory_rate',15,16)) m(metric,baseline,today);
	insert into metric_points(health_record_id,metric_name,date,source,qty,quality)
	select (select min(id) from health_records),'heart_rate',to_char(timestamp '2026-03-20' + h*interval '1 hour' + m*interval '5 minutes','YYYY-MM-DD HH24:MI:SS')||' +0000','A',69,'ok'
	from generate_series(8,15) h cross join generate_series(0,11) m;
	insert into settings(key,value) values ('energy.z_threshold','1.5') on conflict(key) do update set value=excluded.value`)
	// Pulse and HRV are the night series (S4-1): constant 60 bpm and 50 ms, tonight 66 bpm and 40 ms.
	var nights []string
	for i := 0; i <= 15; i++ {
		nights = append(nights, subtractDays(day, i))
	}
	seedNightsOn(t, db, nights...)
	for _, n := range nights {
		setNight(t, db, n, 60, 50)
	}
	setNight(t, db, day, 66, 40)
	check := func(load float64, flags ...string) {
		t.Helper()
		_, err := db.UpsertSustainedHRLoadForDate(day, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		var stored *float64
		var got []string
		if err := db.pool.QueryRow(ctx, `select sustained_hr_load,stress_flags from daily_scores where date=$1`, day).Scan(&stored, &got); err != nil {
			t.Fatal(err)
		}
		// load < 0 means a gated (unmeasured) day, stored as NULL rather than 0.
		nullWant := load < 0
		if (stored == nil) != nullWant || (stored != nil && *stored != load) || !slices.Equal(got, flags) {
			t.Fatalf("load %v flags %v; want %v, %v", stored, got, load, flags)
		}
	}
	// Stress formula 4: 12 z-hours over 8 scored hours on the 15-hour scale.
	check(22.5, "acute_stress", "sustained_load", "illness_signature", "recovery_debt")
	// Two low-coverage hours break the four-hour runs while all eight clock
	// hours still count toward the awake-window gate.
	exec(`update metric_points set quality='invalid' where metric_name='heart_rate' and substring(date,12,2) in ('11','15') and substring(date,15,2)<>'00'`)
	// 9 z-hours over the 6 hours still scored: the same mean excess, so the same load (the sum of
	// formula 3 fell from 12 to 9 only because fewer hours were covered).
	check(22.5, "acute_stress", "illness_signature", "recovery_debt")
	setNight(t, db, day, 66, 65)
	// Higher HR and HRV alone do not establish recovery.
	check(22.5, "acute_stress")
	exec(`update metric_points set quality='invalid' where metric_name='heart_rate' and substring(date,12,2)='08'`)
	setNight(t, db, day, 66, 40)
	check(-1, "stale_stress", "illness_signature", "recovery_debt")
	exec(`update metric_points set quality='invalid' where metric_name='wrist_temperature' and date like '2026-03-20%'`)
	check(-1, "stale_stress", "recovery_debt")
}
