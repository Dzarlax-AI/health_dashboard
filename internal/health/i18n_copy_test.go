package health

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Reader-facing copy is for non-technical people. These checks keep
// statistics jargon, internal names and formal address out of the i18n
// tables. Prompt templates are checked in internal/ai.

var (
	copyCodeSpan    = regexp.MustCompile(`(?s)<code>.*?</code>`)
	copyHTMLTag     = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
	copyFormatVerb  = regexp.MustCompile(`%[-+# 0]*\d*(\.\d+)?[a-zA-Z%]`)
	copyPlaceholder = regexp.MustCompile(`\{[a-z_]+\}`)
	copyLatinWord   = regexp.MustCompile(`[A-Za-z][A-Za-z0-9₂]*`)
)

// copyBannedEverywhere are jargon fragments no locale may show, matched
// case-insensitively as substrings of the stripped text.
var copyBannedEverywhere = []string{
	"σ", "z=", "z =", "z-score", "baseline", "suspect", "canonical", "autonomic",
	"chronic", "vagal", "rebound", "recovery debt", "warmup", "backfill",
	"energybank", "acwr", "rmssd",
}

// copyBannedWords are banned as whole words (they are too short for a
// substring match).
var copyBannedWords = []string{"SD", "CV"}

// Latin words allowed in Russian copy: product and device names and
// established abbreviations without a common Russian form.
var ruLatinAllowlist = map[string]bool{
	"REM": true, "VO2": true, "VO₂": true, "max": true, "Max": true, "Apple": true, "Watch": true,
	"Health": true, "Sync": true, "SpO2": true, "SpO₂": true, "Telegram": true,
}

// ruFormalAddress matches formal Russian "вы" forms as whole words.
var ruFormalAddress = regexp.MustCompile(`(?i)(^|[^\p{L}])(вы|вас|вам|вами|ваш|ваша|ваше|ваши|вашего|вашей|вашему|вашим|ваших|вашу)([^\p{L}]|$)`)

// srFormalAddress matches formal Serbian "vi" possessive/object forms.
var srFormalAddress = regexp.MustCompile(`(?i)(^|[^\p{L}])(vaš|vaša|vaše|vaši|vašeg|vašem|vašu|vašim|vas|vam|vama)([^\p{L}]|$)`)

func stripCopyMarkup(text string) string {
	text = copyCodeSpan.ReplaceAllString(text, " ")
	text = copyHTMLTag.ReplaceAllString(text, " ")
	text = copyFormatVerb.ReplaceAllString(text, " ")
	return copyPlaceholder.ReplaceAllString(text, " ")
}

func sortedCopyKeys(table LangStrings) []string {
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func TestI18nCopyHasNoJargon(t *testing.T) {
	for _, lang := range []string{"en", "ru", "sr"} {
		table := GetStrings(lang)
		for _, key := range sortedCopyKeys(table) {
			text := stripCopyMarkup(table[key])
			lower := strings.ToLower(text)
			for _, banned := range copyBannedEverywhere {
				if strings.Contains(lower, banned) {
					t.Errorf("%s %s contains %q: %q", lang, key, banned, table[key])
				}
			}
			for _, word := range copyLatinWord.FindAllString(text, -1) {
				for _, banned := range copyBannedWords {
					if word == banned {
						t.Errorf("%s %s contains %q: %q", lang, key, banned, table[key])
					}
				}
			}
		}
	}
}

func TestI18nRussianCopyIsRussianAndInformal(t *testing.T) {
	table := GetStrings("ru")
	for _, key := range sortedCopyKeys(table) {
		text := stripCopyMarkup(table[key])
		for _, word := range copyLatinWord.FindAllString(text, -1) {
			if !ruLatinAllowlist[word] {
				t.Errorf("ru %s contains Latin word %q: %q", key, word, table[key])
			}
		}
		if strings.Contains(text, "HRV") {
			t.Errorf("ru %s uses HRV instead of ВСР: %q", key, table[key])
		}
		if ruFormalAddress.MatchString(text) {
			t.Errorf("ru %s uses formal address: %q", key, table[key])
		}
	}
}

func TestI18nSerbianCopyIsInformal(t *testing.T) {
	table := GetStrings("sr")
	for _, key := range sortedCopyKeys(table) {
		if srFormalAddress.MatchString(stripCopyMarkup(table[key])) {
			t.Errorf("sr %s uses formal address: %q", key, table[key])
		}
	}
}

// The checker itself must catch what it claims to catch.
func TestI18nCopyCheckerCatchesKnownViolations(t *testing.T) {
	for _, tc := range []struct {
		text string
		re   *regexp.Regexp
	}{
		{"Проверьте, как ваш сон", ruFormalAddress},
		{"Вы спали меньше", ruFormalAddress},
		{"Vaš san je kraći", srFormalAddress},
	} {
		if !tc.re.MatchString(tc.text) {
			t.Errorf("checker missed %q", tc.text)
		}
	}
	if ruFormalAddress.MatchString("Выбирай спокойный темп") {
		t.Error("checker flagged an informal sentence")
	}
	if got := stripCopyMarkup("<b>%.0f</b> {verdict} <code>settings.x</code> ok"); strings.TrimSpace(strings.Join(strings.Fields(got), " ")) != "ok" {
		t.Errorf("stripCopyMarkup = %q", got)
	}
}
