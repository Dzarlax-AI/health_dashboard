// Package conclusion puts the one conclusion of the day into words. The grid pass
// chooses it (day_conclusion_v1); this package only picks texts of the
// presentation catalog. Pure: no database, no clock, no AI.
package conclusion

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

const maxReasons = 2

// goodNight are the reasons that are news of the morning alone. A short night or a
// low recovery still explains the advice of the evening.
var goodNight = []string{"recovery_high", "night_long"}

// Facts is one published conclusion (grid_day_conclusions).
type Facts struct {
	Date         string
	Kind         string
	Part         string
	Reasons      []string
	Restrictions []string
	Memory       Memory
}

// Memory is the stored memory of a conclusion (day_memory_v1). Sports hold
// names already in the reader's language.
type Memory struct {
	Same *struct {
		DaysAgo int `json:"days_ago"`
		Streak  int `json:"streak"`
	} `json:"same"`
	After *struct {
		When string `json:"when"`
	} `json:"after"`
	Repeat    map[string]int `json:"repeat"` // reason -> days of the last 14
	Sports    []string       `json:"sports"`
	Wellbeing *struct {
		Date   string `json:"date"`
		Answer string `json:"answer"`
	} `json:"wellbeing"`
}

// ParseMemory reads the stored JSON; an unreadable one is an empty memory, the
// phrase does not depend on it.
func ParseMemory(raw []byte) Memory {
	var m Memory
	if json.Unmarshal(raw, &m) != nil {
		return Memory{}
	}
	return m
}

// Phrase is what the reader sees.
type Phrase struct {
	Emoji string
	Title string
	Text  string
}

// Brief is everything AI learns about the day: words only, no numbers, dates or
// names.
type Brief struct {
	Restricted bool     `json:"-"`
	Kind       string   `json:"-"` // for the local checks only
	Conclusion string   `json:"conclusion"`
	Reasons    []string `json:"reasons,omitempty"`
	Meaning    string   `json:"meaning"`
	Action     string   `json:"action"`
	Time       string   `json:"time"`
	Short      bool     `json:"short"`
	Repeat     string   `json:"repeat,omitempty"`
	RepeatWord string   `json:"-"` // the count in Repeat, for the local checks
	Known      []string `json:"known,omitempty"`
	Previous   string   `json:"previous,omitempty"`
}

// Keep the evening rest advice even when the daytime variant suggests a walk.
func restricted(f Facts, lang string) (string, string) {
	if len(f.Restrictions) == 0 || f.Kind == "easy" && f.Part == "evening" {
		return "", ""
	}
	texts := dbtmetrics.Presentation().Conclusions
	v, ok := texts.Restricted[f.Kind]
	if !ok {
		return "", ""
	}
	var parts []string
	for _, code := range f.Restrictions {
		if word := texts.Restrictions[code].For(lang); word != "" {
			parts = append(parts, word)
		}
	}
	if len(parts) == 0 {
		return "", ""
	}
	last := len(parts) - 1
	words := parts[last]
	if last > 0 {
		words = strings.Join(parts[:last], ", ") + " " + texts.Restrictions["and"].For(lang) + " " + words
	}
	return v.Title.For(lang), strings.ReplaceAll(v.Text.For(lang), "{parts}", words)
}

// Ready is the server's own phrase; ok is false for an unknown kind. The variant
// follows the date, so one day keeps its words and two days in a row differ.
func Ready(f Facts, lang string) (Phrase, bool) {
	k, ok := dbtmetrics.Presentation().Conclusions.Kinds[f.Kind]
	if !ok || len(k.Variants) == 0 {
		return Phrase{}, false
	}
	variants := k.Variants
	if f.Part == "evening" && len(k.Evening) > 0 {
		variants = k.Evening
	}
	v := variants[dayNumber(f.Date)%len(variants)]
	parts := reasons(k, f, lang)
	repeat, _ := repeatText(k, f, lang)
	if repeat != "" {
		parts = append(parts, repeat)
	}
	if after := afterText(f, lang); after != "" && repeat == "" {
		parts = append(parts, after)
	}
	title, action := restricted(f, lang)
	if action == "" {
		title, action = v.Title.For(lang), v.Text.For(lang)
	}
	parts = append(parts, action) // the advice comes last
	if !k.First.IsZero() && (f.Memory.Same == nil || f.Memory.Same.Streak%3 == 0) {
		parts = append(parts, k.First.For(lang))
	}
	return Phrase{Emoji: k.Emoji, Title: title, Text: strings.Join(parts, " ")}, true
}

