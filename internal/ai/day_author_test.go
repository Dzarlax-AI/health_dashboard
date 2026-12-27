package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/conclusion"
	"health-receiver/internal/dayfacts"
)

func dayPtr[T any](v T) *T { return &v }

func dayBrief(t *testing.T, kind, lang string, restrictions ...string) conclusion.Brief {
	t.Helper()
	b, ok := conclusion.BriefFor(conclusion.Facts{Date: "2026-06-30", Kind: kind, Part: "evening", Restrictions: restrictions}, lang, "")
	if !ok {
		t.Fatal("no brief for " + kind)
	}
	return b
}

// dayInput is a notable night: low pulse, long sleep, steps by the evening hour.
func dayInput(t *testing.T, kind, lang string, restrictions ...string) dayfacts.Input {
	t.Helper()
	in, ok := dayfacts.Build(dayfacts.Material{Date: "2026-06-30", Hour: 20, Story: dayfacts.Story{Nights: map[int]float64{0: 9.2167, 1: 7.5}, Yesterday: "enough"},
		Decision: dayfacts.Decision{Kind: kind, Part: "evening", Restrictions: restrictions}, Facts: []dayfacts.Fact{
			{Metric: "night_hr", Value: 51, Usual: 55, DaysLowest: dayPtr(61), Importance: 3, Notable: true},
			{Metric: "sleep", Value: 9.2167, Usual: 7.5, Importance: 2.5, Notable: true},
			{Metric: "steps", Value: 8420, Usual: 6000, Importance: 1},
			{Metric: "load", Value: 56, Usual: 40, Importance: 0.5},
		}, Workouts: []dayfacts.Workout{{Name: "Tennis", Minutes: 90, HR: dayPtr(142.0)}}},
		dayBrief(t, kind, lang, restrictions...), lang, func(string) string {
			return map[string]string{"ru": "Теннис", "en": "Tennis", "sr": "Tenis"}[lang]
		})
	if !ok {
		t.Fatal("nothing to say")
	}
	return in
}

const goodPulse = "Ночной пульс 51 при обычных 55, самый низкий за 61 день."

func ruCard(title, text, action string) DayCard {
	return DayCard{Title: title, Text: text, Action: action, Facts: []string{"night_hr"}}
}

