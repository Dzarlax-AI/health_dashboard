package notify

import (
	"testing"
)

func TestCheckinPromptButtons(t *testing.T) {
	rows, _ := buildCheckinPromptButtons("ru", "2026-05-18")
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 2 {
		t.Fatalf("expected 2x2 keyboard, got %d rows", len(rows))
	}
	want := []string{
		"checkin:great:2026-05-18",
		"checkin:ok:2026-05-18",
		"checkin:meh:2026-05-18",
		"checkin:sick:2026-05-18",
	}
	got := []string{
		rows[0][0].CallbackData,
		rows[0][1].CallbackData,
		rows[1][0].CallbackData,
		rows[1][1].CallbackData,
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("button %d callback: got %q want %q", i, got[i], want[i])
		}
	}
	// At least the first button text should differ between en and ru.
	rowsEN, _ := buildCheckinPromptButtons("en", "2026-05-18")
	if rowsEN[0][0].Text == rows[0][0].Text {
		t.Errorf("en and ru labels collided: %q", rowsEN[0][0].Text)
	}
}

func TestParseCheckinCallback(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		answer string
		date   string
		ok     bool
	}{
		{"valid great", "checkin:great:2026-05-18", "great", "2026-05-18", true},
		{"valid sick", "checkin:sick:2026-01-01", "sick", "2026-01-01", true},
		{"wrong prefix", "ping:great:2026-05-18", "", "", false},
		{"bad answer", "checkin:wonderful:2026-05-18", "", "", false},
		{"missing date", "checkin:great", "", "", false},
		{"empty", "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answer, date, ok := parseCheckinCallback(tc.input)
			if ok != tc.ok || answer != tc.answer || date != tc.date {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", answer, date, ok, tc.answer, tc.date, tc.ok)
			}
		})
	}
}

// SendCheckinPrompt orchestration tests use fakes.
