package dbtmetrics

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode"

	"health-receiver/internal/copylint"
)

// presentationMetrics and presentationConcepts are the ids the catalog must
// cover (insights plan section 3). Adding an entry beyond these is allowed;
// removing one is a plan change.
var (
	presentationMetrics = []string{
		"resting_heart_rate", "heart_rate_variability", "step_count", "sleep_total",
		"sleep_deep", "sleep_rem", "sleep_core", "sleep_awake", "heart_rate",
		"blood_oxygen_saturation", "respiratory_rate", "vo2_max", "active_energy",
		"apple_exercise_time", "wrist_temperature",
	}
	presentationConcepts = []string{
		"readiness", "energy", "sleep_score", "strain", "stress", "sleep_unspecified",
	}
	presentationPhrases = []string{"insufficient", "all_usual", "neutral", "no_data", "updating", "partial_day"}
	presentationActions = []string{"keep_intensity", "walk_15", "earlier_bedtime", "rest_day", "none"}

	// Same values as the ColorToken enum in internal/api/sleep_detail.go.
	presentationColorTokens = []string{"heart", "cardio", "activity", "sleep", "readiness", "warn", "good", "danger"}
	presentationDirections  = []string{"lower_better", "higher_better", "target_band", "neutral"}
	presentationAudiences   = []string{"user", "details_only"}
	templatePlaceholders    = []string{"{name}", "{state}", "{usual}", "{value}"}
	// Placeholders of the insight_texts block.
	insightPlaceholders = []string{"{name}", "{date}", "{state}", "{days}", "{total}", "{categories}", "{now}", "{before}",
		"{time}", "{reason}", "{wake}", "{bedtime}", "{low}", "{high}", "{value}"}
	// Placeholders of the screens block.
	screenPlaceholders = []string{"{days}", "{delta}", "{value}", "{caption}", "{date}", "{name}", "{baseline}", "{coverage}", "{need}", "{total}", "{hour}"}
	// Verbs of advice are allowed only in the verdict and the action texts (one
	// action per screen); doctor words only in the illness card (design 7).
	adviceWords = []string{"ляг", "выбери", "сделай", "отдохни", "go to bed", "choose", "take it easy", "idi ranije", "izaberi"}
	doctorWords = []string{"врач", "doctor", "lekar"}

	placeholderPattern = regexp.MustCompile(`\{[a-z_]+\}`)
)

// Word limits for level-1 style texts (plan section 4.1: summary 20 words,
// action 15 words).
const (
	maxPlainWords    = 30
	maxGoodWhenWords = 25
	maxSoWhatWords   = 20
	maxActionWords   = 15
	maxPhraseWords   = 20
	// Screen texts are labels and one-line notes.
	maxScreenTextWords = 20
)

type presentationText struct {
	path     string
	lang     string
	text     string
	maxWords int
	template bool
}

func localizedTexts(path string, l Localized, maxWords int, template bool) []presentationText {
	return []presentationText{
		{path, "en", l.EN, maxWords, template},
		{path, "ru", l.RU, maxWords, template},
		{path, "sr", l.SR, maxWords, template},
	}
}

func stateTexts(path string, s *StateTexts, maxWords int) []presentationText {
	if s == nil {
		return nil
	}
	var out []presentationText
	out = append(out, localizedTexts(path+".higher", s.Higher, maxWords, false)...)
	out = append(out, localizedTexts(path+".lower", s.Lower, maxWords, false)...)
	out = append(out, localizedTexts(path+".usual", s.Usual, maxWords, false)...)
	return out
}

