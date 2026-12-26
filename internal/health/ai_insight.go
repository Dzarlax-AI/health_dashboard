package health

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// AIInsightVersion is deliberately separate from the retired explanatory
// narrative contract. Old approved prose cannot be decoded as a second opinion.
const AIInsightVersion = "today-ai-insight-v1"
const AIInsightInputVersion = "today-ai-insight-input-v14"

const partialSleepCurrentDurationMeaning = "currently recorded sleep duration; completeness of the night and sleep quality are unconfirmed by available data"
const partialSleepCurrentDurationWindow = "current date, currently recorded duration; night completeness and quality unconfirmed"
const recordedSleepEpisodeMeaning = "duration of the current recorded sleep episode"
const recordedSleepEpisodeWindow = "current recorded episode"

func RecordedSleepDurationFact(locale string, hours float64) DailyInsightNarrativeFact {
	statement := localizedNarrativePartialSleepFact(locale, hours)
	values := narrativeDisplayValues(statement)
	return DailyInsightNarrativeFact{ID: "sleep_current_recorded_duration", Domain: "sleep", Meaning: partialSleepCurrentDurationMeaning, Window: partialSleepCurrentDurationWindow, Authority: "server_derived", Fresh: true, Statement: statement, DisplayValues: values, EvidenceIDs: []string{"sleep_current_recorded_duration"}}
}

// RecordedSleepEpisodeFact separates a complete captured episode from a partial
// capture. The observations support an analysis of that episode; canonical
// finality and any numerical quality score remain separate server decisions.
func RecordedSleepEpisodeFact(locale string, hours float64) DailyInsightNarrativeFact {
	fact := RecordedSleepDurationFact(locale, hours)
	fact.Meaning, fact.Window = recordedSleepEpisodeMeaning, recordedSleepEpisodeWindow
	switch normalizeDailyInsightLocale(locale) {
	case "ru":
		fact.Statement = "Сон за ночь: " + readableSleepDuration(hours, locale) + "."
	case "sr":
		fact.Statement = "San tokom noći: " + readableSleepDuration(hours, locale) + "."
	default:
		fact.Statement = "Last night's sleep: " + readableSleepDuration(hours, locale) + "."
	}
	fact.DisplayValues = narrativeDisplayValues(fact.Statement)
	return fact
}

// AIInsightReaderCopyValidationRevision keeps cached/evaluated AI output tied
// to the local reader-copy safety gate as that gate gains observed regressions.
const AIInsightReaderCopyValidationRevision = "today-ai-insight-reader-copy-v5.7"

type DailyInsightAIInsight struct {
	PartialEvidence   bool       `json:"partial_evidence,omitempty"`
	Stale             bool       `json:"stale,omitempty"`
	SourceDate        string     `json:"source_date,omitempty"`
	GeneratedAt       *time.Time `json:"generated_at,omitempty"`
	Text              string     `json:"text"`
	Stance            string     `json:"stance"`
	AlternativeAction string     `json:"alternative_action,omitempty"`
	FactIDs           []string   `json:"fact_ids"`
	EvidenceIDs       []string   `json:"evidence_ids"`
}

type AIInsightServerView struct {
	State       string `json:"state"`
	AnswerKind  string `json:"answer_kind"`
	GapReason   string `json:"gap_reason,omitempty"`
	Observation string `json:"observation"`
	Meaning     string `json:"meaning"`
	Action      string `json:"action,omitempty"`
	ActionMode  string `json:"action_mode,omitempty"`
}

type AIInsightSibling struct {
	Slot              string `json:"slot"`
	Text              string `json:"text,omitempty"`
	AlternativeAction string `json:"alternative_action,omitempty"`
	State             string `json:"state"`
}

type AIInsightDomainState struct {
	Domain     string `json:"domain"`
	DataState  string `json:"data_state"`
	Confidence string `json:"confidence,omitempty"`
}

// PreviousCard is editorial context. It cannot establish a clinical or numeric change.
type PreviousCard struct {
	Date      string   `json:"date"`
	Headline  string   `json:"headline,omitempty"`
	Mentioned []string `json:"mentioned,omitempty"`
	Updated   []string `json:"updated_evidence,omitempty"`
}

// AIInsightInput contains bounded, derived evidence and the server's view as
// a comparison point. It never contains raw samples or device provenance.
type InsightStory struct {
	Theme  string
	IDs    []string
	Basis  string
	Memory []string
}
type AIInsightInput struct {
	Story             *InsightStory               `json:"-"`
	PreviousCard      *PreviousCard               `json:"previous_card,omitempty"`
	PreviousHeadlines []string                    `json:"previous_headlines,omitempty"`
	RecentTopics      [][]string                  `json:"recent_topics,omitempty"`
	DayPart           string                      `json:"day_part,omitempty"`
	Date              string                      `json:"date"`
	Version           string                      `json:"version"`
	Locale            string                      `json:"locale"`
	Slot              string                      `json:"slot"`
	ServerInsight     AIInsightServerView         `json:"server_insight"`
	DailyGuidance     AIInsightServerView         `json:"daily_guidance"`
	Facts             []DailyInsightNarrativeFact `json:"facts"`
	DomainStates      []AIInsightDomainState      `json:"domain_states"`
	Siblings          []AIInsightSibling          `json:"siblings,omitempty"`
}

