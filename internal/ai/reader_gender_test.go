package ai

import (
	"strings"
	"testing"

	"health-receiver/internal/dayfacts"
	"health-receiver/internal/health"
)

func TestTextsUseTheChosenGender(t *testing.T) {
	in := dayfacts.Input{Free: true, Other: []dayfacts.Item{{ID: "sleep", Value: "6 ч 10 мин", Usual: "7 ч 30 мин", Off: -1, Side: -1}}}
	for text, own := range map[string]string{
		"Ты спал 6 часов 10 минут, это меньше обычного.":  health.ReaderGenderMasculine,
		"Ты спала 6 часов 10 минут, это меньше обычного.": health.ReaderGenderFeminine,
	} {
		for _, gender := range []string{"", health.ReaderGenderMasculine, health.ReaderGenderFeminine} {
			in.Gender = gender
			if p := NoteProblem(in, text, "ru"); (p == "") != (gender == own) {
				t.Errorf("%q for %q: %q", text, gender, p)
			}
		}
	}
}

// Every prompt drops its rule against showing a gender once the reader chose one.
func TestPromptsFollowTheChosenGender(t *testing.T) {
	prompts := map[string][]string{"ru": {dayAuthorPrompts["ru"]}, "sr": {dayAuthorPrompts["sr"]}, "en": {dayAuthorPrompts["en"]}}
	for lang := range prompts {
		for _, subject := range []string{"sleep", "recovery", "energy", "workout"} {
			p, ok := notePrompt(subject, lang)
			if !ok {
				t.Fatal(lang, subject)
			}
			prompts[lang] = append(prompts[lang], p)
		}
	}
	for lang, list := range prompts {
		for i, p := range list {
			if addressed(p, lang, "") != p {
				t.Errorf("%s %d: changed without a choice", lang, i)
			}
			got := addressed(p, lang, health.ReaderGenderFeminine)
			switch lang {
			case "en":
				if got != p {
					t.Errorf("English prompt %d changed", i)
				}
			default:
				if strings.Contains(got, "без рода") || strings.Contains(got, "without showing their gender") || strings.Contains(got, "show gender") ||
					!strings.Contains(got, map[string]string{"ru": "ты спала", "sr": "spavala si"}[lang]) {
					t.Errorf("%s prompt %d still hides the gender", lang, i)
				}
			}
		}
	}
}

// The words of a poor rest are taken out before the check of advice, not of gender.
func TestUnrestedReaderKeepsTheGenderCheck(t *testing.T) {
	in := dayfacts.Input{Free: true, Load: 1, Other: []dayfacts.Item{{ID: "sleep", Value: "6 ч", Usual: "7 ч 30 мин", Off: -1, Side: -1}}}
	for _, gender := range []string{"", health.ReaderGenderMasculine, health.ReaderGenderFeminine} {
		in.Gender = gender
		if p := NoteProblem(in, "Сон длился 6 часов. Похоже, ты ещё не отдохнула.", "ru"); (p == "") != (gender == health.ReaderGenderFeminine) {
			t.Errorf("%q: %q", gender, p)
		}
	}
}
