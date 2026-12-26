package ai

import (
	"regexp"
	"strings"

	"health-receiver/internal/dayfacts"
)

// The note of a workout ends with its conclusion, in words. takeawayWords are those a
// conclusion is made of, takeawayHarder and takeawayEasier point one way.
var (
	takeawayWords = dayWords(
		[]string{`нагруз*|интенсив*|спокойн*|напряж*|л[её]гк*|легч*|тяжел*|тяжёл*|бодр*|трудн*|проще|размеренн*|обычн*`},
		[]string{`load|intens*|calm*|eas*|hard*|light*|gentl*|demanding|tough*|effort|usual*|ask(?:ed|s)? (?:_ ){0,2}(?:more|less|much)|(?:more|less|much) of (?:you|a workout)`},
		[]string{`optereć*|intenz*|mirn*|lak*|lakš*|tež*|tešk*|napor*|jač*|žustr*|zahtev*|uobičajen*|obično|inače`})
	takeawayHarder = dayWords([]string{`тяжелее|интенсивнее|напряж[её]ннее|труднее`}, []string{`harder|more intense|tougher|more demanding`}, []string{`teže|teži|teža|intenzivnij*|napornij*`})
	takeawayEasier = dayWords([]string{`легче|спокойнее|проще`}, []string{`easier|calmer|lighter|gentler`}, []string{`lakše|lakši|lakša|mirnij*`})
	takeawayNot    = regexp.MustCompile(`(?i)(?:^|\s)(?:не|но|а|not|no|but|ne|nije|ali)\s`)
)

// noteItself is "the game itself": the word shows no gender of the reader.
var noteItself = regexp.MustCompile(`(?i)сама (игра|тренировка|прогулка|ходьба|пробежка|нагрузка|интенсивность|поездка)`)

func takeawayProblem(in dayfacts.Input, text, lang string) string {
	if in.Takeaway == "" {
		return ""
	}
	var last string
	for _, s := range daySentenceEnd.Split(text, -1) {
		if s = strings.TrimSpace(s); s != "" {
			last = s
		}
	}
	switch {
	case !takeawayWords[lang].MatchString(last):
		return "end with the takeaway: what this workout was like beside the earlier ones"
	case noteDigits.MatchString(last):
		return "say the takeaway in the last sentence, in words without numbers"
	case takeawayNot.MatchString(last):
		return ""
	case in.Load > 0 && takeawayEasier[lang].MatchString(last), in.Load < 0 && takeawayHarder[lang].MatchString(last):
		return "the last sentence says the opposite of the takeaway"
	}
	return ""
}