type AIInsightSection struct {
	PartialEvidence   bool     `json:"partial_evidence,omitempty"`
	Text              string   `json:"text"`
	FactIDs           []string `json:"fact_ids"`
	Stance            string   `json:"stance"`
	AlternativeAction string   `json:"alternative_action"`
}

type AIInsightSlotResponse struct {
	Version string            `json:"version"`
	Locale  string            `json:"locale"`
	Slot    string            `json:"slot"`
	Insight *AIInsightSection `json:"insight"`
	// Values are the ready values a note was given beside those of its facts, such
	// as earlier nights or workouts. The server writes them, never a model.
	Values []string `json:"values,omitempty"`
	// ReaderGender is the gender the text was written for, also set by the server.
	ReaderGender string `json:"reader_gender,omitempty"`
}

// AIInsightValidationError exposes a stable, content-free reason for offline
// evaluation. Err remains internal and must not be copied to public telemetry.
type AIInsightValidationError struct {
	Code string
	Err  error
}

func (e *AIInsightValidationError) Error() string { return e.Err.Error() }
func (e *AIInsightValidationError) Unwrap() error { return e.Err }

func aiInsightValidationError(code, format string, args ...any) error {
	return &AIInsightValidationError{Code: code, Err: fmt.Errorf(format, args...)}
}

// EveningActivityFact uses the same date-aligned, source-deduplicated
// intraday total as the briefing. A missing sum is not a sedentary day.
func EveningActivityFact(b *BriefingResponse, locale string) *DailyInsightNarrativeFact {
	if b == nil || b.Date == "" || b.RawMetrics == nil || b.RawMetrics.LastDate != b.Date {
		return nil
	}
	steps := math.Round(b.RawMetrics.StepsToday)
	if !(steps > 0) || math.IsInf(steps, 0) {
		return nil
	}
	n := fmt.Sprintf("%.0f", steps)
	statement := "Steps recorded today so far: " + n + "."
	switch normalizeDailyInsightLocale(locale) {
	case "ru":
		statement = "За сегодня записано шагов: " + n + "."
	case "sr":
		statement = "Danas zabeleženi koraci do sada: " + n + "."
	}
	return &DailyInsightNarrativeFact{ID: "today_steps", Domain: "activity", Fresh: true, Authority: "server_derived", Window: "today so far", Meaning: "recorded steps only; coverage may be incomplete", Statement: statement, DisplayValues: []string{n}, EvidenceIDs: []string{"today_steps"}}
}

func (input AIInsightInput) HasEveningActivity() bool {
	if input.DayPart != "evening" || input.Slot != DailyInsightNarrativeOverallSlot {
		return false
	}
	for _, f := range input.Facts {
		if f.Fresh && (f.ID == "today_steps" || f.ID == "energy_authoritative_state" || f.ID == "recent_workout") {
			return true
		}
	}
	return false
}

