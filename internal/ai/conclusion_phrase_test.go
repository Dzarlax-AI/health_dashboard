package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"health-receiver/internal/conclusion"
)

type phraseProvider struct {
	answers  []string
	err      error
	payloads []string
}

func (p *phraseProvider) Descriptor() ProviderDescriptor { return ProviderDescriptor{ID: "fake"} }
func (p *phraseProvider) ListModels(context.Context, string) ([]Model, error) {
	return nil, nil
}
func (p *phraseProvider) Generate(_ context.Context, _ ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	p.payloads = append(p.payloads, string(q.UserPayload))
	if p.err != nil {
		return GenerationResult{}, p.err
	}
	return GenerationResult{Text: p.answers[min(len(p.payloads), len(p.answers))-1]}, nil
}

func phraseJSON(title, text string) string {
	b, _ := json.Marshal(map[string]string{"title": title, "text": text})
	return string(b)
}

func TestPhraseConclusion(t *testing.T) {
	brief := conclusion.Brief{Conclusion: "сегодня лучше полегче", Reasons: []string{"Этой ночью сна было мало."}, Meaning: "спешить незачем", Action: "перенести тяжёлую тренировку", Time: "morning"}
	good := phraseJSON("Сегодня без спешки", "Этой ночью сна было мало. Тяжёлую тренировку лучше перенести.")

	p := &phraseProvider{answers: []string{phraseJSON("Сегодня полегче", "Твой показатель снизился."), good}}
	got, err := PhraseConclusion(context.Background(), p, ProviderConfig{}, brief, "ru")
	if err != nil || got.Title != "Сегодня без спешки" || len(p.payloads) != 2 || !strings.Contains(p.payloads[1], "forbidden word") {
		t.Fatalf("retry: %+v %v %v", got, err, p.payloads)
	}
	p = &phraseProvider{answers: []string{"not json"}}
	if _, err := PhraseConclusion(context.Background(), p, ProviderConfig{}, brief, "ru"); !errors.Is(err, ErrConclusionNotWorded) || len(p.payloads) != 3 {
		t.Fatalf("give up: %v after %d", err, len(p.payloads))
	}
	p = &phraseProvider{err: errors.New("upstream")}
	if _, err := PhraseConclusion(context.Background(), p, ProviderConfig{}, brief, "ru"); err == nil || len(p.payloads) != 1 {
		t.Fatalf("a provider error must not be retried here: %v after %d", err, len(p.payloads))
	}
}

func TestConclusionProblem(t *testing.T) {
	for _, tc := range []struct{ lang, title, text, want string }{
		{"ru", "Сегодня без спешки", "Этой ночью сна было мало. Ходи и занимайся делами, а тяжёлую тренировку перенеси.", ""},
		{"ru", "Один два три четыре пять шесть семь", "Текст.", "six words"},
		{"ru", "Сбавь темп", "Сегодня 8000 шагов.", "digits"},
		{"ru", "Сбавь темп", "Отдохни сегодня!", "exclamation"},
		{"ru", "Сбавь темп", "Сегодня сбавь темп.", "repeats the title"},
		{"ru", "Сбавь темп", "Ты сегодня много двигался.", "gender"},
		{"ru", "Сбавь темп", "Ты хорошо и долго спала.", "gender"},
		{"ru", "Сбавь темп", "Сил меньше из-за короткой ночи.", "forbidden"},
		{"ru", "Сбавь темп", "Отдохните сегодня.", "formal"},
		{"ru", "Сбавь темп", "Take it easy.", "language"},
		{"ru", "Сбавь темп", strings.Repeat("очень ", 60), "too long"},
		{"en", "Take it easier", "You slept less than usual. Move the hard workout to another day.", ""},
		{"en", "Take it easier", "Your recovery score is low.", "forbidden"},
		{"en", "Take it easier", "You slept badly because of stress.", "forbidden"},
		{"sr", "Danas bez žurbe", "Noćas je bilo malo sna. Težak trening ostavi za drugi dan.", ""},
		{"sr", "Danas bez žurbe", "Noćas si malo spavao.", "gender"},
		{"sr", "Danas bez žurbe", "Spavala si kratko.", "gender"},
		{"sr", "Danas bez žurbe", "Данас полако.", "language"},
	} {
		got := ConclusionProblem(conclusion.Brief{}, tc.title, tc.text, tc.lang)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s %q: %q, want %q", tc.lang, tc.text, got, tc.want)
		}
	}
	if got := ConclusionProblem(conclusion.Brief{Previous: "Сбавь темп. Отдохни немного."}, "Сбавь темп", "Сил стало меньше.", "ru"); !strings.Contains(got, "previous") {
		t.Errorf("a repeated title: %q", got)
	}
	if got := ConclusionProblem(conclusion.Brief{Short: true}, "Обычный день", strings.Repeat("слово ", 30), "ru"); got == "" {
		t.Error("an ordinary day must stay short")
	}
}

