package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/copylint"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

func illnessRevision(findings ...insight.ResultFinding) *storage.InsightDayRevision {
	return &storage.InsightDayRevision{Source: insight.SourceExact, Result: &insight.Result{Findings: findings}}
}

func illnessFinding(cats ...any) insight.ResultFinding {
	return insight.ResultFinding{FindingKey: illnessFindingKey, Kind: "combined", Safety: true, Values: map[string]any{"categories": cats}}
}

func TestIllnessFromRevisionNeedsTwoCategories(t *testing.T) {
	if s := illnessFromRevision(nil); s.Known || s.Present {
		t.Fatalf("nil revision: %+v", s)
	}
	if s := illnessFromRevision(&storage.InsightDayRevision{Source: insight.SourceDelivered, Result: &insight.Result{}}); s.Known {
		t.Fatalf("a delivered stand-in revision is not exact: %+v", s)
	}
	if s := illnessFromRevision(illnessRevision()); !s.Known || s.Present {
		t.Fatalf("no finding: %+v", s)
	}
	if s := illnessFromRevision(illnessRevision(illnessFinding("autonomic"))); s.Present {
		t.Fatalf("one category must not fire: %+v", s)
	}
	if s := illnessFromRevision(illnessRevision(illnessFinding("autonomic", "respiratory"))); !s.Present {
		t.Fatalf("two categories must fire: %+v", s)
	}
	notSafety := illnessFinding("autonomic", "respiratory")
	notSafety.Safety = false
	if s := illnessFromRevision(illnessRevision(notSafety)); s.Present {
		t.Fatalf("non-safety finding must not fire: %+v", s)
	}
}

func TestIllnessInMorningDelivery(t *testing.T) {
	rev := illnessRevision(illnessFinding("autonomic", "respiratory"))
	rev.Delivered = &insight.Delivered{FindingKeys: []string{illnessFindingKey}}
	if s := illnessFromRevision(rev); !s.Present || !s.InMorning {
		t.Fatalf("%+v", s)
	}
}

func TestIllnessCalmState(t *testing.T) {
	for in, want := range map[string]struct {
		n int
		d string
	}{"": {0, ""}, "bad": {0, ""}, "2|2026-11-12": {2, "2026-11-12"}, "x|y": {0, ""}, "-1|d": {0, ""}} {
		if n, d := illnessCalmState(in); n != want.n || d != want.d {
			t.Fatalf("%q: got %d %q", in, n, d)
		}
	}
}

func TestIllnessTextsAreNeutralAndPlain(t *testing.T) {
	for _, lang := range []string{"en", "ru", "sr"} {
		msg := formatDaytimeIllness(Config{Lang: lang}, "")
		plain := strings.NewReplacer("<b>", "", "</b>", "").Replace(msg)
		if problems := copylint.Check(lang, plain); len(problems) > 0 {
			t.Errorf("%s: %v", lang, problems)
		}
		low := strings.ToLower(plain)
		for _, banned := range []string{"простуд", "болезн", "врач", "cold", "illness", "doctor", "prehlad", "bolest", "lekar"} {
			if strings.Contains(low, banned) {
				t.Errorf("%s: diagnostic word %q in %q", lang, banned, plain)
			}
		}
	}
}

func TestIllnessRuleEnabledByDefault(t *testing.T) {
	rule := daytimeRuleByInternal(daytimeIllnessRule)
	if rule.ID != "illness_signal" || !rule.Default || !DaytimeRuleEnabled(nil, rule) {
		t.Fatalf("illness_signal must ship on: %+v", rule)
	}
	sc := newDaytimeScenario(t)
	if !DaytimeRuleEnabled(sc.db, rule) {
		t.Fatal("missing key must keep illness_signal on")
	}
	if err := sc.db.SaveSettings(map[string]string{DaytimeRuleSettingKey(rule.ID): "false"}); err != nil {
		t.Fatal(err)
	}
	if DaytimeRuleEnabled(sc.db, rule) {
		t.Fatal("a stored false must still switch illness_signal off")
	}
}

type illnessHarness struct {
	daytimeScenario
	briefing func() (*health.BriefingResponse, error)
	present  bool
	known    bool
}

func (h *illnessHarness) fire(at time.Time) bool {
	date := at.In(h.cfg.location()).Format("2006-01-02")
	b := &health.BriefingResponse{Date: date, DailyDecision: &health.DailyDecision{ID: "d-" + date, Mode: "rest"}}
	return maybeFireIllnessSignal(h.ctx, h.db, h.cfg, "", at, func() (*health.BriefingResponse, error) { return b, nil },
		func(context.Context, *health.BriefingResponse) (illnessSignal, error) {
			return illnessSignal{Known: h.known, Present: h.present}, nil
		})
}

