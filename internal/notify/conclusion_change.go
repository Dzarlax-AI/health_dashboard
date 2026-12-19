package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// toldConclusion is the last conclusion the person got in a message today.
type toldConclusion struct {
	kind string
	from *storage.ArchivedGuidance
}

func lastToldConclusion(ctx context.Context, db *storage.DB, date string) (*toldConclusion, error) {
	var last *toldConclusion
	consider := func(g *storage.ArchivedGuidance, err error) error {
		if err != nil || g == nil || last != nil && !g.PreparedAt.After(last.from.PreparedAt) {
			return err
		}
		// A message without a conclusion (a sleep update) takes nothing back.
		var archived archivedGuidanceContext
		if json.Unmarshal(g.Context, &archived) == nil && archived.Conclusion != "" {
			last = &toldConclusion{kind: archived.Conclusion, from: g}
		}
		return nil
	}
	for _, kind := range []string{"morning", "evening"} {
		if err := consider(db.LastDeliveredGuidance(ctx, date, kind)); err != nil {
			return nil, err
		}
	}
	for _, rule := range []string{daytimeSleepAnalysisRule, daytimeGuidanceRule} {
		if err := consider(db.LastDeliveredProactiveAnalysis(ctx, date, rule)); err != nil {
			return nil, err
		}
	}
	return last, nil
}

// correctedSince reports a conclusion that replaced the told one because data about
// past hours changed. A day that simply moved on is no news worth a message. The
// times are not compared: one published while the report was being prepared is
// earlier than the report and still new to the person.
func correctedSince(told *toldConclusion, now *storage.DayConclusion) bool {
	return told != nil && now != nil && (now.Change == "refined" || now.Change == "confirmed") &&
		now.Kind != told.kind
}

// maybeFireConclusionChange tells the person that advice already sent in a message
// was corrected. It reports whether the conclusion decides for this profile today;
// otherwise the rule of reports without a conclusion runs.
func maybeFireConclusionChange(ctx context.Context, db *storage.DB, cfg Config, baseURL string, now time.Time, loadBriefing func() (*health.BriefingResponse, error)) bool {
	date := now.In(cfg.location()).Format("2006-01-02")
	told, err := lastToldConclusion(ctx, db, date)
	if err != nil || told == nil {
		return err != nil
	}
	current, err := db.TodayConclusion(ctx, now)
	if err != nil || !correctedSince(told, current) {
		return true
	}
	briefing, err := loadBriefing()
	if err != nil || conclusionKind(briefing) != current.Kind {
		return true // still settling: the next tick looks again
	}
	event := storage.ProactiveEventCandidate{Rule: daytimeGuidanceRule, FactualIdentity: fmt.Sprintf("conclusion:%s:%d", date, current.Revision),
		PreviousConclusion: told.kind, CurrentConclusion: current.Kind, SourceReportID: told.from.ReportID}
	active, err := db.ActiveProactiveEpisode(ctx, daytimeGuidanceRule)
	if err != nil {
		return true
	}
	if active != nil && !strings.HasPrefix(active.FactualIdentity, "conclusion:"+date+":") {
		// An episode of another day says nothing about this one.
		if closed, err := db.ResolveProactiveEvent(ctx, daytimeGuidanceRule, *active, now); err != nil || !closed {
			return true
		}
		active = nil
	}
	if active != nil {
		event.ExpectedEpisodeID, event.ExpectedRevision, event.PreviousConclusion = active.ID, active.Revision, active.Conclusion
	}
	snapshot, _ := json.Marshal(map[string]any{"date": date, "decision": briefing.DailyDecision, "conclusion": current.Kind})
	h := storage.ReportHistory{Kind: "proactive", LocalDate: date, Timezone: cfg.location().String(), Language: cfg.Lang,
		PlainBody: formatConclusionChange(briefing.Verdict, cfg.Lang, baseURL), DecisionID: briefing.DailyDecision.ID, Context: snapshot, FallbackReason: "deterministic_daytime"}
	_, _, _ = db.PublishProactiveToInbox(ctx, &h, "", "proactive:daytime:pending", &event, now, cfg.location(), storage.InboxKindGuidanceChange, 8*time.Hour)
	return true
}

func formatConclusionChange(v *health.InsightVerdict, lang, baseURL string) string {
	title, link := "Your recommendation changed", "Open Health"
	switch lang {
	case "ru":
		title, link = "Рекомендация изменилась", "Открыть Health"
	case "sr":
		title, link = "Preporuka je promenjena", "Otvori Health"
	}
	msg := fmt.Sprintf("<b>%s</b>\n%s\n%s", title, html.EscapeString(v.Title), html.EscapeString(v.Reason))
	if v.UpdateLabel != "" {
		msg += "\n" + html.EscapeString(v.UpdateLabel)
	}
	if baseURL != "" {
		msg += fmt.Sprintf("\n<a href=\"%s\">%s</a>", html.EscapeString(baseURL), link)
	}
	return msg
}
