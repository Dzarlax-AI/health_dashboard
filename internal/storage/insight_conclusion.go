package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/ai"
	"health-receiver/internal/conclusion"
	"health-receiver/internal/dayfacts"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// conclusionWordingVersion marks a worded conclusion in the overall slot. The
// retired day letter reads only its own version, so neither takes the other's text.
const conclusionWordingVersion = "day-conclusion/1"

// dayCardVersion marks a card of the day's author: Text tells, Action advises.
const dayCardVersion = "day-card/1"

// dayCardMemory is how many cards of earlier days the author sees.
const dayCardMemory = 4

// conclusionWording is the stored AI wording. An empty title means AI had its
// attempts and the ready phrase stays.
type conclusionWording struct {
	Version    string `json:"version"`
	Restricted bool   `json:"restricted,omitempty"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	Action     string `json:"action,omitempty"`
	// Meaning is the digest of the day the card was written for.
	Meaning string `json:"meaning,omitempty"`
	// Gender is the gender of the reader the card shows.
	Gender string `json:"reader_gender,omitempty"`
}

// TodayConclusion is the conclusion published for the local day of now, or nil.
func (s *DB) TodayConclusion(ctx context.Context, now time.Time) (*DayConclusion, error) {
	date := now.In(s.reportTZLocationContext(ctx)).Format(isoDate)
	return s.DayConclusionForDate(ctx, date)
}

// DayConclusionForDate excludes the previous day while today's result is pending.
func (s *DB) DayConclusionForDate(ctx context.Context, date string) (*DayConclusion, error) {
	c, err := s.PublishedDayConclusion(ctx, date)
	if err != nil || c == nil || c.Date != date {
		return nil, err
	}
	return c, nil
}

// AdvanceDayConclusion moves today's conclusion on with the clock. Between
// uploads no pass runs, but the stored hours already say what holds if nothing
// new arrives. It works once per local hour, and once more when the person is up.
func (s *DB) AdvanceDayConclusion(ctx context.Context, now time.Time) error {
	local := now.In(s.reportTZLocationContext(ctx))
	if err := s.countNightAfterWaking(ctx, local); err != nil {
		return err
	}
	hour := local.Format("2006-01-02 15")
	if last, _ := s.conclusionHour.Load().(string); last == hour {
		return nil
	}
	if err := s.publishDayConclusion(ctx, local); err != nil {
		return err
	}
	s.conclusionHour.Store(hour)
	return nil
}

// countNightAfterWaking computes the day's night, readiness and conclusion again once the
// night they hold as unfinished is over. Half an hour after the sleep only the clock tells that, no upload.
func (s *DB) countNightAfterWaking(ctx context.Context, local time.Time) error {
	date := local.Format(isoDate)
	var partial bool
	err := s.pool.QueryRow(ctx, `select exists(select 1 from grid_hourly_conclusions
		where date = $1 and local_hour = $2 and night_partial)`, date, local.Hour()).Scan(&partial)
	if err != nil || !partial {
		return err
	}
	if wait, err := s.awakeAt(ctx, date, local); err != nil || wait != nil {
		return err
	}
	// A running rebuild is not waited for: it writes the same rows, or the next tick does.
	lock, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := s.cacheMu.LockBackground(lock); err != nil {
		return ctx.Err()
	}
	defer s.cacheMu.Unlock()
	return s.rebuildGridRange(withGridLayers(ctx, gridLayerClosure(gridLayerSet(0).with(gridLayerSleep))), date, date)
}

// facts are the conclusion in the terms of its texts. The part of the day is the
// reader's, so a conclusion that still holds in the evening speaks of the evening.
func (c *DayConclusion) facts(lang string, local time.Time) conclusion.Facts {
	f := conclusion.Facts{Date: c.Date, Kind: c.Kind, Part: "evening", Reasons: c.Reasons, Restrictions: c.Restrictions, Memory: conclusion.ParseMemory(c.Memory)}
	switch h := local.Hour(); {
	case h < 12:
		f.Part = "morning"
	case h < 18:
		f.Part = "day"
	}
	i := map[string]int{"ru": 1, "sr": 2}[lang]
	var sports []string
	for _, name := range f.Memory.Sports {
		if label, ok := workoutLabels[name]; ok {
			sports = append(sports, strings.ToLower(label[i]))
		}
	}
	f.Memory.Sports = sports
	return f
}

// conclusionWordingHash identifies what a wording was written for; ok is false
// for a kind that keeps its ready phrase.
func conclusionWordingHash(f conclusion.Facts, lang string) (string, bool) {
	brief, ok := conclusion.BriefFor(f, lang, "")
	if !ok {
		return "", false
	}
	raw, err := json.Marshal([]any{conclusionWordingVersion, f.Date, f.Kind, lang, brief})
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), true
}

// readConclusionWording returns the AI wording of exactly these facts and the
// state of the slot. It never calls a provider.
func (s *DB) readConclusionWording(ctx context.Context, f conclusion.Facts, lang string) (conclusionWording, string, error) {
	hash, ok := conclusionWordingHash(f, lang)
	if !ok || !TodayInsightsB1PreviewEnabled(s) {
		return conclusionWording{}, DailyInsightStateDisabled, nil
	}
	var state string
	var raw []byte
	err := s.pool.QueryRow(ctx, `select case when material_input_hash=$3 then generation_state else 'cold' end,
		case when narrative_input_hash=$3 then narrative end
		from daily_insight_narrative_slots where date=$1 and lang=$2 and slot='overall'`, f.Date, lang, hash).Scan(&state, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return conclusionWording{}, DailyInsightStateCold, nil
	}
	if err != nil {
		return conclusionWording{}, DailyInsightStateDisabled, err
	}
	var w conclusionWording
	if len(raw) > 0 && json.Unmarshal(raw, &w) == nil && (w.Version == conclusionWordingVersion || w.Version == dayCardVersion) {
		if w.Title == "" || w.Text == "" {
			return conclusionWording{}, DailyInsightStateDisabled, nil
		}
		// A card kept from before the choice changed may show the other gender.
		if w.Gender != "" && w.Gender != s.GetSetting(health.ReaderGenderSetting, "") {
			return conclusionWording{}, DailyInsightStateCold, nil
		}
		return w, DailyInsightStateReady, nil
	}
	return conclusionWording{}, state, nil
}

func canShowDayConclusion(view *insight.View) bool {
	return view != nil && view.Verdict != nil && view.Verdict.State != "night"
}

// nightNoteFor is how long the card says that the record of the night changed it.
const nightNoteFor = 2 * time.Hour

// applyDayConclusion makes the conclusion of the day the verdict of every reader
// of this view: one title, one text that ends with the advice, no second one.
// The night before waking keeps its own card. Without a conclusion the view stays.
func (s *DB) applyDayConclusion(ctx context.Context, view *insight.View, date, lang string, local time.Time) {
	if !canShowDayConclusion(view) || date != local.Format(isoDate) {
		return
	}
	c, phrase, state := s.conclusionPhrase(ctx, lang, local)
	if c == nil {
		return
	}
	note := conclusion.UpdateNote(c.Change, c.Cause, c.PublishedAt.In(local.Location()).Format("15:04"), lang)
	if strings.HasPrefix(c.Cause, "night_") && local.Sub(c.PublishedAt) >= nightNoteFor {
		note = ""
	}
	insight.ApplyConclusion(view, insight.Conclusion{
		Kind: c.Kind, Phrase: phrase, Provisional: c.Provisional, PublishedAt: c.PublishedAt, Cause: c.Cause,
		Note: note, WordingState: state, Daytime: local.Hour() >= nightToldHour,
	}, lang)
}

// conclusionPhrase is today's conclusion with its AI wording, or the ready phrase
// and the state of the wording; nil without a conclusion.
func (s *DB) conclusionPhrase(ctx context.Context, lang string, local time.Time) (*DayConclusion, conclusion.Phrase, string) {
	c, err := s.TodayConclusion(ctx, local)
	if err != nil {
		log.Printf("day conclusion: read: %v", err)
	}
	if err != nil || c == nil {
		return nil, conclusion.Phrase{}, ""
	}
	f := c.facts(lang, local)
	phrase, ok := conclusion.Ready(f, lang)
	if !ok {
		return nil, conclusion.Phrase{}, ""
	}
	w, state, err := s.readConclusionWording(ctx, f, lang)
	if err != nil {
		log.Printf("day conclusion: wording: %v", err)
	}
	if state == DailyInsightStateReady {
		phrase.Title, phrase.Text = w.Title, strings.TrimSpace(w.Text+" "+w.Action)
	}
	return c, phrase, state
}

// ConcludeAIBlocks puts today's conclusion in the advice-bearing blocks of the
// older morning text, whose own advice could differ. Empty blocks, other days and
// days without a conclusion stay as they are. It returns the phrase it used.
func (s *DB) ConcludeAIBlocks(ctx context.Context, blocks map[string]string, date, lang string, now time.Time) (map[string]string, *conclusion.Phrase) {
	local := now.In(s.reportTZLocationContext(ctx))
	if len(blocks) == 0 || date != local.Format(isoDate) {
		return blocks, nil
	}
	c, phrase, _ := s.conclusionPhrase(ctx, lang, local)
	if c == nil {
		return blocks, nil
	}
	out := maps.Clone(blocks)
	out["SYNTHESIS"] = phrase.Text
	delete(out, "RECOMMENDATION")
	return out, &phrase
}

// HasInsightConclusion respects the night card when opening an explanation
// without queuing an insight_day receipt.
func (s *DB) HasInsightConclusion(ctx context.Context, b *health.BriefingResponse, lang string, now time.Time, defaults NotifyConfig) (bool, error) {
	if b == nil || b.DailyDecision == nil {
		return false, nil
	}
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil || b.Date != now.In(loc).Format(isoDate) {
		return false, err
	}
	// The normal view tolerates a failed conclusion read. Advice needs a known absence.
	c, err := s.DayConclusionForDate(ctx, b.Date)
	if err != nil || c == nil {
		return false, err
	}
	ctx = withoutDecisionJournal(ctx)
	view, _, err := s.baseInsightDayView(ctx, b, lang, now.In(loc), s.MorningClockAtContext(ctx, defaults, now))
	return canShowDayConclusion(view), err
}

// ApplyInsightView gives a briefing the verdict and alerts of the view, for the
// screen, the reports and MCP alike. The decision keeps its id and mode; its label
// and reason carry the verdict for released clients. A status (waiting for sleep,
// watch silent) never replaces the decision.
func ApplyInsightView(b *health.BriefingResponse, view *insight.View) {
	if b == nil || b.DailyDecision == nil || view == nil {
		return
	}
	b.Alerts = view.Alerts()
	applyVerdict(b, view.Verdict)
}

// ApplyConclusionVerdict is ApplyInsightView for a view whose findings must not
// be used: only the conclusion, which does not depend on them, is taken.
func ApplyConclusionVerdict(b *health.BriefingResponse, view *insight.View) {
	if b != nil && b.DailyDecision != nil && view != nil && view.Verdict != nil && view.Verdict.Conclusion != "" {
		applyVerdict(b, view.Verdict)
	}
}

func applyVerdict(b *health.BriefingResponse, v *health.InsightVerdict) {
	if v == nil {
		return
	}
	b.Verdict = v
	if v.State != "ready" && v.Conclusion == "" {
		return
	}
	d := *b.DailyDecision
	d.Label, d.Reason = v.Title, v.Reason
	b.DailyDecision = &d
	if v.Conclusion == "" {
		return
	}
	// Released clients read any of these texts. Keep the captured modes and
	// severity, and never rewrite the bank or guidance shared with the capture.
	if b.TodayGuidance != nil {
		g := *b.TodayGuidance
		g.Label, g.Reason = v.Title, v.Reason
		if g.Summary != "" {
			g.Summary = v.Reason
		}
		b.TodayGuidance = &g
	}
	if b.EnergyBank != nil {
		bank := *b.EnergyBank
		bank.VerdictLabel, bank.VerdictReason = v.Title, v.Reason
		bank.FlagDetails = slices.Clone(bank.FlagDetails)
		for i, flag := range bank.FlagDetails {
			// These descriptions append advice after the observation.
			switch flag.Key {
			case "recovery_debt", "illness_signature", "sustained_load":
				if end := strings.Index(flag.Description, ". "); end >= 0 {
					bank.FlagDetails[i].Description = flag.Description[:end+1]
				}
			}
		}
		b.EnergyBank = &bank
	}
	if b.ReadinessTip != "" {
		b.ReadinessTip = v.Reason
	}
}

// conclusionAuthor is the model that writes the main card: the owner's lab choice,
// else the configured one.
func conclusionAuthor(cfg AIConfig) (ai.Provider, ai.ProviderConfig, error) {
	if cfg.labActive() {
		return cfg.labResolve(false)
	}
	return resolveInsightAuthor(cfg)
}

// refreshConclusionWording asks AI to word today's conclusion, once per material.
// It reports whether a conclusion owns the overall slot today. The ready phrase is
// already on the screen, so nothing waits for the answer.
func (s *DB) refreshConclusionWording(ctx context.Context, cfg AIConfig, lang, trigger string) (bool, error) {
	now := s.dailyInsightNow()
	local := now.In(s.reportTZLocationContext(ctx))
	c, err := s.TodayConclusion(ctx, now)
	if err != nil || c == nil {
		return false, err
	}
	f := c.facts(lang, local)
	hash, ok := conclusionWordingHash(f, lang)
	cfg = cfg.ForInsight(health.DailyInsightNarrativeOverallSlot, lang)
	if !ok || !TodayAIInsightGenerationEnabled(s, cfg) {
		return true, nil
	}
	provider, active, err := conclusionAuthor(cfg)
	if err != nil {
		return true, err
	}
	const slot = health.DailyInsightNarrativeOverallSlot
	identity := ai.GenerationFingerprint{Provider: provider.Descriptor().ID, Model: active.Model, ReasoningEffort: active.ReasoningEffort,
		MaxOutputTokens: ai.DayAuthorMaxTokens, PromptRevision: ai.DayAuthorPromptRevision + "|" + lang + genderKey(cfg, lang)}
	fingerprint := ai.HashForGeneration("conclusion", identity)
	if err := s.UpsertDailyInsightNarrativeSlot(ctx, DailyInsightNarrativeSlot{Date: c.Date, Lang: lang, Slot: slot,
		MaterialInputHash: hash, ProviderFingerprint: fingerprint}); err != nil {
		return true, err
	}
	if err := s.reopenDayCard(ctx, f, lang, hash, now); err != nil {
		return true, err
	}
	if s.waitsForFacts(c.Date, lang, slot) {
		return true, nil
	}
	// The claim is the single flight: it fails while another attempt runs, waits
	// out its backoff or is done.
	lease, err := s.ClaimDailyInsightNarrativeSlotGeneration(ctx, c.Date, lang, slot, hash, fingerprint, now)
	if err != nil || lease == "" {
		return true, err
	}
	status := AIGenerationStatus{Pipeline: "today", Date: c.Date, Lang: lang, Slot: slot, MaterialHash: hash, ProviderFingerprint: fingerprint,
		State: DailyInsightStateGenerating, ReasonCode: "provider_started", Trigger: trigger, LastAttemptAt: &now}
	s.observeAIGenerationStatus(ctx, status)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), dailyInsightGenerationDeadline)
		defer cancel()
		if err := s.wordConclusion(ctx, provider, active, f, lang, readerGender(cfg, lang), now, hash, fingerprint, lease, status); err != nil {
			log.Printf("day conclusion: wording deferred: error_type=%T", err)
		}
	}()
	return true, nil
}

// dayCardCheck is how often a written card is compared with its day again.
const dayCardCheck = 30 * time.Minute

// reopenDayCard asks for a new card when the day has changed under a written one:
// a workout came, energy ran out, the night arrived. The conclusion may stay the
// same through all that. The old card stays on the screen until the new one is
// ready; changed numbers alone do not reopen it.
func (s *DB) reopenDayCard(ctx context.Context, f conclusion.Facts, lang, hash string, now time.Time) error {
	var written string
	err := s.pool.QueryRow(ctx, `select coalesce(narrative->>'meaning','') from daily_insight_narrative_slots
		where date=$1 and lang=$2 and slot='overall' and generation_state='ready' and narrative_input_hash=$3`, f.Date, lang, hash).Scan(&written)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	key := f.Date + "|" + lang + "|" + hash
	if at, ok := s.cardChecked.Load(lang); ok && at.(cardCheck).key == key && now.Sub(at.(cardCheck).at) < dayCardCheck {
		return nil
	}
	_, meaning, _, err := s.dayCardInput(ctx, f, lang, now)
	if errors.Is(err, ErrNoDayFacts) {
		return nil
	}
	if err != nil {
		return err
	}
	s.cardChecked.Store(lang, cardCheck{key, now})
	if meaning == written {
		return nil
	}
	_, err = s.pool.Exec(ctx, `update daily_insight_narrative_slots set generation_state='cold', lease_hash=null, lease_until=null, retry_after=null, updated_at=now()
		where date=$1 and lang=$2 and slot='overall' and generation_state='ready' and narrative_input_hash=$3
			and coalesce(narrative->>'meaning','')=$4`, f.Date, lang, hash, written)
	return err
}

type cardCheck struct {
	key string
	at  time.Time
}

// dayCardInput is what the author of the card sees, and the digest of its meaning;
// ok is false when the day has no news.
func (s *DB) dayCardInput(ctx context.Context, f conclusion.Facts, lang string, now time.Time) (dayfacts.Input, string, bool, error) {
	m, err := s.DayFacts(ctx, now)
	if err != nil {
		return dayfacts.Input{}, "", false, err
	}
	m.Decision = dayfacts.Decision{Kind: f.Kind, Part: f.Part, Reasons: f.Reasons, Restrictions: f.Restrictions}
	in, ok := dayInput(m, lang)
	if !ok {
		return in, "none", false, nil
	}
	return in, labDigest(in.CardMeaning()), true, nil
}

func (s *DB) wordConclusion(ctx context.Context, provider ai.Provider, active ai.ProviderConfig, f conclusion.Facts,
	lang, gender string, asked time.Time, hash, fingerprint, lease string, status AIGenerationStatus) error {
	const slot = health.DailyInsightNarrativeOverallSlot
	seen := s.factsSeen()
	callCtx, journal := s.journalContext(ctx, f.Date, lang, slot, "")
	wording, err := s.writeDayCard(callCtx, provider, active, f, lang, gender, asked)
	now := s.dailyInsightNow()
	status.ReasonCode = "ready"
	if errors.Is(err, ai.ErrDayNotWritten) {
		// Final for this material: the ready phrase stays and no call repeats.
		wording.Title, wording.Text, wording.Action = "", "", ""
		err, status.ReasonCode = nil, "rejected"
	}
	if err != nil {
		status.State, status.ReasonCode = DailyInsightStateFailed, "provider_error"
		var wait *factsWait
		if errors.As(err, &wait) {
			status.ReasonCode = "facts_pending"
		}
		if _, failErr := s.FailDailyInsightNarrativeSlotGeneration(ctx, f.Date, lang, slot, hash, fingerprint, lease, now); failErr != nil {
			return fmt.Errorf("record failure: %w", failErr)
		}
		s.observeAIGenerationStatus(ctx, status)
		if wait != nil {
			s.holdForFacts(f.Date, lang, slot, wait, seen)
			return nil
		}
		return err
	}
	wording.Kind = f.Kind
	raw, err := json.Marshal(wording)
	if err != nil {
		return err
	}
	saved, err := s.SaveDailyInsightNarrativeSlot(ctx, f.Date, lang, slot, hash, fingerprint, lease, raw)
	journal.publication(saved, err)
	if err != nil || !saved { // not saved: the conclusion has moved on meanwhile
		return err
	}
	status.State, status.LastSuccessAt = DailyInsightStateReady, &now
	s.observeAIGenerationStatus(ctx, status)
	return nil
}

// writeDayCard writes the card of the day from its facts and story, for the
// conclusion the readers show. An empty card means the day has no news: the ready
// phrase stays.
func (s *DB) writeDayCard(ctx context.Context, provider ai.Provider, active ai.ProviderConfig, f conclusion.Facts, lang, gender string, now time.Time) (conclusionWording, error) {
	w := conclusionWording{Version: dayCardVersion, Gender: gender}
	in, meaning, ok, err := s.dayCardInput(ctx, f, lang, now)
	if err != nil {
		return w, err
	}
	w.Meaning = meaning
	if !ok {
		return w, nil
	}
	if in.Said, err = s.dayCardsBefore(ctx, f.Date, lang); err != nil {
		return w, err
	}
	in.Gender = gender
	res, err := ai.WriteDay(ctx, provider, active, in, lang)
	if err != nil {
		return w, err
	}
	w.Restricted, w.Title, w.Text, w.Action = in.Decision.Restricted, res.Card.Title, res.Card.Text, res.Card.Action
	return w, nil
}

// dayCardsBefore are the last cards of the author, the newest first.
func (s *DB) dayCardsBefore(ctx context.Context, date, lang string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `select date || ': ' || (narrative->>'title') || '. ' || (narrative->>'text') from daily_insight_narrative_slots
		where lang=$1 and slot='overall' and date<$2 and narrative->>'version'=$3 and narrative->>'title'<>''
		order by date desc limit $4`, lang, date, dayCardVersion, dayCardMemory)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// normCardDays is how long a moved norm stays on Today.
const normCardDays = 3

// NormChange is the card of a recently moved activity norm, or nil. It is not
// mentioned while the day asks for a pause.
func (s *DB) NormChange(ctx context.Context, date, lang, kind string) (*health.NormChange, error) {
	var since string
	var direction int
	var from, to *float64
	err := s.pool.QueryRow(ctx, `select date, direction, old_steps, ref_steps from grid_daily_norm
		where direction<>0 and date>$1 and date<=$2 order by date desc limit 1`, subtractDays(date, normCardDays), date).
		Scan(&since, &direction, &from, &to)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (kind == "pause" || kind == "unwell") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return conclusion.NormCard(since, direction, from, to, lang), nil
}
