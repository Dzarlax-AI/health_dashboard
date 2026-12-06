// Package copylint holds the reader-facing copy rules shared by every
// place that stores user-visible text: the i18n tables in internal/health
// and the metric presentation catalog. Reader copy is for non-technical
// people, so statistics jargon, internal names and formal address stay out.
// Rules, not data: the package never reads a table itself.
package copylint

import (
	"regexp"
	"strings"
)

var (
	codeSpan    = regexp.MustCompile(`(?s)<code>.*?</code>`)
	htmlTag     = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
	formatVerb  = regexp.MustCompile(`%[-+# 0]*\d*(\.\d+)?[a-zA-Z%]`)
	placeholder = regexp.MustCompile(`\{[a-z_]+\}`)
	// LatinWord finds Latin-script words, including SpO₂-style subscripts.
	LatinWord = regexp.MustCompile(`[A-Za-z][A-Za-z0-9₂]*`)
)

// BannedEverywhere are jargon fragments no locale may show, matched
// case-insensitively as substrings of the stripped text.
var BannedEverywhere = []string{
	"σ", "z=", "z =", "z-score", "baseline", "suspect", "canonical", "autonomic",
	"chronic", "vagal", "rebound", "recovery debt", "warmup", "backfill",
	"energybank", "acwr", "rmssd",
}

// BannedWords are banned as whole words (too short for a substring match).
var BannedWords = []string{"SD", "CV"}

// CatalogBannedEverywhere and CatalogBannedWords extend the lists above for
// the metric presentation catalog only. They come from the plan lint list and
// the terminology audit; the i18n tables predate them and still carry some.
var (
	CatalogBannedEverywhere = []string{
		"deviation", "provisional", "threshold", "anomal", "parasympathetic",
		"payload", "tenant",
	}
	CatalogBannedWords = []string{"z"}
)

// RuLatinAllowlist lists Latin words allowed in Russian copy: product and
// device names and established abbreviations without a common Russian form.
var RuLatinAllowlist = map[string]bool{
	"REM": true, "VO2": true, "VO₂": true, "max": true, "Max": true, "Apple": true, "Watch": true,
	"Health": true, "Sync": true, "SpO2": true, "SpO₂": true, "Telegram": true,
	// Vitamin letters are standard notation, e.g. "Витамин B12".
	"A": true, "C": true, "D": true, "E": true, "K": true,
	"B1": true, "B2": true, "B3": true, "B5": true, "B6": true, "B7": true, "B12": true,
}

// RuFormalAddress matches formal Russian "вы" forms as whole words.
var RuFormalAddress = regexp.MustCompile(`(?i)(^|[^\p{L}])(вы|вас|вам|вами|ваш|ваша|ваше|ваши|вашего|вашей|вашему|вашим|ваших|вашу)([^\p{L}]|$)`)

// SrFormalAddress matches formal Serbian "vi" possessive/object forms.
var SrFormalAddress = regexp.MustCompile(`(?i)(^|[^\p{L}])(vaš|vaša|vaše|vaši|vašeg|vašem|vašu|vašim|vas|vam|vama)([^\p{L}]|$)`)

// Formal plural imperatives without a pronoun: RU "Проверьте", "Подтвердите",
// "Отдохните"; SR "Proverite", "Pogledajte". Informal forms end in -ь/-и/-й
// (RU) or -i/-j (SR). Go's \b is ASCII-only, so word edges are explicit.
var (
	RuFormalImperative = regexp.MustCompile(`(?:^|[^\p{L}])(\p{L}+(?:ите|йте|ьте))(?:[^\p{L}]|$)`)
	SrFormalImperative = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(\p{L}+(?:ite|jte))(?:[^\p{L}]|$)`)
)

// FormalImperativeAllowlist names words that end like a formal imperative
// but are not one. Keep it explicit; it is empty because no text needs it.
var FormalImperativeAllowlist = map[string]bool{}

// FormalImperatives returns the formal imperatives matched by re in text.
func FormalImperatives(re *regexp.Regexp, text string) []string {
	var found []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if !FormalImperativeAllowlist[strings.ToLower(m[1])] {
			found = append(found, m[1])
		}
	}
	return found
}

// StripMarkup removes code spans, HTML tags, printf verbs and {placeholders}.
func StripMarkup(text string) string {
	text = codeSpan.ReplaceAllString(text, " ")
	text = htmlTag.ReplaceAllString(text, " ")
	text = formatVerb.ReplaceAllString(text, " ")
	return placeholder.ReplaceAllString(text, " ")
}

// Check applies the shared rules to one text in one language (en, ru, sr)
// and returns a description of each violation. Serbian is written in Latin
// script, so only RU gets the Latin-word rule.
func Check(lang, text string) []string {
	return check(lang, text, false)
}

// CheckCatalog is Check plus the catalog-only banned terms.
func CheckCatalog(lang, text string) []string {
	return check(lang, text, true)
}

func check(lang, raw string, catalog bool) []string {
	var problems []string
	text := StripMarkup(raw)
	lower := strings.ToLower(text)
	banned := BannedEverywhere
	words := BannedWords
	if catalog {
		banned = append(append([]string{}, banned...), CatalogBannedEverywhere...)
		words = append(append([]string{}, words...), CatalogBannedWords...)
	}
	for _, term := range banned {
		if strings.Contains(lower, term) {
			problems = append(problems, "contains banned term "+quote(term))
		}
	}
	for _, word := range LatinWord.FindAllString(text, -1) {
		for _, term := range words {
			if word == term || (catalog && len(term) == 1 && strings.EqualFold(word, term)) {
				problems = append(problems, "contains banned word "+quote(term))
			}
		}
	}
	switch lang {
	case "ru":
		for _, word := range LatinWord.FindAllString(text, -1) {
			if !RuLatinAllowlist[word] {
				problems = append(problems, "contains Latin word "+quote(word))
			}
		}
		if strings.Contains(text, "HRV") {
			problems = append(problems, "uses HRV instead of ВСР")
		}
		if RuFormalAddress.MatchString(text) {
			problems = append(problems, "uses formal address")
		}
		if found := FormalImperatives(RuFormalImperative, text); len(found) > 0 {
			problems = append(problems, "uses formal imperative "+strings.Join(found, ","))
		}
	case "sr":
		if SrFormalAddress.MatchString(text) {
			problems = append(problems, "uses formal address")
		}
		if found := FormalImperatives(SrFormalImperative, text); len(found) > 0 {
			problems = append(problems, "uses formal imperative "+strings.Join(found, ","))
		}
	}
	return problems
}

func quote(s string) string { return `"` + s + `"` }
