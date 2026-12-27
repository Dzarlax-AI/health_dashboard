package conclusion

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/copylint"
)

func macroWords(t *testing.T, file, pattern string) []string {
	t.Helper()
	raw, err := os.ReadFile("../../experiments/dbt_metrics/macros/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(raw), -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s: nothing matches %s", file, pattern)
	}
	return out
}

// Every key the macros can produce has words, and the words name no other key.
func TestCatalogCoversTheRules(t *testing.T) {
	c := dbtmetrics.Presentation().Conclusions
	kinds := macroWords(t, "day_conclusion_kind_v1.sql", `(?:then|else) '([a-z_]+)'`)
	reasons := macroWords(t, "day_conclusion_v1.sql", `then '((?:illness|sick|workout|load|energy|recovery|night|sleep)_?[a-z]*)'`)
	causes := macroWords(t, "day_conclusion_revision_v1.sql", `then '((?:night|activity)_[a-z]+)'`)
	if len(kinds) != 14 || len(c.Kinds) != 14 || len(reasons) != 12 || len(c.Reasons) != 12 || len(causes) != 4 {
		t.Fatalf("kinds %v / %d, reasons %v / %d, causes %v", kinds, len(c.Kinds), reasons, len(c.Reasons), causes)
	}
	for _, k := range kinds {
		if len(c.Kinds[k].Variants) < 2 {
			t.Errorf("kind %s needs two variants", k)
		}
		for _, r := range c.Kinds[k].Says {
			if !slices.Contains(reasons, r) {
				t.Errorf("kind %s says unknown reason %s", k, r)
			}
		}
	}
	for _, r := range reasons {
		if c.Reasons[r].IsZero() {
			t.Errorf("reason %s has no words", r)
		}
	}
	for _, cause := range causes {
		for _, change := range []string{"refined", "confirmed"} {
			if got := UpdateNote(change, cause, "10:40", "ru"); !strings.Contains(got, "10:40") || strings.Contains(got, "{") {
				t.Errorf("%s/%s: %q", change, cause, got)
			}
		}
	}
	if got := UpdateNote("moved", "", "10:40", "ru"); got != "" {
		t.Errorf("a day that moved on has no note: %q", got)
	}
}

// Every ready phrase in every language reads as plain copy without AI.
func TestReadyPhrasesAreClean(t *testing.T) {
	c := dbtmetrics.Presentation().Conclusions
	check := func(where, lang, text string, limit int) {
		t.Helper()
		if strings.TrimSpace(text) == "" || len([]rune(text)) > limit {
			t.Errorf("%s (%s): empty or longer than %d: %q", where, lang, limit, text)
		}
		if strings.ContainsAny(text, "0123456789!") {
			t.Errorf("%s (%s): digits or exclamation: %q", where, lang, text)
		}
		if lang != "ru" && strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) }) {
			t.Errorf("%s (%s): Cyrillic: %q", where, lang, text)
		}
		for _, p := range copylint.CheckCatalog(lang, text) {
			t.Errorf("%s (%s): %s: %q", where, lang, p, text)
		}
	}
	for _, lang := range dbtmetrics.PresentationLanguages {
		for kind, k := range c.Kinds {
			for _, part := range []string{"morning", "evening"} {
				for day := 1; day <= 2; day++ {
					f := Facts{Date: fmt.Sprintf("2026-06-%02d", day), Kind: kind, Part: part, Reasons: k.Says}
					if day == 2 { // with the longest repeat
						f.Memory.Repeat = map[string]int{"night_short": 4, "recovery_low": 4, "recovery_high": 4, "load_high": 4}
					}
					p, ok := Ready(f, lang)
					if !ok || p.Emoji == "" {
						t.Fatalf("%s: no phrase", kind)
					}
					where := fmt.Sprintf("%s/%s/%d", kind, part, day)
					check(where+" title", lang, p.Title, 40)
					check(where, lang, p.Text, 290)
					if strings.HasSuffix(p.Title, ".") || len(strings.Fields(p.Title)) > 6 {
						t.Errorf("%s (%s) title: %q", where, lang, p.Title)
					}
				}
			}
			b, ok := BriefFor(Facts{Date: "2026-06-01", Kind: kind, Part: "evening", Reasons: k.Says}, lang, "")
			if ready := kind == "pause" || kind == "unwell" || kind == "learning"; ok == ready {
				t.Errorf("%s: AI brief = %v; illness and learning keep their ready phrase", kind, ok)
			}
			if ok && (b.Meaning == "" || b.Action == "") {
				t.Errorf("%s (%s): empty brief %+v", kind, lang, b)
			}
		}
		for d, n := range c.Norm {
			check("norm."+d, lang, n.Title.For(lang), 40)
			check("norm."+d, lang, n.Text.For(lang), 290)
			if s := n.Steps.For(lang); !strings.Contains(s, "{from}") || !strings.Contains(s, "{to}") {
				t.Errorf("norm.%s.steps (%s): %q", d, lang, s)
			}
		}
		for k, v := range c.Repeats {
			if len(v.Nth) != 6 || c.Reasons[k].IsZero() || !strings.Contains(v.Text.For(lang), "{nth}") {
				t.Errorf("repeats.%s (%s): %+v", k, lang, v)
			}
			for _, nth := range v.Nth {
				check("repeats."+k, lang, strings.ReplaceAll(v.Text.For(lang), "{nth}", nth.For(lang)), 90)
			}
		}
		for k, v := range c.Known {
			check("known."+k, lang, v.For(lang), 120)
		}
	}
	if len(c.Norm) != 2 {
		t.Errorf("norm = %d, want up and down", len(c.Norm))
	}
}

