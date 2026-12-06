package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

const WakeFeedbackCallbackPrefix = "wake"

type WakeFeedbackStore interface {
	GetDerivedMetric(metricName, metricDate string) (*storage.DerivedMetric, error)
	HasRecentDerivedMetricFeedback(metricName, channel, beforeDate string, days int) (bool, error)
	SaveDerivedMetricFeedbackPrompted(feedback storage.DerivedMetricFeedback) (bool, error)
}

// WakeFeedbackPromptOptions returns the localized prompt text and canonical
// ordered answer options shared across Telegram, iOS, and Web.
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

func buildWakeFeedbackPrompt(lang, date string, wake time.Time) ([][]InlineButton, string) {
	text, opts := WakeFeedbackPromptOptions(lang, wake)
	rows := [][]InlineButton{
		{
			{Text: opts[0].Label, CallbackData: fmt.Sprintf("%s:%s:%s", WakeFeedbackCallbackPrefix, opts[0].ID, date)},
			{Text: opts[1].Label, CallbackData: fmt.Sprintf("%s:%s:%s", WakeFeedbackCallbackPrefix, opts[1].ID, date)},
		},
		{
			{Text: opts[2].Label, CallbackData: fmt.Sprintf("%s:%s:%s", WakeFeedbackCallbackPrefix, opts[2].ID, date)},
			{Text: opts[3].Label, CallbackData: fmt.Sprintf("%s:%s:%s", WakeFeedbackCallbackPrefix, opts[3].ID, date)},
		},
	}
	return rows, text
}

// DeliverWakeFeedbackToTelegram delivers an already-committed canonical wake
// feedback prompt to Telegram using its durable delivery key, guarded by the
// live telegram_notifications_enabled barrier.
func DeliverWakeFeedbackToTelegram(bot CheckinBot, db *storage.DB, lang string, feedback storage.DerivedMetricFeedback, location *time.Location) error {
	if bot == nil || db == nil || feedback.MetricDate == "" || feedback.PromptMessageID != nil || feedback.Response != "" {
		return nil
	}
	if enabled, checkErr := checkTelegramNotificationsEnabled(db); checkErr != nil {
		return checkErr
	} else if !enabled {
		return nil
	}
	var wake time.Time
	if err := json.Unmarshal(feedback.ProposedValue, &wake); err != nil {
		return fmt.Errorf("decode saved wake feedback proposal: %w", err)
	}
	date := feedback.MetricDate
	key := "prompt:wake_feedback:" + date
	ctx, cancel := context.WithTimeout(context.Background(), notificationDeliveryTimeout)
	token, reserved, err := db.ReserveNotificationDelivery(ctx, key)
	cancel()
	if err != nil || !reserved {
		return err
	}
	if enabled, checkErr := checkTelegramNotificationsEnabled(db); checkErr != nil {
		return errors.Join(checkErr, completeNotificationDelivery(db, key, token, "failed", "archive_unavailable"))
	} else if !enabled {
		_ = completeNotificationDelivery(db, key, token, "failed", "telegram_disabled")
		return nil
	}
	rows, text := buildWakeFeedbackPrompt(lang, date, wake.In(location))
	msgID, err := bot.SendInlineKeyboard(text, rows)
	if err != nil {
		status, code := deliveryFailureStatus(err)
		return errors.Join(err, completeNotificationDelivery(db, key, token, status, code))
	}
	attachCtx, attachCancel := context.WithTimeout(context.Background(), notificationDeliveryTimeout)
	attachErr := db.AttachWakeFeedbackTelegramMessageID(attachCtx, date, msgID)
	attachCancel()
	if attachErr != nil {
		return errors.Join(attachErr, completeNotificationDelivery(db, key, token, "sent", ""))
	}
	return completeNotificationDelivery(db, key, token, "sent", "")
}

func parseWakeFeedbackCallback(payload string) (response, date string, ok bool) {
	parts := strings.Split(payload, ":")
	if len(parts) != 3 || parts[0] != WakeFeedbackCallbackPrefix {
		return "", "", false
	}
	if err := storage.ValidateWakeFeedbackResponse(parts[1]); err != nil {
		return "", "", false
	}
	if _, err := time.Parse("2006-01-02", parts[2]); err != nil {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func wakeFeedbackAckText(lang, response string) string {
	t := health.GetStrings(lang)
	switch response {
	case storage.WakeFeedbackConfirmed:
		return t["wake_feedback_ack_yes"]
	case storage.WakeFeedbackEarlier, storage.WakeFeedbackLater, storage.WakeFeedbackReturnedSleep:
		return t["wake_feedback_ack_adjust"]
	default:
		return ""
	}
}