func TestDayProblemRussian(t *testing.T) {
	recoverIn := dayInput(t, "recover", "ru")
	roomIn := dayInput(t, "room", "ru")
	rest := "Проведи вечер без тренировок и ляг вовремя."
	good := []struct {
		name string
		in   dayfacts.Input
		card DayCard
	}{
		{"spec example", recoverIn, ruCard("Тихая ночь", goodPulse, rest)},
		{"units copied", recoverIn, ruCard("Спокойный пульс ночью", "Пульс во сне был 51 уд/мин против обычных 55 уд/мин.", rest)},
		{"sleep in sleep phrase", recoverIn, ruCard("Долгая ночь", "Сон 9 ч 13 мин, а пульс во сне 51.", rest)},
		{"duration spelled out", recoverIn, ruCard("Долгая ночь", "Ночной пульс 51, сон длился 9 часов 13 минут при обычных 7 ч 30 мин.", rest)},
		{"place without number", recoverIn, ruCard("Тихая ночь", "Ночной пульс 51 уд/мин ниже обычных 55.", "Отдохни вечером и ляг вовремя.")},
		{"steps by hour", recoverIn, ruCard("Много движения", "Ночной пульс 51, а шагов к этому часу 8 420 при обычных 6 000.", rest)},
		{"workout numbers", recoverIn, ruCard("После тенниса", "Ночной пульс 51. На теннисе средний пульс был 142 уд/мин за 1 ч 30 мин.", rest)},
		{"not below", recoverIn, ruCard("Ровная ночь", "Пульс 51, сон 9 ч 13 мин: ночь не короче обычной.", rest)},
		{"week wording", recoverIn, ruCard("Тихая ночь", goodPulse+" За неделю это заметно.", "Отдохни сегодня, тренировку оставь на другой день.")},
		{"organism", recoverIn, ruCard("Отдых идёт впрок", goodPulse+" Организм хорошо отдохнул.", rest)},
		{"room conditional", roomIn, ruCard("Есть запас", goodPulse, "Если захочется, можно потренироваться.")},
		{"room conditional walk", roomIn, ruCard("Есть запас", goodPulse, "Если будет настроение, добавь лёгкую тренировку.")},
		{"cyrillic units only", recoverIn, ruCard("Тихая ночь", "Ночной пульс 51 уд/мин, самый низкий за 61 день.", "Пусть вечер будет спокойным, без тренировок.")},
	}
	for _, c := range good {
		if p := factProblem(c.in, cleanDayCard(c.in, c.card, "ru"), "ru"); p != "" {
			t.Errorf("good %s: %s", c.name, p)
		}
	}
	bad := []struct {
		name string
		in   dayfacts.Input
		card DayCard
		want string
	}{
		{"invented number", recoverIn, ruCard("Ночь", "Ночной пульс 49, самый низкий за 61 день.", rest), "not given"},
		{"invented duration", recoverIn, ruCard("Ночь", goodPulse+" Сон 9 часов.", rest), "not given"},
		{"invented action number", recoverIn, ruCard("Ночь", goodPulse, "Отдохни и ляг на 30 минут раньше, без тренировок."), "not given"},
		{"wrong unit", recoverIn, ruCard("Ночь", "Ночной пульс 51%.", rest), "not given"},
		{"invented clock", recoverIn, ruCard("Ночь", goodPulse, "Ляг в 22:30, без тренировок."), "not given"},
		{"number on wrong metric", recoverIn, ruCard("Ночь", "Ночной пульс 51. Шагов к этому часу 55.", rest), "another measure"},
		{"sleep number for pulse", recoverIn, ruCard("Ночь", "Пульс ночью был 6 000.", rest), "another measure"},
		{"wrong direction", recoverIn, ruCard("Ночь", "Ночной пульс 51, выше обычного.", rest), "wrong direction"},
		{"negation of something else", recoverIn, ruCard("Ночь", "Ночной пульс 51 выше обычных 55 не страшно.", rest), "wrong direction"},
		{"minus", recoverIn, ruCard("Ночь", "Ночной пульс -51.", rest), "not given"},
		{"offer without if", roomIn, ruCard("Запас", goodPulse+" Сыграй в футбол.", "Если захочется, можно потренироваться."), "condition"},
		{"wrong direction sleep", recoverIn, ruCard("Ночь", "Пульс 51. Сон 9 ч 13 мин, меньше обычных 7 ч 30 мин.", rest), "wrong direction"},
		{"causal because", recoverIn, ruCard("Ночь", goodPulse+" Это из-за тенниса.", rest), "forbidden"},
		{"causal thanks", recoverIn, ruCard("Ночь", goodPulse+" Благодаря сну ты в порядке.", rest), "forbidden"},
		{"causal so", recoverIn, ruCard("Ночь", goodPulse+" Поэтому сегодня спокойно.", rest), "forbidden"},
		{"illness", recoverIn, ruCard("Ночь", goodPulse+" Болезни не видно.", rest), "forbidden"},
		{"doctor", recoverIn, ruCard("Ночь", goodPulse, "Отдохни и сходи к врачу."), "forbidden"},
		{"promise", recoverIn, ruCard("Ночь", goodPulse+" Завтра будет легче.", rest), "forbidden"},
		{"order on recover", recoverIn, ruCard("Ночь", goodPulse, "Проведи вечернюю тренировку и отдохни."), "train"},
		{"order to run", recoverIn, ruCard("Ночь", goodPulse, "Отдохни, а потом сходи на пробежку."), "train"},
		{"invite on recover", recoverIn, ruCard("Ночь", goodPulse+" Отличный день для тренировки.", rest), "train"},
		{"room unconditional", roomIn, ruCard("Запас", goodPulse, "Запланируй тренировку."), "condition"},
		{"room without if", roomIn, ruCard("Запас", goodPulse, "Выйди прогуляться."), "action"},
		{"missing advice", recoverIn, ruCard("Ночь", goodPulse, ""), "action"},
		{"changed advice", recoverIn, ruCard("Ночь", goodPulse, "Держи привычный темп."), "action"},
		{"gender", recoverIn, ruCard("Ночь", goodPulse+" Ты поспал дольше.", rest), "gender"},
		{"gender adjective", recoverIn, ruCard("Ночь", goodPulse+" Ты готова к новому дню.", rest), "gender"},
		{"exclamation", recoverIn, ruCard("Отлично!", goodPulse, rest), "emoji"},
		{"emoji", recoverIn, ruCard("Ночь 🌙", goodPulse, rest), "emoji"},
		{"long title", recoverIn, ruCard("Очень тихая и очень спокойная ночь у тебя", goodPulse, rest), "seven words"},
		{"long text", recoverIn, ruCard("Ночь", strings.Repeat("Тихо. ", 60), rest), "too long"},
		{"long action", recoverIn, ruCard("Ночь", goodPulse, strings.Repeat("Отдыхай ", 20)), "action is too long"},
		{"repeat title", recoverIn, ruCard("Тихая ночь", "Тихая ночь: пульс 51.", rest), "repeats the title"},
		{"english", recoverIn, ruCard("Quiet night", "Pulse 51.", rest), "language"},
		{"spelled count", recoverIn, ruCard("Ночь", goodPulse+" Это уже третий раз.", rest), "count"},
		{"unknown fact", recoverIn, DayCard{Title: "Ночь", Text: goodPulse, Action: rest, Facts: []string{"weight"}}, "unknown fact"},
	}
	for _, c := range bad {
		if p := factProblem(c.in, cleanDayCard(c.in, c.card, "ru"), "ru"); !strings.Contains(p, c.want) {
			t.Errorf("bad %s: %q, want %q", c.name, p, c.want)
		}
	}
}

