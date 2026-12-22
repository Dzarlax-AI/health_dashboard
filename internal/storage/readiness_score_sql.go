package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5/pgconn"
)

// Arrays retain the exact order supplied by the history, warm, cold or
// projected-sleep reader. Evidence is dated independently by the morning reader.
type readinessScoreInput struct {
	Date                                 string
	HRV, RHR, Sleep                      []float64
	HRVPresent, RHRPresent, SleepPresent bool
	LowQuality, Provisional              bool
	Samples                              int
	Illness                              string
	// Raw inputs of headline_v1 (formula 4): calendar-aligned series newest
	// first, nil = no data, and the LastDate night's awake hours. Only the
	// morning reader carries them; the receipt hash covers them.
	HeadlineRHR, HeadlineHRV, HeadlineSleep []*float64 `json:",omitempty"`
	HeadlineAwake                           *float64   `json:",omitempty"`

	// Formula 5 (night window). NightMode selects the formula 5 receipt: the
	// effective object then carries NightHR/NightHRV (one cohort, newest first,
	// at most 30 calendar days D-29..D) and NightHRVQuality instead of the
	// HRV/RHR day arrays and their presence, provisional and samples fields.
	NightMode       bool                `json:"-"`
	NightHR         []health.NightValue `json:",omitempty"`
	NightHRV        []health.NightValue `json:",omitempty"`
	NightHRVQuality string              `json:",omitempty"`
	// SleepSource is the device Sleep and HeadlineSleep were read from (formula 9).
	SleepSource string `json:",omitempty"`
	// LatestNightHR / LatestNightHRV are display-only (the explanation shows them when a night is
	// missing); they are not part of the receipt.
	LatestNightHR, LatestNightHRV *health.LatestNight `json:"-"`
}

// legacyReadinessFormula is the formula of the day-series input (HRV/RHR arrays) the Go
// evaluator still computes for captured receipts and unit tests; ScoreVersion is the night formula.
const legacyReadinessFormula = 4

// readinessFormula is the formula version the inputs of one batch are evaluated and published under.
func readinessFormula(inputs []readinessScoreInput) int {
	if len(inputs) > 0 && inputs[0].NightMode {
		return ScoreVersion
	}
	return legacyReadinessFormula
}

// nightReceipt is the effective object of formula 5: Date, NightHR, NightHRV, NightHRVQuality, Sleep,
// SleepPresent, LowQuality, Illness and the raw inputs of headline_v2 that are not already in the receipt: the
// calendar-aligned sleep series and the awake hours (heart rate and HRV are NightHR and NightHRV).
type nightReceipt struct {
	Date            string
	NightHR         []health.NightValue
	NightHRV        []health.NightValue
	NightHRVQuality string
	Sleep           []float64
	SleepPresent    bool
	SleepSource     string `json:",omitempty"`
	LowQuality      bool
	Illness         string
	HeadlineSleep   []*float64 `json:",omitempty"`
	HeadlineAwake   *float64   `json:",omitempty"`
}

// MarshalJSON writes the formula 5 receipt for night inputs and the unchanged formula 4 shape otherwise.
func (i readinessScoreInput) MarshalJSON() ([]byte, error) {
	if !i.NightMode {
		type legacy readinessScoreInput
		return json.Marshal(legacy(i))
	}
	r := nightReceipt{Date: i.Date, NightHR: i.NightHR, NightHRV: i.NightHRV, NightHRVQuality: i.NightHRVQuality,
		Sleep: i.Sleep, SleepPresent: i.SleepPresent, SleepSource: i.SleepSource, LowQuality: i.LowQuality, Illness: i.Illness,
		HeadlineSleep: i.HeadlineSleep, HeadlineAwake: i.HeadlineAwake}
	if r.NightHR == nil {
		r.NightHR = []health.NightValue{}
	}
	if r.NightHRV == nil {
		r.NightHRV = []health.NightValue{}
	}
	return json.Marshal(r)
}

// UnmarshalJSON reads both shapes; a NightHR key marks formula 5.
func (i *readinessScoreInput) UnmarshalJSON(b []byte) error {
	type legacy readinessScoreInput
	var l legacy
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return err
	}
	*i = readinessScoreInput(l)
	_, i.NightMode = keys["NightHR"]
	return nil
}

