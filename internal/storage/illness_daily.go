package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"health-receiver/internal/health"
)

// IllnessDailyRuleVersion identifies how grid_daily_illness rows are computed:
// the dated illness evidence of one past day (illnessForMorning, the same dbt
// macros the briefing uses) with that day's check-in, evaluated after the fact
// on the data as it is now. A row written by an older rule is recomputed.
const IllnessDailyRuleVersion = 1

// illnessDailySettleDays: a day's evidence reads that day's night and day and
// the days before it; late syncs land within about two days. A row computed
// before date+illnessDailySettleDays is provisional and is recomputed on the
// next refresh; after that it stays.
const illnessDailySettleDays = 3

// illnessDailyReadLimit bounds the days one read computes, newest first, so a
// long history window never stalls a request; the rest follow on later reads
// or through RefreshIllnessDays with no limit (cmd/illness_probe -store).
const illnessDailyReadLimit = 31

// RefreshIllnessDays computes and stores the illness signal of the grid days of
// from..to before today that have no settled row of the current rule, newest
// first; limit <= 0 means no limit. A day that fails is logged and skipped: the
// signal is a safety cap for history and research, never a reason to fail a
// read. It returns the number of rows written.
func (s *DB) RefreshIllnessDays(ctx context.Context, from, to string, limit int) (int, error) {
	today := s.TodayContext(ctx)
	query := `select g.date from grid_daily_composites g
		left join grid_daily_illness i using (date)
		where g.date between $1 and $2 and g.date < $3
		  and (i.date is null or i.rule_version <> $4::int
		       or i.computed_at < ((g.date::date + $5::int)::timestamp at time zone 'UTC'))
		order by g.date desc`
	args := []any{from, to, today, IllnessDailyRuleVersion, illnessDailySettleDays}
	if limit > 0 {
		query += ` limit $6::int`
		args = append(args, limit)
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("illness days to refresh: %w", err)
	}
	var dates []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return 0, err
		}
		dates = append(dates, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	written := 0
	for _, date := range dates {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		if err := s.storeIllnessDay(ctx, date); err != nil {
			log.Printf("[GRID] illness day %s: %v", date, err)
			continue
		}
		written++
	}
	return written, nil
}

func (s *DB) storeIllnessDay(ctx context.Context, date string) error {
	var checkin *health.SubjectiveCheckinSummary
	if row, err := s.GetCanonicalTodayCheckin(date); err == nil && row != nil {
		checkin = &health.SubjectiveCheckinSummary{Status: row.Status, Answer: row.Answer}
	}
	ill, err := s.illnessForMorning(ctx, date, checkin, nil)
	if err != nil {
		return err
	}
	if ill == nil {
		return fmt.Errorf("no illness result")
	}
	doc, err := json.Marshal(ill)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `insert into grid_daily_illness (date, confidence, pattern, suspicion, rule_version, computed_at)
		values ($1, $2, $3, $4, $5, now())
		on conflict (date) do update set confidence = excluded.confidence, pattern = excluded.pattern,
		  suspicion = excluded.suspicion, rule_version = excluded.rule_version, computed_at = excluded.computed_at`,
		date, ill.Confidence, nullIfEmpty(ill.Pattern), json.RawMessage(doc), IllnessDailyRuleVersion)
	return err
}