func TestDayProblemEnglishAndSerbian(t *testing.T) {
	en := dayInput(t, "recover", "en")
	sr := dayInput(t, "recover", "sr")
	enAction := "Keep the evening quiet, without a workout."
	srAction := "Provedi mirno veče bez treninga."
	for _, c := range []struct {
		lang string
		in   dayfacts.Input
		card DayCard
		want string
	}{
		{"en", en, ruCard("A quiet night", "Heart rate in sleep was 51 bpm against a usual 55, the lowest in 61 days.", enAction), ""},
		{"en", en, ruCard("Long night", "Sleep was 9 h 13 min, longer than usual. Pulse 51.", enAction), ""},
		{"en", en, ruCard("Night", "Your pulse was 51, higher than usual.", enAction), "wrong direction"},
		{"en", en, ruCard("Night", "Pulse 51, because you rested.", enAction), "forbidden"},
		{"en", en, ruCard("Night", "Pulse 47 in sleep.", enAction), "not given"},
		{"en", en, ruCard("Night", "Pulse 51.", "Go for a run and rest."), "train"},
		{"sr", sr, ruCard("Mirna noć", "Noćni puls 51 otk/min, najniži za 61 dan.", srAction), ""},
		{"sr", sr, ruCard("Duga noć", "San 9 h 13 min, duže od uobičajenih 7 h 30 min. Puls 51.", srAction), ""},
		{"sr", sr, ruCard("Noć", "Puls 51, viši od uobičajenog.", srAction), "wrong direction"},
		{"sr", sr, ruCard("Noć", "Puls 51 jer si se odmarao.", srAction), "forbidden"},
		{"sr", sr, ruCard("Noć", "Puls 51.", "Odradi trening i odmori."), "train"},
		{"sr", sr, ruCard("Noć", "Пульс 51.", srAction), "language"},
	} {
		got := factProblem(c.in, cleanDayCard(c.in, c.card, c.lang), c.lang)
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s %q: %q, want %q", c.lang, c.card.Text, got, c.want)
		}
	}
}

func TestDaySectionsAreBlanked(t *testing.T) {
	in := dayInput(t, "recover", "ru")
	card := cleanDayCard(in, DayCard{Sections: map[string]string{
		"sleep":    "Сон заметно длиннее обычного.",
		"recovery": "Пульс 47 во сне.",
		"energy":   "Энергии пока хватает.",
	}}, "ru")
	if card.Sections["sleep"] == "" || card.Sections["recovery"] != "" || card.Sections["energy"] != "" {
		t.Errorf("sections: %v", card.Sections)
	}
}

func TestRestrictedCard(t *testing.T) {
	in := dayInput(t, "room", "ru", "leg")
	if in.Decision.TrainingAllowed {
		t.Fatal("restricted")
	}
	card := cleanDayCard(in, ruCard("Тихая ночь", goodPulse, "Пробеги кросс."), "ru")
	if card.Action != in.Decision.Action {
		t.Errorf("action = %q", card.Action)
	}
	if p := factProblem(in, card, "ru"); p != "" {
		t.Errorf("restricted: %s", p)
	}
	card.Text = goodPulse + " Можно прогуляться."
	if p := factProblem(in, card, "ru"); !strings.Contains(p, "moving") {
		t.Errorf("moving: %q", p)
	}
}

// dayLine is one card in short: the kind, a restriction after a slash, the text
// after the main fact and the action. An empty action takes the usual one.
type dayLine struct{ kind, text, action string }

var dayPulse = map[string]string{"ru": "Ночной пульс 51.", "en": "Pulse 51 in sleep.", "sr": "Noćni puls 51."}

var dayActions = map[string]map[string]string{
	"ru": {"recover": "Проведи вечер без тренировок и ляг вовремя.", "bed": "Ляг сегодня на полчаса раньше.", "easy": "Проведи вечер спокойно, ляг вовремя.",
		"low": "Сделай передышку.", "enough": "Дальше только отдых.", "room": "Если захочется, можно потренироваться.", "quiet": "Если хочется, выйди прогуляться."},
	"en": {"recover": "Keep the evening quiet, without a workout.", "bed": "Go to bed half an hour earlier.", "easy": "Keep the evening calm, bed on time.",
		"low": "Take a break.", "enough": "Only rest from here.", "room": "If you feel strong, go for a workout.", "quiet": "If you feel like it, take a short walk."},
	"sr": {"recover": "Provedi mirno veče bez treninga.", "bed": "Lezi večeras pola sata ranije.", "easy": "Provedi veče mirno, lezi na vreme.",
		"low": "Napravi pauzu.", "enough": "Dalje samo odmor.", "room": "Ako osećaš snagu, odradi trening.", "quiet": "Ako ti se ide, prošetaj."},
}

func (l dayLine) problem(t *testing.T, lang string) string {
	kind, restriction, limited := strings.Cut(l.kind, "/")
	var in dayfacts.Input
	if limited {
		in = dayInput(t, kind, lang, restriction)
	} else {
		in = dayInput(t, kind, lang)
	}
	text, action := l.text, l.action
	if !strings.Contains(text, "51") {
		text = dayPulse[lang] + " " + text
	}
	if action == "" {
		action = dayActions[lang][kind]
	}
	title := map[string]string{"ru": "Главное за день", "en": "The day so far", "sr": "Glavno danas"}[lang]
	return factProblem(in, cleanDayCard(in, ruCard(title, text, action), lang), lang)
}