func allPresentationTexts(c *PresentationCatalog) []presentationText {
	var out []presentationText
	for _, id := range slices.Sorted(mapKeys(c.Phrases)) {
		out = append(out, localizedTexts("phrases."+id, c.Phrases[id], maxPhraseWords, false)...)
	}
	for _, id := range slices.Sorted(mapKeys(c.Actions)) {
		out = append(out, localizedTexts("actions."+id, c.Actions[id], maxActionWords, false)...)
	}
	for _, key := range slices.Sorted(mapKeys(c.InsightTexts)) {
		// Insight texts are templates with their own placeholder set.
		out = append(out, localizedTexts("insight_texts."+key, c.InsightTexts[key], insightTextWords(key), true)...)
	}
	for _, screen := range slices.Sorted(mapKeys(c.Screens)) {
		for _, key := range slices.Sorted(mapKeys(c.Screens[screen])) {
			out = append(out, localizedTexts("screens."+screen+"."+key, c.Screens[screen][key], maxScreenTextWords, true)...)
		}
	}
	for _, id := range c.IDs() {
		e := c.Entries[id]
		p := "entries." + id + "."
		out = append(out, localizedTexts(p+"name", e.Name, 8, false)...)
		out = append(out, localizedTexts(p+"short_name", e.ShortName, 4, false)...)
		out = append(out, localizedTexts(p+"plain", e.Plain, maxPlainWords, false)...)
		out = append(out, localizedTexts(p+"good_when", e.GoodWhen, maxGoodWhenWords, false)...)
		out = append(out, localizedTexts(p+"unit_label", e.UnitLabel, 2, false)...)
		out = append(out, stateTexts(p+"state_words", e.StateWords, 5)...)
		out = append(out, stateTexts(p+"so_what", e.SoWhat, maxSoWhatWords)...)
		if e.Templates != nil {
			out = append(out, localizedTexts(p+"templates.finding", e.Templates.Finding, 25, true)...)
		}
	}
	return out
}

// insightTextWords is the word limit of an insight text: titles are short,
// sentences are at most one short paragraph.
func insightTextWords(key string) int {
	if strings.HasPrefix(key, "verdict.") && strings.Count(key, ".") == 2 && !strings.HasPrefix(key, "verdict.reason.") && !strings.HasPrefix(key, "verdict.update_reason.") {
		return 8
	}
	return 30
}

func mapKeys[V any](m map[string]V) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for key := range m {
			if !yield(key) {
				return
			}
		}
	}
}

func isCyrillic(r rune) bool { return unicode.Is(unicode.Cyrillic, r) }

func placeholderSet(text string) string {
	found := placeholderPattern.FindAllString(text, -1)
	sort.Strings(found)
	return strings.Join(slices.Compact(found), "")
}

