package explain

import (
	"strings"
	"testing"

	"health-receiver/internal/copylint"
)

func allViewTexts(v ExplanationView) string {
	return strings.ToLower(strings.Join(viewTexts(v), "\n"))
}

// Formula 5 reads the night: no view may call the heart rate "resting", and an HRV from three samples
// carries no data-quality warning in any language.
func TestNightReadinessNamesTheNightChannelsAndNeverWarnsAboutThreeSamples(t *testing.T) {
	bannedByLang := map[string][]string{
		"en": {"resting", "few ", "too little", "still being confirmed", "low quality", "limited", "provisional", "not enough data"},
		"ru": {"покоя", "мало ", "уточняется", "низк", "предварительн"},
		"sr": {"u mirovanju", "malo ", "potvrđuje", "preliminarn"},
	}
	for _, name := range []string{"g6", "g7"} {
		for lang, banned := range bannedByLang {
			e := loadReadiness(t, name)
			views := []ExplanationView{PresentReadiness(e, nil, lang), PresentVital(KeyRestingHR, e, nil, lang), PresentVital(KeyHRV, e, nil, lang)}
			for _, v := range views {
				text := allViewTexts(v)
				for _, word := range banned {
					if strings.Contains(text, word) {
						t.Errorf("%s/%s/%s: contains %q:\n%s", name, lang, v.Key, word, text)
					}
				}
			}
			label := NewTexts(nil, lang).Get("readiness.comp_rhr_night")
			if text := allViewTexts(views[0]); !strings.Contains(text, strings.ToLower(label)) {
				t.Errorf("%s/%s: readiness view never names %q", name, lang, label)
			}
		}
	}
}

func TestNightReadinessPartialBasisAndLatestNight(t *testing.T) {
	want := map[string]string{"en": "based on 2 of 3", "ru": "по 2 из 3", "sr": "na osnovu 2 od 3"}
	for lang, basis := range want {
		partial := PresentReadiness(loadReadiness(t, "g7"), nil, lang)
		var title string
		for _, b := range partial.Blocks {
			if b.Type == BlockContributions {
				title = b.Title
			}
		}
		if !strings.HasSuffix(title, basis) {
			t.Errorf("%s: contributions title %q, want the basis %q", lang, title, basis)
		}
		// The missing night comes with the latest night and its date, from latest_night_hrv only.
		var detail string
		for _, b := range partial.Blocks {
			for _, it := range b.Items {
				if b.Type == BlockContributions && it.Detail != "" {
					detail = it.Detail
				}
			}
		}
		if !strings.Contains(detail, "49") || !strings.Contains(detail, "7") {
			t.Errorf("%s: missing HRV night shows %q, want the latest value 49 with its date", lang, detail)
		}
		full := PresentReadiness(loadReadiness(t, "g6"), nil, lang)
		for _, b := range full.Blocks {
			if b.Type == BlockContributions && strings.Contains(b.Title, basis) {
				t.Errorf("%s: a full basis must not say %q", lang, basis)
			}
		}
	}
}

func TestNightReadinessCopyPassesLint(t *testing.T) {
	for _, name := range []string{"g6", "g7"} {
		for _, lang := range langs {
			e := loadReadiness(t, name)
			for _, v := range []ExplanationView{PresentReadiness(e, nil, lang), PresentVital(KeyRestingHR, e, nil, lang), PresentVital(KeyHRV, e, nil, lang)} {
				for _, text := range levelTexts(v, LevelFactors) {
					if text == "" {
						continue
					}
					// Device names are data, not copy.
					text = strings.ReplaceAll(text, "Apple Watch", "")
					if problems := copylint.CheckCatalog(lang, text); len(problems) > 0 {
						t.Errorf("%s/%s/%s: %q: %v", name, lang, v.Key, text, problems)
					}
				}
			}
		}
	}
}
