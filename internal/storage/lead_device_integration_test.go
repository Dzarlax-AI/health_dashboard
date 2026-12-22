package storage

import (
	"context"
	"math"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

// seedDeviceNights stores a usable row per channel for every date of from..to.
func seedDeviceNights(t *testing.T, db *DB, source, from, to string, channels ...string) {
	t.Helper()
	gridExec(t, db, `insert into grid_device_nights (date, channel, source, epoch, value, provisional, rule_version, computed_at)
		select to_char(d,'YYYY-MM-DD'), c, $1, 'e1', 50 + (extract(doy from d)::int * 7) % 11, false, 1, now()
		from generate_series($2::date, $3::date, interval '1 day') d cross join unnest($4::text[]) c`, source, from, to, channels)
}

func rebuildLead(t *testing.T, db *DB, from, to string) {
	t.Helper()
	gridExec(t, db, `delete from grid_lead_device where date between $1 and $2`, from, to)
	if err := db.rebuildDeviceNormsAndLead(context.Background(), from, to); err != nil {
		t.Fatal(err)
	}
}

// leadChanges lists the dates on which the lead of a role changed.
func leadChanges(t *testing.T, db *DB, role string) string {
	t.Helper()
	var got string
	if err := db.pool.QueryRow(t.Context(), `select coalesce(string_agg(date||' '||source||' '||reason, ', ' order by date),'') from (
		select *, lag(source) over (order by date) as before from grid_lead_device where role=$1) l where source is distinct from before`, role).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLeadDevice(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch, ring, phone = "Apple Watch", "RingConn", "Someone’s iPhone"
	// The phone keeps a sleep schedule all along. The watch comes on 10 January
	// and measures HRV, the ring joins on 1 February and measures more nights.
	seedDeviceNights(t, db, phone, "2026-01-01", "2026-07-31", "sleep")
	seedDeviceNights(t, db, watch, "2026-01-10", "2026-04-10", "sleep", "hr", "hrv", "rhr")
	seedDeviceNights(t, db, watch, "2026-06-01", "2026-07-31", "sleep", "hr", "hrv", "rhr")
	seedDeviceNights(t, db, ring, "2026-02-01", "2026-07-31", "sleep", "hr", "resp", "spo2", "rhr")
	// Two weeks without the watch change nothing.
	gridExec(t, db, `delete from grid_device_nights where source=$1 and date between '2026-03-10' and '2026-03-23'`, watch)
	// An unusable night does not count.
	gridExec(t, db, `update grid_device_nights set reason='ambiguous_segment' where source=$1 and date='2026-01-10'`, watch)
	gridExec(t, db, `delete from grid_device_nights where source=$1 and date='2026-01-10' and channel<>'sleep'`, watch)
	rebuildLead(t, db, "2026-01-01", "2026-07-31")

	// The watch is off from 11 April: on 25 April it has 13 of the ring's 28 nights,
	// the third such date is the 27th. It is back on 1 June and has 14 on the 14th.
	// The phone has no resting heart rate, so it never leads the day.
	night := leadChanges(t, db, "night")
	if want := "2026-01-01 " + phone + " only_device, 2026-01-11 Apple Watch only_device, 2026-04-27 RingConn leads, 2026-06-16 Apple Watch leads"; night != want {
		t.Fatalf("night lead:\n%s\nwant\n%s", night, want)
	}
	if day := leadChanges(t, db, "day"); day != strings.SplitN(night, ", ", 2)[1] {
		t.Fatalf("day lead: %s", day)
	}

	dump := func() (got string) {
		if err := db.pool.QueryRow(t.Context(), `select md5(string_agg(x,'|' order by x)) from (
			select (to_jsonb(l)-'computed_at')::text x from grid_lead_device l
			union all select (to_jsonb(n)-'computed_at')::text from grid_device_nights n) r`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	whole := dump()
	for d := "2026-04-20"; d <= "2026-06-20"; d = addDaysText(d, 1) {
		rebuildLead(t, db, d, d)
	}
	if dump() != whole {
		t.Fatal("day by day differs from the whole range")
	}

	// The person's choice wins at night while that device measures, and the
	// automatic choice goes on under it.
	gridExec(t, db, `insert into settings(key,value,updated_at) values($1,$2,'') on conflict (key) do update set value=excluded.value`, PreferredSleepSourceSetting, ring)
	rebuildLead(t, db, "2026-07-01", "2026-07-31")
	var source, reason, auto string
	if err := db.pool.QueryRow(t.Context(), `select source, reason, auto_source from grid_lead_device where date='2026-07-31' and role='night'`).Scan(&source, &reason, &auto); err != nil || source != ring || reason != "manual" || auto != watch {
		t.Fatalf("manual night: %q %q %q %v", source, reason, auto, err)
	}
	if err := db.pool.QueryRow(t.Context(), `select source from grid_lead_device where date='2026-07-31' and role='day'`).Scan(&source); err != nil || source != watch {
		t.Fatalf("the night choice moved the day: %q %v", source, err)
	}
	gridExec(t, db, `update settings set value='Lost watch' where key=$1`, PreferredSleepSourceSetting)
	rebuildLead(t, db, "2026-07-01", "2026-07-31")
	if dump() != whole {
		t.Fatal("a chosen device without nights changed the lead")
	}
}

// Months without data keep the lead and do not join the dates another device was
// ahead before them to the date it comes back.
func TestLeadDeviceAfterSilence(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedDeviceNights(t, db, "Apple Watch", "2026-01-01", "2026-01-02", "sleep")
	seedDeviceNights(t, db, "RingConn", "2026-01-03", "2026-01-04", "sleep")
	seedDeviceNights(t, db, "RingConn", "2026-06-01", "2026-06-05", "sleep")
	rebuildLead(t, db, "2026-01-01", "2026-06-05")
	if got, want := leadChanges(t, db, "night"), "2026-01-01 Apple Watch only_device, 2026-06-03 RingConn only_device"; got != want {
		t.Fatalf("night lead: %s, want %s", got, want)
	}
}

// The stored norm of a device is the baseline today's readers compute for a
// person who wears only that device, and it grows while another device leads.
func TestDeviceNorm(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const first, last = "2026-01-01", "2026-03-31"
	seedDeviceNights(t, db, "Apple Watch", first, last, "hr", "hrv", "sleep")
	seedDeviceNights(t, db, "RingConn", first, last, "hr")
	// Gaps make warming and stale windows; an epoch starts the norm again; a flat
	// stretch reaches the spread floor; an unusable night has no part in a norm.
	gridExec(t, db, `delete from grid_device_nights where source='Apple Watch' and (date between '2026-01-20' and '2026-02-08' or extract(dow from date::date)=2)`)
	gridExec(t, db, `update grid_device_nights set epoch='e2' where date >= '2026-03-20'`)
	gridExec(t, db, `update grid_device_nights set value=52 where source='RingConn' and date < '2026-02-01'`)
	gridExec(t, db, `update grid_device_nights set value=2, reason='sleep_outlier' where channel='sleep' and date='2026-03-01'`)
	rebuildLead(t, db, first, last)

	rows, err := db.pool.Query(t.Context(), `select date, channel, source, epoch, value, norm_nights, norm_fresh, norm_mean, norm_sd, coalesce(norm_reason,'')
		from grid_device_nights where channel in ('hr','hrv') order by date`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type stored struct {
		n, fresh int
		mean, sd *float64
		reason   string
		night    health.NightObservation
	}
	series, reasons := map[string][]stored{}, map[string]int{}
	for rows.Next() {
		var s stored
		if err := rows.Scan(&s.night.Date, &s.night.Channel, &s.night.Source, &s.night.Epoch, &s.night.Value, &s.n, &s.fresh, &s.mean, &s.sd, &s.reason); err != nil {
			t.Fatal(err)
		}
		series[s.night.Channel+s.night.Source] = append(series[s.night.Channel+s.night.Source], s)
		reasons[s.reason]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(series) != 3 || reasons[""] == 0 || reasons[health.NightBaselineCohortWarming] == 0 || reasons[health.NightBaselineStale] == 0 {
		t.Fatalf("series %d, reasons %v", len(series), reasons)
	}
	for name, nights := range series {
		var obs []health.NightObservation
		for _, s := range nights {
			obs = append(obs, s.night)
		}
		for _, s := range nights {
			want := health.BuildNightBaseline(s.night.Channel, s.night.Date, obs)
			if s.n != want.N || s.fresh != want.Fresh || s.reason != want.Usability() {
				t.Fatalf("%s %s: n %d fresh %d %q, want %d %d %q", name, s.night.Date, s.n, s.fresh, s.reason, want.N, want.Fresh, want.Usability())
			}
			if want.N >= 7 && (math.Abs(*s.mean-want.Mean) > 1e-12 || math.Abs(*s.sd-want.SD) > 1e-12) || want.N < 7 && s.sd != nil {
				t.Fatalf("%s %s: mean %v sd %v, want %v %v", name, s.night.Date, s.mean, s.sd, want.Mean, want.SD)
			}
		}
	}
	var bad int
	if err := db.pool.QueryRow(t.Context(), `select count(*) from grid_device_nights where date='2026-03-01' and channel='sleep' and norm_nights is not null
		or date='2026-03-10' and channel='sleep' and norm_mean < 50`).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("an unusable night has a norm or enters one: %d %v", bad, err)
	}
}
