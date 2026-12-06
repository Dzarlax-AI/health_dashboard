package health

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	"health-receiver/internal/copylint"
)

// Reader-facing copy is for non-technical people. These checks keep
// statistics jargon, internal names and formal address out of the i18n
// tables. Prompt templates are checked in internal/ai. The rules live in
// internal/copylint, so the metric presentation catalog is held to exactly
// the same lists.

var (
	copyLatinWord        = copylint.LatinWord
	copyBannedEverywhere = copylint.BannedEverywhere
	copyBannedWords      = copylint.BannedWords
	ruLatinAllowlist     = copylint.RuLatinAllowlist
	ruFormalAddress      = copylint.RuFormalAddress
	srFormalAddress      = copylint.SrFormalAddress
	ruFormalImperative   = copylint.RuFormalImperative
	srFormalImperative   = copylint.SrFormalImperative
)

func formalImperatives(re *regexp.Regexp, text string) []string {
	return copylint.FormalImperatives(re, text)
}

func stripCopyMarkup(text string) string { return copylint.StripMarkup(text) }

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
		if found := formalImperatives(ruFormalImperative, text); len(found) > 0 {
			t.Errorf("ru %s uses formal imperative %v: %q", key, found, table[key])
		}
	}
}

func TestI18nSerbianCopyIsInformal(t *testing.T) {
	table := GetStrings("sr")
	for _, key := range sortedCopyKeys(table) {
		text := stripCopyMarkup(table[key])
		if srFormalAddress.MatchString(text) {
			t.Errorf("sr %s uses formal address: %q", key, table[key])
		}
		if found := formalImperatives(srFormalImperative, text); len(found) > 0 {
			t.Errorf("sr %s uses formal imperative %v: %q", key, found, table[key])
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
	// Isolated formal imperatives, with no pronoun to give them away.
	for _, tc := range []struct {
		text string
		re   *regexp.Regexp
	}{
		{"Проверьте сон.", ruFormalImperative},
		{"Подтвердите время пробуждения.", ruFormalImperative},
		{"Сегодня отдохните", ruFormalImperative},
		{"Откройте приложение на телефоне.", ruFormalImperative},
		{"Proverite san.", srFormalImperative},
		{"Danas se odmorite", srFormalImperative},
		{"Pogledajte aplikaciju.", srFormalImperative},
	} {
		if len(formalImperatives(tc.re, tc.text)) == 0 {
			t.Errorf("checker missed formal imperative in %q", tc.text)
		}
	}
	// Informal negative controls must pass.
	for _, tc := range []struct {
		text string
		re   *regexp.Regexp
	}{
		{"Проверь сон.", ruFormalImperative},
		{"Подтверди время пробуждения.", ruFormalImperative},
		{"Сегодня отдохни", ruFormalImperative},
		{"Открой приложение на телефоне.", ruFormalImperative},
		{"Держи нагрузку лёгкой.", ruFormalImperative},
		{"Proveri san.", srFormalImperative},
		{"Danas se odmori", srFormalImperative},
		{"Pogledaj aplikaciju.", srFormalImperative},
		{"Drži opterećenje laganim.", srFormalImperative},
	} {
		if found := formalImperatives(tc.re, tc.text); len(found) > 0 {
			t.Errorf("checker flagged informal %q as formal %v", tc.text, found)
		}
	}
	if got := stripCopyMarkup("<b>%.0f</b> {verdict} <code>settings.x</code> ok"); strings.TrimSpace(strings.Join(strings.Fields(got), " ")) != "ok" {
		t.Errorf("stripCopyMarkup = %q", got)
	}
}
