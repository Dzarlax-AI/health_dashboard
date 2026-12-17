package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

const legacyBankInputsSQL = `with selected as (select ''::text as profile, ''::text as capture_id,
	$1::integer as readiness,$2::text as headline,$3::float8[] as sleep,$4::float8[] as hrv,$5::float8[] as rhr,
	$6::float8 as steps,$7::float8 as usual_steps,$8::float8 as kcal,$9::float8 as usual_kcal,
	$10::float8 as hrv_z_in,$11::float8 as rhr_z_in,$12::float8 as rhr_base_in),
`

var legacyBankSQL = legacyBankInputsSQL + `legacy as (` + dbtmetrics.EnergyLegacyFormula4SQL("selected") + `)
`

// lastNightSleep is the sleep array of formula 3 aligned to the wake date: d.Sleep keeps only positive
// values, so its first element can be an older night. Without a measured night on d.LastDate the array
// is empty and the fallback is unavailable (no verdict from an earlier night).
func lastNightSleep(d *health.RawMetrics) []float64 {
	for _, day := range d.Daily {
		if day.Date == d.LastDate && day.Sleep != nil && *day.Sleep > 0 && len(d.Sleep) > 0 && d.Sleep[0] == *day.Sleep {
			return d.Sleep
		}
	}
	return []float64{}
}

// Earlier receipts keep their original verdicts through the versioned dbt model.
const energyLegacyFormulaVersion = 4

const legacyBankSelectSQL = `select capacity,current,drained,strain,stress,hrv_z,rhr_base,verdict,reason from legacy where state='available'`

