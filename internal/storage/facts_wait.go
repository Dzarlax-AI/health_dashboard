package storage

import (
	"context"
	"log"
	"time"
)

// factsWait is the ErrNoDayFacts of one moment: what is missing and when time alone
// may bring it. New data may bring it earlier.
type factsWait struct {
	reason string
	until  time.Time
}

func (w *factsWait) Error() string { return ErrNoDayFacts.Error() + ": " + w.reason }
func (w *factsWait) Unwrap() error { return ErrNoDayFacts }

// waitForHour waits for the next hour: every hour gets its own conclusion, and noon
// and the first hour of the day are hours too.
func waitForHour(at time.Time, reason string) *factsWait {
	return &factsWait{reason, time.Date(at.Year(), at.Month(), at.Day(), at.Hour()+1, 0, 0, 0, at.Location())}
}

// heldSlot is a text that waits for the facts of its day. It is asked for again when
// the derived data has been refreshed or when its time comes, not on every tick.
type heldSlot struct {
	date, reason string
	until        time.Time
	// released: the slot may try again. The reason stays, so that the same wait is
	// not told twice, and a real failure afterwards keeps its own backoff.
	released bool
}

type heldKey struct{ lang, slot string }

// holdForFacts keeps the slot waiting and tells it once per reason. seen is the count
// of data refreshes at the start of the attempt: data that came meanwhile is looked
// at again at once.
func (s *DB) holdForFacts(date, lang, slot string, w *factsWait, seen uint64) {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	key := heldKey{lang, slot}
	before := s.heldSlots[key]
	held := heldSlot{date: date, reason: w.reason, until: w.until}
	if s.factsRefreshes != seen {
		held.until = time.Time{}
	}
	if s.heldSlots == nil {
		s.heldSlots = map[heldKey]heldSlot{}
	}
	s.heldSlots[key] = held
	if before.date != date || before.reason != w.reason {
		log.Printf("insight text waits for the facts of the day: slot=%s reason=%q", slot, w.reason)
	}
}

func (s *DB) factsSeen() uint64 {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	return s.factsRefreshes
}

func (s *DB) waitsForFacts(date, lang, slot string) bool {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	held, ok := s.heldSlots[heldKey{lang, slot}]
	return ok && held.date == date && !held.released
}

// releaseHeldSlots lets the waiting slots try again: all of them after new data, the
// others when their time has come. The failure backoff of a wait is dropped with it.
func (s *DB) releaseHeldSlots(ctx context.Context, date, lang string, newData bool) error {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if newData {
		s.factsRefreshes++
	}
	now := s.dailyInsightNow()
	for key, held := range s.heldSlots {
		if key.lang != lang {
			continue
		}
		if held.date != date {
			delete(s.heldSlots, key)
			continue
		}
		if held.released || !newData && now.Before(held.until) {
			continue
		}
		if _, err := s.pool.Exec(ctx, `update daily_insight_narrative_slots set retry_after=null
			where date=$1 and lang=$2 and slot=$3 and generation_state='failed'`, date, lang, key.slot); err != nil {
			return err
		}
		held.released = true
		s.heldSlots[key] = held
	}
	return nil
}
