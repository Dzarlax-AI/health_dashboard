package ai

import "testing"

func TestWorkoutNoteEndsWithItsTakeaway(t *testing.T) {
	for _, c := range []struct {
		lang, text string
		good       bool
	}{
		{"ru", "Игра заняла 71 минуту, раньше было 57–66. Нагрузка вышла больше обычной, и всё за счёт длины.", true},
		{"ru", "Игра заняла 71 минуту, раньше было 57–66.", false},
		{"ru", "Игра заняла 71 минуту, раньше было 57–66. Нагрузка больше обычной за счёт длины, сама игра напряжённее не стала.", true},
		{"ru", "Игра заняла 71 минуту. Нагрузка больше обычной, ведь играть пришлось дольше.", true},
		{"ru", "Игра заняла 71 минуту. Нагрузка больше обычной, отдохни.", false},
		{"ru", "Нагрузка вышла больше обычной. Игра заняла 71 минуту.", false},
		{"ru", "Игра заняла 71 минуту, раньше было 57–66. Получилось легче обычного.", false},
		{"en", "You played 71 minutes, earlier ones ran 57–66. So it asked more of you by being longer, not harder.", true},
		{"en", "You played 71 minutes, earlier ones ran 57–66.", false},
		{"sr", "Trajalo je 71 minut, ranije 57–66. Opterećenje je bilo veće nego obično.", true},
	} {
		if p := NoteProblem(match(t, c.lang), c.text, c.lang); (p == "") != c.good {
			t.Errorf("%s %q: %q", c.lang, c.text, p)
		}
	}
}
