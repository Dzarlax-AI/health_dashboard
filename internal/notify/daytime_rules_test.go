package notify

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/copylint"
	"health-receiver/internal/health"
)

func TestDaytimeRuleCatalogIsCompleteAndPlain(t *testing.T) {
	seen := map[string]bool{}
	for _, rule := range DaytimeRules {
		if rule.ID == "" || rule.InternalRule == "" || seen[rule.ID] {
			t.Fatalf("bad or duplicate rule %+v", rule)
		}
		seen[rule.ID] = true
		for _, lang := range []string{"en", "ru", "sr"} {
			text, ok := rule.Text[lang]
			if !ok || text.Title == "" || text.Description == "" {
				t.Fatalf("%s: missing %s copy", rule.ID, lang)
			}
			for _, field := range []string{text.Title, text.Description} {
				if problems := copylint.Check(lang, field); len(problems) > 0 {
					t.Errorf("%s/%s %q: %v", rule.ID, lang, field, problems)
				}
			}
		}
	}
	if daytimeGuidanceRule != "final_sleep_guidance_change" || DaytimeRules[1].InternalRule != daytimeGuidanceRule || DaytimeRules[1].ID != "verdict_change" {
		t.Fatal("verdict_change must keep the stored internal rule name")
	}
}

func TestDaytimeRuleEnabledDefaultsOnWithoutDB(t *testing.T) {
	for _, rule := range DaytimeRules {
		// Every daytime rule ships on (illness_signal since 2026-12-17) except the
		// single oxygen readings, which each person asks for.
		if want := rule.ID != oxygenDropSingleRule; rule.Default != want || DaytimeRuleEnabled(nil, rule) != want {
			t.Fatalf("%s default is wrong", rule.ID)
		}
	}
}

func TestDaytimeBothRulesOffTouchesNothing(t *testing.T) {
	cfg := Config{Timezone: "UTC", Lang: "en", DaytimeEnabled: true, DaytimeStartHour: 9, DaytimeEndHour: 21}
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	// A nil DB would panic if any rule evaluated, so this proves both rules
	// are skipped before evaluation, reservation or delivery.
	maybeFireDaytimeRules(context.Background(), nil, cfg, "", now, func() (*health.BriefingResponse, error) {
		t.Fatal("briefing must not be loaded when every rule is off")
		return nil, nil
	}, func(DaytimeRule) bool { return false })
}

func countGuidanceCards(t *testing.T, sc daytimeScenario) int {
	t.Helper()
	var n int
	if err := sc.pool.QueryRow(sc.ctx, `SELECT count(*) FROM inbox_items WHERE kind = 'guidance_change'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDaytimeVerdictChangeToggleSuppressesGuidanceCard(t *testing.T) {
	sc := newDaytimeScenario(t)
	if err := sc.db.SaveSettings(map[string]string{DaytimeRuleSettingKey("verdict_change"): "false"}); err != nil {
		t.Fatal(err)
	}
	maybeFireDaytime(sc.ctx, sc.db, sc.cfg, "", sc.now, sc.load)
	if n := countGuidanceCards(t, sc); n != 0 {
		t.Fatalf("disabled verdict_change produced %d cards", n)
	}
	var active int
	if err := sc.pool.QueryRow(sc.ctx, `SELECT count(*) FROM proactive_events`).Scan(&active); err != nil || active != 0 {
		t.Fatalf("disabled rule must not reserve events: %d %v", active, err)
	}
	// Missing key is the default (on) and the rule fires again once enabled.
	if err := sc.db.SaveSettings(map[string]string{DaytimeRuleSettingKey("verdict_change"): "true"}); err != nil {
		t.Fatal(err)
	}
	maybeFireDaytime(sc.ctx, sc.db, sc.cfg, "", sc.now, sc.load)
	if n := countGuidanceCards(t, sc); n != 1 {
		t.Fatalf("enabled verdict_change produced %d cards", n)
	}
}

func TestDaytimeMissingKeyKeepsRulesOnAndSleepToggleIsIndependent(t *testing.T) {
	sc := newDaytimeScenario(t)
	for _, rule := range DaytimeRules {
		if DaytimeRuleEnabled(sc.db, rule) != rule.Default {
			t.Fatalf("%s must follow its default when the key is missing", rule.ID)
		}
	}
	// Switching off the sleep analysis rule must not silence the guidance rule.
	if err := sc.db.SaveSettings(map[string]string{DaytimeRuleSettingKey("sleep_analysis_update"): "false"}); err != nil {
		t.Fatal(err)
	}
	maybeFireDaytime(sc.ctx, sc.db, sc.cfg, "", sc.now, sc.load)
	if n := countGuidanceCards(t, sc); n != 1 {
		t.Fatalf("guidance cards=%d with only sleep_analysis_update off", n)
	}
}

func TestDaytimeGlobalSwitchStillMasters(t *testing.T) {
	sc := newDaytimeScenario(t)
	sc.cfg.DaytimeEnabled = false
	maybeFireDaytime(sc.ctx, sc.db, sc.cfg, "", sc.now, sc.load)
	if n := countGuidanceCards(t, sc); n != 0 {
		t.Fatalf("daytime_enabled=false still produced %d cards", n)
	}
}