// readinessScoresSQL is the Go evaluator of readiness formula 4: headline_v1 on
// the receipt's headline inputs, then readiness_score_v4. The v3 evaluator is the
// readiness_score_v1 macro, kept for receipts captured under formula 3.
var readinessScoresSQL = `with raw_inputs as (
	select "Date" as target_date, "Date" as case_id, ''::text as profile, $2::text as reader,
	"HRV" as hrv, "RHR" as rhr, "Sleep" as sleep, "HRVPresent" as hrv_present,
	"RHRPresent" as rhr_present, "SleepPresent" as sleep_present,
	"LowQuality" as low_sleep_quality, "Provisional" as hrv_provisional,
	"Samples" as hrv_samples, "Illness" as illness,
	"HeadlineRHR" as h_rhr, "HeadlineHRV" as h_hrv, "HeadlineSleep" as h_sleep, "HeadlineAwake" as h_awake,
	true as captured
	from jsonb_to_recordset($1::jsonb) as i("Date" text, "HRV" float8[], "RHR" float8[], "Sleep" float8[],
		"HRVPresent" bool, "RHRPresent" bool, "SleepPresent" bool, "LowQuality" bool,
		"Provisional" bool, "Samples" int, "Illness" text,
		"HeadlineRHR" float8[], "HeadlineHRV" float8[], "HeadlineSleep" float8[], "HeadlineAwake" float8)
), headlines as (
	` + dbtmetrics.ReadinessHeadlineV4SQL("raw_inputs") + `
), inputs as (
	select r.*, h.headline from raw_inputs r join headlines h using (case_id)
), eligibility as (
	` + dbtmetrics.ReadinessEffectiveEligibilitySQL("inputs") + `
), hrv_scores as (` + dbtmetrics.ReadinessHRVMathSQL("eligibility") + `),
captures as (select *, weighted_z as hrv_weighted_z, component_weight as hrv_weight, skip_reason as hrv_reason from hrv_scores),
scores as (` + dbtmetrics.ReadinessScoreV4SQL("captures") + `)
`

// readinessNightScoresSQL is the Go evaluator of a night formula: the headline macro on the receipt's night
// series and headline inputs, then the score macro on the night series. The columns are those of the formula
// 5 receipt shape (formulas 5 to 7 share it); the macro text is the one the worker model and the semantic
// reader compile.
func readinessNightScoresSQL(headline, score func(string) string) string {
	return `with raw_inputs as (
	select "Date" as target_date, "Date" as case_id, ''::text as profile, $2::text as reader,
	"NightHR" as night_hr, "NightHRV" as night_hrv, "NightHRVQuality" as night_hrv_quality,
	"Sleep" as sleep, "SleepPresent" as sleep_present,
	"LowQuality" as low_sleep_quality,
	"Illness" as illness,
	"HeadlineSleep" as h_sleep, "HeadlineAwake" as h_awake,
	true as captured
	from jsonb_to_recordset($1::jsonb) as i("Date" text, "NightHR" jsonb, "NightHRV" jsonb, "NightHRVQuality" text,
		"Sleep" float8[], "SleepPresent" bool, "LowQuality" bool, "Illness" text,
		"HeadlineSleep" float8[], "HeadlineAwake" float8)
), headlines as (
	` + headline("raw_inputs") + `
), inputs as (
	select r.case_id, r.profile, r.target_date, r.reader, r.night_hr, r.night_hrv, r.night_hrv_quality, r.sleep,
	       r.sleep_present, r.low_sleep_quality, r.illness, h.headline, r.captured
	from raw_inputs r join headlines h using (case_id)
), scores as (` + score("inputs") + `)
`
}

// readinessScoresV6SQL evaluates readiness formula 6 (formula 5 on the ln HRV scale: headline_v2, then
// readiness_score_v6). The backend no longer writes formula 6; tests keep it to pin the formula 6 replay.
var readinessScoresV6SQL = readinessNightScoresSQL(dbtmetrics.ReadinessHeadlineV5SQL, dbtmetrics.ReadinessScoreV6SQL)

