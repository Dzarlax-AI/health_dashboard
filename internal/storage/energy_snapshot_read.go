package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// LatestEnergySnapshot is a read-only projection of the freshest
// energy_snapshots row for a given local date — the value that should
// drive "what's my bank right now?" rendering. Distinct from
// BankResult (compute side) so callers can't accidentally feed a
// half-populated read object back into the writer.
type LatestEnergySnapshot struct {
	Bank           int
	DrainDelta     int
	RestoreDelta   int
	FormulaVersion int
	Flags          []string
	// Components is the stored audit trail of the formula inputs; nil when
	// the row has none (or the snapshot came from another path).
	Components map[string]float64
}

// EnergyHeldValueDate is the date of the last stored Energy value that is not
// itself a held day: the newest snapshot date before `before` whose flags carry
// neither missing_sleep_input nor the stale marker. A day without sleep data
// holds the bank, so its number belongs to that date. Empty when there is none.
func (s *DB) EnergyHeldValueDate(ctx context.Context, before string) (string, error) {
	date, _, err := s.energyHeldSnapshot(ctx, before)
	return date, err
}

// energyHeldSnapshot selects, in one ordered query, the newest qualifying
// snapshot before `before` (neither missing_sleep_input nor the stale marker)
// together with its date, so the value that is published for a date is always a
// row that qualified: a stale evening row of the same day never replaces a valid
// morning one. A nil snapshot with an empty date means there is none.
func (s *DB) energyHeldSnapshot(ctx context.Context, before string) (string, *LatestEnergySnapshot, error) {
	var date string
	var snap LatestEnergySnapshot
	var components []byte
	err := s.pool.QueryRow(ctx, `SELECT date, bank, drain_delta, restore_delta, formula_version, flags, components
		FROM `+s.productArchiveRelation(ctx, "energy_snapshots", "tenant_native_energy_snapshot_v1")+`
		WHERE date < $1
		  AND NOT ('missing_sleep_input'=ANY(flags)) AND NOT ($2=ANY(flags))
		ORDER BY date DESC, formula_version DESC, ts_bucket DESC LIMIT 1`, before, energySnapshotStaleFlag).Scan(
		&date, &snap.Bank, &snap.DrainDelta, &snap.RestoreDelta, &snap.FormulaVersion, &snap.Flags, &components)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	snap.finish(components)
	return date, &snap, s.settleEnergy(ctx, date, &snap)
}

// settleEnergy gives a finished day the energy of the unified grid, the value its
// history bar shows. A snapshot is what was seen at its moment: rows of an earlier
// formula or time zone stay in the table and are never recomputed. Today, and a day the
// grid has no value for, keep the snapshot.
func (s *DB) settleEnergy(ctx context.Context, date string, snap *LatestEnergySnapshot) error {
	if s.profileGraphSchema != "" || date >= s.TodayContext(ctx) {
		return nil
	}
	days, err := s.GridEnergyDays(ctx, date, date)
	if err != nil {
		return fmt.Errorf("energy of a finished day: %w", err)
	}
	if len(days) == 0 || days[0].EOD == snap.Bank {
		return nil
	}
	snap.Bank = days[0].EOD
	if days[0].Drain != nil {
		snap.DrainDelta = *days[0].Drain
	}
	snap.Components = nil // the inputs of another number
	return nil
}

// finish normalizes a scanned snapshot: no nil flags, and the stored audit trail
// when it parses (a malformed trail only drops the optional detail).
func (snap *LatestEnergySnapshot) finish(components []byte) {
	if snap.Flags == nil {
		snap.Flags = []string{}
	}
	if len(components) > 0 {
		var parsed EnergyComponents
		if json.Unmarshal(components, &parsed) == nil {
			snap.Components = parsed
		}
	}
}

