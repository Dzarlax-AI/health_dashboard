package storage

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/ai"
	"health-receiver/internal/dayfacts"
	"health-receiver/internal/health"
)

const (
	noteBlock  = "NOTE:" // the rows of ai_briefing_blocks that hold the notes
	noteMemory = 4       // earlier notes shown to the writer
	// noteRepeatDays is how long an earlier note of the same place counts as said.
	noteRepeatDays = 14
)

// storedNote is a section note as kept in its slot, with the state the lab's limits
// are counted from.
type storedNote struct {
	health.AIInsightSlotResponse
	Lab *labBaseline `json:"lab,omitempty"`
}

// writeSectionNote writes the note of a section from the facts and the story of
// the day. A nil insight means there is nothing to add to the server's text.
func (s *DB) writeSectionNote(ctx context.Context, cfg AIConfig, input health.AIInsightInput) (storedNote, error) {
	note := storedNote{AIInsightSlotResponse: health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: input.Locale, Slot: input.Slot}}
	if cfg.labActive() {
		note.Lab = labState(input, s.dailyInsightNow())
		note.Lab.Event = cfg.labEvent
	}
	text, values, err := s.noteText(ctx, cfg, input.Date, input.Locale, input.Slot)
	if err != nil {
		return note, err
	}
	note.Values, note.ReaderGender = values, readerGender(cfg, input.Locale)
	return sectionNote(note, input, text), nil
}

// noteText returns the note of a section, written once for its meaning: the slot of
// the app and the morning report share it, and a sync that changes only numbers
// does not ask again. An empty note is an answer too.
func (s *DB) noteText(ctx context.Context, cfg AIConfig, date, lang, slot string) (string, []string, error) {
	cfg = cfg.ForInsight(slot, lang)
	provider, active, err := ResolveInsightProviders(cfg)
	if err != nil {
		return "", nil, err
	}
	lock, _ := s.noteLocks.LoadOrStore(date+"|"+lang+"|"+slot, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	m, err := s.DayFacts(ctx, s.dailyInsightNow())
	if err != nil {
		return "", nil, err
	}
	in, ok := dayfacts.BuildNote(m, lang, slot, workoutNames(lang))
	if !ok {
		return "", nil, nil
	}
	in.Gender = readerGender(cfg, lang)
	block, key := noteBlock+slot, labDigest([]string{AIInsightGenerationFingerprint(cfg, lang), in.Meaning()})
	var text string
	err = s.pool.QueryRow(ctx, `select text from ai_briefing_blocks where date=$1 and lang=$2 and block=$3 and inputs_hash=$4`, date, lang, block, key).Scan(&text)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return text, in.NoteValues(), err
	}
	rows, err := s.pool.Query(ctx, `select text from ai_briefing_blocks where lang=$1 and block=$2 and date<$3 and date>=$4 and text<>''
		order by date desc limit $5`, lang, block, date, subtractDays(date, noteRepeatDays), noteMemory)
	if err == nil {
		in.Said, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return "", nil, err
	}
	written, err := ai.WriteNote(ctx, provider, active, in, slot, lang)
	if err != nil && !errors.Is(err, ai.ErrNoteNotWritten) {
		return "", nil, err
	}
	// A rejected note is final for this material: the server's text stays.
	_, err = s.pool.Exec(ctx, `insert into ai_briefing_blocks (date, lang, block, text, inputs_hash, created_at) values ($1,$2,$3,$4,$5,now())
		on conflict (date, lang, block) do update set text=excluded.text, inputs_hash=excluded.inputs_hash, created_at=now()`, date, lang, block, written.Text, key)
	return written.Text, in.NoteValues(), err
}

// writeMorningBlocks makes the blocks of the morning report. A block left empty has
// nothing to add to the numbers beside it.
func (s *DB) writeMorningBlocks(ctx context.Context, cfg AIConfig, evidence health.MorningInsightEvidence, date, lang string) (map[string]string, error) {
	blocks := ai.ServerBlocks(evidence)
	for _, b := range [][2]string{{ai.BlockSleep, "sleep"}, {ai.BlockRecovery, "recovery"}} {
		text, _, err := s.noteText(ctx, cfg, date, lang, b[1])
		if err != nil {
			return nil, err
		}
		blocks[b[0]] = text
	}
	return blocks, nil
}

