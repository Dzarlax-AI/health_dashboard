package insight

import (
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/conclusion"
)

// Conclusion is the published conclusion of the day in words.
type Conclusion struct {
	Kind         string
	Phrase       conclusion.Phrase
	Provisional  bool
	PublishedAt  time.Time
	Cause        string
	Note         string
	WordingState string
	// Daytime: the caption of the morning assessment no longer belongs to the card.
	Daytime bool
}

// ApplyConclusion replaces the verdict's words with the conclusion. The text
// already holds the advice, so the separate action and the bedtime hint go.
// Mode, readiness, revision, findings and monitor stay.
func ApplyConclusion(view *View, c Conclusion, lang string) {
	v := view.Verdict
	status := ""
	if v.State != "ready" && v.State != "preliminary" {
		// "The watch is silent" stays as a line; what is known is shown anyway.
		status = v.Title
	}
	v.Conclusion, v.WordingState = c.Kind, c.WordingState
	v.Title, v.Reason = c.Phrase.Emoji+" "+c.Phrase.Title, c.Phrase.Text
	v.Action, v.Routine, v.ReasonFindingKey = nil, false, ""
	view.Evening = nil
	if c.Daytime {
		v.AssessedLabel = ""
	}
	if c.Provisional || v.State != "ready" {
		v.State = "preliminary"
		v.Badge, _ = dbtmetrics.Presentation().InsightText("verdict.preliminary_badge", lang)
	}
	v.UpdatedAt, v.UpdateReason, v.UpdateLabel = nil, "", status
	if c.Note != "" {
		at := c.PublishedAt
		v.UpdatedAt, v.UpdateReason, v.UpdateLabel = &at, "other", c.Note
		if c.Cause != "activity_changed" {
			v.UpdateReason = "sleep_corrected"
		}
	}
}