// lintPresentation returns every completeness and copy problem in the catalog.
func lintPresentation(c *PresentationCatalog) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if c.SchemaVersion != 1 {
		add("schema_version = %d, want 1", c.SchemaVersion)
	}
	for _, id := range presentationPhrases {
		if _, ok := c.Phrases[id]; !ok {
			add("phrases.%s is missing", id)
		}
	}
	for _, id := range presentationActions {
		if _, ok := c.Actions[id]; !ok {
			add("actions.%s is missing", id)
		}
	}
	for _, id := range presentationMetrics {
		if entry, ok := c.Entries[id]; !ok {
			add("entries.%s is missing", id)
		} else if entry.Kind != "metric" {
			add("entries.%s kind = %q, want metric", id, entry.Kind)
		}
	}
	for _, id := range presentationConcepts {
		if entry, ok := c.Entries[id]; !ok {
			add("entries.%s is missing", id)
		} else if entry.Kind != "concept" {
			add("entries.%s kind = %q, want concept", id, entry.Kind)
		}
	}

	names := map[string]string{}
	for _, id := range c.IDs() {
		e := c.Entries[id]
		p := "entries." + id
		if e.Kind != "metric" && e.Kind != "concept" {
			add("%s kind = %q", p, e.Kind)
		}
		if !slices.Contains(presentationAudiences, e.Audience) {
			add("%s audience = %q", p, e.Audience)
		}
		if !slices.Contains(presentationDirections, e.GoodDirection) {
			add("%s good_direction = %q", p, e.GoodDirection)
		}
		if e.ColorToken != "" && !slices.Contains(presentationColorTokens, e.ColorToken) {
			add("%s color_token = %q", p, e.ColorToken)
		}
		if e.AxisHint != nil && e.AxisHint.Min >= e.AxisHint.Max {
			add("%s axis_hint min >= max", p)
		}
		require := func(field string, l Localized) {
			for _, t := range localizedTexts(p+"."+field, l, 0, false) {
				if strings.TrimSpace(t.text) == "" {
					add("%s is empty in %s", t.path, t.lang)
				}
			}
		}
		require("name", e.Name)
		require("short_name", e.ShortName)
		require("plain", e.Plain)
		// Only the planned set and user-facing entries require guidance.
		planned := slices.Contains(presentationMetrics, id) || slices.Contains(presentationConcepts, id)
		if !planned && e.Audience != "user" {
			if !e.GoodWhen.IsZero() {
				require("good_when", e.GoodWhen)
			}
			if !e.UnitLabel.IsZero() {
				require("unit_label", e.UnitLabel)
			}
			if e.Format != nil && e.Format.Decimals < 0 {
				add("%s.format.decimals < 0", p)
			}
		} else if e.Kind == "metric" {
			require("good_when", e.GoodWhen)
			require("unit_label", e.UnitLabel)
			if e.Format == nil {
				add("%s.format is missing", p)
			} else if e.Format.Decimals < 0 {
				add("%s.format.decimals < 0", p)
			}
		} else {
			require("good_when", e.GoodWhen)
		}
		if e.Audience == "user" {
			if e.StateWords == nil || e.SoWhat == nil || e.Templates == nil {
				add("%s: audience user needs state_words, so_what and templates", p)
			} else {
				for _, group := range []struct {
					field string
					s     *StateTexts
				}{{"state_words", e.StateWords}, {"so_what", e.SoWhat}} {
					require(group.field+".higher", group.s.Higher)
					require(group.field+".lower", group.s.Lower)
					require(group.field+".usual", group.s.Usual)
				}
				require("templates.finding", e.Templates.Finding)
			}
			if len(e.Actions) == 0 {
				add("%s: audience user needs actions", p)
			}
			if e.CooldownDays <= 0 {
				add("%s: audience user needs cooldown_days > 0", p)
			}
			if e.Kind == "metric" {
				s := e.Significance
				if s == nil || s.RobustZ <= 0 || s.MinSamples <= 0 || s.MinPersistDays <= 0 || s.MaxDailyJumpPct <= 0 {
					add("%s: audience user metric needs a complete significance block", p)
				}
			}
		}
		for _, action := range e.Actions {
			if _, ok := c.Actions[action]; !ok {
				add("%s uses unknown action %q", p, action)
			}
		}
		for _, lang := range PresentationLanguages {
			name := e.Name.For(lang)
			key := lang + "|" + strings.ToLower(name)
			if other, dup := names[key]; dup && name != "" {
				add("%s and %s share the %s name %q", p, other, lang, name)
			}
			names[key] = p
		}
	}

	for _, t := range allPresentationTexts(c) {
		if t.maxWords == 0 || t.text == "" {
			continue
		}
		if words := len(strings.Fields(t.text)); words > t.maxWords {
			add("%s (%s) has %d words, limit %d", t.path, t.lang, words, t.maxWords)
		}
	}

	// Copy rules, one language at a time, plus script purity: EN and SR are
	// written in Latin script, so a Cyrillic look-alike letter is a typo.
	byPath := map[string][]presentationText{}
	for _, t := range allPresentationTexts(c) {
		byPath[t.path] = append(byPath[t.path], t)
		for _, problem := range copylint.CheckCatalog(t.lang, t.text) {
			add("%s (%s) %s: %q", t.path, t.lang, problem, t.text)
		}
		if t.lang != "ru" && strings.IndexFunc(t.text, isCyrillic) >= 0 {
			add("%s (%s) contains Cyrillic letters: %q", t.path, t.lang, t.text)
		}
	}
	// Placeholders: templates may use the shared set; every language must
	// carry the same placeholders; non-template text carries none.
	for path, texts := range byPath {
		reference := placeholderSet(texts[0].text)
		for _, t := range texts {
			set := placeholderSet(t.text)
			if set != reference {
				add("%s placeholders differ between languages: %s has %q, %s has %q",
					path, texts[0].lang, reference, t.lang, set)
			}
			if t.template && strings.HasPrefix(path, "screens.") {
				for _, found := range placeholderPattern.FindAllString(t.text, -1) {
					if !slices.Contains(screenPlaceholders, found) {
						add("%s (%s) uses unknown placeholder %s", path, t.lang, found)
					}
				}
			}
			if !t.template && set != "" {
				add("%s (%s) has placeholders but is not a template", path, t.lang)
			}
			if t.template && strings.HasPrefix(path, "insight_texts.") {
				for _, found := range placeholderPattern.FindAllString(t.text, -1) {
					if !slices.Contains(insightPlaceholders, found) {
						add("%s (%s) uses unknown placeholder %s", path, t.lang, found)
					}
				}
			} else if t.template && !strings.HasPrefix(path, "screens.") {
				for _, found := range placeholderPattern.FindAllString(t.text, -1) {
					if !slices.Contains(templatePlaceholders, found) {
						add("%s (%s) uses unknown placeholder %s", path, t.lang, found)
					}
				}
			}
		}
	}
	for _, key := range slices.Sorted(mapKeys(c.InsightTexts)) {
		for _, t := range localizedTexts("insight_texts."+key, c.InsightTexts[key], 0, true) {
			lower := strings.ToLower(t.text)
			if strings.TrimSpace(t.text) == "" {
				add("insight_texts.%s is empty in %s", key, t.lang)
			}
			if (strings.HasPrefix(key, "insight.") || strings.HasPrefix(key, "monitor.") || strings.HasPrefix(key, "verdict.reason.")) &&
				slices.ContainsFunc(adviceWords, func(w string) bool { return strings.Contains(lower, w) }) {
				add("insight_texts.%s (%s) gives advice: %q", key, t.lang, t.text)
			}
			if !strings.HasPrefix(key, "insight.illness_like.") &&
				slices.ContainsFunc(doctorWords, func(w string) bool { return strings.Contains(lower, w) }) {
				add("insight_texts.%s (%s) mentions a doctor outside the illness card: %q", key, t.lang, t.text)
			}
			for _, alarm := range []string{"тревог", "риск", "alarm", "risk", "alarm", "rizik"} {
				if strings.Contains(lower, alarm) {
					add("insight_texts.%s (%s) uses an alarm word: %q", key, t.lang, t.text)
				}
			}
			if strings.HasPrefix(key, "verdict.reason.") && !slices.Contains([]string{"verdict.reason.signal"}, key) &&
				placeholderPattern.MatchString(t.text) {
				add("insight_texts.%s (%s) repeats a number or placeholder in the reason: %q", key, t.lang, t.text)
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func TestMetricPresentationCatalogIsCompleteAndClean(t *testing.T) {
	for _, problem := range lintPresentation(Presentation()) {
		t.Error(problem)
	}
}

func TestMetricPresentationCoversPlannedEntries(t *testing.T) {
	c := Presentation()
	if got, want := len(c.Entries), len(presentationMetrics)+len(presentationConcepts); got < want {
		t.Fatalf("catalog has %d entries, want at least %d", got, want)
	}
	for _, id := range presentationMetrics {
		if !healthKitReservedKeys[id] && id != "sleep_total" {
			// Metric ids must be real catalog metrics, not invented names.
			if _, ok := healthKit.observationKeys[id]; !ok {
				t.Errorf("metric %q is not a known observation key", id)
			}
		}
	}
	if name, ok := c.Name("sleep_unspecified", "ru"); !ok || name != "Сон без фазы" {
		t.Errorf("sleep_unspecified ru name = %q, %v", name, ok)
	}
	if name, _ := c.Name("sleep_unspecified", "sr"); name != "San bez faze" {
		t.Errorf("sleep_unspecified sr name = %q", name)
	}
	if name, _ := c.Name("heart_rate_variability", "xx"); name != "Heart-rate variability (HRV)" {
		t.Errorf("unknown language falls back to English, got %q", name)
	}
	if len(PresentationDigest()) != 64 {
		t.Errorf("digest = %q", PresentationDigest())
	}
}

// The lint must catch what it claims to catch. Each case edits a fresh copy.
func TestMetricPresentationLintCatchesViolations(t *testing.T) {
	fresh := func() *PresentationCatalog {
		c, err := parsePresentationCatalog(presentationCatalogYAML)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	mutate := func(id string, edit func(*PresentationEntry)) *PresentationCatalog {
		c := fresh()
		e := c.Entries[id]
		edit(&e)
		c.Entries[id] = e
		return c
	}
	cases := []struct {
		name string
		c    *PresentationCatalog
		want string
	}{
		{"banned word in EN", mutate("resting_heart_rate", func(e *PresentationEntry) { e.Plain.EN = "Compared with your baseline." }), "baseline"},
		{"catalog-only banned word", mutate("resting_heart_rate", func(e *PresentationEntry) { e.Plain.EN = "Above the threshold." }), "threshold"},
		{"Latin word in RU", mutate("resting_heart_rate", func(e *PresentationEntry) { e.Plain.RU = "Как часто бьётся heart в покое." }), "Latin word"},
		{"HRV in RU", mutate("heart_rate_variability", func(e *PresentationEntry) { e.Plain.RU = "Показатель HRV сегодня." }), "HRV"},
		{"formal address in RU", mutate("resting_heart_rate", func(e *PresentationEntry) { e.Plain.RU = "Как бьётся ваше сердце." }), "formal address"},
		{"formal imperative in RU", mutate("resting_heart_rate", func(e *PresentationEntry) { e.Plain.RU = "Проверьте пульс." }), "formal imperative"},
		{"formal address in SR", mutate("resting_heart_rate", func(e *PresentationEntry) { e.Plain.SR = "Vaše srce kuca." }), "formal address"},
		{"missing SR text", mutate("step_count", func(e *PresentationEntry) { e.Plain.SR = "" }), "empty in sr"},
		{"missing state word", mutate("sleep_total", func(e *PresentationEntry) { e.StateWords.Lower.RU = "" }), "empty in ru"},
		{"Cyrillic look-alike in SR", mutate("step_count", func(e *PresentationEntry) { e.Plain.SR = "Koliko korakа se nakupilo." }), "Cyrillic"},
		{"placeholder mismatch", mutate("energy", func(e *PresentationEntry) { e.Templates.Finding.SR = "{name}: {state}." }), "placeholders differ"},
		{"unknown placeholder", mutate("energy", func(e *PresentationEntry) {
			e.Templates.Finding.EN += " {score}"
			e.Templates.Finding.RU += " {score}"
			e.Templates.Finding.SR += " {score}"
		}), "unknown placeholder"},
		{"placeholder outside template", mutate("energy", func(e *PresentationEntry) {
			e.Plain.EN += " {name}"
			e.Plain.RU += " {name}"
			e.Plain.SR += " {name}"
		}), "not a template"},
		{"too long", mutate("energy", func(e *PresentationEntry) { e.SoWhat.Higher.EN = strings.Repeat("word ", 25) }), "words, limit"},
		{"unknown action", mutate("energy", func(e *PresentationEntry) { e.Actions = []string{"teleport"} }), "unknown action"},
		{"user entry without significance", mutate("step_count", func(e *PresentationEntry) { e.Significance = nil }), "significance"},
		{"bad color token", mutate("heart_rate", func(e *PresentationEntry) { e.ColorToken = "purple" }), "color_token"},
		{"duplicate name", mutate("heart_rate", func(e *PresentationEntry) { e.Name = Presentation().Entries["step_count"].Name }), "share the"},
	}
	for _, tc := range cases {
		problems := lintPresentation(tc.c)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
			t.Errorf("%s: no problem mentioning %q in %v", tc.name, tc.want, problems)
		}
	}
	// Serbian Latin and the RU allowlist must not trip the lint.
	clean := fresh()
	e := clean.Entries["resting_heart_rate"]
	e.Plain.SR = "Koliko brzo ti kuca srce kada si u miru, čuvaj šest sati."
	e.Plain.RU = "Сон и REM на Apple Watch, SpO₂ и VO₂ max."
	clean.Entries["resting_heart_rate"] = e
	if problems := lintPresentation(clean); len(problems) != 0 {
		t.Errorf("clean edit flagged: %v", problems)
	}
	if _, err := parsePresentationCatalog([]byte("version: 2\nmodels:\n  - name: semantic_metric_presentation_v1\n    config:\n      meta:\n        health_presentation:\n          surprise: 1\n")); err == nil {
		t.Error("an unknown field must fail to parse")
	}
}

// The insight_* dbt models read insight_policy at compile time and the tenant
// worker checks the monitor keys of every published insight_day result.
func TestInsightPolicyIsConsistent(t *testing.T) {
	policy := Presentation().InsightPolicy
	if policy == nil {
		t.Fatal("insight_policy missing")
	}
	var keys []string
	for _, tile := range policy.Monitor {
		keys = append(keys, tile.Key)
		if tile.Adverse != "above" && tile.Adverse != "below" {
			t.Errorf("%s: adverse %q", tile.Key, tile.Adverse)
		}
		if tile.Domain != "recovery" && tile.Domain != "sleep" {
			t.Errorf("%s: domain %q", tile.Key, tile.Domain)
		}
		if tile.MinDelta <= 0 || tile.Unit == "" {
			t.Errorf("%s: min_delta/unit missing", tile.Key)
		}
		if tile.Signal && tile.Category == "" {
			t.Errorf("%s: a signal tile needs an illness category", tile.Key)
		}
	}
	want := []string{"resting_hr", "hrv", "respiratory_rate", "wrist_temp", "spo2", "sleep_duration"}
	if !slices.Equal(keys, want) {
		t.Fatalf("monitor tiles %v, want %v", keys, want)
	}
	// good follows the catalog's good_direction of the tile's metric: the
	// opposite of adverse for lower/higher_better, none for a target band.
	entryOf := map[string]string{
		"resting_hr": "resting_heart_rate", "hrv": "heart_rate_variability", "respiratory_rate": "respiratory_rate",
		"wrist_temp": "wrist_temperature", "spo2": "blood_oxygen_saturation", "sleep_duration": "sleep_total",
	}
	var partial []string
	for _, tile := range policy.Monitor {
		wantGood := ""
		switch Presentation().Entries[entryOf[tile.Key]].GoodDirection {
		case "lower_better":
			wantGood = "below"
		case "higher_better":
			wantGood = "above"
		}
		if tile.Good != wantGood {
			t.Errorf("%s: good %q, want %q from good_direction", tile.Key, tile.Good, wantGood)
		}
		if tile.Good != "" && tile.Good == tile.Adverse {
			t.Errorf("%s: good and adverse are the same direction", tile.Key)
		}
		if tile.PartialToday {
			partial = append(partial, tile.Key)
		}
	}
	if !slices.Equal(partial, []string{"resting_hr", "hrv"}) {
		t.Errorf("partial_today tiles %v, want resting_hr and hrv", partial)
	}
	raw, err := os.ReadFile("scripts/tenant_aggregate_worker.py")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "array['resting_hr','hrv','respiratory_rate','wrist_temp','spo2','sleep_duration']") {
		t.Error("the worker's insight integrity check lists other monitor keys than insight_policy")
	}
	for _, m := range policy.Trend.Metrics {
		if !slices.Contains(keys, m.Key) || (m.Good != "above" && m.Good != "below") {
			t.Errorf("trend metric %+v", m)
		}
	}
	for _, key := range policy.RecoveryStrain.Keys {
		if !slices.Contains(keys, key) {
			t.Errorf("recovery_strain key %s is not a tile", key)
		}
	}
	for mode, action := range policy.ModeActions {
		if action == "" || mode == "" {
			t.Errorf("mode action %q -> %q", mode, action)
		}
	}
	// Every action the decision can emit (mode and finding actions) resolves to
	// a text in each language.
	emitted := map[string]bool{
		policy.Signal.Action: true, policy.IllnessLike.Action: true,
		policy.RecoveryStrain.Action: true, policy.SleepDebt.Action: true,
	}
	for _, action := range policy.ModeActions {
		emitted[action] = true
	}
	for action := range emitted {
		text, ok := Presentation().Actions[action]
		if !ok || text.EN == "" || text.RU == "" || text.SR == "" {
			t.Errorf("policy action %q has no complete EN/RU/SR text: %+v", action, text)
		}
	}
	if policy.Z != 1.5 || policy.WindowDays != 28 || policy.MinSamples != 14 || policy.SleepMinNights != 10 {
		t.Errorf("owner-approved thresholds changed: %+v", policy)
	}
}

// The verdict rules insight_day/3 publishes are complete and consistent with
// the texts and actions the presenter shows.
func TestInsightPresentationRulesAreConsistent(t *testing.T) {
	policy := Presentation().InsightPolicy
	rules := policy.Presentation
	if rules.DayParts.MorningUntilHour != 12 || rules.DayParts.DayUntilHour != 19 {
		t.Errorf("day parts %+v", rules.DayParts)
	}
	if !rules.StandIn.SameModeOnly || !rules.StandIn.DropOnReadinessMismatch || !slices.Equal(rules.StandIn.DropKinds, []string{"trend_positive"}) {
		t.Errorf("stand-in rules %+v", rules.StandIn)
	}
	for from, to := range rules.Preliminary.CapModes {
		if _, ok := policy.ModeActions[from]; !ok {
			t.Errorf("cap mode %s has no mode action", from)
		}
		if !slices.Contains(rules.Preliminary.Modes, to) {
			t.Errorf("cap %s -> %s lands on a mode the preliminary verdict does not speak for", from, to)
		}
	}
	for _, mode := range rules.Preliminary.Modes {
		if _, ok := policy.ModeActions[mode]; !ok {
			t.Errorf("preliminary mode %s has no mode action", mode)
		}
	}
	if rules.UpdateFallback == "" || len(rules.UpdateReasons) == 0 {
		t.Fatalf("update rules missing: %+v", rules)
	}
	for _, r := range append(slices.Clone(rules.UpdateReasons), InsightUpdateRule{Reason: rules.UpdateFallback, Test: "finding_appeared", Key: "x"}) {
		if r.Test != "finding_appeared" && r.Test != "fact_changed" || r.Key == "" {
			t.Errorf("update rule %+v", r)
		}
		if _, ok := Presentation().InsightText("verdict.update_reason."+r.Reason, "en"); !ok {
			t.Errorf("update reason %s has no text", r.Reason)
		}
	}
}

// Shared with insight_day_cases.POLICY_REV_VECTOR (Python): both languages must
// produce this digest for the same file, whatever else the file holds.
const policyRevVectorYAML = `models:
  - name: semantic_metric_presentation_v1
    config:
      meta:
        health_presentation:
          phrases: {a: "text <&> é"}
          insight_policy:
            version: 1
            z: 1.5
            ratio: 2.0
            enabled: true
            none: null
            name: "a<b&c"
            list: [{key: x, n: 3}, 0.6]
`

const policyRevVectorDigest = "3fe4ffafb6d315f30824088c6e7db16796e354314bc46c77cca51a82b577b516"

func TestInsightPolicyRevisionVector(t *testing.T) {
	got, err := insightPolicyRevision([]byte(policyRevVectorYAML))
	if err != nil || got != policyRevVectorDigest {
		t.Fatalf("revision = %s, %v; want %s", got, err, policyRevVectorDigest)
	}
	// Reader texts outside insight_policy do not change the revision; a
	// threshold does.
	text, _ := insightPolicyRevision([]byte(strings.Replace(policyRevVectorYAML, "text <&> é", "other text", 1)))
	if text != policyRevVectorDigest {
		t.Errorf("a text outside the policy changed the revision")
	}
	threshold, _ := insightPolicyRevision([]byte(strings.Replace(policyRevVectorYAML, "z: 1.5", "z: 1.6", 1)))
	if threshold == policyRevVectorDigest {
		t.Errorf("a changed threshold kept the revision")
	}
	if rev := InsightPolicyRevision(); len(rev) != 64 {
		t.Errorf("InsightPolicyRevision() = %q", rev)
	}
}

func TestMetricPresentationScreenTexts(t *testing.T) {
	c := Presentation()
	allowed := screenPlaceholders
	for screen, keys := range map[string][]string{"sleep": SleepScreenTextKeys, "energy": EnergyScreenTextKeys, "trends": TrendsScreenTextKeys, "section": SectionScreenTextKeys, "today": TodayScreenTextKeys, "metric": MetricScreenTextKeys} {
		t.Run(screen, func(t *testing.T) {
			entries := c.Screens[screen]
			for _, key := range keys {
				l, ok := entries[key]
				if !ok {
					t.Errorf("screens.%s.%s is missing", screen, key)
					continue
				}
				for lang, text := range map[string]string{"en": l.EN, "ru": l.RU, "sr": l.SR} {
					if strings.TrimSpace(text) == "" {
						t.Errorf("screens.%s.%s is empty in %s", screen, key, lang)
					}
					for _, found := range placeholderPattern.FindAllString(text, -1) {
						if !slices.Contains(allowed, found) {
							t.Errorf("screens.%s.%s (%s) uses unknown placeholder %s", screen, key, lang, found)
						}
					}
				}
				if placeholderSet(l.EN) != placeholderSet(l.RU) || placeholderSet(l.EN) != placeholderSet(l.SR) {
					t.Errorf("screens.%s.%s placeholders differ between languages", screen, key)
				}
			}
			for key := range entries {
				if !slices.Contains(keys, key) {
					t.Errorf("screens.%s.%s is not in the required keys", screen, key)
				}
			}
		})
	}
}

func TestMetricPresentationScreenTextFallback(t *testing.T) {
	c := &PresentationCatalog{Screens: map[string]map[string]Localized{
		"sleep": {"title": {EN: "Sleep"}},
	}}
	if got, ok := c.ScreenText("sleep", "title", "ru"); !ok || got != "Sleep" {
		t.Errorf("ScreenText fallback = %q, %v; want English", got, ok)
	}
	if _, ok := c.ScreenText("sleep", "nope", "en"); ok {
		t.Error("missing key reported as present")
	}
	if _, ok := c.ScreenText("nope", "title", "en"); ok {
		t.Error("missing screen reported as present")
	}
	if got, ok := Presentation().ScreenText("sleep", "title", "ru"); !ok || got != "Сон" {
		t.Errorf("catalog ru title = %q, %v", got, ok)
	}
}

func TestMetricPresentationCoversHealthKit(t *testing.T) {
	check := func(key string) {
		t.Helper()
		if _, ok := Presentation().Resolve(key); !ok {
			t.Errorf("missing explanation for %q", key)
		}
	}
	for _, q := range healthKit.Quantities {
		check(q.Key)
	}
	for _, c := range healthKit.Categories {
		if c.Mode == "skip" {
			continue
		}
		check(c.Key)
		if c.CycleStartKey != "" {
			check(c.CycleStartKey)
		}
	}
	for key := range healthKit.StateOfMind {
		check(key)
	}
}