// BuildAIInsightInput returns no packet when there is no fresh, derived fact
// for this screen. A missing AI opinion must never hide its server counterpart.
func BuildAIInsightInput(snapshot *DailyInsightSnapshot, locale, slot string, siblings []AIInsightSibling) (AIInsightInput, bool) {
	locale = normalizeDailyInsightLocale(locale)
	if snapshot == nil || !isDailyInsightNarrativeSlot(slot) {
		return AIInsightInput{}, false
	}
	context := BuildInsightFactContext(snapshot)
	sleepUnconfirmed := insightSleepUnconfirmed(snapshot)
	input := AIInsightInput{Date: snapshot.Date, Version: AIInsightInputVersion, Locale: locale, Slot: slot, Facts: []DailyInsightNarrativeFact{}, DailyGuidance: structuralInsightServerView(snapshot.Primary)}
	var server DailyInsight
	if slot == DailyInsightNarrativeOverallSlot {
		server = snapshot.Primary
		input.DayPart = snapshot.DayPart
		if f := snapshot.EveningActivity; input.DayPart == "evening" && f != nil && f.Fresh {
			input.Facts = append(input.Facts, *f)
		}
		input.Facts = append(input.Facts, aiInsightUsableFacts(snapshot)...)
		if len(input.Facts) > 0 {
			energyNarrativeFreshFact := false
			readinessFresh := false
			for _, fact := range input.Facts {
				if fact.ID == "readiness_current" {
					readinessFresh = true
				}
				if fact.ID == "energy_authoritative_state" {
					energyNarrativeFreshFact = true
				}
			}
			for _, f := range snapshot.PersonalFacts {
				if f.ID == "today_rest" && sleepUnconfirmed {
					continue
				}
				if f.Fresh && (f.ID != "morning_comparison" || readinessFresh) && (f.Domain != "energy" || energyNarrativeFreshFact) {
					input.Facts = append(input.Facts, f)
				}
			}
		}
		if f := snapshot.RecentWorkout; f != nil && f.Fresh {
			input.Facts = append(input.Facts, *f)
			// A workout story uses direct observations. Late domain prose must
			// neither hold up nor invalidate this independent explanation.
			siblings = nil
		}
		for _, domain := range snapshot.Domains {
			input.DomainStates = append(input.DomainStates, AIInsightDomainState{Domain: domain.Key, DataState: domain.DataState, Confidence: domain.Confidence})
		}
		input.Siblings = append([]AIInsightSibling(nil), siblings...)
		if sleepUnconfirmed {
			for i := range input.Siblings {
				input.Siblings[i].Text, input.Siblings[i].AlternativeAction = "", ""
			}
		}
	} else {
		found := false
		partialSleepDataGuidance := false
		for _, domain := range snapshot.Domains {
			if domain.Key != slot {
				continue
			}
			found = true
			partialSleepDataGuidance = slot == "sleep" && ((domain.DataState == "partial" && domain.Insight.State == "insufficient_data" && domain.Insight.GapReason == "sleep_partial") || (domain.DataState == "fresh" && domain.Confidence == "provisional" && domain.Insight.State == "insight" && domain.Insight.GapReason == "sleep_recorded_episode"))
			if (domain.DataState != "fresh" || domain.Insight.State != "insight") && !partialSleepDataGuidance {
				return AIInsightInput{}, false
			}
			server = domain.Insight
			input.DomainStates = append(input.DomainStates, AIInsightDomainState{Domain: domain.Key, DataState: domain.DataState, Confidence: domain.Confidence})
			break
		}
		if !found {
			return AIInsightInput{}, false
		}
		for _, state := range context.DomainStates {
			if state.Domain != slot && state.Domain != "sleep" {
				input.DomainStates = append(input.DomainStates, state)
			}
		}
		facts := aiInsightUsableFacts(snapshot)
		if partialSleepDataGuidance {
			facts = aiInsightPartialSleepSafeFacts(snapshot)
		}
		hasFocusFact := false
		for _, fact := range facts {
			if fact.Domain == slot {
				hasFocusFact = true
			}
			if insightContextFactForSlot(fact, slot) && (fact.Domain == slot || insightContextCrossFactEligible(context, fact)) {
				input.Facts = append(input.Facts, fact)
			}
		}
		// Use the same derived comparison as Today without exposing the
		// entire weekly diary or treating a missing score as current.
		if slot == "recovery" && locale == "ru" && slices.ContainsFunc(input.Facts, func(f DailyInsightNarrativeFact) bool { return f.ID == "readiness_current" && f.Fresh }) {
			for _, f := range snapshot.PersonalFacts {
				if f.ID == "morning_comparison" && f.Domain == "recovery" && f.Fresh && f.Statement != "" {
					input.Facts = append(input.Facts, f)
					break
				}
			}
		}
		// Keep the same dbt comparisons for the energy card and the day story.
		if slot == "energy" && locale == "ru" && insightContextDomainFinal(context, slot) && slices.ContainsFunc(input.Facts, func(f DailyInsightNarrativeFact) bool { return f.ID == "energy_authoritative_state" && f.Fresh }) {
			for _, f := range snapshot.PersonalFacts {
				if !f.Fresh || f.Domain != "energy" || f.Statement == "" {
					continue
				}
				switch f.ID {
				case "energy_same_hour", "today_energy_change", "today_energy_path":
					input.Facts = append(input.Facts, f)
				}
			}
		}
		if !hasFocusFact {
			return AIInsightInput{}, false
		}
	}
	for _, f := range snapshot.ExplanationFacts {
		if !f.Fresh || f.Window != input.Date || f.Statement == "" || (slot != "overall" && slot != f.Domain) || !insightContextDomainFinal(context, f.Domain) {
			continue
		}
		anchor := ""
		switch f.ID {
		case "sleep_score_factors":
			anchor = "sleep_quality"
		case "sleep_phase_reference":
			anchor = "sleep_recorded_architecture"
		case "recovery_score_factors":
			anchor = "readiness_current"
		case "energy_score_factors":
			anchor = "energy_authoritative_state"
		default:
			continue
		}
		if slices.ContainsFunc(input.Facts, func(a DailyInsightNarrativeFact) bool { return a.Fresh && a.ID == anchor && a.Domain == f.Domain }) {
			input.Facts = append(input.Facts, f)
		}
	}
	partialSleepDataGuidance := slot == "sleep" && ((server.State == "insufficient_data" && server.GapReason == "sleep_partial") || (server.State == "insight" && server.GapReason == "sleep_recorded_episode"))
	if len(input.Facts) == 0 || server.State == "" ||
		(slot != DailyInsightNarrativeOverallSlot && (server.State != "insight" || server.Remediation != "") && !partialSleepDataGuidance) {
		return AIInsightInput{}, false
	}
	input.ServerInsight = structuralInsightServerView(server)
	return input, true
}