// sectionNote cites the section's own facts; a text the readers would refuse is
// dropped here, not on their side.
func sectionNote(note storedNote, input health.AIInsightInput, text string) storedNote {
	if text == "" {
		return note
	}
	section := &health.AIInsightSection{Text: text}
	for _, f := range input.Facts {
		if f.Domain == input.Slot && !slices.Contains(section.FactIDs, f.ID) {
			section.FactIDs = append(section.FactIDs, f.ID)
		}
	}
	section.PartialEvidence = health.PartialEvidenceFor(input, section.FactIDs)
	checked := note.AIInsightSlotResponse
	checked.Insight = section
	if _, err := health.ValidateAIInsightSlot(input, checked); err != nil {
		log.Printf("AI insight slot=%s note dropped: %v", input.Slot, err)
		return note
	}
	note.Insight = section
	return note
}

// workoutNames gives the reader's name of a workout type.
func workoutNames(lang string) func(string) string {
	i := map[string]int{"ru": 1, "sr": 2}[lang]
	return func(name string) string {
		if label, known := workoutLabels[name]; known {
			return label[i]
		}
		return [3]string{"Workout", "Тренировка", "Trening"}[i]
	}
}

// workoutNoteInput is what the writer of the note of one session sees; ok is false
// for a session like the others. sessions is the list it stands in.
func (s *DB) workoutNoteInput(ctx context.Context, w session, sessions []session, lang string) (dayfacts.Input, bool, error) {
	if w.name == "" {
		return dayfacts.Input{}, false, nil
	}
	past := []dayfacts.PastSession{}
	for _, p := range sessions {
		if p.name == w.name && (p.daysAgo > w.daysAgo || p.daysAgo == w.daysAgo && p.card.Time < w.card.Time) {
			past = append(past, dayfacts.PastSession{DaysAgo: p.daysAgo - w.daysAgo, Minutes: p.minutes, HR: p.pulse, KM: p.km, KCal: p.kcal})
		}
	}
	slices.SortStableFunc(past, func(a, b dayfacts.PastSession) int { return cmp.Compare(a.DaysAgo, b.DaysAgo) })
	day, err := time.ParseInLocation(time.DateOnly, w.card.Date, s.reportTZLocationContext(ctx))
	if err != nil {
		return dayfacts.Input{}, false, err
	}
	story, err := s.dayStory(ctx, w.card.Date, day)
	if err != nil {
		return dayfacts.Input{}, false, err
	}
	// Half a recorded night is not a short one.
	var partial bool
	err = s.pool.QueryRow(ctx, `select night_partial from grid_hourly_conclusions where date=$1 order by local_hour desc limit 1`, w.card.Date).Scan(&partial)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return dayfacts.Input{}, false, err
	}
	if partial {
		delete(story.Nights, 0)
	}
	shape, _, err := s.workoutPulseShape(ctx, w.card.ID)
	if err != nil {
		return dayfacts.Input{}, false, err
	}
	in, ok := dayfacts.BuildSession(w.card.Date, dayfacts.Workout{Name: w.name, Minutes: w.minutes, HR: w.pulse, KM: w.km, Peak: w.peak, KCal: w.kcal},
		past, shape, story.Nights, lang, workoutNames(lang)(w.name))
	return in, ok, nil
}

// writeWorkoutNote writes the note of one session, "" when there is nothing to tell,
// and lists the values it was allowed to hold.
func (s *DB) writeWorkoutNote(ctx context.Context, provider ai.Provider, active ai.ProviderConfig, w session, sessions []session, lang, gender string) (string, []string, error) {
	in, ok, err := s.workoutNoteInput(ctx, w, sessions, lang)
	in.Gender = gender
	if err != nil || !ok {
		return "", nil, err
	}
	rows, err := s.pool.Query(ctx, `select text::jsonb->'insight'->>'text' from ai_briefing_blocks
		where lang=$1 and block like 'WORKOUT:%' and text like '{%' and date<=$2 and date>=$3 and text::jsonb->'insight'->>'text'<>''
		order by date desc limit $4`, lang, w.card.Date, subtractDays(w.card.Date, noteRepeatDays), noteMemory)
	if err == nil {
		in.Said, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return "", nil, err
	}
	written, err := ai.WriteNote(ctx, provider, active, in, "workout", lang)
	if errors.Is(err, ai.ErrNoteNotWritten) {
		return "", nil, nil
	}
	return written.Text, in.NoteValues(), err
}