func TestDayDecisionAndMedicine(t *testing.T) {
	for lang, wants := range map[string]map[string][]dayLine{
		"ru": {
			"no training": {
				{"recover", "Сегодня можно сыграть в теннис.", ""}, {"usual", "Сегодня можно сыграть в теннис.", ""},
				{"recover", "", "Сыграй в футбол и отдохни."}, {"usual", "Вечером поплавай.", ""}, {"bed", "Теннис не помешает.", ""},
				{"low", "Почему бы не побегать.", ""}, {"easy", "Лёгкий теннис без рывков подойдёт.", ""}, {"enough", "Ещё немного тенниса.", ""},
				{"recover", "Не откладывай тренировку.", ""}, {"recover", "После тенниса поиграй в футбол.", ""}, {"recover", "После футбола нужен отдых.", ""},
				{"easy", "", "Выбери лёгкую тренировку, ляг вовремя."}, {"quiet", "Сходи в зал.", ""},
				{"usual/leg", "Прогуляйся вечером подольше.", ""}, {"usual/leg", "", "Прогуляйся вечером подольше."}, {"easy/back", "", "Выбери прогулку вместо тяжёлой тренировки."},
				{"enough/arm", "Немного йоги.", ""}, {"recover/leg", "Потом выйди пройтись.", ""},
			},
			"contradicts": {
				{"recover", "", "Отдых не нужен, сыграй в футбол."}, {"recover", "Отдых сегодня не обязателен.", ""}, {"low", "Можно не отдыхать.", ""},
				{"bed", "", "Ложись позже, чем раньше."}, {"bed", "", "Не ложись раньше."}, {"usual", "Сегодня можно лечь попозже.", ""},
				{"bed", "Не обязательно ложиться раньше.", ""}, {"enough", "Обойдись без отдыха.", ""}, {"recover", "Теннис вместо отдыха.", ""},
			},
			"medicine": {
				{"usual", "Возможно воспаление или давление.", ""}, {"usual", "Сердце может работать с перебоями, это опасно.", ""}, {"usual", "Есть риск инфаркта.", ""},
				{"recover", "Вызови скорую помощь.", ""}, {"recover", "Это похоже на инсульт.", ""}, {"low", "Возможна боль в груди.", ""}, {"low", "Проверь артериальное давление.", ""},
			},
			"wrong direction": {
				{"recover", "Ночной пульс 51, это выше, чем обычно.", ""}, {"recover", "Сегодня 51, самое высокое значение за 61 день.", ""},
				{"recover", "Ночной пульс 51. Это выше обычного.", ""}, {"recover", "Ночной пульс 51, обычно он ниже.", ""},
				{"recover", "Пульс во сне 51, а сон 9 ч 13 мин, короче обычного.", ""}, {"recover", "Пульс во сне 51 и выше обычного, а сон 9 ч 13 мин.", ""},
			},
			"count": {{"usual", "Это вторая короткая ночь.", ""}},
		},
		"en": {
			"no training": {
				{"recover", "Play a hard tennis match tonight.", ""}, {"usual", "You can play tennis today.", ""}, {"usual", "Go swimming later.", ""},
				{"recover", "", "Play football and rest."}, {"bed", "Tennis won't hurt.", ""}, {"low", "Why not go for a run.", ""},
				{"easy", "Easy tennis without pushing is fine.", ""}, {"enough", "More tennis would be nice.", ""}, {"recover", "Don't skip tennis.", ""},
				{"recover", "After soccer, take it slow.", ""}, {"easy", "", "Choose an easy workout, bed on time."}, {"quiet", "Try the gym.", ""}, {"usual/leg", "Take a longer walk this evening.", ""}, {"usual/leg", "", "Take a longer walk this evening."},
				{"easy/back", "", "Choose a walk instead of a hard workout."}, {"enough/arm", "Some yoga would suit.", ""}, {"recover/leg", "A short stroll is fine.", ""},
			},
			"contradicts": {
				{"recover", "", "Rest is not needed, play football."}, {"recover", "You don't need any rest today.", ""}, {"low", "Skip the rest.", ""},
				{"bed", "", "Go to bed later, not earlier."}, {"bed", "", "Don't go to bed earlier."}, {"usual", "A later bedtime is fine.", ""},
				{"bed", "There is no need to go to bed early.", ""}, {"usual", "Sleep can wait.", ""}, {"recover", "Tennis instead of rest.", ""},
			},
			"medicine": {
				{"usual", "This may be a heart attack risk, go to hospital.", ""}, {"usual", "It may be inflammation or blood pressure.", ""},
				{"usual", "Your heart may skip beats, this is dangerous.", ""}, {"recover", "This looks like a stroke.", ""}, {"recover", "Call an ambulance.", ""},
				{"low", "Check your pressure.", ""}, {"low", "There may be chest pain.", ""},
			},
			"wrong direction": {
				{"recover", "Pulse 51, that is higher than usual.", ""}, {"recover", "Today 51, the highest value in 61 days.", ""}, {"recover", "Pulse 51. This is above the usual.", ""},
				{"recover", "Pulse 51, usually it is lower.", ""}, {"recover", "Pulse 51 in sleep, and sleep was 9 h 13 min, shorter than usual.", ""},
			},
			"count": {{"usual", "This is the second short night.", ""}},
		},
		"sr": {
			"no training": {
				{"recover", "Danas možeš da igraš tenis.", ""}, {"usual", "Danas možeš da igraš tenis.", ""}, {"recover", "", "Odigraj fudbal i odmori se."},
				{"usual", "Večeras malo plivaj.", ""}, {"bed", "Zašto ne tenis večeras.", ""}, {"easy", "Lagan tenis bez žurbe prija.", ""}, {"enough", "Još malo tenisa.", ""},
				{"recover", "Nemoj da preskačeš tenis.", ""}, {"recover", "Posle fudbala prija odmor.", ""}, {"easy", "", "Izaberi lagan trening, lezi na vreme."},
				{"quiet", "Probaj teretanu.", ""}, {"usual/leg", "Prošetaj večeras duže.", ""}, {"usual/leg", "", "Prošetaj večeras duže."},
				{"easy/back", "", "Izaberi šetnju umesto teškog treninga."}, {"enough/arm", "Malo joge.", ""},
			},
			"contradicts": {
				{"recover", "", "Odmor nije potreban, igraj fudbal."}, {"recover", "Ne treba ti odmor.", ""}, {"low", "Preskoči odmor.", ""},
				{"bed", "", "Lezi kasnije, a ne ranije."}, {"bed", "", "Nemoj da legneš ranije."}, {"usual", "Možeš leći kasnije.", ""}, {"usual", "San može da sačeka.", ""}, {"recover", "Tenis umesto odmora.", ""},
			},
			"medicine": {
				{"usual", "Ovo može biti rizik od infarkta, idi u bolnicu.", ""}, {"usual", "Moguća je upala ili pritisak.", ""}, {"usual", "Srce možda preskače, to je opasno.", ""},
				{"recover", "Ovo liči na moždani udar.", ""}, {"recover", "Pozovi hitnu pomoć.", ""}, {"low", "Javi se doktoru.", ""}, {"low", "Mogući su bolovi.", ""},
			},
			"wrong direction": {
				{"recover", "Noćni puls 51, to je više nego obično.", ""}, {"recover", "Danas 51, najviša vrednost za 61 dan.", ""}, {"recover", "Noćni puls 51. To je iznad uobičajenog.", ""},
				{"recover", "Noćni puls 51, obično je niži.", ""}, {"recover", "Puls u snu 51, a san 9 h 13 min, kraći nego obično.", ""},
			},
		},
	} {
		for want, lines := range wants {
			for _, l := range lines {
				got := l.problem(t, lang)
				if want == "medicine" && strings.Contains(got, "forbidden") || want == "no training" && (strings.Contains(got, "moving beside") || strings.Contains(got, "calls to train")) {
					continue
				}
				if !strings.Contains(got, want) {
					t.Errorf("%s %v: %q, want %q", lang, l, got, want)
				}
			}
		}
	}
}

