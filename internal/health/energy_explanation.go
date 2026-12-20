package health

import (
	"math"
	"slices"
)

// Statuses of an EnergyExplanation.
const (
	EnergyExplanationCalculated = "calculated"
	// EnergyExplanationEstimated means a number is shown but part of its
	// input (last night's sleep or today's activity) was estimated. A night
	// without sleep data (missing_sleep_input), unrecorded awake time
	// (efficiency_unknown) and a night with duration only (duration_only) are
	// not estimates: nothing is imputed, so they stay "calculated".
	EnergyExplanationEstimated = "estimated"
	EnergyExplanationNoData    = "no_data"
)

// EnergyExplanation is the already-computed state of the Energy bank for one
// date, gathered from the briefing's EnergyBank and the energy snapshot the
// briefing itself reads. It carries no calculation: every field is a stored
// value. The explain package only formats it.
type EnergyExplanation struct {
	Status string `json:"status" jsonschema:"enum=calculated,enum=estimated,enum=no_data"`
	Date   string `json:"date"`
	// Bank is the energy left now (0-100), Capacity what the day started
	// with after sleep, DrainSoFar what activity and stress used.
	Bank       *int `json:"bank"`
	Capacity   *int `json:"capacity"`
	DrainSoFar *int `json:"drain_so_far"`
	// RestoreDelta is what the night's sleep restored; nil when the snapshot
	// does not carry it.
	RestoreDelta *int `json:"restore_delta"`
	// Band is the level of Bank: good, medium, low or critical.
	Band string `json:"band,omitempty"`
	// ActionVerdict is the existing verdict: push_hard, moderate,
	// active_recovery, rest or insufficient_data. VerdictReason is its localized sentence.
	ActionVerdict string   `json:"action_verdict,omitempty"`
	VerdictReason string   `json:"verdict_reason,omitempty"`
	Flags         []string `json:"flags,omitempty"`
	// Snapshot components: the inputs of the formula, when stored.
	SleepHours         *float64 `json:"sleep_hours"`
	ActiveKcal         *float64 `json:"active_kcal"`
	HeartLoad          *float64 `json:"heart_load"`
	SleepQualityFactor *float64 `json:"sleep_quality_factor"`
	// ValueDate is the date of the last night the value comes from when
	// the day holds the bank (flag missing_sleep_input); empty otherwise.
	ValueDate string `json:"-"`
	// HRVZ is today's HRV distance from the personal usual used by the verdict.
	HRVZ *float64 `json:"hrv_z"`
	// MorningRecorded: Capacity is the recorded morning level.
	MorningRecorded bool `json:"-"`
	// FactsOnly leaves the advice to the conclusion of the day.
	FactsOnly bool `json:"-"`
}

// NewEnergyExplanation assembles the source object from stored values. It
// performs no scoring. bank nil means the bank is not available for the date.
func NewEnergyExplanation(date string, bank *EnergyBank, restore *int, components map[string]float64) EnergyExplanation {
	e := EnergyExplanation{Status: EnergyExplanationNoData, Date: date}
	if bank == nil {
		return e
	}
	cur, capacity, drain := bank.Current, bank.Capacity, bank.DrainSoFar
	e.Bank, e.Capacity, e.DrainSoFar, e.RestoreDelta = &cur, &capacity, &drain, restore
	e.MorningRecorded = bank.MorningLevel != nil
	e.Band = bank.Level()
	e.ActionVerdict, e.VerdictReason = bank.ActionVerdict, bank.VerdictReason
	e.Flags = slices.Clone(bank.Flags)
	if !bank.HRVZAbsent && bank.ActionVerdict != InsufficientData {
		z := bank.HRVZRaw
		e.HRVZ = &z
	}
	pick := func(key string) *float64 {
		if v, ok := components[key]; ok {
			return &v
		}
		return nil
	}
	e.SleepHours, e.ActiveKcal = pick("sleep_total_h"), pick("active_kcal")
	e.HeartLoad, e.SleepQualityFactor = pick("sustained_hr_load_z"), pick("sleep_quality")
	e.Status = EnergyExplanationCalculated
	if slices.Contains(e.Flags, "imputed_sleep") || slices.Contains(e.Flags, "imputed_activity") {
		e.Status = EnergyExplanationEstimated
	}
	return e
}

// SleepQualityBand names the band of a sleep score: restorative, good, mixed
// or poor. It is the band the daily insights use.
func SleepQualityBand(score int) string { return sleepQualityInsightBand(score) }

// DrainParts accepts only the stored decomposition from the same publication.
// A missing channel is distinct from a measured zero.
func (bank *EnergyBank) DrainParts() (activity, heart *float64, disabled bool) {
	if bank == nil || bank.ValueDate != "" || slices.Contains(bank.Flags, "missing_sleep_input") || slices.Contains(bank.Flags, "imputed_activity") || slices.Contains(bank.Flags, "activity_pending") {
		return
	}
	c := bank.SnapshotComponents
	a, ok := c["drain_activity"]
	h, hasHeart := c["drain_heart"]
	enabled, known := c["drain_heart_enabled"]
	total, present := c["drain"]
	if !ok || !present || a < 0 || h < 0 || !(math.Abs(a+h-total) < 1e-7) || math.Round(total) != float64(bank.DrainSoFar) || (known && enabled == 0 && hasHeart) {
		return
	}
	if hasHeart {
		heart = &h
	}
	return &a, heart, known && enabled == 0
}