// A wording may not turn the action around while keeping one of its words.
func TestConclusionOrdersNoTraining(t *testing.T) {
	for _, tc := range []struct {
		lang, text string
		ok         bool
	}{
		{"en", "There has been plenty of movement. Rest briefly, then train hard today.", false},
		{"en", "There has been plenty of movement. Rest a little and add a short workout.", false},
		{"en", "There has been plenty of movement. Do not plan or add another workout, just rest.", true},
		{"en", "There has been plenty of movement. Rest today and train another day.", true},
		{"ru", "Движения сегодня много. Отдохни немного, а потом тренируйся в полную силу.", false},
		{"ru", "Движения сегодня много. Отдохни и проведи тяжёлую тренировку.", false},
		{"ru", "Движения сегодня много. Отдохни, не добавляй тренировок.", true},
		{"ru", "Движения сегодня много. Отдохни, тяжёлую тренировку оставь на другой день.", true},
		{"sr", "Danas je bilo mnogo kretanja. Odmori se malo, onda treniraj jako.", false},
		{"sr", "Danas je bilo mnogo kretanja. Odmori se i ne planiraj trening.", true},
	} {
		title := map[string]string{"ru": "Сегодня полегче", "en": "Keep things simple", "sr": "Danas mirnije"}[tc.lang]
		if got := ConclusionProblem(conclusion.Brief{Kind: "enough"}, title, tc.text, tc.lang); (got == "") != tc.ok {
			t.Errorf("%s %q: %q", tc.lang, tc.text, got)
		}
	}
}

// Only the server counts: its repeat is kept, no other count appears.
func TestConclusionRepeat(t *testing.T) {
	f := conclusion.Facts{Date: "2026-06-01", Kind: "bed", Part: "evening", Reasons: []string{"night_short"},
		Memory: conclusion.ParseMemory([]byte(`{"repeat":{"night_short":3}}`))}
	for _, tc := range []struct{ lang, text, want string }{
		{"ru", "Этой ночью сна было мало, и это уже третья такая ночь за две недели. Ляг сегодня раньше.", ""},
		{"ru", "Сна мало уже третий раз за две недели. Ляг сегодня раньше.", ""},
		{"ru", "Этой ночью сна было мало. Ляг сегодня раньше.", "repeat is missing"},
		{"ru", "Это уже вторая короткая ночь за две недели. Ляг сегодня раньше.", "repeat is missing"},
		{"ru", "Это третья короткая ночь, такое уже было дважды. Ляг сегодня раньше.", "not given"},
		{"en", "This is the third short night in two weeks. Go to bed earlier today.", ""},
		{"en", "This is the third short night, it happened twice before. Go to bed earlier.", "not given"},
		{"sr", "Ovo je već treća kratka noć u dve nedelje. Lezi ranije večeras.", ""},
		{"sr", "Ovo je druga kratka noć u dve nedelje. Lezi ranije večeras.", "repeat is missing"},
		{"en", "This is the third short night in two weeks. This is also your third tiring day. Go to bed earlier.", "more counts"},
		{"ru", "Это уже третья короткая ночь за две недели и третий трудный день. Ляг сегодня раньше.", "more counts"},
	} {
		b, _ := conclusion.BriefFor(f, tc.lang, "")
		got := ConclusionProblem(b, map[string]string{"ru": "Вечер для сна", "en": "An evening for sleep", "sr": "Veče za san"}[tc.lang], tc.text, tc.lang)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s %q: %q, want %q", tc.lang, tc.text, got, tc.want)
		}
	}
	b, _ := conclusion.BriefFor(conclusion.Facts{Kind: "bed", Reasons: []string{"sleep_debt"}}, "ru", "")
	if got := ConclusionProblem(b, "Вечер для сна", "Короткие ночи уже второй раз за две недели. Ляг сегодня раньше.", "ru"); !strings.Contains(got, "not given") {
		t.Errorf("an invented count: %q", got)
	}
}

