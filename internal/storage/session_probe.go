//go:build insightpilot

package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

func (s *DB) SessionProbe(ctx context.Context, scores string) ([]health.AIInsightInput, error) {
	if _, ok := s.pool.(diaryPool); !ok || !s.diaryReadOnly(ctx) {
		return nil, errors.New("offline only")
	}
	now := s.dailyInsightNow()
	day := now.Format(time.DateOnly)
	sessions, err := s.sessions(ctx, day, "ru", now, 7, 100)
	if err != nil {
		return nil, err
	}
	if scores == "" {
		scores = "{}"
	}
	sql := dbtmetrics.PilotSessionSQL(s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1"))
	var out []health.AIInsightInput
	for _, w := range sessions {
		if w.card.Date != day {
			continue
		}
		w.card.Comparison = ""
		w.comparison = "" // Independently reconstruct the historical reference.
		in := w.analysisInput("ru")
		f := &in.Facts[0]
		var n int
		var a, b, c, e, r *int
		err = s.pool.QueryRow(ctx, sql, day, now, s.reportTZLocationContext(ctx).String(), w.card.ID, scores).Scan(&n, &a, &b, &c, &e, &r)
		if err != nil {
			fmt.Printf("comparison failure %T\\n", err)
			return nil, err
		}
		if n > 0 && w.card.Sport != "Тренировка" {
			f.Statement += ". Сравнение с " + []string{"", "предыдущим занятием", "средним двух предыдущих занятий", "средним трёх предыдущих занятий"}[n] + " того же вида по округлённым значениям."
			for i, delta := range []*int{a, b, c, e} {
				if delta != nil {
					f.Statement += " " + []string{"Длительность", "Средний пульс", "Расход энергии в ккал", "Дистанция"}[i] + " " + []string{"меньше", "совпадает", "больше"}[*delta+1] + "."
				}
			}
			if r != nil {
				f.Statement += fmt.Sprintf(" Средняя утренняя оценка восстановления на следующий день только после этих прошлых занятий — %d из 100. Это не прогноз и не следствие занятия.", *r)
				f.DisplayValues = append(f.DisplayValues, fmt.Sprint(*r))
			}
		}
		out = append(out, in)
	}
	return out, nil
}

// ProbePatterns waits only for the selected day's isolated replay cache.
func (s *DB) ProbePatterns(ctx context.Context, snap *health.DailyInsightSnapshot, in health.AIInsightInput) health.AIInsightInput {
	if _, ok := s.pool.(diaryPool); !ok {
		return in
	}
	s.QueuePatterns(snap.PatternSeed)
	bound, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if p := s.patterns.ready.Load(); p != nil && p.seed == snap.PatternSeed {
			return s.WithPatterns(snap, in)
		}
		select {
		case <-bound.Done():
			return in
		case <-ticker.C:
		}
	}
}