// readinessScoresV7SQL evaluates readiness formula 7: headline_v3, then
// readiness_score_v7 (formula 6 with the heart-rate spread floor of the shared night baseline, baseline
// freshness and value > 0 on both night channels).
var readinessScoresV7SQL = readinessNightScoresSQL(dbtmetrics.ReadinessHeadlineV6SQL, dbtmetrics.ReadinessScoreV7SQL)

// readinessScoresV8SQL is the Go evaluator of readiness formula 8 (ScoreVersion 8): headline_v3, then
// readiness_score_v8 (formula 7 without the long-sleep penalty and with today's night counted once in the sleep z,
// science audit stage 7). Formula 9 is the same arithmetic on the nights of one device, so it is evaluated here too.
var readinessScoresV8SQL = readinessNightScoresSQL(dbtmetrics.ReadinessHeadlineV6SQL, dbtmetrics.ReadinessScoreV8SQL)

func readinessScoresSQLFor(inputs []readinessScoreInput) string {
	if readinessFormula(inputs) == legacyReadinessFormula {
		return readinessScoresSQL
	}
	return readinessScoresV8SQL
}

const readinessResultSQL = ` select target_date,raw_score,display_score,coalesce(confidence,''),coalesce(cap_reason,''),
	status,present_weight,coalesce(components_present,'{}') from scores order by target_date`

// readinessResultJSON is the published result of one scored row (alias s). Go
// journals it and the worker model publishes it; both must build the same object.
const readinessResultJSON = `jsonb_build_object('RawScore',s.raw_score,'DisplayScore',s.display_score,
            'Confidence',coalesce(s.confidence,''),'CapReason',coalesce(s.cap_reason,''),
            'Status',s.status,'PresentWeight',s.present_weight,'Components',to_jsonb(coalesce(s.components_present,'{}'::text[])))`

const readinessDecisionPackets = `, decision_packets as (
    select 'readiness'::text as metric, $2||'/'||s.target_date as decision_key, $3::int as formula_version,
        jsonb_build_object('reader',$2,'effective',e.input) as inputs,
        ` + readinessResultJSON + ` as result
    from scores s join jsonb_array_elements($1::jsonb) e(input) on e.input->>'Date'=s.target_date
)`

// readinessProjectionRow scans the nullable columns of one scored row.
type readinessProjectionRow struct {
	raw, display *int
	confidence   string
	capReason    string
	status       *string
	weight       *float64
	components   []string
}

func (r readinessProjectionRow) projection() health.ReadinessProjection {
	p := health.ReadinessProjection{Confidence: r.confidence, CapReason: r.capReason, ComponentsPresent: r.components}
	if r.raw != nil {
		p.RawScore = *r.raw
	}
	if r.display != nil {
		p.DisplayScore = *r.display
	}
	if r.status != nil {
		p.Status = *r.status
	}
	if r.weight != nil {
		p.PresentWeight = *r.weight
	}
	return p
}

// ReadinessProvenance values name the path that answered a readiness read.
const (
	ProvenanceGo  = "go"
	ProvenanceDBT = "dbt"
)

func (s *DB) readReadinessScores(ctx context.Context, reader string, inputs []readinessScoreInput) ([]health.ReadinessProjection, error) {
	scores, _, err := s.readReadinessScoresSource(ctx, reader, inputs)
	return scores, err
}

// readReadinessScoresSource also reports whether published dbt decisions
// answered the whole batch ("dbt") or the Go evaluator did ("go").
// Dates are unique and ascending. A history window requires only one query.
func (s *DB) readReadinessScoresSource(ctx context.Context, reader string, inputs []readinessScoreInput) ([]health.ReadinessProjection, string, error) {
	return s.readReadinessScoresSourceMode(ctx, reader, inputs, false)
}

// readReadinessScoresSourceMode is readReadinessScoresSource; strict returns a
// failed receipt capture as an error instead of falling back to an uncaptured
// evaluation of the whole batch.
func (s *DB) readReadinessScoresSourceMode(ctx context.Context, reader string, inputs []readinessScoreInput, strict bool) ([]health.ReadinessProjection, string, error) {
	if len(inputs) == 0 {
		return nil, "", nil
	}
	payload, err := json.Marshal(inputs)
	if err != nil {
		return nil, "", err
	}
	if s.profileGraphSchema == "" {
		published, ok, err := s.publishedReadinessScores(ctx, reader, payload, len(inputs), readinessFormula(inputs))
		if err != nil {
			return nil, "", err
		}
		if ok {
			return published, ProvenanceDBT, nil
		}
	}
	scores, err := s.evaluateReadinessMisses(ctx, reader, inputs, strict)
	return scores, ProvenanceGo, err
}

