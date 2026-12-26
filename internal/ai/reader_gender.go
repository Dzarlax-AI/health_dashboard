package ai

import (
	"strings"

	"health-receiver/internal/health"
)

// genderLines are the rules of the prompts that hide the reader's gender.
var genderLines = map[string][]string{
	"ru": {
		"- На «ты», но без рода: ни «спал», ни «устала», ни «готов», ни «сам».",
		"- На «ты», но без рода: ни «спал», ни «устала». Проще говорить о событии: «ночь была короткой», «теннис вышел долгим».",
		"- На «ты», но без рода: ни «спал», ни «устала». Если фраза из-за этого звучит неуклюже, сделай подлежащим сон, пульс или тренировку.",
	},
	"sr": {
		serbianNoGender,
		serbianNoGenderDay,
		" If that makes a phrase clumsy, make sleep, the pulse or the workout the subject.",
		", without showing their gender",
	},
}

const (
	serbianNoGender    = `: no past tense or adjectives about the reader that show gender, such as "spavao si" or "umorna"`
	serbianNoGenderDay = `: no past tense or adjectives about the reader that show gender, such as "spavao si", "umorna" or "spreman"; write "bilo je manje sna" instead`
)

// addressed lets a prompt speak to the reader in the gender they chose. English
// shows none, and an unknown gender leaves the prompt as it is.
func addressed(prompt, lang, gender string) string {
	masculine := gender == health.ReaderGenderMasculine
	if !masculine && gender != health.ReaderGenderFeminine || genderLines[lang] == nil {
		return prompt
	}
	for _, line := range genderLines[lang] {
		prompt = strings.ReplaceAll(prompt, line, "")
	}
	form := map[string]string{
		"ru": "- На «ты». Человек выбрал женский род, в прошедшем времени пиши так: «ты спала 6 часов 10 минут», «ты играла».",
		"sr": `- The reader chose the feminine gender: "spavala si 6 sati i 10 minuta", "igrala si".`,
	}
	if masculine {
		form = map[string]string{
			"ru": "- На «ты». Человек выбрал мужской род, в прошедшем времени пиши так: «ты спал 6 часов 10 минут», «ты играл».",
			"sr": `- The reader chose the masculine gender: "spavao si 6 sati i 10 minuta", "igrao si".`,
		}
	}
	more := map[string]string{
		"ru": " Говори с человеком прямо, где это естественно, но не начинай с «ты» каждое предложение. Другой род не используй.",
		"sr": " Speak to the reader directly where it is natural, but do not begin every sentence that way. Never use the other gender.",
	}
	return prompt + "\n\n" + form[lang] + more[lang]
}