// backdateInbox moves the real-clock created_at of inbox cards to the
// simulated time, because the budget compares it with the simulated now.
func (h *illnessHarness) backdateInbox(t *testing.T, at time.Time) {
	t.Helper()
	if _, err := h.pool.Exec(h.ctx, `UPDATE inbox_items SET created_at=$1 WHERE kind='nudge'`, at); err != nil {
		t.Fatal(err)
	}
}

func (h *illnessHarness) cards(t *testing.T) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM inbox_items i JOIN report_history r ON r.id=i.report_id WHERE r.fallback_reason='illness_signal'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIllnessFiresOncePerEpisodeAndReopensAfterTwoCalmDays(t *testing.T) {
	h := &illnessHarness{daytimeScenario: newDaytimeScenario(t), known: true, present: true}
	day := func(n int) time.Time { return h.now.AddDate(0, 0, n) }

	if !h.fire(day(0)) || h.cards(t) != 1 {
		t.Fatalf("first day with two categories on two days must publish: %d", h.cards(t))
	}
	// Same episode: later ticks, and the next two days, never repeat.
	if h.fire(day(0).Add(2*time.Hour)) || h.fire(day(1)) || h.fire(day(2)) || h.cards(t) != 1 {
		t.Fatalf("episode repeated: %d", h.cards(t))
	}
	// Two calm days in a row close the episode.
	h.present = false
	if h.fire(day(3)); h.cards(t) != 1 {
		t.Fatal("calm day published something")
	}
	if a, _ := h.db.ActiveProactiveEpisode(h.ctx, daytimeIllnessRule); a == nil {
		t.Fatal("one calm day must not close the episode")
	}
	h.fire(day(4))
	if a, _ := h.db.ActiveProactiveEpisode(h.ctx, daytimeIllnessRule); a != nil {
		t.Fatal("two calm days must close the episode")
	}
	// A new episode publishes again (the budget allows it on another day).
	h.present = true
	h.backdateInbox(t, day(0))
	if !h.fire(day(5)) || h.cards(t) != 2 {
		t.Fatalf("new episode must publish: %d", h.cards(t))
	}
}

func TestIllnessCalmDayBetweenDoesNotCloseEpisode(t *testing.T) {
	h := &illnessHarness{daytimeScenario: newDaytimeScenario(t), known: true, present: true}
	h.fire(h.now)
	h.present = false
	h.fire(h.now.AddDate(0, 0, 1))
	h.present = true
	if h.fire(h.now.AddDate(0, 0, 2)) || h.cards(t) != 1 {
		t.Fatalf("a single calm day split the episode: %d", h.cards(t))
	}
}

func TestIllnessNothingWithoutExactRevisionOrFinding(t *testing.T) {
	h := &illnessHarness{daytimeScenario: newDaytimeScenario(t), known: false, present: true}
	if h.fire(h.now) || h.cards(t) != 0 {
		t.Fatal("unpublished revision must wait")
	}
	h.known, h.present = true, false
	if h.fire(h.now) || h.cards(t) != 0 {
		t.Fatal("no finding means no card")
	}
}

func TestIllnessSkippedWhenMorningReportAlreadyCarriedIt(t *testing.T) {
	h := daytimeScenario(newDaytimeScenario(t))
	b := &health.BriefingResponse{Date: h.now.Format("2006-01-02"), DailyDecision: &health.DailyDecision{ID: "x"}}
	got := maybeFireIllnessSignal(h.ctx, h.db, h.cfg, "", h.now, func() (*health.BriefingResponse, error) { return b, nil },
		func(context.Context, *health.BriefingResponse) (illnessSignal, error) {
			return illnessSignal{Known: true, Present: true, InMorning: true}, nil
		})
	if got {
		t.Fatal("duplicate of the morning report")
	}
}

