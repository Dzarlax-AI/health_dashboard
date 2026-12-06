package notify

import (
	"testing"

	"health-receiver/internal/storage"
)

func TestParseWakeFeedbackCallback(t *testing.T) {
	response, date, ok := parseWakeFeedbackCallback("wake:later:2026-08-05")
	if !ok || response != storage.WakeFeedbackLater || date != "2026-08-05" {
		t.Fatalf("response=%q date=%q ok=%v", response, date, ok)
	}
	for _, malformed := range []string{"wake:nope:2026-08-05", "wake:later:05-08-2026", "checkin:later:2026-08-05"} {
		if _, _, ok := parseWakeFeedbackCallback(malformed); ok {
			t.Fatalf("accepted %q", malformed)
		}
	}
}