func TestReadyPhrase(t *testing.T) {
	f := Facts{Date: "2026-06-01", Kind: "easy", Part: "morning", Reasons: []string{"workout_done", "recovery_low", "night_short"}}
	p, _ := Ready(f, "ru")
	if !strings.HasPrefix(p.Text, "Этой ночью сна было мало. За ночь организм восстановился хуже обычного. ") || strings.Contains(p.Text, "ренировка сегодня уже") {
		t.Errorf("reasons: %q", p.Text)
	}
	next := f
	next.Date = "2026-06-02"
	if q, _ := Ready(next, "ru"); q.Title == p.Title || q.Text == p.Text {
		t.Errorf("two days in a row repeat %q", p.Title)
	}
	f.Memory = ParseMemory([]byte(`{"after":{"when":"next_day","days":9},"same":{"days_ago":1,"streak":1}}`))
	if q, _ := Ready(f, "ru"); !strings.Contains(q.Text, "на следующий день") || !strings.HasSuffix(q.Text, strings.TrimPrefix(p.Text, "Этой ночью сна было мало. За ночь организм восстановился хуже обычного. ")) {
		t.Errorf("after: %q", q.Text)
	}
	pause := Facts{Date: "2026-06-01", Kind: "pause", Part: "day", Reasons: []string{"illness"}}
	if q, _ := Ready(pause, "ru"); !strings.Contains(q.Text, "врач") {
		t.Errorf("first pause must mention a doctor: %q", q.Text)
	}
	pause.Memory = f.Memory
	if q, _ := Ready(pause, "ru"); strings.Contains(q.Text, "врач") {
		t.Errorf("a continued pause must not repeat it: %q", q.Text)
	}
	if _, ok := Ready(Facts{Kind: "new_kind"}, "ru"); ok {
		t.Error("an unknown kind has no phrase")
	}
}

func TestRepeat(t *testing.T) {
	f := Facts{Date: "2026-06-01", Kind: "easy", Part: "morning", Reasons: []string{"recovery_low", "night_short"},
		Memory: ParseMemory([]byte(`{"repeat":{"night_short":2,"recovery_low":5},"after":{"when":"next_day"}}`))}
	p, _ := Ready(f, "ru")
	if !strings.Contains(p.Text, "Это уже вторая короткая ночь за две недели.") || strings.Contains(p.Text, "пятое") || strings.Contains(p.Text, "следующий день") {
		t.Errorf("one observation, of the first reason: %q", p.Text)
	}
	if b, _ := BriefFor(f, "ru", ""); b.RepeatWord != "вторая" || b.Repeat == "" {
		t.Errorf("brief: %+v", b)
	}
	f.Memory = ParseMemory([]byte(`{"repeat":{"recovery_low":3}}`))
	if b, _ := BriefFor(f, "ru", ""); b.Repeat != "Это уже третье утро с плохим восстановлением за две недели." {
		t.Errorf("the second reason came back: %q", b.Repeat)
	}
	for _, memory := range []string{`{}`, `{"repeat":{"load_high":3}}`, `{"repeat":{"night_short":9}}`} {
		f.Memory = ParseMemory([]byte(memory))
		if b, _ := BriefFor(f, "ru", ""); b.Repeat != "" {
			t.Errorf("%s: %q", memory, b.Repeat)
		}
	}
	// An ordinary day says nothing of repeats.
	f = Facts{Date: "2026-06-01", Kind: "usual", Part: "day", Reasons: []string{"recovery_high"}, Memory: ParseMemory([]byte(`{"repeat":{"recovery_high":3}}`))}
	if b, _ := BriefFor(f, "ru", ""); b.Repeat != "" {
		t.Errorf("usual: %q", b.Repeat)
	}
}

func TestBriefCarriesWordsOnly(t *testing.T) {
	f := Facts{Date: "2026-06-01", Kind: "room", Part: "day", Reasons: []string{"recovery_high"},
		Memory: ParseMemory([]byte(`{"sports":["Теннис"],"wellbeing":{"date":"2026-06-01","answer":"meh"},"same":{"days_ago":1,"streak":3},"sleep_goal_hours":8}`))}
	b, ok := BriefFor(f, "ru", "")
	raw, _ := json.Marshal(b)
	if !ok || len(b.Known) != 3 || strings.ContainsAny(string(raw), "0123456789") {
		t.Fatalf("brief = %s", raw)
	}
	f.Memory = ParseMemory([]byte(`{"wellbeing":{"date":"2026-05-31","answer":"sick"}}`))
	if b, _ := BriefFor(f, "ru", ""); len(b.Known) != 0 {
		t.Fatalf("yesterday's check-in is not today's: %v", b.Known)
	}
}

// A good night invites to train in the morning; later the day itself does.
func TestGoodNightIsMorningNews(t *testing.T) {
	f := Facts{Date: "2026-06-30", Kind: "room", Part: "morning", Reasons: []string{"recovery_high", "night_long"}}
	morning, _ := BriefFor(f, "en", "")
	f.Part = "day"
	day, _ := BriefFor(f, "en", "")
	if len(morning.Reasons) != 2 || len(day.Reasons) != 0 || strings.Contains(day.Meaning, "night") || day.Meaning == morning.Meaning {
		t.Errorf("morning %+v, day %+v", morning, day)
	}
	if p, _ := Ready(f, "ru"); strings.Contains(strings.ToLower(p.Text), "ноч") {
		t.Errorf("ready phrase of the day: %q", p.Text)
	}
	if b, _ := BriefFor(Facts{Kind: "bed", Part: "evening", Reasons: []string{"night_short"}}, "en", ""); len(b.Reasons) != 1 {
		t.Errorf("a short night explains an early bed: %+v", b)
	}
}
