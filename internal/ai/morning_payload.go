package ai

import (
	"encoding/json"
	"math"

	"health-receiver/internal/health"
)

// MorningProviderPayload separates useful night observations from internal
// capture/finalization bookkeeping. Those states decide eligibility in Go;
// they are not material for the reader-facing sleep analysis.
func MorningProviderPayload(evidence health.MorningInsightEvidence) ([]byte, error) {
	raw, err := json.Marshal(evidence)
	if err != nil {
		return nil, err
	}
	sleep := evidence.NightSleep
	eligible := health.MorningSleepProseEligible(sleep, evidence.Date)
	partialNight := health.PartialNightProseEligible(sleep, evidence.Date)
	var payload map[string]any
	if err = json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	normalizeMorningPayload(payload)
	if !eligible {
		if night, ok := payload["night_sleep"].(map[string]any); ok {
			if sleep != nil && sleep.Comparison != nil {
				night["comparison"] = comparisonObservations(sleep.Comparison)
			}
		}
		return json.Marshal(payload)
	}
	night := map[string]any{"date": sleep.Date, "recorded_sleep_minutes": int(math.Round(*sleep.Hours * 60))}
	if partialNight {
		// The night is still being recorded: no comparison or baseline can
		// describe it, and the prose must treat it as the night so far.
		night["recorded_so_far"] = true
	}
	if sleep.YesterdayActivity != nil {
		activity := map[string]any{"date": sleep.YesterdayActivity.Date}
		for key, value := range map[string]*float64{"steps": sleep.YesterdayActivity.Steps, "calories": sleep.YesterdayActivity.Calories, "exercise": sleep.YesterdayActivity.Exercise} {
			if value != nil {
				activity[key] = int(math.Round(*value))
			}
		}
		night["yesterday_activity"] = activity
	}
	if sleep.Comparison != nil && !partialNight {
		night["duration_comparison"] = comparisonObservations(sleep.Comparison)
		if sleep.Comparison.DurationMinutes != nil {
			night["recorded_sleep_minutes"] = *sleep.Comparison.DurationMinutes
		}
	}
	if sleep.RecentRecordedMeanHours != nil && !partialNight {
		night["recent_recorded_mean_minutes"] = int(math.Round(*sleep.RecentRecordedMeanHours * 60))
		night["recent_recorded_nights"] = sleep.RecentRecordedNights
		night["recent_mean_includes_this_night"] = true
		night["difference_from_recent_mean_minutes"] = sleep.RecentRecordedDifferenceMinutes
	}
	if sleep.BaselineHours != nil && !partialNight {
		night["prior_comparable_mean_minutes"] = int(math.Round(*sleep.BaselineHours * 60))
		night["prior_comparable_nights"] = sleep.BaselineNights
	}
	if e := sleep.Episode; e != nil {
		episode := map[string]any{}
		for key, value := range map[string]*int{"deep_minutes": e.DeepMinutes, "rem_minutes": e.REMMinutes, "core_minutes": e.CoreMinutes, "unstaged_minutes": e.UnspecifiedMinutes, "recorded_awake_minutes": e.AwakeMinutes, "recorded_awake_bouts": e.AwakeBouts, "unclassified_minutes": e.UnclassifiedMinutes} {
			if value != nil {
				episode[key] = *value
			}
		}
		if e.Start != nil {
			episode["start_local"] = e.Start.Format("15:04")
		}
		if e.Wake != nil {
			episode["wake_local"] = e.Wake.Format("15:04")
		}
		night["episode"] = episode
	}
	payload["night_sleep"] = night
	return json.Marshal(payload)
}

func comparisonObservations(c *health.SleepDurationComparison) map[string]any {
	return map[string]any{
		"wake_date": c.WakeDate, "status": c.Status, "duration_minutes": c.DurationMinutes,
		"window_start": c.WindowStart, "window_end_exclusive": c.WindowEndExclusive,
		"eligible_nights": c.EligibleNights, "reference_minutes": c.ReferenceMinutes, "delta_minutes": c.DeltaMinutes,
	}
}

// dailySleepHourKeys are the daily_scores sleep channels, stored in hours.
// The model gets whole minutes so it never sees or repeats decimal hours.
var dailySleepHourKeys = map[string]string{
	"sleep": "sleep_minutes", "deep": "deep_minutes", "rem": "rem_minutes", "core": "core_minutes",
	"unspecified": "unspecified_minutes", "awake": "awake_minutes",
}

