package insight

import "health-receiver/internal/health"

// ApplySnapshot overlays one revision on the factual snapshot, so released
// clients that read primary, changes[] and domains[] show the same revision as
// the new fields. The snapshot keeps its evidence and destinations; texts come
// from the revision only. No AI text is attached here.
func ApplySnapshot(snapshot *health.DailyInsightSnapshot, view *View, fallback bool) {
	if snapshot == nil || view == nil || view.Verdict == nil {
		return
	}
	v := view.Verdict
	snapshot.AIInsight = nil
	primary := &snapshot.Primary
	primary.Title = v.Title
	primary.Observation = v.Reason
	primary.Meaning = ""
	primary.NextStep = nil
	primary.Narrative = nil
	primary.Fallback = fallback
	if len(view.Findings) > 0 && view.Findings[0].Kind != "trend_positive" {
		primary.Observation = view.Findings[0].Text
		primary.Meaning = v.Reason
	}
	if v.Action != nil {
		primary.NextStep = &health.DailyInsightAction{ID: v.Action.ID, Text: v.Action.Text}
	}

	snapshot.Changes = snapshot.Changes[:0]
	add := func(f health.InsightFinding) {
		severity := "info"
		if f.Safety || f.Kind == "combined" {
			severity = "warning"
		}
		domain := "recovery"
		if f.Destination.Kind == "sleep" {
			domain = "sleep"
		}
		snapshot.Changes = append(snapshot.Changes, health.DailyInsightChange{
			ID: f.Key, Domain: domain, Severity: severity, Title: f.Text, Detail: f.Detail,
			EvidenceIDs: []string{}, Destination: f.Destination,
		})
	}
	start := 1
	if len(view.Findings) > 0 && view.Findings[0].Kind == "trend_positive" {
		start = 0
	}
	for i := start; i < len(view.Findings); i++ {
		add(view.Findings[i])
	}
	for _, l := range view.Lines {
		add(l)
	}

	for i := range snapshot.Domains {
		d := &snapshot.Domains[i]
		d.AIInsight = nil
		d.Insight.Narrative = nil
		d.Insight.NextStep = nil
		d.Insight.Meaning = ""
		d.Insight.Fallback = fallback
		if text := view.DomainTexts[d.Key]; text != "" {
			d.Insight.Observation = text
		}
	}
}
