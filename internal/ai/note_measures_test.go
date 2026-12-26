package ai

import (
	"testing"

	"health-receiver/internal/dayfacts"
)

func match(t *testing.T, lang string) dayfacts.Input {
	t.Helper()
	v := func(f float64) *float64 { return &f }
	past := []dayfacts.PastSession{
		{DaysAgo: 7, Minutes: 63, HR: v(139), KCal: v(570)}, {DaysAgo: 14, Minutes: 66, HR: v(142), KCal: v(540)},
		{DaysAgo: 35, Minutes: 61, HR: v(132), KCal: v(500)}, {DaysAgo: 42, Minutes: 57, HR: v(135), KCal: v(460)},
	}
	in, ok := dayfacts.BuildSession("2026-06-30", dayfacts.Workout{Name: "Tennis", Minutes: 71, HR: v(138), Peak: v(178), KCal: v(610)}, past, nil, nil, lang, "Tennis")
	if !ok {
		t.Fatal("nothing to tell")
	}
	return in
}

func TestNumbersOfAWorkoutNote(t *testing.T) {
	for _, c := range []struct {
		lang, text string
		good       bool
	}{
		{"ru", "Эта игра вышла дольше прежних, 71 минута. Ушло 610 ккал, раньше было 460–570.", true},
		{"ru", "Средний пульс почти как в прошлый раз: 138 против 139. Выше всего он забрался до 178.", true},
		{"ru", "Игра заняла 71 минуту, раньше выходило от 57 до 66.", true},
		{"ru", "Пульс доходил до 178 ударов.", true},
		{"ru", "Средний пульс дошёл до 138.", true},
		{"ru", "Средний пульс обычный, а самый высокий 178.", true},
		{"ru", "Эта игра дольше 4 последних.", true},
		{"ru", "Эта игра длиннее любой из 4 прошлых: 71 минута.", true},
		{"ru", "Ушло 4.", false},
		{"ru", "Перерыв был в 5 недель.", false},
		{"ru", "Игра заняла 1 час 11 минут.", false},
		{"ru", "Ушло 620 ккал.", false},
		{"ru", "Средний пульс был 178.", false},
		{"ru", "Пульс доходил до 138.", false},
		{"ru", "Ушло 138 ккал.", false},
		{"ru", "На игру ушло 570 ккал.", false},
		{"ru", "Раньше уходило 610 ккал, а теперь больше.", false},
		{"ru", "Ушло 610 ккал, в прошлый раз 460.", false},
		{"en", "This one ran longer than the others, 71 minutes. It took 610 kcal, earlier ones took 460–570.", true},
		{"en", "The mean pulse was 138, last time 139, and it peaked at 178.", true},
		{"en", "You played 71 minutes, longer than the 63 last time.", true},
		{"en", "This one ran longer than any of your last 4: 71 minutes.", true},
		{"en", "The mean pulse was 178.", false},
		{"en", "The mean pulse was 139.", false},
		{"en", "It took 540 kcal.", false},
		{"sr", "Trajalo je 71 minut, ranije od 57 do 66. Otišlo je 610 kcal, ranije 460–570.", true},
		{"sr", "Prosečan puls je bio 178.", false},
		{"sr", "Prosečan puls bio je 138 otkucaja u minutu, a prošli put 139.", true},
		{"ru", "Средний пульс был 138 ударов в минуту, в прошлый раз 139.", true},
		{"ru", "Средний пульс вышел почти прежним, 138. Раньше бывало от 132 до 142.", true},
	} {
		if p := measureProblem(match(t, c.lang), c.text, c.lang); (p == "") != c.good {
			t.Errorf("%s %q: %q", c.lang, c.text, p)
		}
	}
}

func TestWalkKeepsFewNumbers(t *testing.T) {
	in := match(t, "ru")
	in.Walk = true
	if p := measureProblem(in, "Вышла 71 минута, ушло 610 ккал, средний пульс 138, выше всего он забрался до 178.", "ru"); p == "" {
		t.Fatal("four measures for a walk")
	}
}