// BriefFor is the input of the AI wording; ok is false for a kind that keeps its
// ready phrase.
func BriefFor(f Facts, lang, previous string) (Brief, bool) {
	k, ok := dbtmetrics.Presentation().Conclusions.Kinds[f.Kind]
	if !ok || k.Brief.IsZero() {
		return Brief{}, false
	}
	action := k.Action
	if f.Part == "evening" && !k.EveningAction.IsZero() {
		action = k.EveningAction
	}
	meaning := k.Meaning
	if f.Part != "morning" && !k.DayMeaning.IsZero() {
		meaning = k.DayMeaning
	}
	repeat, nth := repeatText(k, f, lang)
	title, advice := restricted(f, lang)
	if advice != "" {
		// A former invitation or favourite sport may conflict with today's limits.
		return Brief{Restricted: true, Kind: f.Kind, Conclusion: title, Reasons: reasons(k, f, lang),
			Meaning: meaning.For(lang), Action: advice, Time: f.Part, Repeat: repeat, RepeatWord: nth}, true
	}
	return Brief{Repeat: repeat, RepeatWord: nth, Kind: f.Kind, Conclusion: k.Brief.For(lang), Reasons: reasons(k, f, lang), Meaning: meaning.For(lang), Action: action.For(lang),
		Time: f.Part, Short: k.Short, Known: known(f, k.Short, lang), Previous: previous}, true
}

// UpdateNote says why a conclusion was corrected, at the reader's local time
// ("10:40"). Empty when the day simply moved on.
func UpdateNote(change, cause, localTime, lang string) string {
	texts := dbtmetrics.Presentation().Conclusions.Updates
	if change != "refined" && change != "confirmed" {
		return ""
	}
	why, ok := texts[cause]
	if !ok {
		return ""
	}
	return strings.NewReplacer("{time}", localTime, "{cause}", why.For(lang)).Replace(texts[change].For(lang))
}

func reasons(k dbtmetrics.ConclusionKind, f Facts, lang string) []string {
	var out []string
	for _, key := range k.Says {
		if f.Part != "morning" && slices.Contains(goodNight, key) {
			continue
		}
		if text, ok := dbtmetrics.Presentation().Conclusions.Reasons[key]; ok && slices.Contains(f.Reasons, key) && len(out) < maxReasons {
			out = append(out, text.For(lang))
		}
	}
	return out
}

// repeatText says how often a stated reason held in the last two weeks, the first
// one that came back, and returns the word of the count. The server counts: AI
// given the days themselves got the number wrong.
func repeatText(k dbtmetrics.ConclusionKind, f Facts, lang string) (string, string) {
	stated := 0
	for _, key := range k.Says {
		if !slices.Contains(f.Reasons, key) || f.Part != "morning" && slices.Contains(goodNight, key) {
			continue
		}
		if stated++; stated > maxReasons {
			break
		}
		t := dbtmetrics.Presentation().Conclusions.Repeats[key]
		n := f.Memory.Repeat[key] - 2
		if n < 0 || n >= len(t.Nth) {
			continue
		}
		nth := t.Nth[n].For(lang)
		return strings.ReplaceAll(t.Text.For(lang), "{nth}", nth), nth
	}
	return "", ""
}

func repeated(f Facts) bool { return f.Memory.Same != nil && f.Memory.Same.Streak > 0 }

// afterText is the observation about similar days. It only reassures after a day
// of low recovery; elsewhere it would sound like a promise.
func afterText(f Facts, lang string) string {
	if f.Kind != "easy" || f.Memory.After == nil || !slices.Contains(f.Reasons, "recovery_low") {
		return ""
	}
	return dbtmetrics.Presentation().Conclusions.Known[f.Memory.After.When].For(lang)
}

func known(f Facts, short bool, lang string) []string {
	texts := dbtmetrics.Presentation().Conclusions.Known
	var out []string
	if w := f.Memory.Wellbeing; w != nil && w.Date == f.Date && w.Answer == "meh" && !short {
		out = append(out, texts[w.Answer].For(lang))
	}
	if after := afterText(f, lang); after != "" {
		out = append(out, after)
	}
	if f.Kind == "room" && len(f.Memory.Sports) > 0 {
		out = append(out, texts["sports"].For(lang)+": "+strings.Join(f.Memory.Sports, ", "))
	}
	if repeated(f) {
		out = append(out, texts["repeat"].For(lang))
	}
	return out
}

func dayNumber(date string) int {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return 0
	}
	return int(t.Unix() / 86400)
}
