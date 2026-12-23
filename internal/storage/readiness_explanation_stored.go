package storage

import (
	"context"
	"encoding/json"

	"health-receiver/internal/health"
)

// storedReadinessHistoryInputs rebuilds the history-reader inputs of the dates
// [from, through] from the morning receipts the grid pass stored in
// grid_daily_readiness (stage 6v′): the sleep series and the night series of
// each date, without the morning-only caps (headline, illness, low quality).
// A date takes part when it has a sleep value or a night value of its own,
// the date set of readinessNightDataDates. ok is false when a date of the
// range has no stored night-formula receipt: the caller then assembles the
// inputs from the source series.
func (s *DB) storedReadinessHistoryInputs(ctx context.Context, from, through string) (inputs []readinessScoreInput, ok bool, err error) {
	rows, err := s.pool.Query(ctx, `select date, receipt, formula_version from grid_daily_readiness
		where date between $1 and $2 order by date`, from, through)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	want := daysBetween(from, through)
	seen := 0
	for rows.Next() {
		var date string
		var receipt []byte
		var formula int
		if err := rows.Scan(&date, &receipt, &formula); err != nil {
			return nil, false, err
		}
		seen++
		if formula == legacyReadinessFormula {
			return nil, false, nil
		}
		var in readinessScoreInput
		if err := json.Unmarshal(receipt, &in); err != nil {
			return nil, false, err
		}
		h := readinessScoreInput{Date: date, Sleep: in.Sleep, NightMode: true,
			NightHR: in.NightHR, NightHRV: in.NightHRV, NightHRVQuality: in.NightHRVQuality, SleepSource: in.SleepSource}
		if (len(h.Sleep) > 0 && in.SleepPresent) || nightOn(h.NightHR, date) || nightOn(h.NightHRV, date) {
			inputs = append(inputs, h)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return inputs, seen == want, nil
}

func nightOn(series []health.NightValue, date string) bool {
	return len(series) > 0 && series[0].Date == date
}
