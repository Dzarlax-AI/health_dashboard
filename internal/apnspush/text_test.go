package apnspush

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"

	"health-receiver/internal/storage"
)

func textRow(kind, lang, plain, fallback, ctx string) *storage.InboxRow {
	id := uuid.New()
	row := &storage.InboxRow{ID: uuid.New(), Kind: kind, ReportID: &id, ReportLanguage: lang, ReportPlainBody: plain, ReportFallbackReason: fallback}
	if ctx != "" {
		row.ReportContext = json.RawMessage(ctx)
	}
	return row
}

func TestNormGrowthTextStaysOffRelay(t *testing.T) {
	row := textRow(storage.InboxKindNudge, "en", "Header\nActivity text\nSteps", storage.NormGrowthNudge, "")
	if title, body := pushTextForTransport(row, "en", storage.PushTransportRelay); title != "" || body != "" {
		t.Fatal("relay received norm text")
	}
	if title, body := pushTextForTransport(row, "en", storage.PushTransportDirect); title != "Your usual day has grown" || body != "Activity text Steps" {
		t.Fatalf("direct alert: %q %q", title, body)
	}
}

func TestPushTextPerKind(t *testing.T) {
	morning := "<b>🌅 Morning report — 2026-12-06</b>\n\n⚡ <b>Today: Recover</b>\nHRV is below your baseline.\nKeep activity light today.\n\n<b>Sleep</b>\n7h 10m"
	cases := []struct {
		name        string
		row         *storage.InboxRow
		title, body string
	}{
		{"morning", textRow(storage.InboxKindMorningReport, "en", morning, "", ""), "Today: Recover", "HRV is below your baseline. Keep activity light today."},
		{"morning ru", textRow(storage.InboxKindMorningReport, "ru", "<b>🌅 Утренний отчёт — 2026-12-06</b>\n\n⚡ <b>Сегодня: Восстановление</b>\nВариабельность ниже нормы.\nДержи нагрузку лёгкой.\n\nСон", "", ""), "Сегодня: Восстановление", "Вариабельность ниже нормы. Держи нагрузку лёгкой."},
		{"evening", textRow(storage.InboxKindEveningReport, "en", "<b>🌆 Evening — d</b>\n\n  👟 5000", "", `{"decision":{"label":"Easy day","reason":"Energy is low this evening."}}`), "Easy day", "Energy is low this evening."},
		{"evening no decision", textRow(storage.InboxKindEveningReport, "en", "body", "", `{"decision":null}`), "", ""},
		{"sleep", textRow(storage.InboxKindSleepUpdate, "en", "<b>😴 Updated sleep analysis</b>\nNew data arrived for the night of 2026-12-06.\n7h → 7h 30m\n\nSleep was longer.", "", ""), "Updated Sleep Analysis", "New data arrived for the night of 2026-12-06. 7h → 7h 30m Sleep was longer."},
		{"guidance", textRow(storage.InboxKindGuidanceChange, "en", "<b>Your recommendation changed</b>\nRecover → Train\nA finalized sleep record changed the guidance.", "", ""), "Guidance Updated", "Recover → Train A finalized sleep record changed the guidance."},
		{"nudge", textRow(storage.InboxKindNudge, "en", "<b>Energy Bank</b>\n\nCalibrating needs 3 more days.", "energy_backfill", ""), "Energy Bank Calibration", "Calibrating needs 3 more days."},
		{"digest", textRow(storage.InboxKindWeeklyDigest, "ru", "<b>Недельный дайджест</b>\n\nНайдены пропуски сна.", "", ""), "Еженедельный дайджест", "Найдены пропуски сна."},
		{"header only", textRow(storage.InboxKindNudge, "en", "<b>Only header</b>", "", ""), "", ""},
		{"prompt checkin", textRow(storage.InboxKindPromptCheckin, "en", "x\ny", "", ""), "", ""},
		{"prompt wake", textRow(storage.InboxKindPromptWakeFeedback, "en", "x\ny", "", ""), "", ""},
		{"prompt context", textRow(storage.InboxKindPromptContext, "en", "x\ny", "", ""), "", ""},
		{"morning without verdict line", textRow(storage.InboxKindMorningReport, "en", "no marker\nhere", "", ""), "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			title, body := PushText(tc.row, "en")
			if title != tc.title || body != tc.body {
				t.Fatalf("PushText = (%q, %q), want (%q, %q)", title, body, tc.title, tc.body)
			}
		})
	}
	if title, body := PushText(nil, "en"); title != "" || body != "" {
		t.Fatalf("nil row must yield empty text")
	}
	noReport := textRow(storage.InboxKindMorningReport, "en", morning, "", "")
	noReport.ReportID = nil
	if title, body := PushText(noReport, "en"); title != "" || body != "" {
		t.Fatalf("row without report must yield empty text")
	}
}