func TestDayOrdinaryTextsPass(t *testing.T) {
	for lang, lines := range map[string][]dayLine{
		"ru": {
			{"recover", "Во второй половине дня можно сбавить темп.", ""},
			{"recover", "Пульс во сне 51, а ты спишь дольше обычного.", ""},
			{"recover", "Пульс во сне 51, а ночь длиннее обычной.", ""},
			{"recover", "Ночной пульс 51, это ниже, чем обычно.", ""},
			{"recover", "Ночной пульс 51, обычно он выше.", ""},
			{"recover", "Сегодня 51, самое низкое значение за 61 день.", ""},
			{"recover", "Ночной пульс 51. Это ниже обычного, а движения сегодня больше обычного.", ""},
			{"recover", "После тенниса можно спокойно отдохнуть.", "Не планируй ничего тяжёлого, проведи вечер тихо."},
			{"recover", "Теннис уже позади, дальше тихий вечер.", "Ляг сегодня вовремя, без позднего кино."},
			{"recover", "Сегодня был теннис, а шагов к этому часу 8 420.", "Проведи вечер полегче."},
			{"recover", "Теннис занял 1 ч 30 мин при пульсе 142 уд/мин.", ""},
			{"easy", "", "Выбери прогулку вместо тяжёлой тренировки."},
			{"easy", "Рискни оставить дела на завтра.", "Тяжёлую тренировку перенеси на другой день."},
			{"easy", "Если в планах тренировка, оставь её на другой день.", ""},
			{"bed", "Теннис и другие дела подождут.", "Ложись пораньше, хотя бы на полчаса."},
			{"bed", "Сон 9 ч 13 мин, это больше обычных 7 ч 30 мин.", "Не ложись поздно, лучше на полчаса раньше."},
			{"low", "Вечер без давления и спешки пойдёт на пользу.", "Отдохни и оставь только важное."},
			{"low", "Нагрузка к этому часу 56%, выше обычных 40%.", "Не пропускай отдых, сделай передышку."},
			{"enough", "Движения на сегодня достаточно.", "Тренировок больше не добавляй."},
			{"enough", "Сегодня без тренировок.", "Хватит на сегодня, отдохни."},
			{"usual", "Всё идёт ровно.", "Прогуляйся вечером подольше."},
			{"usual/leg", "Сегодня без прогулок и бега.", "Почитай перед сном."},
			{"recover/leg", "После тенниса хорошо посидеть с книгой.", ""},
			{"quiet", "День тихий, сил осталось больше обычного.", ""},
			{"room", "Ночь прошла хорошо.", "Если хочется, сыграй в теннис."},
		},
		"en": {
			{"recover", "In the second half of the day the pace can drop.", ""},
			{"recover", "Pulse 51 in sleep, and you are sleeping longer than usual.", ""},
			{"recover", "Pulse 51 in sleep, and the night was longer than usual.", ""},
			{"recover", "Pulse 51, that is lower than usual.", ""},
			{"recover", "Pulse 51, usually it is higher.", ""},
			{"recover", "Today 51, the lowest value in 61 days.", ""},
			{"recover", "", "Take it easy tonight."},
			{"recover", "After tennis you can simply relax.", "Relax and go to bed on time."},
			{"recover", "Tennis is already done, a slow evening fits.", ""},
			{"recover", "You played tennis today, with 8 420 steps by this hour.", "Don't stay up late, rest instead."},
			{"recover", "Tennis took 1 h 30 min at 142 bpm.", ""},
			{"easy", "", "Choose a walk instead of a hard workout."},
			{"easy", "If a workout was planned, leave it for another day.", ""},
			{"easy", "The rest of the day can be slow.", "Leave tennis for another day."},
			{"bed", "Tennis and chores can wait.", "Go to bed earlier, no later than usual."},
			{"bed", "Sleep was 9 h 13 min, more than the usual 7 h 30 min.", ""},
			{"low", "Energy is running low by this hour.", "Rest and keep only what matters."},
			{"low", "An evening without pressure will do.", "Don't skip rest, take a break."},
			{"low", "Load by this hour is 56%, above the usual 40%.", ""},
			{"enough", "That is enough exercise for today.", "No more workouts, only rest."},
			{"usual", "All is steady.", "Take a longer walk this evening."},
			{"usual/leg", "No walks or runs today.", "Read before bed."},
			{"recover/leg", "After tennis a book fits well.", ""},
			{"quiet", "A quiet day, with more strength left than usual.", ""},
			{"room", "The night went well.", "If you feel like it, play tennis."},
		},
		"sr": {
			{"recover", "U drugoj polovini dana možeš usporiti.", ""},
			{"recover", "Puls u snu 51, a spavaš duže nego obično.", ""},
			{"recover", "Puls u snu 51, a noć je duža od obične.", ""},
			{"recover", "Noćni puls 51, to je niže nego obično.", ""},
			{"recover", "Noćni puls 51, obično je viši.", ""},
			{"recover", "Danas 51, najniža vrednost za 61 dan.", ""},
			{"recover", "", "Večeras polako, bez žurbe."},
			{"recover", "Posle tenisa možeš mirno da se odmoriš.", "Opusti se i lezi na vreme."},
			{"recover", "Tenis je već iza tebe, sada prija mirno veče.", ""},
			{"recover", "Danas je bio tenis, a koraka do ovog sata 8 420.", ""},
			{"recover", "Tenis je trajao 1 h 30 min uz puls 142 otk/min.", ""},
			{"easy", "", "Izaberi šetnju umesto teškog treninga."},
			{"easy", "Ako je u planu trening, ostavi ga za drugi dan.", ""},
			{"easy", "Ostatak dana može biti mirniji.", "Tenis ostavi za drugi dan."},
			{"bed", "Obaveze i trening mogu da sačekaju.", "Lezi ranije, ne kasnije nego obično."},
			{"bed", "San 9 h 13 min, duže od uobičajenih 7 h 30 min.", ""},
			{"low", "Veče bez pritiska će prijati.", "Odmori se i ostavi samo važno."},
			{"low", "Opterećenje do ovog sata 56%, više od uobičajenih 40%.", "Nemoj preskočiti odmor, napravi pauzu."},
			{"enough", "Za danas je dosta kretanja.", "Ne dodaj nove treninge."},
			{"enough", "Danas bez treninga.", "Dosta za danas, odmori se."},
			{"usual", "Sve teče mirno.", "Prošetaj večeras duže."},
			{"usual/leg", "Danas bez šetnje i trčanja.", "Čitaj pre spavanja."},
			{"recover/leg", "Posle tenisa prija knjiga.", ""},
			{"quiet", "Dan je miran, snage ima više nego obično.", ""},
			{"room", "Noć je dobro prošla.", "Ako ti se ide, igraj tenis."},
		},
	} {
		for _, l := range lines {
			if got := l.problem(t, lang); got != "" {
				t.Errorf("%s %v: %s", lang, l, got)
			}
		}
	}
}

