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
