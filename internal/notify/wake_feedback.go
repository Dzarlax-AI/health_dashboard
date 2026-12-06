package notify

import (
	"fmt"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

type WakeFeedbackStore interface {
	GetDerivedMetric(metricName, metricDate string) (*storage.DerivedMetric, error)
	HasRecentDerivedMetricFeedback(metricName, channel, beforeDate string, days int) (bool, error)
	SaveDerivedMetricFeedbackPrompted(feedback storage.DerivedMetricFeedback) (bool, error)
}

// WakeFeedbackPromptOptions returns the localized prompt text and canonical
// ordered answer options shared across iOS and Web.
func WakeFeedbackPromptOptions(lang string, wake time.Time) (string, []CheckinOption) {
	t := health.GetStrings(lang)
	opts := []CheckinOption{
		{ID: storage.WakeFeedbackConfirmed, Label: t["wake_feedback_btn_yes"]},
		{ID: storage.WakeFeedbackEarlier, Label: t["wake_feedback_btn_earlier"]},
		{ID: storage.WakeFeedbackLater, Label: t["wake_feedback_btn_later"]},
		{ID: storage.WakeFeedbackReturnedSleep, Label: t["wake_feedback_btn_returned"]},
	}
	text := t["wake_feedback_prompt"]
	if !wake.IsZero() {
		text = fmt.Sprintf(t["wake_feedback_prompt"], wake.Format("15:04"))
	}
	return text, opts
}
