package storage

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// settingsLocation resolves a timezone setting value the way
// reportTZLocationContext does: empty falls back to REPORT_TZ, then UTC.
func settingsLocation(value string) *time.Location {
	if value == "" {
		value = os.Getenv("REPORT_TZ")
	}
	if value == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(value)
	if err != nil || loc == nil {
		return time.UTC
	}
	return loc
}

// writeSettingsMarkingDirty writes settings in the caller's transaction. If a
// key selected by affects changed value, it marks the start of the unsettled
// window (today - gridSettledDays) dirty in the same transaction; maintenance
// repairs the causal suffix from there. A timezone change also considers
// "today" in the old zone and marks the earlier date. Nothing is marked when
// no selected value changed.
func (s *DB) writeSettingsMarkingDirty(ctx context.Context, tx pgx.Tx, settings map[string]string, affects func(key string) bool) error {
	// Serialize these writers: two concurrent saves must not both read the same
	// old value, so the one that changes it always marks (no lost mark).
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_schema() || ':settings_dirty'))`); err != nil {
		return err
	}
	old := map[string]string{}
	changed := false
	for key, value := range settings {
		if !affects(key) {
			continue
		}
		var prev string
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT value FROM settings WHERE key=$1),'')`, key).Scan(&prev); err != nil {
			return err
		}
		old[key] = prev
		if prev != value {
			changed = true
		}
	}
	// The old zone is read in the same transaction, before the write.
	var oldTZ string
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT value FROM settings WHERE key='timezone'),'')`).Scan(&oldTZ); err != nil {
		return err
	}
	oldLoc := settingsLocation(oldTZ)
	if err := writeSettings(ctx, tx, settings); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	newLoc := oldLoc
	if tz, ok := settings["timezone"]; ok && affects("timezone") {
		newLoc = settingsLocation(tz)
	}
	now := time.Now()
	from := subtractDays(now.In(newLoc).Format(isoDate), gridSettledDays)
	if oldFrom := subtractDays(now.In(oldLoc).Format(isoDate), gridSettledDays); oldFrom < from {
		from = oldFrom
	}
	if err := s.MarkCacheDirtyTx(ctx, tx, []string{from}); err != nil {
		return err
	}
	// The balance windows run noon to noon in the tenant zone, and readers
	// serve saved snapshots as they are: a zone change recomputes every saved
	// snapshot through the balance journal drain. The cache journal lock
	// above is taken first, as in a period write.
	if newLoc.String() != oldLoc.String() {
		var earliest *string
		if err := tx.QueryRow(ctx, `select min(wake_date) from sleep_duration_balance_snapshot`).Scan(&earliest); err != nil {
			return fmt.Errorf("saved balances for a zone change: %w", err)
		}
		if earliest != nil {
			if err := markSleepBalanceDirtyFromTx(ctx, tx, *earliest, now.In(newLoc).Format(isoDate)); err != nil {
				return fmt.Errorf("mark balances dirty for a zone change: %w", err)
			}
		}
	}
	return nil
}