// evaluateReadinessMisses evaluates inputs with the Go evaluator under the
// decision journal, without looking at publications. Callers that already know
// which dates are unpublished use it so no second lookup can swallow an error.
func (s *DB) evaluateReadinessMisses(ctx context.Context, reader string, inputs []readinessScoreInput, strict bool) ([]health.ReadinessProjection, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	return withDecisionJournalMode(ctx, s, strict, func(db *DB, journal bool) ([]health.ReadinessProjection, error) {
		return db.evaluateReadinessScores(ctx, reader, inputs, payload, journal)
	})
}

// publicationLookupFatal reports the lookup errors that must reach the caller
// instead of being treated as "not published": a spent context, a confirmed
// rollback, or a savepoint/commit marker. Other lookup errors keep the historical
// behaviour of the live readers (evaluate locally).
func (s *DB) publicationLookupFatal(ctx context.Context, err error) bool {
	return ctx.Err() != nil || propagateUnitError(ctx, err, s.inMaintenanceUnit())
}

// publicationDecodeError marks a row of a publication that cannot be decoded
// (a NULL or mistyped field); with PostgreSQL data exceptions (class 22) it is
// the only kind of lookup failure the per-date fallback may absorb.
type publicationDecodeError struct{ err error }

func (e *publicationDecodeError) Error() string {
	return "decode published readiness: " + e.err.Error()
}
func (e *publicationDecodeError) Unwrap() error { return e.err }

func publicationMalformed(err error) bool {
	// A decode or class-22 error combined with a savepoint failure (for example a
	// failed rollback after it) is not a malformed publication: fatal first.
	if maintenanceFatalMarker(err) {
		return false
	}
	var decode *publicationDecodeError
	if errors.As(err, &decode) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && len(pgErr.Code) == 5 && pgErr.Code[:2] == "22"
}

// A history request uses one snapshot for the entire batch. An absent receipt,
// including a late input revision, keeps the ordinary evaluator on the same request.
func (s *DB) publishedReadinessScores(ctx context.Context, reader string, payload []byte, count, formula int) ([]health.ReadinessProjection, bool, error) {
	const query = `select (r.result->>'RawScore')::int,(r.result->>'DisplayScore')::int,
        r.result->>'Confidence',r.result->>'CapReason',r.result->>'Status',(r.result->>'PresentWeight')::float8,
        array(select jsonb_array_elements_text(coalesce(r.result->'Components','[]'::jsonb))) from jsonb_array_elements($1::jsonb) with ordinality e(input,ord)
        join hdbt_decision_results r on r.metric='readiness'
          and r.decision_key=$2||'/'||(e.input->>'Date') and r.formula_version=$3::integer
          and r.input_hash=encode(sha256(convert_to(jsonb_build_array($3::integer,
              jsonb_build_object('reader',$2::text,'effective',e.input))::text,'UTF8')),'hex')
        where ` + decisionPublishedReadPredicate + ` order by e.ord`
	scores, found, err := withPublishedDecision(ctx, s, func(db *DB) ([]health.ReadinessProjection, bool, error) {
		rows, err := db.pool.Query(ctx, query, json.RawMessage(payload), reader, formula)
		if err != nil {
			return nil, false, err
		}
		defer rows.Close()
		var scores []health.ReadinessProjection
		for rows.Next() {
			var row readinessProjectionRow
			if err := rows.Scan(&row.raw, &row.display, &row.confidence, &row.capReason, &row.status, &row.weight, &row.components); err != nil {
				return nil, false, err
			}
			scores = append(scores, row.projection())
		}
		return scores, len(scores) == count, rows.Err()
	})
	if err != nil && s.publicationLookupFatal(ctx, err) {
		return nil, false, err
	}
	return scores, found && err == nil, nil
}