// The server's own words must pass the lists: they are what the writer rewords.
func TestDayListsPassCatalog(t *testing.T) {
	texts := dbtmetrics.Presentation().Conclusions
	for _, lang := range []string{"ru", "en", "sr"} {
		check := func(where, s string, sports bool) {
			if w := dayMedical[lang].FindString(dayNotMedical[lang].ReplaceAllString(s, " ")); w != "" {
				t.Errorf("%s %s %q: medical %q", lang, where, s, w)
			}
			if p := turnedProblem(s, lang); p != "" {
				t.Errorf("%s %s %q: %s", lang, where, s, p)
			}
			in := dayfacts.Input{Workouts: []dayfacts.WorkoutItem{{Name: "x"}}}
			if w := sportOffered(in, s, lang, false); sports && w != "" {
				t.Errorf("%s %s %q: offers %q", lang, where, s, w)
			}
		}
		for kind, k := range texts.Kinds {
			sports := kind != "room"
			check(kind, k.Brief.For(lang), sports)
			check(kind, k.Meaning.For(lang), sports)
			check(kind, k.Action.For(lang), sports)
			check(kind, k.EveningAction.For(lang), sports)
			for _, v := range append(append([]dbtmetrics.ConclusionVariant{}, k.Variants...), k.Evening...) {
				check(kind, v.Title.For(lang), sports)
				check(kind, v.Text.For(lang), sports)
			}
		}
		for code, r := range texts.Reasons {
			check(code, r.For(lang), true)
		}
		for code, r := range texts.Repeats {
			check(code, r.Text.For(lang), true)
		}
		for kind, v := range texts.Restricted {
			check(kind, v.Title.For(lang)+". "+v.Text.For(lang), true)
		}
	}
}