// A date-aligned partial sleep record does not establish that the night was
// complete or that quality is known. Keep partial Sleep out of Overall, and
// expose it to the Sleep slot only through its explicit safe fact.
func aiInsightUsableFacts(snapshot *DailyInsightSnapshot) []DailyInsightNarrativeFact {
	sleepUnconfirmed := insightSleepUnconfirmed(snapshot)
	fresh := dailyInsightFreshNarrativeFacts(snapshot)
	facts := make([]DailyInsightNarrativeFact, 0, len(fresh))
	for _, original := range fresh {
		if sleepUnconfirmed && (original.Domain == "sleep" || factMentionsSleep(original)) {
			if !hasRecordedSleepEpisode(snapshot) || original.Domain != "sleep" || !aiInsightPartialSleepFactIsSafe(original) {
				continue
			}
		}
		if aiInsightHeadlineDuplicatesComponent(original, fresh) {
			continue
		}
		fact := original
		switch fact.ID {
		case "sleep_canonical_comparison":
			fact.Meaning = "latest recorded sleep duration versus the mean of up to seven most recent recorded nights, including latest; not the older personal baseline"
			fact.Window = "latest night and up to seven recent recorded nights including latest"
		case "headline_sleep_total":
			fact.Meaning = "latest sleep duration versus an older personal baseline from day eight onward; not the recent seven-night mean"
			fact.Window = "latest night versus recorded days eight and older"
		case "sleep_recent_four_day_pattern":
			fact.Meaning = "the newest two days versus the preceding two within a four-day window; distinct from the seven-night mean and older baseline"
		}
		facts = append(facts, fact)
	}
	return facts
}

func aiInsightPartialSleepSafeFacts(snapshot *DailyInsightSnapshot) []DailyInsightNarrativeFact {
	facts := make([]DailyInsightNarrativeFact, 0, 1)
	for _, fact := range dailyInsightFreshNarrativeFacts(snapshot) {
		if fact.Domain == "sleep" && aiInsightPartialSleepFactIsSafe(fact) {
			if fact.ID != "sleep_current_recorded_duration" && !hasRecordedSleepEpisode(snapshot) && !(fact.ID == "sleep_recorded_architecture" && hasPartialSleepDomain(snapshot)) {
				continue
			}
			facts = append(facts, fact)
		}
	}
	return facts
}

// hasPartialSleepDomain reports the public partial Sleep domain. A recorded
// stage fact may reach the Sleep slot only in that state; it is never part of
// Overall or cross-domain context.
func hasPartialSleepDomain(snapshot *DailyInsightSnapshot) bool {
	for _, d := range snapshot.Domains {
		if d.Key == "sleep" && d.DataState == "partial" && d.Insight.State == "insufficient_data" && d.Insight.GapReason == "sleep_partial" {
			return true
		}
	}
	return false
}

func hasRecordedSleepEpisode(snapshot *DailyInsightSnapshot) bool {
	for _, d := range snapshot.Domains {
		if d.Key == "sleep" && d.DataState == "fresh" && d.Insight.GapReason == "sleep_recorded_episode" {
			return true
		}
	}
	return false
}

// aiInsightPartialSleepFactIsSafe keeps the exception deliberately narrow:
// the provider may only see a fact whose own fields limit it to the currently
// recorded duration, distinguishing partial capture from a complete episode
// awaiting calendar finalization. It admits observations, not a quality score.
// It does not admit trends or comparisons that could include it.
// Domain state is a guard, not a substitute for each fact's own semantics.
func aiInsightPartialSleepFactIsSafe(fact DailyInsightNarrativeFact) bool {
	meaning, window := strings.ToLower(fact.Meaning), strings.ToLower(fact.Window)
	switch fact.ID {
	case "sleep_current_recorded_duration":
		return (meaning == partialSleepCurrentDurationMeaning && window == partialSleepCurrentDurationWindow) ||
			(meaning == recordedSleepEpisodeMeaning && window == recordedSleepEpisodeWindow)
	case "sleep_recorded_architecture":
		return meaning == recordedSleepArchitectureMeaning && window == "current recorded episode"
	case "sleep_recorded_comparison":
		return meaning == recordedSleepComparisonMeaning && window == "current recorded episode"
	default:
		return false
	}
}

// A confirmed component already carries the same current value and, when
// available, personal baseline. Keep a headline only if it adds a comparison
// that the component does not contain.
func aiInsightHeadlineDuplicatesComponent(headline DailyInsightNarrativeFact, facts []DailyInsightNarrativeFact) bool {
	componentID := ""
	switch headline.ID {
	case "headline_heart_rate_variability":
		componentID = "readiness_hrv_current"
	case "headline_resting_heart_rate":
		componentID = "readiness_rhr_current"
	default:
		return false
	}
	for _, component := range facts {
		if component.ID != componentID || component.Domain != headline.Domain || len(headline.DisplayValues) == 0 {
			continue
		}
		if !containsDailyInsightID(component.DisplayValues, headline.DisplayValues[0]) {
			continue
		}
		if len(headline.DisplayValues) == 1 || (len(headline.DisplayValues) > 1 && containsDailyInsightID(component.DisplayValues, headline.DisplayValues[1])) {
			return true
		}
	}
	return false
}

