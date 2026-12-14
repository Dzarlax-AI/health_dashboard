//go:build stand

package storage

import "context"

// StandHistory reads only the history formula. It neither publishes a score
// nor substitutes the most recent available date for a missing target.
func (s *DB) StandHistory(ctx context.Context, dates []string) (map[string]int, error) {
	from, to := subtractDays(dates[0], readinessHistoryWindowDays), dates[len(dates)-1]
	_, _, sleep, err := s.readinessSourceMaps(ctx, from, to)
	if err != nil {
		return nil, err
	}
	nights, err := s.readinessNights(ctx, from, to)
	if err != nil {
		return nil, err
	}
	rows, err := s.readReadinessMacroRows(ctx, "history", readinessHistoryInputs(dates, sleep, nights), "", "")
	if err != nil {
		return nil, err
	}
	result := map[string]int{}
	for _, r := range rows {
		if r.Raw != nil {
			result[r.Date] = *r.Raw
		}
	}
	return result, nil
}
