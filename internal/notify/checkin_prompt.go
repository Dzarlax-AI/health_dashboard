package notify

import (
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// CheckinOption is a single localized answer choice in canonical server order.
type CheckinOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// CheckinPromptOptions returns the localized title and canonical ordered
// answer options shared across iOS and Web.
func CheckinPromptOptions(lang string) (string, []CheckinOption) {
	t := health.GetStrings(lang)
	return t["checkin_prompt_text"], []CheckinOption{
		{ID: storage.CheckinAnswerGreat, Label: t["checkin_btn_great"]},
		{ID: storage.CheckinAnswerOK, Label: t["checkin_btn_ok"]},
		{ID: storage.CheckinAnswerMeh, Label: t["checkin_btn_meh"]},
		{ID: storage.CheckinAnswerSick, Label: t["checkin_btn_sick"]},
	}
}
