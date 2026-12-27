package storage

import (
	"context"
	"encoding/json"
	"time"
)

// Historical corrections replace synthetic EOD estimates only. A captured
// intraday observation remains an audit of inputs available at that time.
func (s *DB) repairHistoricalEnergyDate(ctx context.Context, date, tz string) error {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return err
	}
	if date >= time.Now().In(loc).Format(isoDate) {
		return nil
	}
	res, err := s.ComputeBankForDate(ctx, tz, date)
	if err != nil {
		return err
	}
	return s.writeHistoricalEnergyResult(ctx, date, loc, res)
}

func (s *DB) writeHistoricalEnergyResult(ctx context.Context, date string, loc *time.Location, res BankResult) error {
	ts, err := historicalEnergyBucket(date, loc)
	if err != nil {
		return err
	}
	return s.writeHistoricalEnergyBucket(ctx, date, ts, res)
}

// HistoricalEnergyBucket is the absolute 23:55-local EOD bucket the historical
// Energy writers (backfill, maintenance) use for a date. Exported so readers
// that must find those rows resolve DST-repeated hours identically.
func HistoricalEnergyBucket(date string, loc *time.Location) (time.Time, error) {
	return historicalEnergyBucket(date, loc)
}

func historicalEnergyBucket(date string, loc *time.Location) (time.Time, error) {
	ts, err := time.ParseInLocation("2006-01-02 15:04", date+" 23:55", loc)
	return ts.Truncate(5 * time.Minute), err
}

func (s *DB) writeHistoricalEnergyBucket(ctx context.Context, date string, ts time.Time, res BankResult) error {
	// A date has one end-of-day row. One written under another time zone sits in another
	// bucket and would pass for the last value of the day.
	if _, err := s.execBriefingWrite(ctx, `DELETE FROM energy_snapshots WHERE date=$1 AND ts_bucket<>$2 AND 'backfilled'=ANY(flags)`, date, ts); err != nil {
		return err
	}
	if res.State == "stale" {
		_, err := s.execBriefingWrite(ctx, `DELETE FROM energy_snapshots WHERE ts_bucket=$1 AND 'backfilled'=ANY(flags)`, ts)
		return err
	}
	// A held day (flag missing_sleep_input) keeps its row: the bank is the previous
	// night's value, the flag travels with it so readers show the last value with
	// its date and the verdict bands skip the row.
	res.Flags = append(res.Flags, "backfilled")
	raw, err := json.Marshal(res.Components)
	if err != nil {
		return err
	}
	_, err = s.execBriefingWrite(ctx, `INSERT INTO energy_snapshots
		(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,components,flags,computed_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NOW())
		ON CONFLICT(ts_bucket) DO UPDATE SET date=EXCLUDED.date,bank=EXCLUDED.bank,
		drain_delta=EXCLUDED.drain_delta,restore_delta=EXCLUDED.restore_delta,
		formula_version=EXCLUDED.formula_version,components=EXCLUDED.components,
		flags=EXCLUDED.flags,computed_at=NOW()
		WHERE 'backfilled'=ANY(energy_snapshots.flags)`,
		ts, date, res.Bank, res.TodayDrain, res.TodayRestore,
		res.FormulaVersion, json.RawMessage(raw), res.Flags)
	return err
}