// Coherence selects the morning capacity before the daily fallback is calculated.
func (s *DB) computeBriefingSQL(ctx context.Context, d *health.RawMetrics, lang string, projection *health.ReadinessProjection) (*health.BriefingResponse, error) {
	headline, err := s.headlineSQL(ctx, *d, health.GetStrings(lang))
	if err != nil {
		return nil, err
	}
	headlineKey := ""
	if headline != nil {
		headlineKey = headline.Key
	}
	trends, weekly, quality, sections, err := s.briefingMetrics(ctx, d, headlineKey)
	if err != nil {
		return nil, err
	}
	resp := health.RenderBriefing(*d, lang, projection, trends, weekly, quality, sections, headline)
	e := health.EnergyBank{}
	var reason string
	var hrvZ, rhrBase *float64
	var night health.EnergyNightVitals
	if d.EnergyNight != nil {
		night = *d.EnergyNight
	}
	available, err := withDecisionJournal(ctx, s, func(db *DB, journal bool) (bool, error) {
		query := legacyBankSQL
		args := []any{resp.ReadinessScore, headlineKey, lastNightSleep(d), d.HRV, d.RHR, d.StepsToday, d.StepsChronic28d, d.ActiveEnergyToday, d.ActiveEnergyChronic28d,
			night.HRVZ, night.RHRZ, night.RHRBase}
		if journal && d.LastDate != "" {
			query += `, decision_packets as (
                select 'energy_legacy'::text as metric,$13::text as decision_key,` + fmt.Sprint(energyLegacyFormulaVersion) + ` as formula_version,
                    to_jsonb(i)-'profile'-'capture_id' as inputs,to_jsonb(l)-'profile'-'capture_id' as result
                from selected i cross join legacy l where l.state='available'
            )` + decisionJournalInsertSQL
			args = append(args, d.LastDate)
		}
		err := db.pool.QueryRow(ctx, query+" "+legacyBankSelectSQL, args...).Scan(
			&e.Capacity, &e.Current, &e.DrainSoFar, &e.Strain, &e.Stress, &hrvZ, &rhrBase, &e.ActionVerdict, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	})
	if err == nil && !available {
		return resp, nil
	}
	if err != nil {
		return nil, err
	}
	if hrvZ != nil {
		e.HRVZRaw = *hrvZ
	} else {
		e.HRVZAbsent = true
	}
	// The legacy bank has no snapshot; its band still comes from the
	// energy_display_v1 macro, never from Go thresholds.
	display, err := s.evaluateEnergyDisplay(ctx, e.Current, 0, false)
	if err != nil {
		return nil, err
	}
	if display.Band != nil {
		e.DisplayBand = *display.Band
	}
	ls := health.GetStrings(lang)
	e.VerdictReason = energyReasonText(ls, reason, e.HRVZRaw, e.Stress, e.Strain)
	e.LoadInputs = &health.EnergyLoadInputs{
		Date: d.LastDate, Steps: d.StepsToday, UsualSteps: d.StepsChronic28d,
		Kcal: d.ActiveEnergyToday, UsualKcal: d.ActiveEnergyChronic28d,
		HRVZ: hrvZ, RHRZ: night.RHRZ,
	}
	e.Components = []health.EnergyBankComponent{
		{Name: "morning_capacity", Value: e.Capacity, Note: fmt.Sprintf(ls["energy_note_capacity"], health.FormatHoursLS(d.Sleep[0], ls))},
		{Name: "activity_load", Value: e.Strain, Note: fmt.Sprintf("steps %.0f vs 28d avg %.0f, kcal %.0f vs %.0f", d.StepsToday, d.StepsChronic28d, d.ActiveEnergyToday, d.ActiveEnergyChronic28d)},
		{Name: "autonomic_stress", Value: e.Stress, Note: autonomicStressNote(hrvZ, night.RHRZ)},
	}
	resp.EnergyBank = &e
	return resp, nil
}

// autonomicStressNote describes the night z behind the stress component; an absent z is omitted, never
// shown as 0.
func autonomicStressNote(hrvZ, rhrZ *float64) string {
	parts := []string{}
	if hrvZ != nil {
		parts = append(parts, fmt.Sprintf("night HRV %+.1f SD", *hrvZ))
	}
	if rhrZ != nil {
		parts = append(parts, fmt.Sprintf("night HR %+.1f SD", *rhrZ))
	}
	if len(parts) == 0 {
		return "night vitals unavailable"
	}
	return strings.Join(parts, ", ")
}

func energyReasonText(ls health.LangStrings, reason string, z float64, stress, strain int) string {
	t := ls["energy_reason_"+reason]
	switch reason {
	case "acwr_spike":
		return fmt.Sprintf(t, float64(strain))
	default:
		return t
	}
}

var guidanceSQL = `with selected as (select ''::text as profile,''::text as capture_id,''::text as mode,
	0 as latest_days,0 as compatible_days,0 as used_days,$1::float8 as hrv_z,$2::int as display_bank,
	$3::float8[] as thresholds,coalesce($4::text[],'{}') as flags,$5::text as confidence,$6::text as pattern),
guidance as (` + dbtmetrics.EnergyGuidanceSQL("selected") + `)
select verdict,reason,rebound from guidance`

// Morning bands retain scale 2. A single HRV value cannot change the advice.
var guidanceV2SQL = `with selected as (select ''::text as profile,''::text as capture_id,''::text as mode,
	0 as latest_days,0 as compatible_days,0 as used_days,$1::float8 as hrv_z,$2::int as morning_capacity,
	$3::float8[] as thresholds,coalesce($4::text[],'{}') as flags,$5::text as confidence,$6::text as pattern),
guidance as (` + dbtmetrics.EnergyMorningGuidanceSQL("selected") + `)
select verdict,reason,rebound from guidance`

// energyMorningCapacity is the morning basis of verdict formula 2: the solver's morning_capacity
// of the shown result (revision 6), else the recorded morning level, else the capacity (display +
// drain, the same quantity up to clamping) for an older snapshot.
func energyMorningCapacity(b *health.EnergyBank) int {
	if v, ok := b.SnapshotComponents["morning_capacity"]; ok {
		return int(math.Round(math.Max(0, math.Min(100, v))))
	}
	if b.MorningLevel != nil {
		return *b.MorningLevel
	}
	return b.Capacity
}

func (s *DB) applySnapshotGuidanceSQL(ctx context.Context, resp *health.BriefingResponse, bands health.VerdictBands, ls health.LangStrings) error {
	b := resp.EnergyBank
	var confidence, pattern, verdict, reason string
	if illness := resp.IllnessSuspicion; illness != nil {
		confidence, pattern = illness.Confidence, illness.Pattern
	}
	// Legacy macros still return the retired rebound column for replay.
	var hrvZ *float64 // nil when there is no night HRV z: the bank thresholds alone decide
	if !b.HRVZAbsent {
		hrvZ = &b.HRVZRaw
	}
	if ok, err := s.applyGridVerdict(ctx, resp, confidence, pattern, ls); ok || err != nil {
		return err
	}
	query, basis := guidanceSQL, b.Current
	if bands.Formula >= 2 {
		query, basis = guidanceV2SQL, energyMorningCapacity(b)
	}
	err := s.pool.QueryRow(ctx, query, hrvZ, basis, []float64{float64(bands.Rest), float64(bands.Recovery), float64(bands.PushHard)}, b.Flags, confidence, pattern).Scan(&verdict, &reason, nil)
	if err != nil {
		return err
	}
	b.ActionVerdict = verdict
	b.VerdictReason = energyReasonText(ls, reason, b.HRVZRaw, 0, 0)
	return nil
}

// gridVerdictSQL evaluates the grid verdict (rule 1) of one date with the live
// safety inputs. The hours are limited to the band window of that date.
var gridVerdictSQL = dbtmetrics.GridEnergyVerdictSQL(
	`(select date, local_hour, energy_bank, energy_drain, flags from grid_hourly_composites
	   where date between (($1::date) - 181)::text and $1::text)`,
	`(select $1::text as date, $2::text[] as flags, $3::text as confidence, $4::text as pattern)`) +
	` `

// applyGridVerdict judges the shown bank's day on the unified grid (the stored
// grid_daily_verdict row when there is one): the morning
// capacity of that day and bands from the grid mornings of the 180 days before,
// with the bank's flags and the illness inputs as safety caps (verdict formula
// 2, bands formula 2). It reports false when the grid has no usable morning for
// that day yet (before the first awake hour, a held night) or the read fails:
// the snapshot verdict then stays.
func (s *DB) applyGridVerdict(ctx context.Context, resp *health.BriefingResponse, confidence, pattern string, ls health.LangStrings) (bool, error) {
	b := resp.EnergyBank
	date := resp.Date
	if b.ValueDate != "" {
		date = b.ValueDate
	}
	if date == "" {
		return false, nil
	}
	var verdict, reason string
	// The row the grid pass stored for that day (grid rule 5) is the verdict;
	// without one (the pass has not judged the day yet) the same macro runs
	// with the live safety inputs.
	err := s.pool.QueryRow(ctx, `select verdict, reason from grid_daily_verdict where date = $1`, date).Scan(&verdict, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `select verdict, reason from (`+gridVerdictSQL+`) v where date = $1`,
			date, b.Flags, nullIfEmpty(confidence), nullIfEmpty(pattern)).Scan(&verdict, &reason)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		// The grid is the preferred basis, not a reason to fail the briefing.
		log.Printf("[GRID] energy verdict %s: %v", date, err)
		return false, nil
	}
	b.ActionVerdict = verdict
	b.VerdictReason = energyReasonText(ls, reason, b.HRVZRaw, 0, 0)
	return true, nil
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
