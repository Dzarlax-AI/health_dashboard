package notify

import (
	"context"
	"log"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

// reportInsight is the insight_day revision a report is built from.
type reportInsight struct {
	view *insight.View
	rev  *storage.InsightDayRevision
}

// resolveReportInsight resolves the revision of the briefing's capture and
// gives the briefing its verdict (decision id unchanged). It never fails: with
// no revision the report keeps the briefing's own text.
func resolveReportInsight(db *storage.DB, b *health.BriefingResponse, lang string, now time.Time) reportInsight {
	if b == nil || b.DailyDecision == nil {
		return reportInsight{}
	}
	view, rev, err := db.InsightDayView(context.Background(), b, lang, now)
	if err != nil {
		log.Printf("report: insight_day: %v", err)
	}
	if view == nil || view.Verdict == nil {
		return reportInsight{rev: rev}
	}
	b.Verdict = view.Verdict
	d := *b.DailyDecision
	d.Label, d.Reason = view.Verdict.Title, view.Verdict.Reason
	b.DailyDecision = &d
	return reportInsight{view: view, rev: rev}
}

// morningFindings are the cards a morning report names: new ones and safety
// ones. Repeats and chronic lines stay in the app.
func (r reportInsight) morningFindings() []health.InsightFinding {
	if r.view == nil {
		return nil
	}
	var out []health.InsightFinding
	for _, f := range r.view.Findings {
		if f.Kind == "trend_positive" || (f.Novelty != "new" && !f.Safety) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// delivery is the record written to report_history.context.insight, the only
// source of "shown". Nil without a revision.
func (r reportInsight) delivery() *storage.InsightDelivery {
	if r.rev == nil {
		return nil
	}
	return r.rev.Delivery()
}

// eveningInsight is what the evening report takes from the revision.
type eveningInsight struct {
	findings []health.InsightFinding
	hint     string
}

// eveningExtras lists new findings (if any) and the bedtime hint.
func (r reportInsight) eveningExtras() eveningInsight {
	e := eveningInsight{findings: r.morningFindings()}
	if r.view != nil && r.view.Evening != nil {
		e.hint = r.view.Evening.Text
	}
	return e
}

// known reports whether a real revision (exact or delivered) backs the text.
func (r reportInsight) known() bool {
	return r.rev != nil && r.rev.Source != insight.SourceFallback && r.view != nil
}
