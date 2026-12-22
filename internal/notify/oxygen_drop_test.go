package notify

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/copylint"
	"health-receiver/internal/storage"
)

func TestOxygenDropWords(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 11, 12, 8, 0, 0, 0, loc)
	ninetySix := 96.0
	for _, lang := range []string{"en", "ru", "sr"} {
		for _, d := range []storage.OxygenDrop{
			{Level: storage.OxygenDropSingle, Kind: "watch", From: now.Add(-time.Hour), To: now.Add(-time.Hour), FromQty: 89, ToQty: 89, OtherKind: "ring", OtherQty: &ninetySix},
			{Level: storage.OxygenDropHeld, Kind: "other", From: now.Add(-9 * time.Hour), To: now.Add(-8 * time.Hour), FromQty: 91, ToQty: 88},
		} {
			for _, line := range strings.Split(formatOxygenDrop(d, 4, lang, now, loc), "\n") {
				if problems := copylint.Check(lang, line); line == "" || strings.Contains(line, "%!") || len(problems) > 0 {
					t.Errorf("%s %s %q: %v", lang, d.Level, line, problems)
				}
			}
		}
		if title := storage.ReportInboxTitle(storage.InboxKindNudge, storage.OxygenDropNudge, lang); title == "" || title == "Рекомендация" {
			t.Errorf("%s title %q", lang, title)
		}
	}
	got := formatOxygenDrop(storage.OxygenDrop{Level: storage.OxygenDropSingle, Kind: "watch", From: now.Add(-4 * time.Hour), To: now.Add(-4 * time.Hour), FromQty: 89, ToQty: 89, OtherKind: "ring", OtherQty: &ninetySix}, 1, "ru", now, loc)
	want := "Низкий замер кислорода\nВ 04:00 часы показали 89%.\nПримерно в то же время кольцо показало 96%.\nОдин низкий замер часто бывает ошибкой датчика.\nЕсли это повторяется, покажи замеры врачу."
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestOxygenDropIsToldOnceAndOutsideTheBudget(t *testing.T) {
	sc := newDaytimeScenario(t)
	// Four in the morning, far from the daytime window, with the day's budget used up.
	now := time.Date(2026, 11, 13, 4, 0, 0, 0, time.UTC)
	cfg := Config{Timezone: "UTC", Lang: "en", DaytimeEnabled: true, DaytimeStartHour: 9, DaytimeEndHour: 21}
	for _, key := range []string{"a", "b"} {
		if _, err := sc.pool.Exec(sc.ctx, `insert into notification_deliveries(delivery_key,status,lease_token,reserved_at,completed_at) values ($1,'sent',md5($1)::uuid,$2,$2)`, "proactive:"+key, now.Add(-10*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	id, err := sc.db.InsertRaw(storage.Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(at time.Time, source string, qty float64) {
		t.Helper()
		if err := sc.db.InsertPoints(id, []storage.MetricPoint{{MetricName: "blood_oxygen_saturation", Units: "%", Date: at.Format("2006-01-02 15:04:05 +0000"), Qty: qty, Source: source}}); err != nil {
			t.Fatal(err)
		}
	}
	bodies := func() []string {
		t.Helper()
		var out []string
		if err := sc.pool.QueryRow(sc.ctx, `select coalesce(array_agg(r.plain_body order by r.prepared_at),'{}') from inbox_items i join report_history r on r.id=i.report_id where r.fallback_reason='oxygen_drop'`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	add(now.Add(-30*time.Hour), "Apple Watch", 85) // a day old: history, not news
	add(now.Add(-60*time.Minute), "Apple Watch", 96)
	add(now.Add(-30*time.Minute), "Apple Watch", 89)
	add(now.Add(-25*time.Minute), "RingConn", 97)
	MaybeFireOxygenDrop(sc.ctx, sc.db, cfg, now)
	if got := bodies(); len(got) != 0 {
		t.Fatalf("a single reading is told only to those who asked: %q", got)
	}
	if err := sc.db.SaveSettings(map[string]string{DaytimeRuleSettingKey(oxygenDropSingleRule): "true"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		MaybeFireOxygenDrop(sc.ctx, sc.db, cfg, now)
	}
	if got := bodies(); len(got) != 1 || !strings.Contains(got[0], "At 03:30 your watch showed 89%.") || !strings.Contains(got[0], "your ring showed 97%") {
		t.Fatalf("single: %q", got)
	}
	// The next reading is low too: now it is a held drop, a new message at once.
	add(now.Add(2*time.Minute), "Apple Watch", 91)
	for i := range 3 {
		MaybeFireOxygenDrop(sc.ctx, sc.db, cfg, now.Add(time.Duration(5+i)*time.Minute))
	}
	if got := bodies(); len(got) != 2 || !strings.Contains(got[1], "From 03:30 to 04:02 your watch showed 89% and 91%.") {
		t.Fatalf("held: %q", got)
	}
	// The held reading resent under another offset is still the same reading.
	if err := sc.db.InsertPoints(id, []storage.MetricPoint{{MetricName: "blood_oxygen_saturation", Units: "%", Date: "2026-11-13 05:02:00 +0100", Qty: 91, Source: "Apple Watch"}}); err != nil {
		t.Fatal(err)
	}
	MaybeFireOxygenDrop(sc.ctx, sc.db, cfg, now.Add(9*time.Minute))
	if got := bodies(); len(got) != 2 {
		t.Fatalf("resent: %q", got)
	}
	// Neither message used the budget of the ordinary ones.
	if _, err := sc.pool.Exec(sc.ctx, `delete from notification_deliveries where delivery_key like 'proactive:%'`); err != nil {
		t.Fatal(err)
	}
	h := storage.ReportHistory{Kind: "proactive", LocalDate: "2026-11-13", Timezone: "UTC", Language: "en", PlainBody: "x\ny"}
	if _, created, err := sc.db.PublishProactiveToInbox(sc.ctx, &h, "nudge:x", "proactive:x", nil, now.Add(10*time.Minute), time.UTC, storage.InboxKindNudge, time.Hour); err != nil || !created {
		t.Fatalf("an ordinary message after two drops: created=%v err=%v", created, err)
	}
	if err := sc.db.SaveSettings(map[string]string{DaytimeRuleSettingKey(oxygenDropSingleRule): "false", DaytimeRuleSettingKey(oxygenDropHeldRule): "false"}); err != nil {
		t.Fatal(err)
	}
	add(now.Add(5*time.Hour), "Apple Watch", 80)
	add(now.Add(5*time.Hour+30*time.Minute), "Apple Watch", 80)
	MaybeFireOxygenDrop(sc.ctx, sc.db, cfg, now.Add(6*time.Hour))
	if got := bodies(); len(got) != 2 {
		t.Fatalf("switched off: %q", got)
	}
}

func TestOxygenDropsFromOneUploadStaySeparate(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 11, 13, h, m, 0, 0, time.UTC) }
	held := func(from, to time.Time) storage.OxygenDrop {
		return storage.OxygenDrop{Level: storage.OxygenDropHeld, Source: "w", From: from, To: to, FromQty: 91, ToQty: 90}
	}
	both := map[string]bool{storage.OxygenDropHeld: true, storage.OxygenDropSingle: true}
	told := []storage.OxygenDropTold{
		{Level: storage.OxygenDropHeld, From: at(0, 0), To: at(0, 30)},
		{Level: storage.OxygenDropSingle, From: at(8, 30), To: at(8, 30)},
	}
	// 04:15 lies between the two told drops, 09:00 turns the single one into a held one.
	pending := untoldOxygenDrops([]storage.OxygenDrop{held(at(0, 0), at(0, 30)), held(at(4, 15), at(4, 45)), held(at(8, 30), at(9, 0))}, told, both)
	if len(pending) != 2 || !pending[0].From.Equal(at(4, 15)) || !pending[1].To.Equal(at(9, 0)) {
		t.Fatalf("pending: %+v", pending)
	}
}