// pendingEnergyFlags describe data bookkeeping, not the person. They are
// dropped from the provider payload together with their details.
var pendingEnergyFlags = map[string]bool{
	"data_accruing": true, "stale_stress": true, "calibration_warmup": true,
	"imputed_sleep": true, "imputed_activity": true, "imputed_stress": true,
	"missing_sleep_input": true, "efficiency_unknown": true, "duration_only": true,
}

// normalizeMorningPayload removes raw floats, debug provenance notes and
// bookkeeping flags from the provider payload. The AI only explains; it
// never needs more precision than the reader sees.
func normalizeMorningPayload(payload map[string]any) {
	if days, ok := payload["daily"].([]any); ok {
		for _, d := range days {
			day, ok := d.(map[string]any)
			if !ok {
				continue
			}
			for hoursKey, minutesKey := range dailySleepHourKeys {
				if v, ok := day[hoursKey].(float64); ok {
					day[minutesKey] = int(math.Round(v * 60))
					delete(day, hoursKey)
				}
			}
		}
	}
	if bank, ok := payload["energy_bank"].(map[string]any); ok {
		delete(bank, "hrv_z_raw")
		if components, ok := bank["components"].([]any); ok {
			for _, c := range components {
				if component, ok := c.(map[string]any); ok {
					delete(component, "note")
				}
			}
		}
		if flags, ok := bank["flags"].([]any); ok {
			kept := []any{}
			for _, f := range flags {
				if name, ok := f.(string); !ok || !pendingEnergyFlags[name] {
					kept = append(kept, f)
				}
			}
			if len(kept) == 0 {
				delete(bank, "flags")
			} else {
				bank["flags"] = kept
			}
		}
		if details, ok := bank["flag_details"].([]any); ok {
			kept := []any{}
			for _, d := range details {
				if detail, ok := d.(map[string]any); ok {
					if key, _ := detail["key"].(string); pendingEnergyFlags[key] {
						continue
					}
				}
				kept = append(kept, d)
			}
			if len(kept) == 0 {
				delete(bank, "flag_details")
			} else {
				bank["flag_details"] = kept
			}
		}
	}
	if night, ok := payload["night_sleep"].(map[string]any); ok {
		normalizeNightSleepHours(night)
	}
	roundPayloadNumbers(payload)
}

// normalizeNightSleepHours converts the non-eligible night_sleep hour fields
// and yesterday's activity to whole minutes and whole counts.
func normalizeNightSleepHours(night map[string]any) {
	for hoursKey, minutesKey := range map[string]string{
		"hours": "recorded_sleep_minutes", "baseline_hours": "prior_comparable_mean_minutes",
		"recent_recorded_mean_hours": "recent_recorded_mean_minutes",
	} {
		if v, ok := night[hoursKey].(float64); ok {
			night[minutesKey] = int(math.Round(v * 60))
		}
		delete(night, hoursKey)
	}
	// observed.hours repeats the observed episode in decimal hours. After
	// generic rounding it would read 2.8 next to asleep_minutes 165, so it
	// becomes whole minutes, or is dropped when the episode already has them.
	if observed, ok := night["observed"].(map[string]any); ok {
		if v, ok := observed["hours"].(float64); ok {
			episode, _ := observed["episode"].(map[string]any)
			if _, hasMinutes := episode["asleep_minutes"]; !hasMinutes {
				observed["recorded_sleep_minutes"] = int(math.Round(v * 60))
			}
		}
		delete(observed, "hours")
	}
	if activity, ok := night["yesterday_activity"].(map[string]any); ok {
		for key, value := range activity {
			if v, ok := value.(float64); ok {
				activity[key] = int(math.Round(v))
			}
		}
	}
}

// roundPayloadNumbers keeps integral values, rounds values of 10 or more to
// whole numbers and smaller values to one decimal.
func roundPayloadNumbers(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			v[key] = roundPayloadNumbers(child)
		}
		return v
	case []any:
		for i, child := range v {
			v[i] = roundPayloadNumbers(child)
		}
		return v
	case float64:
		return roundPayloadNumber(v)
	default:
		return value
	}
}

func roundPayloadNumber(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v == math.Trunc(v) {
		return v
	}
	if math.Abs(v) >= 10 {
		return math.Round(v)
	}
	return math.Round(v*10) / 10
}
