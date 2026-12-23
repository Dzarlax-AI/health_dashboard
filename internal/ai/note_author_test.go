package ai

import (
	"context"
	"errors"
	"testing"

	"health-receiver/internal/dayfacts"
)

func TestNoteProblem(t *testing.T) {
	in := dayfacts.Input{Part: "day"}
	for text, good := range map[string]bool{
		"": true,
		"Пульс во сне вёл себя тихо, и ночь вышла длинной.": true,
		"Сон длился 8 часов.":                    false,
		"Ночь была короткой, стоит лечь раньше.": false,
		"Сил мало из-за короткой ночи.":          false,
	} {
		if p := NoteProblem(in, text, "ru"); (p == "") != good {
			t.Errorf("%q: %q", text, p)
		}
	}
}

type noteProvider struct{ answers []string }

func (p *noteProvider) Descriptor() ProviderDescriptor                      { return ProviderDescriptor{} }
func (p *noteProvider) ListModels(context.Context, string) ([]Model, error) { return nil, nil }
func (p *noteProvider) Generate(context.Context, ProviderConfig, GenerationRequest) (GenerationResult, error) {
	a := p.answers[0]
	p.answers = p.answers[1:]
	return GenerationResult{Text: a}, nil
}

func TestWriteNoteRetriesThenGivesUp(t *testing.T) {
	bad, good := `{"text":"Ты проспал 8 часов."}`, `{"text":"Ночь вышла длинной."}`
	p := &noteProvider{answers: []string{bad, good}}
	if out, err := WriteNote(t.Context(), p, ProviderConfig{}, dayfacts.Input{}, "sleep", "ru"); err != nil || out.Text != "Ночь вышла длинной." || len(p.answers) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := WriteNote(t.Context(), &noteProvider{answers: []string{bad, bad, bad}}, ProviderConfig{}, dayfacts.Input{}, "sleep", "ru"); !errors.Is(err, ErrNoteNotWritten) {
		t.Fatal(err)
	}
}

// Texts carry no numbers, so their words are held against the facts.
func TestClaimsAgainstFacts(t *testing.T) {
	material := func(sleep, pulse, energy float64) dayfacts.Material {
		return dayfacts.Material{Date: "2026-06-30", Hour: 20, Story: dayfacts.Story{Nights: map[int]float64{0: sleep, 1: 7.4, 2: 7.5}},
			Decision: dayfacts.Decision{Kind: "easy", Part: "evening"}, Facts: []dayfacts.Fact{
				{Metric: "sleep", Value: sleep, Usual: 7.5, Importance: 3, Notable: true},
				{Metric: "night_hr", Value: pulse, Usual: 55, Importance: 3, Notable: true},
				{Metric: "energy", Value: energy, Usual: 45, Importance: 3, Notable: true},
			}}
	}
	for _, c := range []struct {
		lang, text string
		short      bool // a short night, a high pulse and little energy, or the other way round
		good       bool
	}{
		{"ru", "Пульс во сне был спокойнее обычного.", true, false},
		{"ru", "Пульс во сне был выше обычного.", true, true},
		{"ru", "Пульс во сне был спокойнее обычного.", false, true},
		{"ru", "Пульс не был спокойнее обычного.", true, true},
		{"ru", "Длинная ночь наконец.", true, false},
		{"ru", "Длинная ночь наконец.", false, true},
		{"ru", "Ночь короче, чем обычно.", false, false},
		{"ru", "Прошлая ночь была длинной, а эта короткой.", true, true},
		{"ru", "К вечеру сил много.", true, false},
		{"ru", "К вечеру сил много.", false, true},
		{"ru", "Сил мало, ночь вышла короткой.", true, true},
		{"ru", "Энергии много.", true, false},
		{"ru", "Длинной ночи не вышло.", true, true},
		{"ru", "Сил больше не осталось.", true, true},
		{"ru", "Короткие ночи закончились.", false, true},
		{"en", "The run of short nights is over.", false, true},
		{"en", "Your pulse never settled in sleep.", true, true},
		{"en", "You slept longer than usual.", true, false},
		{"en", "You slept longer than usual.", false, true},
		{"en", "A long night at last.", true, false},
		{"en", "Your pulse was calmer than usual in sleep.", true, false},
		{"en", "Not much energy left tonight.", true, true},
		{"en", "Plenty of energy left tonight.", true, false},
		{"en", "Your pulse ran higher than usual while you slept.", true, true},
		{"sr", "Puls je u snu bio mirniji nego obično.", true, false},
		{"sr", "Duga noć, konačno.", true, false},
		{"sr", "Kratka noć za tobom.", true, true},
		{"sr", "Puls je u snu bio viši nego obično.", true, true},
		// The pulse of the day is another matter, days in a count are not.
		{"ru", "Днём пульс был намного выше обычного.", false, true},
		{"ru", "В середине дня пульс в покое был выше, чем всегда.", false, true},
		{"ru", "Ночной пульс выше обычного уже три дня.", false, false},
		{"ru", "Ночной пульс самый высокий за 23 дня.", false, false},
		{"en", "In the middle of the day your pulse ran much higher than usual.", false, true},
		{"en", "Your pulse in sleep was higher than usual this morning.", false, false},
		{"sr", "Sredinom dana je puls bio mnogo viši nego inače.", false, true},
		{"sr", "Noćni puls je viši nego obično već 14 dana.", false, false},
	} {
		m := material(9.5, 48, 70)
		if c.short {
			m = material(4.5, 66, 18)
		}
		in, ok := dayfacts.Build(m, dayBrief(t, "easy", c.lang), c.lang, func(s string) string { return s })
		if !ok {
			t.Fatal("no input")
		}
		if p := claimProblem(in, c.text, c.lang); (p == "") != c.good {
			t.Errorf("%s short=%v %q: %q", c.lang, c.short, c.text, p)
		}
	}
}

func TestNoteOnly(t *testing.T) {
	in := dayfacts.Input{Part: "day", Story: []string{"третья короткая ночь за 7 дней", "первый бег за 3 недели", "3 weeks without it"}}
	for text, c := range map[string]struct {
		lang string
		good bool
	}{
		"Ночь длилась три часа.":                 {"ru", false},
		"Three nights in a row.":                 {"en", true},
		"The night lasted three hours.":          {"en", false},
		"Отдохни сегодня.":                       {"ru", false},
		"Ночь вышла короткой, поспи днём.":       {"ru", false},
		"Самое время для подвигов.":              {"ru", false},
		"Ночь на четыре часа, маловато.":         {"ru", false},
		"Самая длинная ночь за полгода.":         {"ru", false},
		"Ночь вдвое короче.":                     {"ru", false},
		"Первая пробежка за три недели.":         {"ru", true},
		"Короткие ночи складываются в привычку.": {"ru", true},
		"Have a nap.":                              {"en", false},
		"Short again, so take it easy.":            {"en", false},
		"Drink more water.":                        {"en", false},
		"The calmest night in a month.":            {"en", false},
		"Back to it after three weeks off.":        {"en", true},
		"The rest of the evening is already calm.": {"en", true},
		"Odmori se danas.":                         {"sr", false},
		"Najduža noć za mesec dana.":               {"sr", false},
		"Još jedna kratka noć.":                    {"sr", true},
	} {
		if p := noteOnlyProblem(in, text, c.lang); (p == "") != c.good {
			t.Errorf("%q: %q", text, p)
		}
	}
}