func (s *DB) evaluateReadinessScores(ctx context.Context, reader string, inputs []readinessScoreInput, payload []byte, journal bool) ([]health.ReadinessProjection, error) {
	query := readinessScoresSQLFor(inputs)
	args := []any{json.RawMessage(payload), reader}
	memo := ""
	if len(inputs) == 1 && !journal && inputs[0].NightMode && len(inputs[0].NightHR) == 0 && len(inputs[0].NightHRV) == 0 {
		// No dated observation: the score does not depend on the date.
		undated := inputs[0]
		undated.Date = ""
		memo = evalMemoKey("readiness", reader, undated)
		if p, ok := gridEvalMemoGet[health.ReadinessProjection](ctx, s, memo); ok {
			p.ComponentsPresent = append([]string(nil), p.ComponentsPresent...)
			return []health.ReadinessProjection{p}, nil
		}
	}
	if journal {
		query += readinessDecisionPackets + decisionJournalInsertSQL
		args = append(args, readinessFormula(inputs))
	}
	rows, err := s.pool.Query(ctx, query+readinessResultSQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := make([]health.ReadinessProjection, 0, len(inputs))
	for rows.Next() {
		var date string
		var row readinessProjectionRow
		if err := rows.Scan(&date, &row.raw, &row.display, &row.confidence, &row.capReason, &row.status, &row.weight, &row.components); err != nil {
			return nil, err
		}
		p := row.projection()
		if len(scores) >= len(inputs) || date != inputs[len(scores)].Date {
			return nil, fmt.Errorf("unexpected readiness date %q", date)
		}
		scores = append(scores, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(scores) != len(inputs) {
		return nil, fmt.Errorf("readiness returned %d of %d dates", len(scores), len(inputs))
	}
	if packet, _ := ctx.Value(localReadinessCaptureKey{}).(*LocalReadinessDecision); packet != nil && s.profileGraphSchema != "" && len(inputs) == 1 {
		packet.Input = inputs[0]
		packet.Result = scores[0]
	}
	if memo != "" {
		gridEvalMemoPut(ctx, s, memo, scores[0])
	}
	return scores, nil
}

func morningReadinessInput(d *health.RawMetrics) readinessScoreInput {
	i := readinessScoreInput{Date: d.LastDate, HRV: d.HRV, RHR: d.RHR, Sleep: d.Sleep, HRVPresent: true, RHRPresent: true, SleepPresent: true}
	// The raw inputs of headline_v1: the evaluation derives the headline cap from them.
	h := health.HeadlineSeriesInputs(*d)
	i.HeadlineRHR, i.HeadlineHRV, i.HeadlineSleep, i.HeadlineAwake = h.RHR, h.HRV, h.Sleep, h.Awake
	if e := d.ReadinessEvidence; e != nil {
		i.HRVPresent, i.RHRPresent, i.SleepPresent = e.HRV.Present, e.RHR.Present, e.SleepDuration.Present
		// The legacy quality evidence is deep-stage share. Keep the field
		// for receipt replay, but never use it as a new morning penalty.
		i.LowQuality = !d.NightWindow && e.SleepQuality.Present && e.SleepQuality.Confidence == health.ReadinessConfidenceLow
		i.Provisional = e.HRV.Confidence == health.ReadinessConfidenceProvisional
		i.Samples = e.HRV.SampleCount
		i.Illness = e.IllnessConfidence
	}
	if d.NightWindow {
		// Formula 5: night series instead of the day series. The HRV/RHR day arrays,
		// their presence flags and the provisional/samples fields are not part of the receipt.
		i.NightMode, i.NightHR, i.NightHRV, i.NightHRVQuality = true, d.NightHR, d.NightHRV, d.NightHRVQuality
		i.LatestNightHR, i.LatestNightHRV = d.LatestNightHR, d.LatestNightHRV
		i.HRV, i.RHR, i.HRVPresent, i.RHRPresent, i.Provisional, i.Samples = nil, nil, false, false, false, 0
		// headline_v2 reads the night series and the sleep series; the day heart rate and HRV are not inputs.
		i.HeadlineRHR, i.HeadlineHRV = nil, nil
		if sleep := d.DeviceSleep; sleep != nil {
			i.Sleep, i.SleepPresent, i.SleepSource = presentValues(sleep.Nights), len(sleep.Nights) > 0, sleep.Source
		}
	}
	return i
}

func (s *DB) morningReadinessProjection(ctx context.Context, d *health.RawMetrics) (health.ReadinessProjection, error) {
	projection, _, err := s.morningReadinessProjectionSource(ctx, d)
	return projection, err
}

func (s *DB) morningReadinessProjectionSource(ctx context.Context, d *health.RawMetrics) (health.ReadinessProjection, string, error) {
	scores, source, err := s.readReadinessScoresSource(ctx, "morning", []readinessScoreInput{morningReadinessInput(d)})
	if err != nil {
		return health.ReadinessProjection{}, "", err
	}
	return scores[0], source, nil
}

// publishedReadinessScoresByDate returns the published dbt result of every date
// of the batch that has one. If the batch lookup fails (a malformed publication
// fails the cast or the scan for the whole statement), the dates are resolved
// one by one, so valid neighbours keep their published scores and only the
// malformed date is evaluated, as a per-date lookup would have it. A lookup that
// fails for a single date answers no result for it.
//
// The fallback is only for decode and cast errors. A confirmed rollback
// (40001/40P01) or a context error is returned to the caller, so the unit that
// owns the transaction can release the gate and retry smaller instead of going
// on under a deadline that is already spent; this holds for the single-date
// lookups too.
func (s *DB) publishedReadinessScoresByDate(ctx context.Context, reader string, payload []byte, formula int) (map[string]health.ReadinessProjection, error) {
	// Only an explicit cast/decode failure may fall back to per-date lookups;
	// every other error (a missing privilege, a rollback, a deadline, a broken
	// savepoint) goes to the caller.
	// maintenanceMustPropagate comes first so a marker, a confirmed rollback or a
	// spent context can never be read as malformed, at the batch lookup and at
	// each single-date lookup alike.
	propagate := func(err error) bool {
		return propagateUnitError(ctx, err, s.inMaintenanceUnit()) || !publicationMalformed(err)
	}
	hits, err := s.publishedReadinessBatch(ctx, reader, payload, formula)
	if err == nil {
		return hits, nil
	}
	if propagate(err) {
		return nil, err
	}
	out := map[string]health.ReadinessProjection{}
	var items []json.RawMessage
	if json.Unmarshal(payload, &items) != nil {
		return out, nil
	}
	for _, item := range items {
		one, err := s.publishedReadinessBatch(ctx, reader, append(append([]byte{'['}, item...), ']'), formula)
		if err != nil {
			if propagate(err) {
				return nil, err
			}
			continue
		}
		for d, p := range one {
			out[d] = p
		}
	}
	return out, nil
}

func (s *DB) publishedReadinessBatch(ctx context.Context, reader string, payload []byte, formula int) (map[string]health.ReadinessProjection, error) {
	const query = `select e.input->>'Date',(r.result->>'RawScore')::int,(r.result->>'DisplayScore')::int,
        r.result->>'Confidence',r.result->>'CapReason',r.result->>'Status',(r.result->>'PresentWeight')::float8,
        array(select jsonb_array_elements_text(coalesce(r.result->'Components','[]'::jsonb))) from jsonb_array_elements($1::jsonb) with ordinality e(input,ord)
        join hdbt_decision_results r on r.metric='readiness'
          and r.decision_key=$2||'/'||(e.input->>'Date') and r.formula_version=$3::integer
          and r.input_hash=encode(sha256(convert_to(jsonb_build_array($3::integer,
              jsonb_build_object('reader',$2::text,'effective',e.input))::text,'UTF8')),'hex')
        where ` + decisionPublishedReadPredicate + ` order by e.ord`
	hits, _, err := withPublishedDecision(ctx, s, func(db *DB) (map[string]health.ReadinessProjection, bool, error) {
		rows, err := db.pool.Query(ctx, query, json.RawMessage(payload), reader, formula)
		if err != nil {
			return nil, false, err
		}
		defer rows.Close()
		out := map[string]health.ReadinessProjection{}
		for rows.Next() {
			var date string
			var row readinessProjectionRow
			if err := rows.Scan(&date, &row.raw, &row.display, &row.confidence, &row.capReason, &row.status, &row.weight, &row.components); err != nil {
				return nil, false, &publicationDecodeError{err}
			}
			out[date] = row.projection()
		}
		return out, true, rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if hits == nil {
		hits = map[string]health.ReadinessProjection{}
	}
	return hits, nil
}