// GetLatestEnergySnapshotForDate returns the most recent (by
// ts_bucket, the current formula first) energy_snapshots row, settled for a
// finished day (settleEnergy), whose `date` column matches
// `dateStr` ("YYYY-MM-DD" in the tenant's TZ). Returns nil with no
// error when no row exists for that date — a fresh tenant or a
// recompute that hasn't run yet for today should not surface as a
// hard error to the briefing path; the caller must fall through to
// the legacy EnergyBank instead.
func (s *DB) GetLatestEnergySnapshotForDate(ctx context.Context, dateStr string) (*LatestEnergySnapshot, error) {
	// Restrict the sort to this day. An unbounded timestamp-index walk can scan
	// years of newer snapshots before reaching a historical date.
	row := s.pool.QueryRow(ctx, `
		WITH day AS MATERIALIZED (
			SELECT ts_bucket, bank, drain_delta, restore_delta, formula_version, flags, components
			FROM `+s.productArchiveRelation(ctx, "energy_snapshots", "tenant_native_energy_snapshot_v1")+`
			WHERE date = $1
		)
		SELECT bank, drain_delta, restore_delta, formula_version, flags, components FROM day
		ORDER BY formula_version DESC, ts_bucket DESC LIMIT 1`, dateStr)

	var snap LatestEnergySnapshot
	var components []byte
	if err := row.Scan(&snap.Bank, &snap.DrainDelta, &snap.RestoreDelta,
		&snap.FormulaVersion, &snap.Flags, &components); err != nil {
		// Surface "no row for that date" as nil/nil so callers handle
		// fresh-tenant / not-yet-computed cases without distinguishing
		// it from a real DB error.
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	snap.finish(components)
	if err := s.settleEnergy(ctx, dateStr, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

// PublishedEnergy is the Energy value a screen shows, with the date it belongs
// to. For a bank that is held (flag missing_sleep_input) it is the end-of-day
// snapshot of the last real day (ValueDate), not the rolling bank the briefing
// computed for the briefing day. For any other bank it is the briefing's own
// bank, dated with the briefing day.
type PublishedEnergy struct {
	// Held is true when the value comes from an earlier day's snapshot.
	Held bool
	// ValueDate is the day the number belongs to: the last real day while held,
	// else the briefing date.
	ValueDate  string
	Value      int // the displayed bank, 0-100
	Capacity   int
	DrainSoFar int
	// MorningLevel and FillPct are nil when the snapshot did not record them.
	MorningLevel *int
	FillPct      *int
	DisplayBand  string
	RestoreDelta *int
	// Components is the stored audit trail of the formula inputs, nil when the
	// result carries none.
	Components map[string]float64
	// ActionVerdict and VerdictReason are the guidance of this value.
	ActionVerdict string
	VerdictReason string
}

// ResolvePublishedEnergy reads the published Energy value of a briefing without
// touching it. It returns nil when the briefing has no bank. The held rule is
// the one the released briefing applies: a day without usable sleep input
// holds the bank, and the number then belongs to the newest earlier day whose
// snapshot is not itself held. This is the screen path: any failed read (the
// snapshot, its display, the verdict bands, the guidance) is returned, never
// replaced by a fallback.
func (s *DB) ResolvePublishedEnergy(ctx context.Context, resp *health.BriefingResponse, lang string) (*PublishedEnergy, error) {
	out, err := s.resolvePublishedEnergy(ctx, resp, lang, true)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// resolvePublishedEnergy works on a copy of the bank. Lenient (the released
// briefing) falls back to the default verdict bands when the user's cannot be
// read, and returns a value whose guidance stays the briefing's own when the
// guidance lookup fails; strict returns those errors.
func (s *DB) resolvePublishedEnergy(ctx context.Context, resp *health.BriefingResponse, lang string, strict bool) (*PublishedEnergy, error) {
	if resp == nil || resp.EnergyBank == nil {
		return nil, nil
	}
	work := *resp
	bank := *resp.EnergyBank
	work.EnergyBank = &bank
	held, err := s.holdEnergyFromPublished(ctx, &work, lang, strict)
	out := &PublishedEnergy{
		Held: held, ValueDate: resp.Date,
		Value: bank.Current, Capacity: bank.Capacity, DrainSoFar: bank.DrainSoFar,
		MorningLevel: bank.MorningLevel, FillPct: bank.FillPct, DisplayBand: bank.DisplayBand,
		RestoreDelta: bank.RestoreDelta, Components: bank.SnapshotComponents,
		ActionVerdict: bank.ActionVerdict, VerdictReason: bank.VerdictReason,
	}
	if held {
		out.ValueDate = bank.ValueDate
	}
	return out, err
}

// applyTo writes a held value into the bank, field by field as the released
// briefing always did. A value that is not held changes nothing.
func (p *PublishedEnergy) applyTo(b *health.EnergyBank) {
	if p == nil || !p.Held || b == nil {
		return
	}
	b.ValueDate = p.ValueDate
	b.Current, b.Capacity, b.DrainSoFar = p.Value, p.Capacity, p.DrainSoFar
	b.MorningLevel, b.FillPct = p.MorningLevel, p.FillPct
	b.DisplayBand = p.DisplayBand
	b.RestoreDelta, b.SnapshotComponents = p.RestoreDelta, p.Components
	b.ActionVerdict, b.VerdictReason = p.ActionVerdict, p.VerdictReason
}

// ApplyHeldEnergyValue makes a held Energy bank show the number published for
// the date it is labelled with. A day without usable sleep input (flag
// missing_sleep_input) holds the bank, but the stored bank of that day is
// recomputed by a rolling window and can differ from the value published for the
// last real day, while clients label the number with that day (value_date). So
// the bank, capacity, drain, restore, inputs and the verdict are taken from that
// date's latest (end-of-day) qualifying snapshot, and the day's own flags stay.
// No-op for a bank that is not held or has no earlier real value.
//
// This is the released briefing's lenient form of ResolvePublishedEnergy.
func (s *DB) ApplyHeldEnergyValue(ctx context.Context, resp *health.BriefingResponse, lang string) error {
	published, err := s.resolvePublishedEnergy(ctx, resp, lang, false)
	if published != nil {
		published.applyTo(resp.EnergyBank)
	}
	return err
}

// ApplyPublishedEnergyStrict is ApplyHeldEnergyValue for the screen path: a
// failed read leaves the bank untouched and is returned.
func (s *DB) ApplyPublishedEnergyStrict(ctx context.Context, resp *health.BriefingResponse, lang string) error {
	published, err := s.ResolvePublishedEnergy(ctx, resp, lang)
	if err != nil {
		return err
	}
	if published != nil {
		published.applyTo(resp.EnergyBank)
	}
	return nil
}

// holdEnergyFromPublished is the held-value rule applied in place to resp's
// bank; it reports whether the bank was held and replaced.
func (s *DB) holdEnergyFromPublished(ctx context.Context, resp *health.BriefingResponse, lang string, strict bool) (bool, error) {
	if resp == nil || resp.EnergyBank == nil || resp.Date == "" || !slices.Contains(resp.EnergyBank.Flags, "missing_sleep_input") {
		return false, nil
	}
	date, snap, err := s.energyHeldSnapshot(ctx, resp.Date)
	if err != nil || snap == nil {
		return false, err
	}
	d, err := s.energySnapshotDisplay(snap)
	if err != nil {
		return false, err
	}
	b := resp.EnergyBank
	b.ValueDate = date
	b.Current, b.Capacity, b.DrainSoFar = *d.Display, *d.Capacity, *d.Drain
	b.MorningLevel, b.FillPct = d.MorningLevel, d.FillPct
	b.DisplayBand = ""
	if d.Band != nil {
		b.DisplayBand = *d.Band
	}
	restore := snap.RestoreDelta
	b.RestoreDelta, b.SnapshotComponents = &restore, snap.Components
	b.ExpireHeldVerdict(resp.Date, health.GetStrings(lang))
	if b.ActionVerdict == health.InsufficientData {
		return true, nil
	}
	// The bands are read only when the grid has no verdict for the day (6b).
	var bandsErr error
	ls := health.GetStrings(lang)
	if err := s.applySnapshotGuidanceLazy(ctx, resp, func() health.VerdictBands {
		bands, err := s.ComputeUserVerdictBandsThrough(ctx, date)
		if err != nil {
			if strict {
				bandsErr = fmt.Errorf("energy verdict bands through %s: %w", date, err)
			}
			return s.defaultVerdictBands()
		}
		return bands
	}, ls); err != nil {
		return true, err
	}
	if bandsErr != nil {
		return true, bandsErr
	}
	if resp.IllnessSuspicion == nil || (resp.IllnessSuspicion.Confidence != health.IllnessConfidenceHigh && resp.IllnessSuspicion.Confidence != health.IllnessConfidenceModerate) {
		b.VerdictReason = fmt.Sprintf(ls["energy_reason_held"], date)
	}
	return true, nil
}
