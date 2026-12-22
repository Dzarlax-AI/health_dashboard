package apnspush

import (
	"encoding/json"
	"os"
	"strings"
	"unicode"

	"health-receiver/internal/storage"
)

const (
	// MaxPushTitleRunes and MaxPushBodyRunes are the alert text limits shared
	// with the APNs relay, which enforces them again.
	MaxPushTitleRunes = 64
	MaxPushBodyRunes  = 178
)

// PushTextEnabled reports whether pushes may carry inbox-card text instead of
// the neutral strings. It is off by default: the deployed relay rejects the
// title/body request fields until it is upgraded.
func PushTextEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APNS_PUSH_TEXT_ENABLED"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func pushTextForTransport(row *storage.InboxRow, lang, transport string) (string, string) {
	// Keep the personal norm and step counts off the relay even with text enabled.
	if transport == storage.PushTransportRelay && row.ReportFallbackReason == storage.NormGrowthNudge {
		return "", ""
	}
	// An oxygen drop must be recognised on the lock screen, but its values and times
	// stay in the app too.
	if transport == storage.PushTransportRelay && row.ReportFallbackReason == storage.OxygenDropNudge {
		if row.ReportLanguage != "" {
			lang = row.ReportLanguage
		}
		title := storage.ReportInboxTitle(row.Kind, row.ReportFallbackReason, lang)
		switch lang {
		case "ru":
			return title, "Открой Health: там время замера и что делать."
		case "sr":
			return title, "Otvori Health: tamo su vreme merenja i saveti."
		}
		return title, "Open Health for the time of the reading and what to do."
	}
	return PushText(row, lang)
}

// PushText derives the alert title and body for a stored inbox item from the
// same stored report the Inbox card renders (never a recomputation). Prompt
// kinds, items without a stored report and items without suitable text return
// ("", "") so callers keep the neutral payload. Title and body are returned
// together or not at all.
//
//   - morning_report: the "Today: <verdict>" line of the report as title, the
//     reason and action lines that follow it as body.
//   - evening_report: the stored daily decision label as title and its reason
//     as body (the evening card body itself carries no verdict).
//   - sleep_update, guidance_change, nudge, weekly_digest: the card title and
//     the lines after the report's own header line.
func PushText(row *storage.InboxRow, fallbackLang string) (title, body string) {
	if row == nil || !storage.IsReportInboxKind(row.Kind) || row.ReportID == nil {
		return "", ""
	}
	lang := row.ReportLanguage
	if lang == "" {
		lang = fallbackLang
	}
	lines := reportLines(row.ReportPlainBody)

	switch row.Kind {
	case storage.InboxKindMorningReport:
		for i, l := range lines {
			if strings.HasPrefix(l, "⚡") {
				title = l
				var rest []string
				for _, next := range lines[i+1:] {
					if next == "" {
						break
					}
					rest = append(rest, next)
				}
				body = strings.Join(rest, " ")
				break
			}
		}
	case storage.InboxKindEveningReport:
		var ctx struct {
			Decision *struct {
				Label  string `json:"label"`
				Reason string `json:"reason"`
			} `json:"decision"`
		}
		if json.Unmarshal(row.ReportContext, &ctx) == nil && ctx.Decision != nil {
			title, body = ctx.Decision.Label, ctx.Decision.Reason
		}
	default:
		title = storage.ReportInboxTitle(row.Kind, row.ReportFallbackReason, lang)
		// lines[0] is the report's own header; the card title replaces it.
		var rest []string
		for i, l := range lines {
			if i == 0 || l == "" {
				continue
			}
			rest = append(rest, l)
		}
		body = strings.Join(rest, " ")
	}

	title = truncateWords(oneLine(trimLeadingSymbols(title)), MaxPushTitleRunes)
	body = truncateWords(oneLine(body), MaxPushBodyRunes)
	if title == "" || body == "" {
		return "", ""
	}
	return title, body
}

// reportLines normalizes a stored plain body exactly as the Inbox preview does
// and returns its trimmed lines (blank lines kept as "" separators).
func reportLines(plain string) []string {
	norm := storage.NormalizeReportPlainText(plain)
	if norm == "" {
		return nil
	}
	lines := strings.Split(norm, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return lines
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// trimLeadingSymbols drops leading emoji and punctuation (the report header
// icons) so the alert title starts with a word.
func trimLeadingSymbols(s string) string {
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// truncateWords shortens s to at most max runes (including the ellipsis),
// cutting on a word boundary when one exists.
func truncateWords(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	cut := r[:max-1]
	for i := len(cut) - 1; i > 0; i-- {
		if unicode.IsSpace(cut[i]) {
			cut = cut[:i]
			break
		}
	}
	out := strings.TrimRightFunc(string(cut), func(c rune) bool {
		return unicode.IsSpace(c) || strings.ContainsRune(",;:—-–", c)
	})
	return out + "…"
}
