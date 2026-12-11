package storage

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

const energySnapshotStaleFlag = "energy_stale"

// energySnapshotProvenanceGuard is the provenance rule for every replacing
// energy_snapshots write. A row without the `backfilled` flag is an observed
// snapshot: immutable evidence of what was known at that time. Synthetic
// (`backfilled`) writes may replace only synthetic rows, so a historical
// backfill colliding with an observed bucket (e.g. 23:55) leaves it intact.
// Observed writes keep last-write-wins within their bucket (live intraday
// refreshes) and may supersede a synthetic estimate. Startup maintenance
// (writeHistoricalEnergyBucket) applies the same rule to its synthetic rows.
const energySnapshotProvenanceGuard = `WHERE 'backfilled' = ANY(energy_snapshots.flags)
			OR NOT ('backfilled' = ANY(EXCLUDED.flags))`

// UpsertEnergySnapshot writes one EnergyBank v2 snapshot row keyed by
// the 5-minute ts_bucket. Multiple ingests landing in the same bucket
// upsert into the same row, last-write-wins; the caller is expected to
// have already debounced via TenantRecompute, so per-bucket churn is
// minimal.
//
// `tz` is used to compute the local-day `date` column; this is the
// same TZ that ComputeBankForToday consumed, so the date here matches
// the iteration's "today". Mismatched TZs across the read and write
// halves would produce snapshots whose date doesn't line up with the
// data they reflect.
func (s *DB) UpsertEnergySnapshot(ctx context.Context, tz string, res BankResult) error {
	return s.UpsertEnergySnapshotAt(ctx, tz, time.Now(), res)
}

// UpsertEnergySnapshotAt is the bucket-parameterised core of
// UpsertEnergySnapshot. Live ingest passes time.Now(); cmd/energy_backfill
// passes an explicit EOD timestamp per historical date so retrospective
// rows land in dedicated 23:55-local buckets. A backfilled result never
// replaces an observed row in that bucket (see energySnapshotProvenanceGuard).
func (s *DB) UpsertEnergySnapshotAt(ctx context.Context, tz string, ts time.Time, res BankResult) error {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return err
	}
	return s.writeEnergySnapshotAt(ctx, loc, ts, res, true)
}

// UpsertEnergySnapshotAtReport is UpsertEnergySnapshotAt that also reports
// whether a row was actually written. written=false with a nil error means the
// provenance guard preserved an existing observed snapshot.
func (s *DB) UpsertEnergySnapshotAtReport(ctx context.Context, tz string, ts time.Time, res BankResult) (written bool, err error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return false, err
	}
	rows, err := s.writeEnergySnapshotRows(ctx, loc, ts, res, true)
	return rows > 0, err
}

func (s *DB) writeEnergySnapshotAt(ctx context.Context, loc *time.Location, ts time.Time, res BankResult, replace bool) error {
	_, err := s.writeEnergySnapshotRows(ctx, loc, ts, res, replace)
	return err
}

// writeEnergySnapshotRows returns the number of rows inserted or updated.
// Zero means the conflict was left untouched (guard, or DO NOTHING).
func (s *DB) writeEnergySnapshotRows(ctx context.Context, loc *time.Location, ts time.Time, res BankResult, replace bool) (int64, error) {
	tsBucket := ts.In(loc).Truncate(5 * time.Minute)
	dateStr := tsBucket.Format(isoDate)

	flags := res.Flags
	if res.State == "stale" {
		flags = append(slices.Clone(flags), energySnapshotStaleFlag)
	}
	if flags == nil {
		flags = []string{}
	}

	// pgx v5 encodes a plain []byte as bytea, not jsonb — that's how
	// the production deploy first surfaced this bug
	// ("invalid input syntax for type json"). Wrapping in
	// json.RawMessage is the existing project convention (see
	// ai_briefing.go::SaveAIBriefing for the same pattern). A nil
	// RawMessage is encoded as SQL NULL, matching the JSONB column's
	// nullable definition.
	var components json.RawMessage
	if res.Components != nil {
		raw, err := json.Marshal(res.Components)
		if err != nil {
			return 0, err
		}
		components = raw
	}

	onConflict := `ON CONFLICT (ts_bucket) DO NOTHING`
	if replace {
		onConflict = `ON CONFLICT (ts_bucket) DO UPDATE SET
			date            = EXCLUDED.date,
			bank            = EXCLUDED.bank,
			drain_delta     = EXCLUDED.drain_delta,
			restore_delta   = EXCLUDED.restore_delta,
			formula_version = EXCLUDED.formula_version,
			components      = EXCLUDED.components,
			flags           = EXCLUDED.flags,
			computed_at     = NOW()
		` + energySnapshotProvenanceGuard
	}
	tag, err := s.execBriefingWrite(ctx, `
		INSERT INTO energy_snapshots (
			ts_bucket, date, bank, drain_delta, restore_delta,
			formula_version, components, flags, computed_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
		`+onConflict,
		tsBucket, dateStr, res.Bank, res.TodayDrain, res.TodayRestore,
		res.FormulaVersion, components, flags)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
