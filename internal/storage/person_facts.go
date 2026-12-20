package storage

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

const personFactsDDL = `
CREATE TABLE IF NOT EXISTS person_facts (
	id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
	kind TEXT NOT NULL,
	code TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('active','replaced','forgotten','expired')),
	source TEXT NOT NULL CHECK (source IN ('web','inbox')),
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	starts_on DATE NOT NULL,
	expires_on DATE,
	ended_at TIMESTAMPTZ,
	CHECK ((kind='restriction' AND code IN ('leg','back','arm')) OR (kind='circumstance' AND code='cold')),
	CHECK (expires_on >= starts_on),
	CHECK ((status='active') = (ended_at IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_person_facts_active_code ON person_facts(code) WHERE status='active';
`

var ErrPersonFactInvalid = errors.New("invalid person fact")

type PersonFactOption struct {
	Kind        string `json:"kind"`
	Code        string `json:"code" jsonschema:"enum=leg,enum=back,enum=arm,enum=cold"`
	Label       string `json:"label"`
	DefaultDays int    `json:"default_days"`
}

type PersonFact struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"`
	Code      string  `json:"code" jsonschema:"enum=leg,enum=back,enum=arm,enum=cold"`
	Label     string  `json:"label"`
	StartsOn  string  `json:"starts_on"`
	ExpiresOn *string `json:"expires_on,omitempty"`
}

func PersonFactOptions(lang string) []PersonFactOption {
	labels := dbtmetrics.Presentation().Conclusions.FactLabels
	return []PersonFactOption{
		{"restriction", "leg", labels["leg"].For(lang), 28},
		{"restriction", "back", labels["back"].For(lang), 28},
		{"restriction", "arm", labels["arm"].For(lang), 28},
		{"circumstance", "cold", labels["cold"].For(lang), 7},
	}
}

// The last day is included, even for a one-day fact.
const activePersonFact = `status='active' AND starts_on <= $1::text::date AND (expires_on IS NULL OR expires_on >= $1::text::date)`

func (s *DB) PersonFacts(ctx context.Context, date, lang string) ([]PersonFact, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, kind, code, starts_on::text, expires_on::text
		FROM person_facts WHERE `+activePersonFact+` ORDER BY code`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	facts := []PersonFact{}
	for rows.Next() {
		var f PersonFact
		if err := rows.Scan(&f.ID, &f.Kind, &f.Code, &f.StartsOn, &f.ExpiresOn); err != nil {
			return nil, err
		}
		f.Label = dbtmetrics.Presentation().Conclusions.FactLabels[f.Code].For(lang)
		facts = append(facts, f)
	}
	return facts, rows.Err()
}

func (s *DB) AddPersonFact(ctx context.Context, code string, days *int) error {
	return s.writePersonFact(ctx, code, days, nil)
}

func (s *DB) ForgetPersonFact(ctx context.Context, id uuid.UUID) error {
	return s.writePersonFact(ctx, "", nil, &id)
}

func (s *DB) writePersonFact(ctx context.Context, code string, days *int, forget *uuid.UUID) error {
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	today := time.Now().In(loc).Format(isoDate)
	if forget != nil {
		err = s.forgetPersonFactTx(ctx, tx, today, *forget)
	} else {
		err = s.addPersonFactTx(ctx, tx, today, code, days, "web", "")
	}
	if err != nil {
		return err
	}
	return s.commitBriefingWrite(ctx, tx)
}

func (s *DB) forgetPersonFactTx(ctx context.Context, tx pgx.Tx, today string, id uuid.UUID) error {
	if err := s.MarkCacheDirtyTx(ctx, tx, []string{today}); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE person_facts SET status='forgotten',ended_at=now() WHERE id=$2 AND `+activePersonFact, today, id)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *DB) addPersonFactTx(ctx context.Context, tx pgx.Tx, today, code string, days *int, source, renewID string) error {
	var option PersonFactOption
	for _, o := range PersonFactOptions("en") {
		if o.Code == code {
			option = o
			break
		}
	}
	n := option.DefaultDays
	if days != nil {
		n = *days
	}
	if option.Kind == "" || n < 1 || n > 90 {
		return ErrPersonFactInvalid
	}
	// Lock the journal first so two statements of the same code serialize.
	if err := s.MarkCacheDirtyTx(ctx, tx, []string{today}); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE person_facts SET ended_at=now(),
		status=CASE WHEN expires_on < $1::text::date THEN 'expired' ELSE 'replaced' END
		WHERE status='active' AND code=$2 AND ($3::text='' OR (id::text=$3 AND expires_on=$1::text::date))`, today, code, renewID)
	if err != nil {
		return err
	}
	if renewID != "" {
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows // The original fact was forgotten or replaced.
		}
		n++ // Extend from tomorrow, keeping today covered.
	}
	_, err = tx.Exec(ctx, `INSERT INTO person_facts(kind, code, status, source, starts_on, expires_on)
		VALUES ($1,$2,'active',$3,$4::text::date,$4::text::date + ($5::int - 1))`, option.Kind, code, source, today, n)
	return err
}

const (
	PersonFactQuestion = "person_facts"
	PersonFactRenew    = "person_fact_renew_"
	personFactAsked    = "_person_fact_question_asked"
)

// The morning follow-up already checked the wake and check-in gates. A renewal
// takes the last available day, while the introductory question can wait.
func (s *DB) PublishPersonFactPrompt(ctx context.Context, now time.Time) (bool, error) {
	if !IsContextPromptsEnabled(s) || now.Hour() < 5 || now.Hour() >= 20 {
		return false, nil
	}
	day := now.Format(isoDate)
	pending, err := s.ListPendingInboxPrompts(ctx, day, now, InboxContractV2)
	if err != nil || len(pending) > 0 {
		return false, err
	}
	reason := PersonFactQuestion
	allowed := []string{"nothing", "leg", "back", "arm", "cold"}
	meta := map[string]any{}
	var id, code string
	err = s.pool.QueryRow(ctx, `SELECT id::text,code FROM person_facts
		WHERE status='active' AND expires_on=$1::text::date ORDER BY created_at, id LIMIT 1`, day).Scan(&id, &code)
	switch {
	case err == nil:
		reason = PersonFactRenew + code
		allowed = []string{"yes", "no"}
		meta["fact_id"] = id
	case errors.Is(err, pgx.ErrNoRows):
		asked, err := s.GetSettingStrictContext(ctx, personFactAsked)
		if err != nil || asked != "" {
			return false, err
		}
	default:
		return false, err
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	_, _, created, err := s.publishContextPrompt(ctx, day, day, now, midnight, reason, "person_facts_v1", allowed, meta)
	return created, err
}