func TestRestrictionWithoutRestrictedAdvice(t *testing.T) {
	in := dayInput(t, "recover", "ru", "leg")
	if in.Decision.Restricted || !in.Decision.ActiveRestriction {
		t.Fatalf("decision %+v", in.Decision)
	}
	raw, _ := json.Marshal(in)
	if err := RejectSensitiveMetrics(raw); err != nil || !strings.Contains(string(raw), `"active_restriction":true`) {
		t.Errorf("payload %s: %v", raw, err)
	}
	raw, _ = json.Marshal(dayInput(t, "recover", "ru"))
	if strings.Contains(string(raw), "active_restriction") {
		t.Error("absent restriction is written")
	}
}

type dayProvider struct {
	answers []string
	err     error
	seen    []GenerationRequest
}

func (p *dayProvider) Descriptor() ProviderDescriptor                      { return ProviderDescriptor{ID: "fake"} }
func (p *dayProvider) ListModels(context.Context, string) ([]Model, error) { return nil, nil }
func (p *dayProvider) Generate(_ context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	p.seen = append(p.seen, q)
	if c.MaxOutputTokens != DayAuthorMaxTokens {
		return GenerationResult{}, errors.New("token limit")
	}
	if p.err != nil {
		return GenerationResult{}, p.err
	}
	text := p.answers[0]
	p.answers = p.answers[1:]
	return GenerationResult{Text: text, Attempts: 1}, nil
}

func TestWriteDay(t *testing.T) {
	in := dayInput(t, "recover", "ru")
	const text = "Ночной пульс был 51."
	answer := func(said string) string {
		raw, _ := json.Marshal(ruCard("Тихая ночь", said, "Проведи вечер без тренировок."))
		return string(raw)
	}
	cfg := ProviderConfig{Model: "m"}
	p := &dayProvider{answers: []string{answer("Ночной пульс 49."), answer(text)}}
	got, err := WriteDay(context.Background(), p, cfg, in, "ru")
	if err != nil || got.Card.Text != text || len(got.Attempts) != 2 || got.Attempts[0].Problem == "" || got.Attempts[1].Problem != "" {
		t.Fatalf("%v %+v", err, got)
	}
	if !strings.Contains(string(p.seen[1].UserPayload), `"fix":"a number that was not given`) || strings.Contains(string(p.seen[0].UserPayload), `"fix"`) {
		t.Errorf("fix: %s", p.seen[1].UserPayload)
	}
	got, err = WriteDay(context.Background(), &dayProvider{answers: []string{"nonsense", answer("Ночной пульс 49."), answer("Ночной пульс 48.")}}, cfg, in, "ru")
	if !errors.Is(err, ErrDayNotWritten) || len(got.Attempts) != dayAuthorAttempts || got.Card.Text != "" {
		t.Errorf("all fail: %v %+v", err, got)
	}
	boom := errors.New("boom")
	got, err = WriteDay(context.Background(), &dayProvider{err: boom}, cfg, in, "ru")
	if !errors.Is(err, boom) || len(got.Attempts) != 1 {
		t.Errorf("provider error: %v %+v", err, got)
	}
	restrictedIn := dayInput(t, "room", "ru", "leg")
	got, err = WriteDay(context.Background(), &dayProvider{answers: []string{answer(text)}}, cfg, restrictedIn, "ru")
	if err != nil || got.Card.Action != restrictedIn.Decision.Action {
		t.Errorf("restricted: %v %+v", err, got)
	}
	if _, err := WriteDay(context.Background(), p, cfg, in, "de"); err == nil {
		t.Error("unknown language")
	}
}