// The wording must keep the action of its conclusion.
func TestConclusionKeepsTheAdvice(t *testing.T) {
	for _, tc := range []struct{ lang, kind, title, text, want string }{
		{"ru", "bed", "Вечер для сна", "Сна было мало. Ляг сегодня вовремя.", "action"},
		{"ru", "bed", "Вечер для сна", "Сна было мало. Если ты отложишь дела, выйдет лечь на полчаса раньше.", ""},
		{"ru", "easy", "Спокойный день", "Сна было мало. Сегодня отличный день для тяжёлой тренировки, отдых потом.", "calls to train"},
		{"ru", "room", "День для движения", "Сегодня удачный день для тренировки.", "action"},
		{"ru", "room", "День для движения", "Организм хорошо отдохнул. Если чувствуешь силы, сегодня хороший день для тренировки.", ""},
		{"ru", "room", "День для движения", "Похоже, ты хорошо отдохнул. Если чувствуешь силы, потренируйся.", "gender"},
		{"ru", "room", "День для движения", "Сил сегодня много. Если хочешь, потренируйся.", "only they know"},
		{"en", "room", "A good day", "You have plenty of energy. If you like, train today.", "only they know"},
		{"sr", "room", "Dobar dan", "Snage ima. Ako želiš, treniraj danas.", "only they know"},
		{"ru", "low", "Сбавь темп", "Возможно, это вирус. Отдохни.", "forbidden"},
		{"ru", "low", "Сбавь темп", "Сегодня мало спала. Отдохни.", "gender"},
		{"en", "bed", "An evening for sleep", "You slept little. Go to bed on time.", "action"},
		{"sr", "bed", "Veče za san", "Bilo je malo sna. Lezi na vreme.", "action"},
	} {
		got := ConclusionProblem(conclusion.Brief{Kind: tc.kind}, tc.title, tc.text, tc.lang)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s %s %q: %q, want %q", tc.lang, tc.kind, tc.text, got, tc.want)
		}
	}
	// Every ready phrase passes the checks of its own kind.
	for _, lang := range []string{"ru", "en", "sr"} {
		for kind := range conclusionAdvice["ru"] {
			for _, date := range []string{"2026-06-01", "2026-06-02"} {
				for _, part := range []string{"morning", "evening"} {
					p, _ := conclusion.Ready(conclusion.Facts{Date: date, Kind: kind, Part: part}, lang)
					if got := ConclusionProblem(conclusion.Brief{Kind: kind}, p.Title, p.Text, lang); got != "" {
						t.Errorf("%s %s %s: %s: %s — %s", lang, kind, part, got, p.Title, p.Text)
					}
				}
			}
		}
	}
}

func TestRestrictedConclusion(t *testing.T) {
	for lang, leg := range map[string]string{"en": "your leg", "ru": "ногу", "sr": "nogu"} {
		for _, kind := range []string{"room", "quiet", "easy"} {
			f := conclusion.Facts{Date: "2026-12-20", Kind: kind, Part: "day", Restrictions: []string{"leg"}}
			f.Memory.Sports = []string{"cycling"}
			p, ok := conclusion.Ready(f, lang)
			b, word := conclusion.BriefFor(f, lang, "old invitation")
			if !ok || !word || !b.Restricted || !strings.Contains(p.Text, leg) || b.Action != p.Text {
				t.Fatalf("%s %s: %+v %+v", lang, kind, p, b)
			}
			raw, _ := json.Marshal(b)
			if strings.Contains(string(raw), f.Date) || strings.Contains(string(raw), "cycling") || b.Previous != "" {
				t.Fatalf("unexpected brief %s", raw)
			}
			if problem := ConclusionProblem(b, p.Title, p.Text, lang); problem != "" {
				t.Errorf("%s %s: %s", lang, kind, problem)
			}
			walk := map[string]string{"en": "Go for a walk. ", "ru": "Выйди на прогулку. ", "sr": "Izađi u šetnju. "}[lang]
			if ConclusionProblem(b, p.Title, walk+b.Action, lang) == "" {
				t.Errorf("%s %s accepted a walk", lang, kind)
			}
			f.Restrictions = nil
			plain, _ := conclusion.Ready(f, lang)
			if ConclusionProblem(b, plain.Title, plain.Text, lang) == "" {
				t.Errorf("%s %s accepted the old action", lang, kind)
			}
		}
	}
}

func TestRestrictionsKeepRestAdvice(t *testing.T) {
	for _, kind := range []string{"pause", "unwell", "enough", "recover", "recover_sleep", "easy", "bed", "low"} {
		f := conclusion.Facts{Kind: kind, Part: "evening", Date: "2026-06-30"}
		before, _ := conclusion.Ready(f, "ru")
		f.Restrictions = []string{"leg", "back", "arm"}
		after, _ := conclusion.Ready(f, "ru")
		if before != after {
			t.Errorf("%s changed: %+v", kind, after)
		}
	}
}
