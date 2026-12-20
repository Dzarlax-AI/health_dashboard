package notify

import (
	"context"
	"log"
	"sync"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

// insightResolveTimeout bounds the insight_day lookup of a scheduled report.
const insightResolveTimeout = 30 * time.Second

// reportInsight is the insight_day revision a report is built from.
type reportInsight struct {
	view *insight.View
	rev  *storage.InsightDayRevision
}

// resolveReportInsight resolves the revision of the briefing's capture and
// gives the briefing its verdict (decision id unchanged). It never fails: with
// no revision the report keeps the briefing's own text.
func resolveReportInsight(ctx context.Context, db *storage.DB, cfg Config, b *health.BriefingResponse, now time.Time, exactOnly bool) reportInsight {
	if b == nil || b.DailyDecision == nil {
		return reportInsight{}
	}
	view, rev, err := db.InsightDayView(ctx, b, cfg.Lang, now, cfg.morningClock(now))
	if err != nil {
		log.Printf("report: insight_day: %v", err)
	}
	if view == nil || view.Verdict == nil {
		return reportInsight{rev: rev}
	}
	// Morning evidence and archive metadata still read the captured guidance.
	// Only the decision, verdict and eligible alerts belong to the report.
	display := *b
	if (exactOnly && !rev.Fresh()) || !rev.Reportable() {
		// The conclusion is independent of a pending or stand-in revision.
		storage.ApplyConclusionVerdict(&display, view)
		b.DailyDecision, b.Verdict = display.DailyDecision, display.Verdict
		return reportInsight{rev: rev}
	}
	storage.ApplyInsightView(&display, view)
	b.DailyDecision, b.Verdict, b.Alerts = display.DailyDecision, display.Verdict, display.Alerts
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

// eveningExtras lists the findings that are new and were not in today's morning
// delivery, and the bedtime hint.
func (r reportInsight) eveningExtras() eveningInsight {
	e := eveningInsight{}
	morning := map[string]bool{}
	if r.rev != nil && r.rev.Delivered != nil {
		for _, k := range r.rev.Delivered.FindingKeys {
			morning[k] = true
		}
	}
	if r.view != nil {
		for _, f := range r.view.Findings {
			// A week shift is the briefing's alert: the evening report already
			// lists it among the alerts, every day it holds.
			if f.Kind == "trend_positive" || f.Novelty != "new" || morning[f.Key] || insight.IsWeekShift(f.Key) {
				continue
			}
			e.findings = append(e.findings, f)
		}
		if r.view.Evening != nil {
			e.hint = r.view.Evening.Text
		}
	}
	return e
}

// insightPendingWait bounds how long daytime messages wait for the exact
// revision: past it (worker stopped or backlogged) they go out as before I2.
const insightPendingWait = 30 * time.Minute

// pending reports a revision that was queued but is not published yet, and
// is still within the wait bound.
func (r reportInsight) pending(now time.Time) bool {
	if r.rev == nil || !r.rev.Writable || r.rev.Fresh() {
		return false
	}
	return r.rev.QueuedAt.IsZero() || now.Sub(r.rev.QueuedAt) < insightPendingWait
}

// daytimeWaits remembers, per profile and day, when daytime messages started
// waiting for an exact revision. Successive receipts (new syncs while the
// worker is down) and an exact revision in between do not restart the wait.
var daytimeWaits sync.Map // key: *storage.DB + date -> time.Time

type daytimeWaitKey struct {
	db   *storage.DB
	date string
}

// holdDaytime reports whether daytime messages should still wait, with the
// bound anchored at the first pending tick of the day (kept for the whole date).
func holdDaytime(db *storage.DB, date string, r reportInsight, now time.Time) bool {
	key := daytimeWaitKey{db, date}
	// The anchor lives for the whole date: an exact revision between two pending
	// ones does not restart the wait. Anchors of earlier dates are dropped.
	daytimeWaits.Range(func(k, _ any) bool {
		if wk := k.(daytimeWaitKey); wk.db == db && wk.date != date {
			daytimeWaits.Delete(k)
		}
		return true
	})
	if !r.pending(now) {
		return false
	}
	first, _ := daytimeWaits.LoadOrStore(key, now)
	return now.Sub(first.(time.Time)) < insightPendingWait
}

// known reports whether a real revision (exact or delivered) backs the text. A published stand-in is
// display only: a report waits for the exact revision instead.
func (r reportInsight) known() bool {
	return r.rev.Reportable() && r.view != nil
}

// morningClock is the morning cap and the morning report time of the day of
// now, the same schedule the scheduler uses.
func (c Config) morningClock(now time.Time) storage.MorningClock {
	clock := storage.MorningClock{Cap: c.MorningCapTime(now)}
	if h := c.morningHour(now.In(c.location()).Weekday()); h >= 0 && h < 24 {
		minutes := h * 60
		clock.ReportMin = &minutes
	}
	return clock
}

// conclusionKind is the conclusion a report speaks from, "" without one. Reports
// archive it, so a later correction knows what the person was told.
func conclusionKind(b *health.BriefingResponse) string {
	if b == nil || b.Verdict == nil {
		return ""
	}
	return b.Verdict.Conclusion
}