func TestPushTextTruncatesCyrillicOnWordBoundary(t *testing.T) {
	long := strings.Repeat("Восстановление организма требует внимания ", 10)
	row := textRow(storage.InboxKindMorningReport, "ru", "<b>h</b>\n\n⚡ "+strings.Repeat("Сегодня особенно длинный вердикт ", 5)+"\n"+long, "", "")
	title, body := PushText(row, "ru")
	if utf8.RuneCountInString(title) > MaxPushTitleRunes || utf8.RuneCountInString(body) > MaxPushBodyRunes {
		t.Fatalf("limits exceeded: %d/%d", utf8.RuneCountInString(title), utf8.RuneCountInString(body))
	}
	for _, s := range []string{title, body} {
		if !strings.HasSuffix(s, "…") || !utf8.ValidString(s) {
			t.Fatalf("expected valid truncated text with ellipsis, got %q", s)
		}
		trimmed := strings.TrimSuffix(s, "…")
		last := trimmed[strings.LastIndex(trimmed, " ")+1:]
		if last != "Сегодня" && last != "особенно" && last != "длинный" && last != "вердикт" && last != "Восстановление" && last != "организма" && last != "требует" && last != "внимания" {
			t.Fatalf("cut inside a word: %q", s)
		}
	}
	if got := truncateWords("short", 10); got != "short" {
		t.Fatalf("short text changed: %q", got)
	}
	if got := truncateWords(strings.Repeat("я", 100), 10); utf8.RuneCountInString(got) != 10 {
		t.Fatalf("single long word: %q", got)
	}
}

func TestPushTextEnabledGate(t *testing.T) {
	t.Setenv("APNS_PUSH_TEXT_ENABLED", "")
	if PushTextEnabled() {
		t.Fatal("must default to off")
	}
	t.Setenv("APNS_PUSH_TEXT_ENABLED", "false")
	if PushTextEnabled() {
		t.Fatal("false must be off")
	}
	t.Setenv("APNS_PUSH_TEXT_ENABLED", "true")
	if !PushTextEnabled() {
		t.Fatal("true must be on")
	}
}

func TestBuildPayloadWithTextGateOffIsByteIdentical(t *testing.T) {
	item, reg := uuid.New(), uuid.New()
	for _, kind := range []string{storage.InboxKindMorningReport, storage.InboxKindEveningReport, storage.InboxKindSleepUpdate, storage.InboxKindGuidanceChange, storage.InboxKindWeeklyDigest, storage.InboxKindNudge, storage.InboxKindPromptCheckin, storage.InboxKindPromptWakeFeedback, storage.InboxKindPromptContext} {
		a, err := BuildPayloadForKind(kind, "ru", item, reg)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := BuildPayloadForKindWithText(kind, "ru", item, reg, "", "")
		if string(a) != string(b) {
			t.Fatalf("%s differs", kind)
		}
	}
}

func TestBuildPayloadWithTextUsesTextForNonPrompts(t *testing.T) {
	item, reg := uuid.New(), uuid.New()
	for _, kind := range []string{storage.InboxKindMorningReport, storage.InboxKindEveningReport, storage.InboxKindSleepUpdate, storage.InboxKindGuidanceChange, storage.InboxKindWeeklyDigest, storage.InboxKindNudge} {
		raw, err := BuildPayloadForKindWithText(kind, "en", item, reg, "Today: Recover", "Keep it light.")
		if err != nil {
			t.Fatal(err)
		}
		var p struct {
			APS struct {
				Alert map[string]string `json:"alert"`
				Sound string            `json:"sound"`
			} `json:"aps"`
			Kind string `json:"kind"`
			Item string `json:"inbox_item_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if p.APS.Alert["title"] != "Today: Recover" || p.APS.Alert["body"] != "Keep it light." || p.Kind != kind || p.Item != item.String() || p.APS.Sound != "default" {
			t.Fatalf("%s: %s", kind, raw)
		}
	}
	// Morning with text keeps the same envelope as the neutral morning payload.
	neutral, _ := BuildPayloadForKind(storage.InboxKindMorningReport, "en", item, reg)
	withText, _ := BuildPayloadForKindWithText(storage.InboxKindMorningReport, "en", item, reg, "Morning Report", "Your morning report is ready.")
	if string(neutral) != string(withText) {
		t.Fatalf("envelope drift:\n%s\n%s", neutral, withText)
	}
	// Prompts ignore text entirely.
	for _, kind := range []string{storage.InboxKindPromptCheckin, storage.InboxKindPromptWakeFeedback, storage.InboxKindPromptContext} {
		a, _ := BuildPayloadForKind(kind, "en", item, reg)
		b, _ := BuildPayloadForKindWithText(kind, "en", item, reg, "T", "B")
		if string(a) != string(b) {
			t.Fatalf("%s must stay neutral", kind)
		}
	}
}

func TestRelayRequestOmitsEmptyText(t *testing.T) {
	raw, _ := json.Marshal(RelayDeliveryRequest{GrantSecret: "s", Kind: "nudge", Locale: "en", InboxItemID: "i", RegID: "r", APNsID: "a", ExpiresAt: 1})
	if strings.Contains(string(raw), "title") || strings.Contains(string(raw), "body") {
		t.Fatalf("unexpected fields: %s", raw)
	}
	raw, _ = json.Marshal(RelayDeliveryRequest{Kind: "nudge", Title: "T", Body: "B"})
	if !strings.Contains(string(raw), `"title":"T"`) || !strings.Contains(string(raw), `"body":"B"`) {
		t.Fatalf("missing text: %s", raw)
	}
}
