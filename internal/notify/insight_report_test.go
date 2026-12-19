package notify

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

func TestMorningReportReadsVerdictAndNewFindings(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-12-06", ReadinessToday: 65, ReadinessScore: 80,
		DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate", Label: "Old label", Reason: "Old reason"},
		Verdict: &health.InsightVerdict{State: "ready", Title: "Verdict title", Reason: "Verdict reason",
			Action: &health.InsightAction{ID: "a", Text: "The one action"}}}
	findings := []health.InsightFinding{{Key: "k", Text: "HRV is below usual"}}
	out := formatMorningInsight(b, nil, "en", time.UTC, freshness{}, findings)
	for _, want := range []string{"Verdict title", "Verdict reason", "The one action", "HRV is below usual"} {
		if !strings.Contains(out, want) {
			t.Errorf("morning report misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Old label") {
		t.Errorf("old label leaked:\n%s", out)
	}
}

func TestMorningFindingsKeepNewAndSafetyOnly(t *testing.T) {
	r := reportInsight{view: &insight.View{Findings: []health.InsightFinding{
		{Key: "a", Novelty: "new", Kind: "signal"},
		{Key: "b", Novelty: "repeat", Kind: "signal"},
		{Key: "c", Novelty: "repeat", Kind: "combined", Safety: true},
		{Key: "d", Novelty: "new", Kind: "trend_positive"},
	}}}
	got := r.morningFindings()
	if len(got) != 2 || got[0].Key != "a" || got[1].Key != "c" {
		t.Fatalf("got %+v", got)
	}
	if (reportInsight{}).known() || (reportInsight{}).delivery() != nil {
		t.Fatal("empty insight must fail open")
	}
}

func TestEveningReadinessIsTheCapturedNumber(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-12-06", ReadinessToday: 65, ReadinessTodayLabel: "Moderate", ReadinessScore: 80, ReadinessLabel: "Good",
		Verdict: &health.InsightVerdict{State: "ready", Reason: "Reason"}}
	out := formatEvening(b, &storage.DashboardResponse{}, "en", time.UTC, freshness{})
	if !strings.Contains(out, "65") || strings.Contains(out, "80") {
		t.Fatalf("evening readiness must be today's captured 65:\n%s", out)
	}
}

func TestEveningConclusionKeepsPreliminaryBadge(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-12-06", Verdict: &health.InsightVerdict{State: "preliminary", Badge: "Preliminary", Conclusion: "easy", Title: "Take it easy", Reason: "Rest."}}
	if out := formatEvening(b, &storage.DashboardResponse{}, "en", time.UTC, freshness{}); !strings.Contains(out, "<b>Preliminary · Take it easy</b>") {
		t.Fatalf("badge is lost:\n%s", out)
	}
}

func TestEveningReportIsSentWithoutNewFindings(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-12-06", ReadinessToday: 65, ReadinessTodayLabel: "Moderate",
		Verdict:    &health.InsightVerdict{State: "ready", Reason: "Reason"},
		EnergyBank: &health.EnergyBank{Capacity: 80, Current: 40}}
	ins := reportInsight{view: &insight.View{Evening: &health.InsightEvening{Text: "Wake 07:30, bed 23:00"}}}
	out := formatEvening(b, &storage.DashboardResponse{}, "en", time.UTC, freshness{}, ins.eveningExtras())
	for _, want := range []string{"Reason", "Wake 07:30, bed 23:00", "65"} {
		if !strings.Contains(out, want) {
			t.Errorf("evening summary misses %q:\n%s", want, out)
		}
	}
}

func TestEveningListsOnlyFindingsNotInTheMorningDelivery(t *testing.T) {
	r := reportInsight{
		view: &insight.View{Findings: []health.InsightFinding{
			{Key: "morning_one", Novelty: "new", Kind: "signal"},
			{Key: "later_one", Novelty: "new", Kind: "signal"},
			{Key: "old_safety", Novelty: "repeat", Kind: "combined", Safety: true},
		}},
		rev: &storage.InsightDayRevision{Delivered: &insight.Delivered{FindingKeys: []string{"morning_one"}}},
	}
	got := r.eveningExtras().findings
	if len(got) != 1 || got[0].Key != "later_one" {
		t.Fatalf("got %+v", got)
	}
}

func TestPendingRevisionHoldsDaytime(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	pending := reportInsight{rev: &storage.InsightDayRevision{Writable: true, Source: insight.SourceFallback, QueuedAt: now.Add(-5 * time.Minute)}}
	exact := reportInsight{rev: &storage.InsightDayRevision{Writable: true, Source: insight.SourceExact, QueuedAt: now.Add(-5 * time.Minute)}}
	off := reportInsight{rev: &storage.InsightDayRevision{Writable: false, Source: insight.SourceFallback}}
	stuck := reportInsight{rev: &storage.InsightDayRevision{Writable: true, Source: insight.SourceFallback, QueuedAt: now.Add(-insightPendingWait)}}
	if !pending.pending(now) || exact.pending(now) || off.pending(now) {
		t.Fatal("only a queued, unpublished revision holds the message")
	}
	if stuck.pending(now) {
		t.Fatal("a receipt unpublished past the wait bound must not hold daytime messages")
	}
}

func TestDaytimeWaitIsAnchoredAcrossReceipts(t *testing.T) {
	db := &storage.DB{}
	date := "2026-06-15"
	start := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	pendingAt := func(queued time.Time) reportInsight {
		return reportInsight{rev: &storage.InsightDayRevision{Writable: true, Source: insight.SourceFallback, QueuedAt: queued}}
	}
	if !holdDaytime(db, date, pendingAt(start), start) {
		t.Fatal("a fresh pending receipt holds daytime messages")
	}
	// A new sync 20 minutes later writes a new receipt; the wait keeps its start.
	later := start.Add(20 * time.Minute)
	if !holdDaytime(db, date, pendingAt(later), later) {
		t.Fatal("still within the bound")
	}
	end := start.Add(insightPendingWait)
	if holdDaytime(db, date, pendingAt(end.Add(-time.Minute)), end) {
		t.Fatal("successive receipts must not restart the wait")
	}
	// An exact revision does not hold, and does not reset the day's anchor either:
	// a later pending revision is already past the bound.
	exact := reportInsight{rev: &storage.InsightDayRevision{Writable: true, Source: insight.SourceExact}}
	if holdDaytime(db, date, exact, end) {
		t.Fatal("an exact revision does not hold")
	}
	if holdDaytime(db, date, pendingAt(end), end) {
		t.Fatal("the anchor of the day survives an exact revision")
	}
	// A new date starts its own wait.
	next := end.AddDate(0, 0, 1)
	if !holdDaytime(db, "2026-06-16", pendingAt(next), next) {
		t.Fatal("a new date starts a new wait")
	}
}

func TestEveningExtrasLeaveWeekShiftsToTheAlertSection(t *testing.T) {
	r := reportInsight{view: &insight.View{Findings: []health.InsightFinding{
		{Key: "respiratory_rate_week_shift", Kind: "multiday", Novelty: "new", Text: "breathing"},
		{Key: "sleep_debt_3n", Kind: "multiday", Novelty: "new", Text: "debt"},
	}}}
	got := r.eveningExtras().findings
	if len(got) != 1 || got[0].Key != "sleep_debt_3n" {
		t.Fatalf("evening extras = %+v, want only the sleep debt (the week shift is an alert)", got)
	}
}