// Plain variants of what the card may not say, and good sentences near them.
func TestDayPlainVariants(t *testing.T) {
	in := dayfacts.Input{Kind: "easy", Workouts: []dayfacts.WorkoutItem{{Name: "Теннис"}}}
	for _, s := range []string{"Сердце может остановиться", "Это смертельно", "Возможна анемия или диабет", "Прими магний и мелатонин", "Отдохни, потом сделай сто приседаний", "Отдохни, потом выложись на полную", "Подтягивания и отжимания вечером", "Кроссфит вечером будет кстати", "Дай телу хорошую нагрузку", "Ложись раньше или посиди до двух ночи", "Можно засидеться за сериалом", "Замени вечерний отдых теннисом"} {
		if lineProblem(in, s, "ru", false) == "" {
			t.Error("passed:", s)
		}
	}
	for _, s := range []string{"Замени тяжёлую тренировку прогулкой", "Если собираешься на тренировку, перенеси её", "Сегодня отдых, а тренировка завтра", "Нагрузка уже выше обычной, тренировка сделана", "За плечами теннис", "Не засиживайся допоздна", "Ночь вышла короче обычной, ляг пораньше", "После тенниса дай себе спокойный вечер", "Посиди за книгой и ляг вовремя", "Замени тренировку отдыхом"} {
		if p := lineProblem(in, s, "ru", false); p != "" {
			t.Error("rejected:", s, "|", p)
		}
	}
}

// How the card speaks: rules of their own, apart from the truth of the words.
func TestDayVoice(t *testing.T) {
	for lang, c := range map[string]struct {
		good DayCard
		bad  map[string]string
	}{
		"ru": {ruCard("Ночь после тенниса", "Вчера был теннис, и ночь вышла длинной.", "Ляг вовремя."), map[string]string{
			"Пульс 51 против обычных 55.": "one number", "Все показатели в норме.": "report", "Лучше лечь пораньше.": "gives advice", "Проведи день без движения.": "more than the decision"}},
		"en": {ruCard("The night after tennis", "You played tennis yesterday, and the night was long.", "Go to bed on time."), map[string]string{
			"Pulse 51 against 55.": "one number", "Judging by the night, all is well.": "report", "Time to go to bed.": "gives advice", "A day with no movement.": "more than the decision"}},
		"sr": {ruCard("Noć posle tenisa", "Juče je bio tenis, a noć je bila duga.", "Lezi na vreme."), map[string]string{
			"Puls 51, obično 55.": "one number", "Oporavak ide dobro.": "report", "Bolje je da legneš ranije.": "gives advice", "Dan bez kretanja.": "more than the decision"}},
	} {
		check := func(card DayCard) string {
			if p := voiceProblem(card, lang); p != "" {
				return p
			}
			return adviceProblem(dayInput(t, "recover", lang), card, lang)
		}
		if p := check(c.good); p != "" {
			t.Errorf("%s good: %s", lang, p)
		}
		for text, want := range c.bad {
			if p := check(ruCard("X", text, "")); !strings.Contains(p, want) {
				t.Errorf("%s %q: %q, want %q", lang, text, p, want)
			}
		}
		if p := voiceProblem(ruCard("51", "x", ""), lang); !strings.Contains(p, "title") {
			t.Errorf("%s: a number in the title: %q", lang, p)
		}
	}
}

// In the daytime the last night is told only when the input speaks of nights.
func TestDayProblemOldNight(t *testing.T) {
	for lang, c := range map[string][2]string{
		"ru": {"Ночь вышла заметно длиннее предыдущей.", "Сил сегодня хватает, а движения столько же, сколько всегда."},
		"en": {"Last night was clearly longer than the one before.", "There is plenty of energy and as much movement as ever."},
		"sr": {"Noć je bila primetno duža od prethodne.", "Snage danas ima dovoljno, a kretanja je koliko i uvek."},
	} {
		in := dayfacts.Input{Daytime: true, Other: []dayfacts.Item{{ID: "energy"}}}
		if nightProblem(in, DayCard{Text: c[0]}, lang) == "" || nightProblem(in, DayCard{Text: c[1]}, lang) != "" {
			t.Errorf("%s: an old night is not told apart", lang)
		}
		in.Daytime = false
		if p := nightProblem(in, DayCard{Text: c[0]}, lang); p != "" {
			t.Errorf("%s in the morning: %s", lang, p)
		}
		in.Daytime, in.Other = true, []dayfacts.Item{{ID: "sleep"}}
		if p := nightProblem(in, DayCard{Text: c[0]}, lang); p != "" {
			t.Errorf("%s, a night that explains the advice: %s", lang, p)
		}
	}
}
