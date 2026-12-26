package health

import (
	"slices"
	"strings"
	"unicode"
)

// ReaderGender is the grammatical gender a reader chose to be addressed in. Empty
// means it is not known, and no text may show one.
const (
	ReaderGenderSetting   = "reader_gender"
	ReaderGenderMasculine = "masculine"
	ReaderGenderFeminine  = "feminine"
)

// ValidReaderGender reports whether value may be stored.
func ValidReaderGender(value string) bool {
	return value == "" || value == ReaderGenderMasculine || value == ReaderGenderFeminine
}

// ReaderGenderAgrees reports whether a phrase that shows the reader's gender, such
// as "ты спала" or "spavao si", shows the chosen one.
func ReaderGenderAgrees(phrase, gender string) bool {
	if gender != ReaderGenderMasculine && gender != ReaderGenderFeminine {
		return false
	}
	words := strings.FieldsFunc(strings.ToLower(phrase), func(r rune) bool { return !unicode.IsLetter(r) })
	if len(words) == 0 {
		return false
	}
	word := words[0]
	if slices.Contains([]string{"ты", "si", "nisi"}, word) {
		word = words[len(words)-1]
	}
	word = strings.TrimSuffix(strings.TrimSuffix(word, "сь"), "ся")
	feminine := strings.HasSuffix(word, "а") || strings.HasSuffix(word, "ая") || strings.HasSuffix(word, "a") // the last is Latin
	return feminine == (gender == ReaderGenderFeminine)
}
