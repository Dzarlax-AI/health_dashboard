package storage

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type PatternSeed = health.PatternSeed
type Pattern struct {
	Kind, Direction, Repeat string
	Current, N              int
	Median                  float64
}
type PatternSearch func(context.Context, PatternSeed) ([]Pattern, error)

func (s *DB) ReadPatterns(ctx context.Context, seed PatternSeed) ([]Pattern, error) {
	if s.dashboardRefreshes.Load() > 0 {
		return nil, errors.New("dashboard busy")
	}
	if p, ok := s.pool.(*pgxpool.Pool); ok {
		st := p.Stat()
		if st.AcquiredConns() >= st.MaxConns()-1 {
			return nil, errors.New("pool busy")
		}
	}
	relation := s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1")
	build := dbtmetrics.InsightPatternsSQL
	if _, ok := s.pool.(diaryPool); ok {
		build = dbtmetrics.DiaryPatternsSQL
	}
	sql := build(relation,
		s.productArchiveRelation(ctx, "energy_snapshots", "tenant_native_energy_snapshot_v1"), "hourly_metrics",
		// The nights the Sleep screen shows, as far back as the longest comparison.
		leadNightsSQL("to_char($1::text::date - 90, 'YYYY-MM-DD')", "$1::text"))
	rows, err := s.pool.Query(ctx, sql, seed.Date, seed.Scores, seed.Zone, seed.SleepMinutes, time.Unix(seed.Hour, 0), s.dailyInsightNow(), seed.Energy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Pattern
	for rows.Next() {
		var p Pattern
		if err := rows.Scan(&p.Kind, &p.Current, &p.Median, &p.N, &p.Direction, &p.Repeat); err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

var patternSlots = make(chan struct{}, 2)

type patternCache struct {
	enabled atomic.Bool
	mu      sync.Mutex
	worker  *patternWorker
	ready   atomic.Pointer[patternPacket]
}
type patternPacket struct {
	seed  PatternSeed
	items []Pattern
}
type patternWorker struct {
	wake   chan struct{}
	latest PatternSeed
	seq    uint64
}

func patternHour(now time.Time) int64 { return now.Unix() - int64(now.Minute()*60+now.Second()) }
func (s *DB) validSeed(seed PatternSeed) bool {
	now := s.dailyInsightNow().Unix()
	return seed.Zone != "" && seed.Epoch == s.briefingEpoch.Load() && now >= seed.Hour && now < seed.Hour+3600
}
func (s *DB) StartPatterns(parent context.Context, search PatternSearch) func() {
	c := &s.patterns
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.worker != nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	w := &patternWorker{wake: make(chan struct{}, 1)}
	c.worker = w
	c.enabled.Store(true)
	stop := func() {
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.worker == w {
			c.enabled.Store(false)
			c.worker = nil
			c.ready.Store(nil)
		}
	}
	go func() {
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.wake:
				c.mu.Lock()
				// A newer signal may have arrived after the receive and before the lock.
				select {
				case <-w.wake:
				default:
				}
				seed, seq := w.latest, w.seq
				if seed.Zone == "" {
					c.mu.Unlock()
					continue
				}
				c.mu.Unlock()
				if ctx.Err() != nil || !s.validSeed(seed) {
					continue
				}
				bounded, end := context.WithTimeout(ctx, 10*time.Second)
				select {
				case patternSlots <- struct{}{}:
				case <-bounded.Done():
					c.mu.Lock()
					if w.seq == seq {
						w.latest = PatternSeed{}
					}
					c.mu.Unlock()
					end()
					continue
				}
				items, err := search(bounded, seed)
				<-patternSlots
				c.mu.Lock()
				if err == nil && bounded.Err() == nil && w.seq == seq && c.worker == w && s.validSeed(seed) {
					c.ready.Store(&patternPacket{seed, slices.Clone(items)})
				}
				if w.seq == seq {
					w.latest = PatternSeed{}
				}
				c.mu.Unlock()
				end()
			}
		}
	}()
	return stop
}

func (s *DB) QueuePatterns(seed PatternSeed) {
	c := &s.patterns
	if !c.enabled.Load() || !s.validSeed(seed) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.worker
	if w == nil || w.latest == seed {
		return
	}
	if p := c.ready.Load(); p != nil && p.seed == seed {
		return
	}
	c.ready.Store(nil)
	w.latest = seed
	w.seq++
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Enrich only existing, fresh facts. The selection is editorial and does not
// change eligibility, safety guidance or the durable generation identity.
func (s *DB) WithPatterns(snap *health.DailyInsightSnapshot, in health.AIInsightInput) health.AIInsightInput {
	if snap == nil || in.Slot != "overall" || in.Date != snap.PatternSeed.Date {
		return in
	}
	packet := s.patterns.ready.Load()
	if packet == nil || packet.seed != snap.PatternSeed || !s.validSeed(packet.seed) {
		return in
	}
	indices := map[string]int{}
	for i, f := range in.Facts {
		if f.Fresh {
			indices[f.ID] = i
		}
	}
	sleep := "sleep_canonical_comparison"
	if _, ok := indices[sleep]; !ok {
		sleep = "headline_sleep_total"
	}
	type candidate struct {
		index, rank int
		statement   string
		joint       bool
	}
	var options []candidate
	for _, p := range packet.items {
		id, statement := patternText(p, sleep, indices)
		i, ok := indices[id]
		if !ok || statement == "" {
			continue
		}
		rank := 0
		if prev := in.PreviousCard; prev != nil && prev.Date == in.Date {
			if slices.Contains(prev.Updated, id) {
				rank = 2
			} else if slices.Contains(prev.Mentioned, id) {
				rank = -1
			}
		}
		options = append(options, candidate{i, rank, statement, p.Kind == "joint"})
	}
	slices.SortStableFunc(options, func(a, b candidate) int { return b.rank - a.rank })
	if len(options) == 0 {
		return in
	}
	in.Facts = slices.Clone(in.Facts)
	added := 0
	for _, opt := range options {
		f := &in.Facts[opt.index]
		if f.HasPersonalPattern {
			// When there is only one eligible domain, a consecutive trend
			// and the standing relative to baseline answer different questions.
			if added == 1 && len(options) == 2 && (f.ID == "readiness_current" || f.ID == sleep) {
				f.EditorSummary += " " + opt.statement
				f.Statement += " " + opt.statement
			}
			continue
		}
		f.HasPersonalPattern = true
		if opt.joint {
			_, summary, _ := strings.Cut(opt.statement, ". ")
			summary, _, _ = strings.Cut(summary, " If using")
			if strings.HasPrefix(summary, "On both dates") {
				f.EditorSummary = "Today and on a comparable earlier day: " + strings.TrimPrefix(summary, "On both dates ")
				f.EditorLinks = []string{sleep, "readiness_current"}
			}
		} else {
			f.EditorSummary = strings.TrimSpace(f.EditorSummary + " " + opt.statement)
		}
		f.Statement += " " + opt.statement + " No causal claims or assumptions about missing days."
		added++
		if added == 2 {
			break
		}
	}
	return in
}

func patternText(p Pattern, sleep string, indices map[string]int) (string, string) {
	const energy = "energy_authoritative_state"
	const recovery = "readiness_current"
	id, label := recovery, "morning recovery score"
	switch p.Kind {
	case "joint":
		if _, ok := indices[sleep]; !ok {
			return "", ""
		}
		if _, ok := indices[recovery]; !ok {
			return "", ""
		}
		return energy, p.Repeat + " If using this combined comparison cite " + sleep + ", readiness_current and energy_authoritative_state. The date is for verification only."
	case "same_hour", "weekday":
		reference := "the recent personal median at this local hour"
		if p.Repeat == "outside" {
			reference = "every comparable recent reading at this local hour"
		}
		if p.Kind == "weekday" {
			reference += " on the same weekday"
		}
		return energy, fmt.Sprintf("Current energy is %s %s.", p.Direction, reference)
	case "rhythm":
		return "today_load", "Today's most active recorded hour so far came " + p.Direction + " than the usual peak among days with the same hours recorded."
	case "trend_sleep", "trend_recovery":
		if p.Kind == "trend_sleep" {
			id, label = sleep, "recorded night duration"
		}
		text := "The " + label + " " + p.Direction + " from the day before yesterday to yesterday and again today."
		if p.Repeat == "smaller" || p.Repeat == "larger" {
			text += " Today's change was " + p.Repeat + " than yesterday's."
		}
		return id, text
	case "after_sport":
		label += " after yesterday's workout compared with mornings after that same sport"
	case "sleep":
		id, label = sleep, "recorded night duration"
	case "recovery":
	default:
		return "", ""
	}
	statement := fmt.Sprintf("Today's %s was %s the recent personal median for comparable mornings.", label, p.Direction)
	if p.Repeat == "two_weeks" {
		statement += " Both preceding separate weeks also had medians on this side of that reference."
	}
	return id, statement
}