func TestIllnessRespectsQuietHoursAndBudget(t *testing.T) {
	h := &illnessHarness{daytimeScenario: newDaytimeScenario(t), known: true, present: true}
	enabled := func(r DaytimeRule) bool { return r.ID == "illness_signal" }
	night := time.Date(2026, 11, 12, 23, 0, 0, 0, time.UTC)
	b := &health.BriefingResponse{Date: "2026-11-12", DailyDecision: &health.DailyDecision{ID: "n"}}
	// Outside the 9-21 window the rule never runs: the nil DB would panic.
	maybeFireDaytimeRules(h.ctx, nil, h.cfg, "", night, func() (*health.BriefingResponse, error) { return b, nil }, enabled)

	// The tenant-wide budget (two a day) is shared: with it spent, no card.
	for i := 0; i < 2; i++ {
		hh := storage.ReportHistory{Kind: "proactive", LocalDate: "2026-11-12", Timezone: "UTC", Language: "en", PlainBody: "x"}
		key := "proactive:other:" + string(rune('a'+i))
		at := h.now.Add(-time.Duration(3-i) * 2 * time.Hour)
		if _, _, err := h.db.PublishProactiveToInbox(h.ctx, &hh, "nudge:"+key, key, nil, at, h.cfg.location(), storage.InboxKindNudge, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := h.pool.Exec(h.ctx, `UPDATE inbox_items SET created_at=$1 WHERE logical_key=$2`, at, "nudge:"+key); err != nil {
			t.Fatal(err)
		}
	}
	var spent int
	if err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM inbox_items WHERE kind='nudge' AND created_at::date='2026-11-12'`).Scan(&spent); err != nil || spent != 2 {
		t.Fatalf("budget seed: %d %v", spent, err)
	}
	if h.fire(h.now) || h.cards(t) != 0 {
		t.Fatalf("budget exhausted but a card was published")
	}
}

func (h *illnessHarness) active(t *testing.T) bool {
	t.Helper()
	a, err := h.db.ActiveProactiveEpisode(h.ctx, daytimeIllnessRule)
	if err != nil {
		t.Fatal(err)
	}
	return a != nil
}

func TestIllnessGapDaysDoNotCloseEpisode(t *testing.T) {
	h := &illnessHarness{daytimeScenario: newDaytimeScenario(t), known: true, present: true}
	h.fire(h.now)
	// Days 1-2 are never evaluated; day 3 still has the finding.
	h.fire(h.now.AddDate(0, 0, 3))
	if !h.active(t) || h.cards(t) != 1 {
		t.Fatalf("unevaluated days closed the episode: active=%v cards=%d", h.active(t), h.cards(t))
	}
	// One calm evaluation after a gap is still only one confirmed day.
	h.present = false
	h.fire(h.now.AddDate(0, 0, 6))
	if !h.active(t) {
		t.Fatal("one confirmed calm day after a gap must not close the episode")
	}
	// Re-evaluating the same day does not count twice.
	h.fire(h.now.AddDate(0, 0, 6).Add(time.Hour))
	if !h.active(t) {
		t.Fatal("same calm day counted twice")
	}
	h.fire(h.now.AddDate(0, 0, 7))
	if h.active(t) {
		t.Fatal("two confirmed calm days must close the episode")
	}
}

func TestIllnessSignalReturningResetsCalmCount(t *testing.T) {
	h := &illnessHarness{daytimeScenario: newDaytimeScenario(t), known: true, present: true}
	h.fire(h.now)
	h.present = false
	h.fire(h.now.AddDate(0, 0, 1))
	h.present = true
	h.fire(h.now.AddDate(0, 0, 2))
	h.present = false
	h.fire(h.now.AddDate(0, 0, 3))
	if !h.active(t) {
		t.Fatal("calm count was not reset when the signal returned")
	}
	h.fire(h.now.AddDate(0, 0, 4))
	if h.active(t) {
		t.Fatal("two calm days after the reset must close the episode")
	}
}

// A card is an irreversible message: before the noon commitment of the night it waits, and it does not
// count a calm day either.
func TestIllnessWaitsForNoonCommitment(t *testing.T) {
	h := &illnessHarness{daytimeScenario: newDaytimeScenario(t), known: true, present: true}
	loc := h.cfg.location()
	y, m, d := h.now.In(loc).Date()
	if h.fire(time.Date(y, m, d, 11, 59, 0, 0, loc)) || h.cards(t) != 0 {
		t.Fatal("card published before the noon commitment")
	}
	if !h.fire(time.Date(y, m, d, 12, 0, 0, 0, loc)) || h.cards(t) != 1 {
		t.Fatal("card not published after the commitment")
	}
}

// A published revision still based on a provisional night (late sync after the noon commitment) neither
// publishes the card nor advances the calm-day counter.
func TestIllnessSkipsProvisionalNight(t *testing.T) {
	rev := illnessRevision(illnessFinding("autonomic", "respiratory"))
	rev.Inputs = &insight.Inputs{Provisional: []string{"hrv"}}
	sig := illnessFromRevision(rev)
	if !sig.Known || !sig.Present || !sig.Provisional {
		t.Fatalf("provisional flag lost: %+v", sig)
	}
	rev.Inputs = &insight.Inputs{Provisional: []string{"sleep"}}
	if illnessFromRevision(rev).Provisional {
		t.Fatal("other series must not mark the signal provisional")
	}

	h := daytimeScenario(newDaytimeScenario(t))
	date := h.now.Format("2006-01-02")
	b := &health.BriefingResponse{Date: date, DailyDecision: &health.DailyDecision{ID: "p"}}
	fire := func(present bool) bool {
		return maybeFireIllnessSignal(h.ctx, h.db, h.cfg, "", h.now, func() (*health.BriefingResponse, error) { return b, nil },
			func(context.Context, *health.BriefingResponse) (illnessSignal, error) {
				return illnessSignal{Known: true, Present: present, Provisional: true}, nil
			})
	}
	if fire(true) {
		t.Fatal("card published on a provisional night")
	}
	if fire(false); h.db.GetSetting(illnessCalmKey, "") != "" {
		t.Fatalf("calm day counted on a provisional night: %q", h.db.GetSetting(illnessCalmKey, ""))
	}
}
