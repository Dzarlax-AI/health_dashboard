package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"health-receiver/internal/conclusion"
	"health-receiver/internal/storage"
)

func TestNormGrowthWords(t *testing.T) {
	from, to := 8000.0, 10600.0
	for _, lang := range []string{"en", "ru", "sr"} {
		card := conclusion.NormCard("2026-11-12", 1, &from, &to, lang)
		title := storage.ReportInboxTitle(storage.InboxKindNudge, storage.NormGrowthNudge, lang)
		if card == nil || card.Title == "" || title != card.Title || card.Text == "" || card.Steps == "" {
			t.Fatalf("%s: title=%q card=%+v", lang, title, card)
		}
	}
}

func TestNormGrowthDaytime(t *testing.T) {
	sc := newDaytimeScenario(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := sc.pool.Exec(sc.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := sc.db.SaveSettings(map[string]string{
		storage.SettingAPNSPushEnabled:                 "true",
		DaytimeRuleSettingKey("sleep_analysis_update"): "false",
		DaytimeRuleSettingKey("verdict_change"):        "false",
		DaytimeRuleSettingKey("illness_signal"):        "false",
		DaytimeRuleSettingKey("norm_growth"):           "false",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.db.UpsertPushDevice(sc.ctx, storage.UpsertPushDeviceInput{
		DeviceID: uuid.New(), APNsToken: strings.Repeat("1", 64), APNsEnv: storage.PushEnvSandbox,
		BundleID: "test.health", Locale: "en", InboxContractVersion: storage.InboxContractV2,
	}); err != nil {
		t.Fatal(err)
	}
	tick := func(at time.Time, wantCards, wantPushes int, why string) {
		t.Helper()
		maybeFireDaytime(sc.ctx, sc.db, sc.cfg, "", at, sc.load)
		var cards, pushes int
		err := sc.pool.QueryRow(sc.ctx, `select count(distinct i.id), count(p.id)
			from inbox_items i left join push_deliveries p on p.inbox_item_id=i.id where i.kind='nudge'`).Scan(&cards, &pushes)
		if err != nil || cards != wantCards || pushes != wantPushes {
			t.Fatalf("%s: cards=%d pushes=%d want=%d/%d err=%v", why, cards, pushes, wantCards, wantPushes, err)
		}
	}
	now := sc.now
	date := now.Format(time.DateOnly)
	publish := func(at time.Time, kind string) {
		exec(`insert into grid_day_conclusions (date, revision, local_hour, kind, part, reasons, night_partial, past_hour, change, memory, rule_version, published_at)
			values ($1,1,10,$2,'day','{}',false,9,'first','{}',1,$3)`, at.Format(time.DateOnly), kind, at)
	}
	publish(now, "usual")
	exec(`insert into grid_daily_norm (date, ref_steps, run, direction, old_steps, rule_version, computed_at)
		values ($1,10600,0,1,8000,1,now())`, date)
	tick(now, 0, 0, "rule off")
	if err := sc.db.SaveSettings(map[string]string{DaytimeRuleSettingKey("norm_growth"): "true"}); err != nil {
		t.Fatal(err)
	}
	sc.cfg.DaytimeEnabled = false
	tick(now, 0, 0, "daytime off")
	sc.cfg.DaytimeEnabled = true
	tick(now.Add(-4*time.Hour), 0, 0, "quiet hours")
	exec(`update grid_daily_norm set date=$1`, now.AddDate(0, 0, -3).Format(time.DateOnly))
	tick(now, 0, 0, "expired")
	exec(`update grid_daily_norm set date=$1, direction=-1`, date)
	tick(now, 0, 0, "down")
	exec(`update grid_daily_norm set direction=1`)
	for _, kind := range []string{"pause", "unwell"} {
		exec(`update grid_day_conclusions set kind=$1`, kind)
		tick(now, 0, 0, kind)
	}
	tomorrow := now.AddDate(0, 0, 1)
	tick(tomorrow, 0, 0, "no conclusion yet")
	publish(tomorrow, "usual")
	tick(tomorrow, 1, 1, "visible again")
	tick(tomorrow.Add(time.Minute), 1, 1, "repeated tick")
	// Move past the cooldown so it cannot mask a duplicate on the third day.
	exec(`update inbox_items set created_at=$1 where kind='nudge'`, tomorrow)
	exec(`update grid_daily_norm set ref_steps=11000, computed_at=now()`)
	publish(tomorrow.AddDate(0, 0, 1), "usual")
	tick(tomorrow.AddDate(0, 0, 1), 1, 1, "recomputed shift")
	var body string
	err := sc.pool.QueryRow(sc.ctx, `select r.plain_body from report_history r join inbox_items i on i.report_id=r.id
		where i.logical_key=$1`, "nudge:norm_growth:"+date+":up").Scan(&body)
	from, to := 8000.0, 10600.0
	card := conclusion.NormCard(date, 1, &from, &to, "en")
	if err != nil || body != card.Title+"\n"+card.Text+"\n"+card.Steps {
		t.Fatalf("stored card: %q %v", body, err)
	}

	if err := sc.db.SaveSettings(map[string]string{storage.SettingPushPrefDigestsNudges: "false"}); err != nil {
		t.Fatal(err)
	}
	next := now.AddDate(0, 0, 30)
	publish(next, "usual")
	exec(`insert into grid_daily_norm (date, run, direction, rule_version, computed_at) values ($1,0,1,1,now())`, next.Format(time.DateOnly))
	tick(next, 2, 1, "new shift with nudge pushes off")
}
