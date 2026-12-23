package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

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
	in, ok := dayfacts.Build(dayfacts.Material{Hour: 20, Decision: dayfacts.Decision{Kind: kind, Part: "evening"}, Facts: []dayfacts.Fact{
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

func ordinaryInput(t *testing.T) dayfacts.Input {
	t.Helper()
	in, ok := dayfacts.Build(dayfacts.Material{Hour: 20, Decision: dayfacts.Decision{Kind: "usual", Part: "evening"}, Facts: []dayfacts.Fact{
		{Metric: "sleep", Value: 7.5, Usual: 7.5, Week: dayPtr(7.0), WeekBefore: dayPtr(7.6667), WeekImportance: 1.2},
	}}, dayBrief(t, "usual", "ru"), "ru", func(s string) string { return s })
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
		{"ordinary shift", ordinaryInput(t), DayCard{Title: "Обычный день", Text: "Всё как обычно, только сон за неделю в среднем 7 ч против 7 ч 40 мин раньше.", Action: "Ляг сегодня вовремя.", Facts: []string{"sleep"}}},
		{"ordinary no numbers", ordinaryInput(t), DayCard{Title: "Обычный день", Text: "Сегодня ничего необычного, неделя идёт ровно.", Action: ""}},
	}
	for _, c := range good {
		if p := DayProblem(c.in, cleanDayCard(c.in, c.card, "ru"), "ru"); p != "" {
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
		{"missing main", recoverIn, ruCard("Долгая ночь", "Сон 9 ч 13 мин при обычных 7 ч 30 мин.", rest), "main fact"},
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
		{"ordinary other number", ordinaryInput(t), DayCard{Title: "Обычный день", Text: "Сегодня 20:00, а из 100 всё ровно."}, "ordinary day"},
	}
	for _, c := range bad {
		if p := DayProblem(c.in, cleanDayCard(c.in, c.card, "ru"), "ru"); !strings.Contains(p, c.want) {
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
		got := DayProblem(c.in, cleanDayCard(c.in, c.card, c.lang), c.lang)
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
	if p := DayProblem(in, card, "ru"); p != "" {
		t.Errorf("restricted: %s", p)
	}
	card.Text = goodPulse + " Можно прогуляться."
	if p := DayProblem(in, card, "ru"); !strings.Contains(p, "moving") {
		t.Errorf("moving: %q", p)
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
	answer := func(text string) string {
		raw, _ := json.Marshal(ruCard("Тихая ночь", text, "Проведи вечер без тренировок."))
		return string(raw)
	}
	cfg := ProviderConfig{Model: "m"}
	p := &dayProvider{answers: []string{answer("Ночной пульс 49."), answer(goodPulse)}}
	got, err := WriteDay(context.Background(), p, cfg, in, "ru")
	if err != nil || got.Card.Text != goodPulse || len(got.Attempts) != 2 || got.Attempts[0].Problem == "" || got.Attempts[1].Problem != "" {
		t.Fatalf("%v %+v", err, got)
	}
	if !strings.Contains(string(p.seen[1].UserPayload), `"fix":"a number that was not given`) || strings.Contains(string(p.seen[0].UserPayload), `"fix"`) {
		t.Errorf("fix: %s", p.seen[1].UserPayload)
	}
	got, err = WriteDay(context.Background(), &dayProvider{answers: []string{"nonsense", answer("Ночной пульс 49.")}}, cfg, in, "ru")
	if !errors.Is(err, ErrDayNotWritten) || len(got.Attempts) != 2 || got.Card.Text != "" {
		t.Errorf("both fail: %v %+v", err, got)
	}
	boom := errors.New("boom")
	got, err = WriteDay(context.Background(), &dayProvider{err: boom}, cfg, in, "ru")
	if !errors.Is(err, boom) || len(got.Attempts) != 1 {
		t.Errorf("provider error: %v %+v", err, got)
	}
	restrictedIn := dayInput(t, "room", "ru", "leg")
	got, err = WriteDay(context.Background(), &dayProvider{answers: []string{answer(goodPulse)}}, cfg, restrictedIn, "ru")
	if err != nil || got.Card.Action != restrictedIn.Decision.Action {
		t.Errorf("restricted: %v %+v", err, got)
	}
	if _, err := WriteDay(context.Background(), p, cfg, in, "de"); err == nil {
		t.Error("unknown language")
	}
}
