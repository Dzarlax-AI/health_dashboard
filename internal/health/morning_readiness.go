package health

// CanonicalReadiness is the single recovery value a morning surface shows.
type CanonicalReadiness struct {
	Score int
	Label string
	// Date is the day the score belongs to.
	Date string
	// Preliminary marks a value for the briefing day that is not confirmed
	// (capped, accruing, or no same-day evidence yet).
	Preliminary bool
}

// MorningCanonicalReadiness selects the recovery score exactly the way the
// Today screen's recovery ring does: a served (not missing/stale) briefing
// shows readiness_today, anything else shows readiness_latest with its own
// day. The morning report line and the AI evidence both read this so one
// report never carries two numbers under the same name. It only selects
// served values; no score is computed here.
func MorningCanonicalReadiness(b *BriefingResponse, lang string) (CanonicalReadiness, bool) {
	if b == nil {
		return CanonicalReadiness{}, false
	}
	s := b.ReadinessServing
	served := s != nil && !b.ReadinessNoScore() && s.Status != ReadinessServingMissing && s.Status != ReadinessServingStale && b.Date != ""
	// A served 0 is a real score (readiness is clamped to [0, 100]); the ring shows it too.
	if served {
		score := b.ReadinessToday
		if score < 0 {
			score = 0
		}
		if score > 100 {
			score = 100
		}
		return CanonicalReadiness{
			Score: score, Label: b.ReadinessTodayLabel, Date: b.Date,
			Preliminary: s.Status != ReadinessServingFresh || s.Confidence != ReadinessConfidenceFinal,
		}, true
	}
	if l := b.ReadinessLatest; l != nil {
		score := int(l.Value)
		if score < 0 {
			score = 0
		}
		if score > 100 {
			score = 100
		}
		return CanonicalReadiness{
			Score: score, Label: ReadinessLabel(score, GetStrings(lang)), Date: l.Date,
			Preliminary: l.Date != "" && l.Date == b.Date,
		}, true
	}
	return CanonicalReadiness{}, false
}
