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
// as "ты спала" or "spavao si", shows the chosen one in every word.
func ReaderGenderAgrees(phrase, gender string) bool {
	if gender != ReaderGenderMasculine && gender != ReaderGenderFeminine {
		return false
	}
	words := strings.FieldsFunc(strings.ToLower(phrase), func(r rune) bool { return !unicode.IsLetter(r) })
	for i, word := range words {
		if i > 0 && slices.Contains(genderPrepositions, words[i-1]) || slices.Contains(NotReaderVerbs, word) {
			continue
		}
		if shown := wordGender(word); shown != "" && shown != gender {
			return false
		}
	}
	return true
}

// NotReaderVerbs are words that end like a past tense and tell nothing of the reader.
var NotReaderVerbs = []string{"дела", "тела", "сила", "сначала", "начала", "правила", "зал", "стол", "футбол", "волейбол", "deo", "posao", "pola", "cela", "mala"}

// genderPrepositions come before a noun: "ты спал после футбола".
var genderPrepositions = []string{"после", "до", "из", "для", "от", "без", "с", "со", "у", "в", "во", "на", "за", "около", "posle", "pre", "do", "iz", "za", "od", "bez", "sa", "s", "u", "na", "oko"}

var (
	masculineStates = []string{"готов", "уверен", "должен", "сам", "отдохнувший", "spreman", "umoran", "oporavljen", "siguran", "aktivan", "odmoran"}
	feminineStates  = []string{"готова", "уверена", "должна", "сама", "отдохнувшая", "spremna", "umorna", "oporavljena", "sigurna", "aktivna", "odmorna"}
)

// wordGender is the gender a word shows, "" when it shows none.
func wordGender(word string) string {
	ends := func(endings ...string) bool {
		return slices.ContainsFunc(endings, func(end string) bool { return strings.HasSuffix(word, end) })
	}
	switch {
	case slices.Contains(masculineStates, word) || ends("л", "лся", "ao", "eo", "uo", "io"):
		return ReaderGenderMasculine
	case slices.Contains(feminineStates, word) || ends("ла", "лась", "la"):
		return ReaderGenderFeminine
	}
	return ""
}
