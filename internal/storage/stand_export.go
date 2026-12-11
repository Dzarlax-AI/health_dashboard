package storage

import (
	"context"
	"encoding/json"
	"reflect"
)

// Stand-only exports for scripts/stand/stage4_compare. Read-only wrappers over unexported readers; the
// same file is used verbatim on both sides of the before/after comparison.

// StandReadinessRow is one history-reader readiness row.
type StandReadinessRow struct {
	Date       string
	Raw        *int
	Band       string
	Confidence string
	HRVZToday  *float64
}

// StandReadiness evaluates the night-mode history reader for every date with source data in [from, through].
func (s *DB) StandReadiness(ctx context.Context, from, through string) ([]StandReadinessRow, error) {
	rows, err := s.readinessHistoryDecisions(ctx, from, through, true)
	if err != nil {
		return nil, err
	}
	out := make([]StandReadinessRow, 0, len(rows))
	for _, r := range rows {
		o := StandReadinessRow{Date: r.Date, Raw: r.Raw, Confidence: r.Confidence, HRVZToday: r.HRVZToday}
		if r.Band != nil {
			o.Band = *r.Band
		}
		out = append(out, o)
	}
	return out, nil
}

// StandStressRow is the stress-signal input and flags of one date.
type StandStressRow struct {
	Date      string
	RHR, Drop *float64 // rhr_shift z and hrv_drop (positive = below baseline); nil: unavailable
	Flags     []string
	Gated     bool
}

// StandStress runs the range writer's compute (no write) for consecutive dates.
func (s *DB) StandStress(ctx context.Context, dates []string) ([]StandStressRow, error) {
	loc := s.reportTZLocationContext(ctx)
	plan, err := s.sustainedRangeCompute(ctx, dates, loc)
	if err != nil {
		return nil, err
	}
	out := make([]StandStressRow, 0, len(plan))
	for _, p := range plan {
		r := StandStressRow{Date: p.date, Flags: p.res.Flags, Gated: p.res.Gated}
		if in := p.res.signalInputs; in != nil {
			r.RHR, r.Drop = in.rhr, in.drop
		}
		out = append(out, r)
	}
	return out, nil
}

// StandEnergyRow is the legacy-bank Energy verdict of a date.
type StandEnergyRow struct {
	Date     string
	Verdict  string
	HRVZ     float64
	HRVZAbs  bool
	RHRZ     *float64 // night heart-rate z of the Energy input; nil before stage 4 or when absent
	Readines int
	Ok       bool
	// Diagnostics of the legacy bank input (v1 current = readiness - drain), before the v2 snapshot override.
	Current, Capacity int
	Snapshot          bool // an energy_snapshots row exists for the date
	SnapshotBank      int
}

// StandEnergy rebuilds the briefing frame of date from the live tables and returns the Energy verdict.
func (s *DB) StandEnergy(ctx context.Context, date string) (StandEnergyRow, error) {
	out := StandEnergyRow{Date: date}
	data, err := s.rawMetricsFromDailyScoresAtErr(date, true)
	if err != nil {
		return out, err
	}
	if data == nil {
		return out, nil
	}
	s.supplementWristTemp(data, date)
	data.StepsToday = s.intradayPartialSum(date, "step_count")
	data.ActiveEnergyToday = s.intradayPartialSum(date, "active_energy")
	data.StepsChronic28d = s.chronicAvg(date, "steps")
	data.ActiveEnergyChronic28d = s.chronicAvg(date, "calories")
	proj, _, err := s.morningReadinessProjectionSource(ctx, data)
	if err != nil {
		return out, err
	}
	resp, err := s.computeBriefingSQL(ctx, data, "en", &proj)
	if err != nil {
		return out, err
	}
	out.Readines = resp.ReadinessScore
	if resp.EnergyBank == nil {
		return out, nil
	}
	b, _ := json.Marshal(resp.EnergyBank)
	var m struct {
		Verdict string  `json:"action_verdict"`
		Z       float64 `json:"hrv_z_raw"`
		Absent  bool    `json:"hrv_z_absent"`
		Current int     `json:"current"`
		Cap     int     `json:"capacity"`
	}
	_ = json.Unmarshal(b, &m)
	out.Ok, out.Verdict, out.HRVZ, out.HRVZAbs = true, m.Verdict, m.Z, m.Absent
	out.Current, out.Capacity = m.Current, m.Cap
	snap, err := s.GetLatestEnergySnapshotForDate(ctx, date)
	if err != nil {
		return out, err
	}
	if snap != nil {
		out.Snapshot, out.SnapshotBank = true, snap.Bank
	}
	if f := reflect.ValueOf(data).Elem().FieldByName("EnergyNight"); f.IsValid() && !f.IsNil() {
		if z := f.Elem().FieldByName("RHRZ"); z.IsValid() && !z.IsNil() {
			v := z.Elem().Float()
			out.RHRZ = &v
		}
	}
	return out, nil
}

// StandNight is the night-series presence of one wake date (shared by coverage counts).
type StandNight struct {
	Date                string
	HR, HRV             *float64
	HRCohort, HRVCohort string
}

// StandNights returns the night rows of wake dates from..to as the readiness night reader sees them.
func (s *DB) StandNights(ctx context.Context, from, to string) (map[string]StandNight, error) {
	m, err := s.readinessNights(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := make(map[string]StandNight, len(m))
	for d, r := range m {
		n := StandNight{Date: d}
		if r.HR != nil {
			v := r.HR.Value
			n.HR, n.HRCohort = &v, r.HR.Source+"|"+r.HR.Epoch+"|"+r.HR.Method
		}
		if r.HRV != nil {
			v := r.HRV.Value
			n.HRV, n.HRVCohort = &v, r.HRV.Source+"|"+r.HRV.Epoch+"|"+r.HRV.Method
		}
		out[d] = n
	}
	return out, nil
}