// AIInsightInputHash binds cache rows to exact evidence, server view, accepted
// sibling opinions, and version. A late sibling invalidates only overall.
func AIInsightInputHash(input AIInsightInput) string {
	// The same readings may arrive in a different order after another sync.
	// Keep every value and date, including corrections to earlier days.
	if input.Slot == DailyInsightNarrativeOverallSlot {
		input.Facts = slices.Clone(input.Facts)
		slices.SortStableFunc(input.Facts, func(a, b DailyInsightNarrativeFact) int { return strings.Compare(a.ID, b.ID) })
	}
	// Editorial hints must not invalidate a card on its own publication.
	input.RecentTopics = nil
	input.PreviousHeadlines = nil
	input.PreviousCard = nil
	encoded, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// Dates and reference windows may appear as labels. Never add their
// digits to the display catalog as if they were measurements.
var historyDateRU = regexp.MustCompile(`(?i)\b[0-9]{1,2} +(января|февраля|марта|апреля|мая|июня|июля|августа|сентября|октября|ноября|декабря)([^\pL\d]|$)`)
var historyWindowRU = regexp.MustCompile(`(?i)\b28 +дней([^\pL\d]|$)`)

// Check explicit date/value pairs even if both dates were cited. Broader
// prose and comparisons still require independent semantic review.
var datedValueRU = regexp.MustCompile(`(?i)([0-9]{1,2} +[а-яё]+|позавчера|вчера) *(?:оценка|восстановление|балл)? *(?:был[ао]?|—|:|–|-) *([0-9]+(?:[.,][0-9]+)?)`)

// A three-day streak requires a starting observation plus three transitions.
// Check date coverage locally and leave the direction to semantic review.
var recoveryStreakRU = regexp.MustCompile(`(?i)восстановление\s+(?:[^.!?\n]{0,65}(?:выше|ниже) вчерашнего\s*[—–-]\s*оно (?:росло|снижалось) и два предыдущих дня|(?:раст[её]т|росло|снижается|снижалось|падает|падало)\s+(?:уже\s+)?(?:третий день|три дня|3 дня)\s+подряд)`)

func validateInsightNumbers(field string, facts []DailyInsightNarrativeFact, today string) error {
	months := [...]string{"", "января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	dates := map[string][]string{}
	now, _ := time.Parse("2006-01-02", today)
	if recoveryStreakRU.MatchString(field) {
		required := map[string]bool{"readiness_current": true}
		for ago := 1; ago <= 3; ago++ {
			required["history_morning_recovery_"+now.AddDate(0, 0, -ago).Format("2006-01-02")] = true
		}
		for _, f := range facts {
			if f.Fresh {
				delete(required, f.ID)
			}
		}
		if len(required) > 0 {
			return fmt.Errorf("insufficient consecutive recovery citations")
		}
	}
	median := false
	for _, f := range facts {
		if !f.Fresh {
			continue
		}
		day := f.Window
		switch {
		case strings.HasPrefix(f.ID, "prior_workout_"):
			// Only the canonical server-generated date, never prose or ID digits.
			var ok bool
			day, ok = strings.CutPrefix(f.Meaning, "completed session on ")
			if !ok {
				continue
			}
		case !strings.HasPrefix(f.ID, "history_"):
			continue
		case strings.HasSuffix(f.ID, "_median"):
			median = true
			continue
		}
		if d, err := time.Parse("2006-01-02", day); err == nil && d.Before(now) {
			label := fmt.Sprintf("%d %s", d.Day(), months[d.Month()])
			dates[label] = append(dates[label], f.DisplayValues...)
			for offset, relative := range []string{"вчера", "позавчера"} {
				if d.Equal(now.AddDate(0, 0, -offset-1)) {
					dates[relative] = append(dates[relative], f.DisplayValues...)
				}
			}
		}
	}
	key := func(label string) string {
		parts := strings.Fields(strings.ToLower(label))
		if len(parts) == 2 {
			parts[0] = strings.TrimLeft(parts[0], "0")
		}
		return strings.Join(parts, " ")
	}
	for _, pair := range datedValueRU.FindAllStringSubmatch(field, -1) {
		label := key(pair[1])
		if len(dates[label]) == 0 && (label == "вчера" || label == "позавчера") {
			return fmt.Errorf("relative date has no cited measurement")
		}
		if values := dates[label]; len(values) > 0 && !narrativeNumberIsAllowed(pair[2], values) {
			return fmt.Errorf("measurement does not match cited day")
		}
	}
	if median {
		field = historyWindowRU.ReplaceAllString(field, " $1")
	}
	invalid := false
	field = historyDateRU.ReplaceAllStringFunc(field, func(label string) string {
		parts := historyDateRU.FindStringSubmatch(label)
		if len(dates[key(strings.TrimSuffix(label, parts[2]))]) == 0 {
			invalid = true
		}
		return " " + parts[2]
	})
	if invalid {
		return fmt.Errorf("date has no cited historical measurement")
	}
	return validateNarrativeNumbers(field, facts)
}

// PartialEvidenceFor limits the notice to domains actually cited by this text.
func PartialEvidenceFor(input AIInsightInput, ids []string) bool {
	for _, d := range input.DomainStates {
		if d.Domain == "" || d.DataState != "partial" {
			continue
		}
		for _, f := range input.Facts {
			if f.Domain == d.Domain && slices.Contains(ids, f.ID) {
				return true
			}
		}
	}
	return false
}

func ValidateAIInsightSlot(input AIInsightInput, candidate AIInsightSlotResponse) (*DailyInsightAIInsight, error) {
	if candidate.Version != AIInsightVersion || candidate.Locale != input.Locale || candidate.Slot != input.Slot {
		return nil, aiInsightValidationError("identity_mismatch", "AI insight response identity does not match input")
	}
	if candidate.Insight == nil {
		return nil, nil
	}
	section := candidate.Insight
	text := strings.TrimSpace(section.Text)
	action := strings.TrimSpace(section.AlternativeAction)
	if text == "" || utf8.RuneCountInString(text) > 4000 || utf8.RuneCountInString(action) > 300 {
		return nil, aiInsightValidationError("text_bounds", "AI insight text exceeds technical bounds or is empty")
	}
	// Stance is no longer requested; an empty value is the normal case and the
	// legacy values stay accepted for cached responses.
	switch section.Stance {
	case "", "agree", "qualify", "disagree":
	default:
		return nil, aiInsightValidationError("invalid_stance", "unsupported AI insight stance %q", section.Stance)
	}
	// Each visible field is a separate utterance. Never infer grammar from a
	// synthetic sentence spanning the text/action boundary.
	for _, field := range []string{text, action} {
		if field != "" {
			if err := validateAIInsightLocale(field, input.Locale, candidate.ReaderGender); err != nil {
				return nil, err
			}
			if aiInsightPartialSleepClaimsCompletion(input, field) {
				return nil, aiInsightValidationError("partial_sleep_completion", "AI insight presents partial sleep as a completed night")
			}
		}
	}
	if len(section.FactIDs) == 0 {
		return nil, aiInsightValidationError("missing_fact_ids", "AI insight must cite at least one supplied fact")
	}
	facts := make(map[string]DailyInsightNarrativeFact, len(input.Facts))
	for _, fact := range input.Facts {
		facts[fact.ID] = fact
	}
	cited := make([]DailyInsightNarrativeFact, 0, len(section.FactIDs))
	seen := map[string]bool{}
	evidence := []string{}
	hasOwnDomainFact := false
	for _, id := range section.FactIDs {
		fact, ok := facts[id]
		if !ok || seen[id] {
			return nil, aiInsightValidationError("invalid_fact_id", "unknown or duplicate AI insight fact ID %q", id)
		}
		seen[id] = true
		if len(candidate.Values) > 0 {
			fact.DisplayValues = append(slices.Clone(fact.DisplayValues), candidate.Values...)
		}
		cited = append(cited, fact)
		if fact.Domain == input.Slot {
			hasOwnDomainFact = true
		}
		for _, evidenceID := range fact.EvidenceIDs {
			if !containsDailyInsightID(evidence, evidenceID) {
				evidence = append(evidence, evidenceID)
			}
		}
	}
	if _, ok := facts["recent_workout"]; ok && input.Slot == DailyInsightNarrativeOverallSlot && (input.Locale != "ru" || facts["recent_workout"].Meaning == "completed_session_only") && !seen["recent_workout"] {
		return nil, aiInsightValidationError("missing_workout", "workout story must cite the recorded session")
	}
	if input.Slot == DailyInsightNarrativeOverallSlot {
		current := false
		for id := range seen {
			if !strings.HasPrefix(id, "history_") && !strings.HasPrefix(id, "prior_workout_") && id != "weekly_history" && id != "personal_reference" && id != "readiness_history" && id != "energy_same_hour" {
				current = true
			}
		}
		if !current {
			return nil, aiInsightValidationError("missing_day_fact", "include a current fact alongside historical context")
		}
	}
	if input.Slot != DailyInsightNarrativeOverallSlot && !hasOwnDomainFact {
		return nil, aiInsightValidationError("missing_domain_fact", "domain AI insight must cite its own domain")
	}
	// A value from an unrelated card cannot substantiate a cited fact.
	// Keep scale context and numeric grouping within the same visible field.
	for _, field := range []string{text, action} {
		if err := validateInsightNumbers(field, cited, input.Date); err != nil {
			code := "unsupported_number"
			if validateInsightNumbers(field, input.Facts, input.Date) == nil {
				code = "uncited_number"
			}
			return nil, &AIInsightValidationError{Code: code, Err: err}
		}
	}
	return &DailyInsightAIInsight{PartialEvidence: PartialEvidenceFor(input, section.FactIDs), Text: text, Stance: section.Stance, AlternativeAction: action,
		FactIDs: append([]string(nil), section.FactIDs...), EvidenceIDs: evidence}, nil
}

func aiInsightPartialSleepClaimsCompletion(input AIInsightInput, field string) bool {
	partialSleep := false
	for _, domain := range input.DomainStates {
		if domain.Domain == "sleep" && (domain.DataState == "partial" || (domain.Confidence != "" && domain.Confidence != "final")) {
			partialSleep = true
			break
		}
	}
	if !partialSleep {
		return false
	}
	for _, fact := range input.Facts {
		if fact.ID == "sleep_current_recorded_duration" && aiInsightPartialSleepFactIsSafe(fact) {
			return partialSleepAffirmativeCompletionPattern.MatchString(field)
		}
	}
	return false
}

// This is a narrow regression guard for direct, affirmative sentence claims.
// It deliberately does not classify clauses, quotations, or implications:
// the reviewer remains responsible for broader wording and implication checks.
var partialSleepAffirmativeCompletionPattern = regexp.MustCompile(`(?i)(?:^|[.!?]\s+)(?:` +
	`(?:(?:this|it|the record|the data|data|record)\s+)?(?:is|was|shows|means|confirms|proves|indicates|counts as|represents)\s+(?:a\s+)?(?:full|completed)\s+night\b` +
	`|(?:last|this|the)\s+night\s+(?:is|was)\s+(?:a\s+)?(?:full|completed)\s+night\b` +
	`|это\s+(?:полная|завершенная|завершённая)\s+ночь` +
	`|(?:прошлая|эта|сегодняшняя)\s+ночь\s+(?:была|есть)\s+(?:полной|завершенной|завершённой)(?:\s+ночью)?` +
	`|(?:ovo je|noć je)\s+(?:cela|završena)\s+noć` +
	`|(?:prošla|ova|ta)\s+noć\s+je\s+(?:bila\s+)?(?:cela|završena)(?:\s+noć)?` +
	`)`)

func validateAIInsightLocale(text, locale, gender string) error {
	if err := validateDailyInsightNarrativeLocale(text, locale); err != nil {
		return &AIInsightValidationError{Code: "wrong_script", Err: err}
	}
	for _, r := range text {
		if unicode.Is(unicode.Cf, r) {
			return aiInsightValidationError("invisible_format", "AI insight contains an invisible formatting character")
		}
		if !unicode.IsLetter(r) {
			continue
		}
		if unicode.In(r, unicode.Latin) {
			continue
		}
		if normalizeDailyInsightLocale(locale) == "ru" && unicode.In(r, unicode.Cyrillic) {
			continue
		}
		return aiInsightValidationError("wrong_script", "AI insight contains a letter outside the requested writing system")
	}
	if err := validateAIInsightReaderCopy(text, normalizeDailyInsightLocale(locale), gender); err != nil {
		return err
	}
	return nil
}

var (
	aiInsightParentheticalEnding = regexp.MustCompile(`\p{L}+\(\p{L}{1,4}\)`)
	aiInsightSlashedWords        = regexp.MustCompile(`\p{L}+/\p{L}+`)
	// Past tense itself is gender-marked, but a suffix-only rule mistakes
	// neutral nouns such as "сигнал" for a past-tense verb. Keep this to the
	// observed reader-address forms until more corpus evidence warrants a form.
	aiInsightRussianPastAddress = regexp.MustCompile(`(?i)(?:^|[^\p{L}])ты(?:\s+\p{L}+){0,3}\s+(?:спал|спала|восстановился|восстановилась)(?:$|[^\p{L}])`)
	// Keep this to direct, observed reader-state forms. It does not reject
	// ordinary informal Russian or every use of "ты".
	aiInsightRussianSecondPersonGenderedState         = regexp.MustCompile(`(?i)(?:^|[^\p{L}])ты(?:\s+\p{L}+){0,3}\s+(?:готов|готова|уверен|уверена|устал|устала|отдохнувший|отдохнувшая)(?:$|[^\p{L}])`)
	aiInsightRussianInvertedSecondPersonGenderedState = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:готов|готова|уверен|уверена|устал|устала|отдохнувший|отдохнувшая)\s+ли\s+ты(?:$|[^\p{L}])`)
	aiInsightRussianReadyGenderAlternative            = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:готов|готова|готовым|готовой)\s+или\s+(?:готов|готова|готовым|готовой)(?:$|[^\p{L}])`)
	aiInsightSerbianPastAddress                       = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:si(?:\s+\p{L}+){0,2}\s+\p{L}+(?:ao|ala|eo|ela|io|ila)|\p{L}+(?:ao|ala|eo|ela|io|ila)\s+si)(?:$|[^\p{L}])`)
	// These are observed model voice forms: the model speaks about itself in a
	// gender-marked past tense. Keep the guard narrow so ordinary Serbian prose
	// and gender-neutral first-person wording remain available.
	aiInsightSerbianFirstPersonPast = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:(?:ja\s+)?sam\s+(?:primetio|primetila|zaključio|zaključila|procenio|procenila|mislio|mislila|video|videla)|(?:primetio|primetila|zaključio|zaključila|procenio|procenila|mislio|mislila|video|videla)\s+sam)(?:$|[^\p{L}])`)
	// Likewise, "bih" marks the AI's conditional first person. Accept a
	// bounded clause only when it contains a gender-marked participle, rather
	// than banning first person or ordinary conditional/impersonal Serbian.
	aiInsightSerbianFirstPersonConditional = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:bih(?:[^\p{L}.!?]+\p{L}+){0,12}[^\p{L}.!?]+(?:izbegao|izbegla|držao|držala|menjao|menjala|shvatio|shvatila|ublažio|ublažila|zadržao|zadržala|uzeo|uzela|preporučio|preporučila)|(?:izbegao|izbegla|držao|držala|menjao|menjala|shvatio|shvatila|ublažio|ublažila|zadržao|zadržala|uzeo|uzela|preporučio|preporučila)\s+bih)(?:$|[^\p{L}])`)
	// These are direct reader states, distinct from the existing second-person
	// past-tense guard. The closed observed forms prevent an AI from assigning
	// the reader a grammatical gender without treating every "si" clause as an
	// error.
	aiInsightSerbianSecondPersonGenderedState = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:si(?:\s+\p{L}+){0,3}\s+(?:spreman|spremna|umoran|umorna|oporavljen|oporavljena|siguran|sigurna|aktivan|aktivna|odmoran|odmorna)|(?:spreman|spremna|umoran|umorna|oporavljen|oporavljena|siguran|sigurna|aktivan|aktivna|odmoran|odmorna)\s+si)(?:$|[^\p{L}])`)
)

