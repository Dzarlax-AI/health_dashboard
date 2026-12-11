package notify

import (
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// daytimeIllnessRule is the proactive_events rule name and the public toggle
// id of the illness signal. The stored name must never change.
const daytimeIllnessRule = "illness_signal"

const (
	illnessFindingKey = "illness_like"
	// illnessCalmKey stores "<count>|<last calm date>": the number of
	// evaluated days in a row on which the finding was absent. Days without an
	// evaluation (worker down, revision unpublished) are never counted. An
	// episode closes after illnessCalmDays confirmed calm days; the finding
	// returning resets the count.
	illnessCalmKey  = "daytime_illness_calm"
	illnessCalmDays = 2
	illnessMinCats  = 2
	// illnessCommitHour: before the local noon commitment the night of today is provisional (readiness
	// formula 5), and the illness finding may rest on it. The card is an irreversible message, so the
	// rule waits for the commitment; the next tick after noon publishes it from the recomputed revision.
	illnessCommitHour = 12
)

// illnessSignal is the server's published illness assessment of today.
// It is read from the insight_day revision: the dbt finding illness_like
// already means that at least two categories (resting pulse and HRV,
// breathing, wrist temperature, blood oxygen) are unfavourable today and
// were unfavourable yesterday. Go does not recalculate anything.
type illnessSignal struct {
	// Known is false while the exact revision of the day is not published.
	Known   bool
	Present bool
	// InMorning says today's delivered morning report already carried the finding.
	InMorning bool
	// Provisional says the night of today behind resting_hr or hrv is still provisional in the receipt
	// (insight_day/5 inputs.provisional: a late sync can leave it so after the noon commitment). The
	// finding may rest on it, so the rule neither publishes nor counts a calm day.
	Provisional bool
}

// illnessFromRevision reads the illness finding of an exact revision.
func illnessFromRevision(rev *storage.InsightDayRevision) illnessSignal {
	if rev == nil || !rev.Fresh() || rev.Result == nil {
		return illnessSignal{}
	}
	sig := illnessSignal{Known: true}
	if rev.Inputs != nil {
		for _, k := range rev.Inputs.Provisional {
			if k == "resting_hr" || k == "hrv" {
				sig.Provisional = true
			}
		}
	}
	for _, f := range rev.Result.Findings {
		if f.FindingKey != illnessFindingKey || !f.Safety || f.Kind != "combined" {
			continue
		}
		cats := map[string]bool{}
		if raw, ok := f.Values["categories"].([]any); ok {
			for _, c := range raw {
				if s, ok := c.(string); ok && s != "" {
					cats[s] = true
				}
			}
		}
		if len(cats) >= illnessMinCats {
			sig.Present = true
		}
	}
	if sig.Present && rev.Delivered != nil {
		for _, k := range rev.Delivered.FindingKeys {
			if k == illnessFindingKey {
				sig.InMorning = true
			}
		}
	}
	return sig
}

// illnessSignalFromDB loads the exact insight revision of the briefing's day.
func illnessSignalFromDB(db *storage.DB) func(context.Context, *health.BriefingResponse) (illnessSignal, error) {
	return func(ctx context.Context, b *health.BriefingResponse) (illnessSignal, error) {
		rev, err := db.InsightDay(ctx, b)
		if err != nil {
			return illnessSignal{}, err
		}
		return illnessFromRevision(rev), nil
	}
}

// maybeFireIllnessSignal publishes at most one card per illness episode. It
// reports true when a card was published, so the caller leaves the rest of the
// budget to the next tick. The daily budget, the one-hour cooldown, the
// per-episode deduplication and the daytime window are enforced by the
// callers and by PublishProactiveToInbox; the push itself stays neutral
// (kind and IDs only).
func maybeFireIllnessSignal(ctx context.Context, db *storage.DB, cfg Config, baseURL string, now time.Time, loadBriefing func() (*health.BriefingResponse, error), load func(context.Context, *health.BriefingResponse) (illnessSignal, error)) bool {
	loc := cfg.location()
	date := now.In(loc).Format("2006-01-02")
	if now.In(loc).Hour() < illnessCommitHour {
		return false // provisional night: no card, no calm count; nothing is decided before the commitment
	}
	briefing, err := loadBriefing()
	if err != nil || briefing == nil || briefing.Date != date {
		return false
	}
	sig, err := load(ctx, briefing)
	if err != nil || !sig.Known {
		// An unpublished revision is not proof that the episode ended.
		return false
	}
	if sig.Provisional {
		return false // the judged night is not committed yet (late sync): wait for the next tick
	}
	active, err := db.ActiveProactiveEpisode(ctx, daytimeIllnessRule)
	if err != nil {
		return false
	}
	calm, calmDate := illnessCalmState(db.GetSetting(illnessCalmKey, ""))
	if sig.Present {
		if calm != 0 {
			_ = db.SaveSettings(map[string]string{illnessCalmKey: "0|"})
		}
		calm = 0
	} else if calmDate != date {
		calm++
		_ = db.SaveSettings(map[string]string{illnessCalmKey: fmt.Sprintf("%d|%s", calm, date)})
	}
	if active != nil && calm >= illnessCalmDays {
		if ok, e := db.ResolveProactiveEvent(ctx, daytimeIllnessRule, *active, now); e != nil || !ok {
			return false
		}
		active = nil
	}
	if !sig.Present {
		return false
	}
	if sig.InMorning {
		// The morning report already told the user; no second message.
		return false
	}
	event := storage.ProactiveEventCandidate{Rule: daytimeIllnessRule, FactualIdentity: illnessFindingKey, CurrentConclusion: illnessFindingKey}
	if active != nil {
		event.ExpectedEpisodeID, event.ExpectedRevision = active.ID, active.Revision
	}
	msg := formatDaytimeIllness(cfg, baseURL)
	h := storage.ReportHistory{Kind: "proactive", LocalDate: date, Timezone: loc.String(), Language: cfg.Lang, PlainBody: msg, FallbackReason: daytimeIllnessRule}
	if briefing.DailyDecision != nil {
		h.DecisionID = briefing.DailyDecision.ID
	}
	h.Context = []byte(fmt.Sprintf(`{"date":%q}`, date))
	_, created, err := db.PublishProactiveToInbox(ctx, &h, "", "proactive:daytime:pending", &event, now, loc, storage.InboxKindNudge, 8*time.Hour)
	return err == nil && created
}

// illnessCalmState parses the stored "<count>|<date>" value.
func illnessCalmState(v string) (int, string) {
	cnt, date, ok := strings.Cut(v, "|")
	n, err := strconv.Atoi(cnt)
	if !ok || err != nil || n < 0 {
		return 0, ""
	}
	return n, date
}

// formatDaytimeIllness is neutral: no diagnosis, no metric values.
func formatDaytimeIllness(cfg Config, baseURL string) string {
	title, fact, action, link := "Your body may need rest", "For the second day in a row, several measures differ from your usual.", "A light day today, and get some sleep.", "Open Health"
	switch cfg.Lang {
	case "ru":
		title, fact, action, link = "Похоже, организму нужен отдых", "Второй день подряд несколько показателей отличаются от обычного.", "Сегодня — лёгкий день, постарайся выспаться.", "Открыть Health"
	case "sr":
		title, fact, action, link = "Izgleda da telu treba odmor", "Drugi dan zaredom nekoliko pokazatelja odstupa od uobičajenog.", "Danas je lak dan, pokušaj da se naspavaš.", "Otvori Health"
	}
	msg := fmt.Sprintf("<b>%s</b>\n%s\n%s", title, fact, action)
	if baseURL != "" {
		msg += fmt.Sprintf("\n<a href=\"%s\">%s</a>", html.EscapeString(baseURL), link)
	}
	return msg
}
