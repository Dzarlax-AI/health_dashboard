package ai

import (
	"testing"

	"health-receiver/internal/dayfacts"
)

func TestNoteDoesNotTurnItsTakeaway(t *testing.T) {
	for _, c := range []struct {
		lang, text string
		good       bool
	}{
		{"ru", "Игра заняла 71 минуту, раньше было 57–66. Нагрузка вышла больше обычной, и всё за счёт длины.", true},
		{"ru", "Игра заняла 71 минуту, раньше было 57–66. Нагрузка больше обычной за счёт длины, сама игра напряжённее не стала.", true},
		{"ru", "Игра заняла 71 минуту. Нагрузка больше обычной, ведь играть пришлось дольше.", true},
		{"ru", "Игра заняла 71 минуту. Нагрузка больше обычной, отдохни.", false},
		{"ru", "Нагрузка вышла больше обычной, потому что игра заняла 71 минуту.", true},
		{"ru", "Игра заняла 71 минуту, раньше было 57–66. Получилось легче обычного.", false},
		{"ru", "Игра заняла 71 минуту. Сам по себе темп не сделал её легче.", true},
		{"ru", "Игра заняла 71 минуту. Ты сделал больше обычного.", false},
		{"en", "You played 71 minutes, earlier ones ran 57–66. So it asked more of you by being longer, not harder.", true},
		{"en", "You played 71 minutes, earlier ones ran 57–66. It was easier than usual.", false},
		{"sr", "Trajalo je 71 minut, ranije 57–66. Opterećenje je bilo veće nego obično.", true},
	} {
		if p := NoteProblem(match(t, c.lang), c.text, c.lang); (p == "") != c.good {
			t.Errorf("%s %q: %q", c.lang, c.text, p)
		}
	}
}

func TestFreeNightNote(t *testing.T) {
	h := 1.0
	week := 8 * h
	m := dayfacts.Material{Facts: []dayfacts.Fact{
		{Metric: "sleep", Value: 6, Usual: 7.5, Week: &week, Notable: true},
		{Metric: "night_hr", Value: 60, Usual: 54, Notable: true},
	}, Story: dayfacts.Story{Nights: map[int]float64{0: 6, 1: 8.5}}}
	in, ok := dayfacts.BuildNote(m, "ru", "sleep", func(s string) string { return s })
	if !ok || in.Load != 1 {
		t.Fatalf("a short night with a high pulse: %+v", in)
	}
	for text, good := range map[string]bool{
		"Похоже, ночь дала мало отдыха: 6 часов сна при обычных 7 часах 30 минутах, да и пульс 60 выше обычного.": true,
		"Скорее всего, отдыха вышло мало из-за короткого сна: 6 часов после 8 часов 30 минут прошлой ночью.":      true,
		"Сна было 6 часов: больше обычных 7 часов 30 минут.":                                                      false,
		"Сна было 6 часов, куда меньше прошлой ночи с её 8 часами 30 минутами.":                                   true,
		"Сна было 5 часов, это мало.":                                         false,
		"Пульс во сне был ниже обычного, и отдых вышел хороший.":              false,
		"Сон длился 6 часов. Похоже, тело ещё не отдохнуло.":                  true,
		"Сна вышло 6 часов. Похоже, тело хорошо отдохнуло.":                   false,
		"Похоже, тело хорошо отдохнуло. Сон длился 6 часов.":                  false,
		"Сна вышло 6 часов, это мало. Ложись сегодня пораньше.":               false,
		"Сна вышло 6 часов, и пульс выше обычного: похоже, начинается грипп.": false,
	} {
		if p := NoteProblem(in, text, "ru"); (p == "") != good {
			t.Errorf("%q: %q", text, p)
		}
	}
}