// Reject obvious draft artifacts and gendered second-person shorthand, not
// opinion length or substance. These existing patterns are an early backstop,
// not a grammar classifier: the mandatory field language review in internal/ai
// handles implicit subjects and novel forms. Do not grow these word lists.
var editorialCitation = regexp.MustCompile(`\(\s*[A-Z]{1,2}(?:\s*[,;]\s*[A-Z]{1,2})*\s*\)`)

func validateAIInsightReaderCopy(text, locale, gender string) error {
	shows := func(patterns ...*regexp.Regexp) bool {
		return slices.ContainsFunc(patterns, func(re *regexp.Regexp) bool {
			return slices.ContainsFunc(re.FindAllString(text, -1), func(found string) bool { return !ReaderGenderAgrees(found, gender) })
		})
	}
	if locale == "ru" && editorialCitation.MatchString(text) {
		return aiInsightValidationError("editorial_citation", "source letters belong only in fact_ids")
	}
	if strings.ContainsAny(text, "[]") || strings.Contains(text, "```") {
		return aiInsightValidationError("draft_markup", "AI insight contains a drafting or markup artifact")
	}
	if locale != "ru" && locale != "sr" {
		return nil
	}
	// The localized units of pulse, pace and speed are also slash-separated words.
	// Exempt only the exact units, leaving every other match subject to review.
	for _, pair := range aiInsightSlashedWords.FindAllString(text, -1) {
		if pair != localizedNarrativeUnit(locale, "bpm") && pair != "мин/км" && pair != "км/ч" {
			return aiInsightValidationError("gender_shorthand", "AI insight contains a gender-alternative shorthand")
		}
	}
	if aiInsightParentheticalEnding.MatchString(text) {
		return aiInsightValidationError("gender_shorthand", "AI insight contains a gender-alternative shorthand")
	}
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		word = strings.ToLower(word)
		if locale == "ru" && (word == "вы" || word == "вам" || word == "вас" || word == "вами" || strings.HasPrefix(word, "ваш")) {
			return aiInsightValidationError("formal_address", "AI insight uses formal address instead of informal singular")
		}
		if locale == "sr" && (word == "vi" || word == "vas" || word == "vama" || strings.HasPrefix(word, "vaš")) {
			return aiInsightValidationError("formal_address", "AI insight uses formal address instead of informal singular")
		}
	}
	if (locale == "ru" && (shows(aiInsightRussianPastAddress, aiInsightRussianSecondPersonGenderedState, aiInsightRussianInvertedSecondPersonGenderedState) || aiInsightRussianReadyGenderAlternative.MatchString(text))) || (locale == "sr" && shows(aiInsightSerbianPastAddress)) {
		return aiInsightValidationError("gender_assumption", "AI insight assumes the reader's grammatical gender")
	}
	if locale == "sr" && (aiInsightSerbianFirstPersonPast.MatchString(text) || aiInsightSerbianFirstPersonConditional.MatchString(text) || shows(aiInsightSerbianSecondPersonGenderedState)) {
		return aiInsightValidationError("gender_assumption", "AI insight assumes Serbian grammatical gender")
	}
	return nil
}

func ApplyAIInsightSlot(snapshot *DailyInsightSnapshot, slot string, insight *DailyInsightAIInsight) (*DailyInsightSnapshot, error) {
	if snapshot == nil {
		return nil, fmt.Errorf("AI insight snapshot is nil")
	}
	out := cloneDailyInsightSnapshot(snapshot)
	if insight == nil {
		return out, nil
	}
	copyInsight := *insight
	copyInsight.FactIDs = append([]string(nil), insight.FactIDs...)
	copyInsight.EvidenceIDs = append([]string(nil), insight.EvidenceIDs...)
	if slot == DailyInsightNarrativeOverallSlot {
		out.AIInsight = &copyInsight
		return out, nil
	}
	for index := range out.Domains {
		if out.Domains[index].Key == slot {
			out.Domains[index].AIInsight = &copyInsight
			return out, nil
		}
	}
	return nil, fmt.Errorf("snapshot lacks AI insight slot %q", slot)
}
