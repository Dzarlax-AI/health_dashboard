package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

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

// Coherence selects the morning capacity before the daily fallback is calculated.
func (s *DB) computeBriefingSQL(ctx context.Context, d *health.RawMetrics, lang string, projection *health.ReadinessProjection) (*health.BriefingResponse, error) {
	// The ordinary briefing renders the results the grid pass stored for its
	// date (grid rule 7); without them it evaluates the same macros.
	if b := storedBriefingFrom(ctx, d.LastDate); b != nil {
		return b.render(d, lang, projection), nil
	}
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
	resp.EnergyBank = energyBankBase(resp, d)
	return resp, nil
}

// energyBankBase is the frame of the briefing's Energy bank (grid rule 6;
// model A, the per-read formula 4 bank, is retired). The bank exists when the
// morning basis does, the rule formula 4 had: a positive readiness and a
// measured last night. Every number is stored: the readers fill capacity,
// current, drain, flags and verdict from the newest energy snapshot of the day
// (and drop the frame without one), strain from the grid load and stress from
// the grid night stress (attachBriefingDaySignals). The HRV z is the night z
// the readiness night reader stored. Strain and stress stay 0 where the grid
// has no value for the day: formula 4 also had 0 there (no steps, no kcal, no
// night z), and the released iOS app decodes both as required integers.
func energyBankBase(resp *health.BriefingResponse, d *health.RawMetrics) *health.EnergyBank {
	if resp.ReadinessScore <= 0 || len(lastNightSleep(d)) == 0 {
		return nil
	}
	e := &health.EnergyBank{Capacity: resp.ReadinessScore, HRVZAbsent: true}
	if d.EnergyNight != nil && d.EnergyNight.HRVZ != nil {
		e.HRVZRaw, e.HRVZAbsent = *d.EnergyNight.HRVZ, false
	}
	return e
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
	return s.applySnapshotGuidanceLazy(ctx, resp, func() health.VerdictBands { return bands }, ls)
}

// applySnapshotGuidanceLazy is applySnapshotGuidanceSQL with the bands asked
// for only when the grid has no verdict for the day (stage 6b): the stored
// grid_daily_verdict row carries its own bands, so the common read never
// scans the snapshot history for them.
func (s *DB) applySnapshotGuidanceLazy(ctx context.Context, resp *health.BriefingResponse, bandsFor func() health.VerdictBands, ls health.LangStrings) error {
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
	bands := bandsFor()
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
