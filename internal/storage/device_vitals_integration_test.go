package storage

import (
	"context"
	"testing"
)

func TestOneDeviceKeepsTheLatestNightsDevice(t *testing.T) {
	nights := []deviceVital{
		{"2026-03-01", "Watch", 15, true}, {"2026-03-01", "Ring", 18, false},
		{"2026-03-02", "Ring", 18.5, true},
		{"2026-03-03", "Ring", 18.1, true}, {"2026-03-03", "Watch", 15.2, false},
	}
	got := oneDevice(nights)
	if len(got) != 3 || got[0].Value != 18 || got[1].Value != 18.5 || got[2].Value != 18.1 {
		t.Fatalf("nights of the ring: %+v", got)
	}
	if got = oneDevice(nights[:2]); len(got) != 1 || got[0].Value != 15 {
		t.Fatalf("nights of the watch: %+v", got)
	}
	if got = oneDevice(nil); got != nil {
		t.Fatalf("no nights: %+v", got)
	}
}

// A change of device is not a shift of the person: every vital of a receipt and
// every resting heart rate of a briefing window comes from one device.
func TestVitalsAreReadFromOneDevice(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const first, last, change = "2026-01-01", "2026-03-10", "2026-03-06"
	const v = `insert into grid_device_nights (date, channel, source, epoch, value, n, provisional, rule_version, computed_at)
		select to_char(d,'YYYY-MM-DD'), $1, $2, 'e1', $3::float8, 30, false, $6, now()
		from generate_series($4::date, $5::date, interval '1 day') d`
	for _, s := range []struct {
		channel, source string
		value           float64
		from, to        string
	}{
		{"hr", "Apple Watch", 60, first, "2026-03-05"}, {"hrv", "Apple Watch", 40, first, "2026-03-05"}, {"sleep", "Apple Watch", 7, first, "2026-03-05"},
		{"resp", "Apple Watch", 15, first, "2026-03-05"}, {"wrist", "Apple Watch", 36, first, "2026-03-05"},
		{"hr", "RingConn", 50, "2026-02-20", last}, {"sleep", "RingConn", 7, "2026-02-20", last}, {"resp", "RingConn", 19, "2026-02-20", last},
	} {
		gridExec(t, db, v, s.channel, s.source, s.value, s.from, s.to, deviceNightsRuleVersion)
	}
	rebuildLead(t, db, first, last)

	vitals, ok, err := db.deviceVitals(ctx, "2026-01-25", last, nightChannelResp, nightChannelWrist)
	if err != nil || !ok {
		t.Fatalf("device vitals: %v %v", ok, err)
	}
	resp := oneDevice(vitals[nightChannelResp])
	if len(resp) != 19 {
		t.Fatalf("ring nights %d, want the 19 it recorded, those the watch led included", len(resp))
	}
	for _, n := range resp {
		if n.Source != "RingConn" || n.Value != 19 {
			t.Fatalf("breathing of another device: %+v", n)
		}
	}
	// The ring has no temperature: the watch's own nights stay, nothing is mixed in.
	if wrist := oneDevice(vitals[nightChannelWrist]); len(wrist) != 40 || wrist[39].Date != "2026-03-05" {
		t.Fatalf("temperature nights: %d", len(wrist))
	}

	series, err := db.MonitorSeries(ctx, "respiratory_rate", "2026-03-04", last)
	if err != nil || len(series) != 7 || series[0].Value != 15 || series[6].Value != 19 {
		t.Fatalf("history shows the device each night is read from: %+v %v", series, err)
	}

	gridExec(t, db, `insert into hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
		select 'resting_heart_rate', to_char(d,'YYYY-MM-DD')||' 03', s, q, q, q, 1
		from generate_series('2026-02-20'::date, $1::date, interval '1 day') d
		cross join (values ('Apple Watch', 63::float8), ('RingConn', 48)) x(s, q)
		where s = 'RingConn' or d < $2::date`, last, change)
	served := 63.0
	rows := []dailyScoreRow{{date: last}, {date: "2026-03-07"}, {date: "2026-03-05", rhr: &served}, {date: "2026-02-25", rhr: &served}, {date: "2026-02-01", rhr: &served}}
	if err := db.oneDeviceRestingHR(ctx, rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows[:4] {
		if r.rhr == nil || *r.rhr != 48 {
			t.Fatalf("%s: resting heart rate %v, want the ring's 48", r.date, r.rhr)
		}
	}
	gridExec(t, db, `delete from hourly_metrics where metric_name='resting_heart_rate' and source='RingConn'`)
	rows = []dailyScoreRow{{date: "2026-03-05", rhr: &served}, {date: "2026-02-01", rhr: &served}}
	if err := db.oneDeviceRestingHR(ctx, rows); err != nil || rows[0].rhr != &served || rows[1].rhr != &served {
		t.Fatalf("a window of one device changed: %+v %v", rows, err)
	}
}
