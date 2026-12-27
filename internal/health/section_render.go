package health

import (
	"fmt"
	"math"
)

// SectionDetailRow is one detail line decided by briefing_section_notes_v1:
// the latest observation, its date, the note as a localisation key and the
// trend. Rendering only formats it.
type SectionDetailRow struct {
	Key   string   `json:"key"`
	Value *float64 `json:"value"`
	Note  string   `json:"note"`
	Trend string   `json:"trend"`
	AsOf  string   `json:"as_of"`
	Extra struct {
		SRI    bool `json:"sri"`
		Nights int  `json:"nights"`
		Night  bool `json:"night"`
	} `json:"extra"`
}

// SectionSummary is the summary line of a section: a localisation key and the
// number it formats.
type SectionSummary struct {
	Key   string  `json:"key"`
	Value float64 `json:"value"`
}

// SectionResults is the briefing_sections and briefing_section_notes_v1
// result: statuses, the overall status, the detail lines, the summaries and
// the scored steps of each section that has data.
type SectionResults struct {
	Statuses  map[string]string
	Overall   string
	Details   map[string][]SectionDetailRow
	Summaries map[string]SectionSummary
	Steps     map[string][]SectionStep
}

// SectionNight is one recorded night of the section input, newest first.
type SectionNight struct {
	Date  string   `json:"date"`
	Sleep float64  `json:"sleep"`
	Deep  *float64 `json:"deep"`
	Awake *float64 `json:"awake"`
	Usual *float64 `json:"usual"`
}

// SectionInputs is the raw input of briefing_sections and
// briefing_section_notes_v1 read from d. It selects values and dates; every
// threshold, average and note is decided by the macros.
func SectionInputs(d RawMetrics) map[string]any {
	nights := []SectionNight{}
	for _, n := range recordedNights(alignedSleepSeries(d, alignedWindowDays)) {
		night := SectionNight{Date: n.Date, Sleep: *n.Sleep, Deep: n.Deep, Awake: n.Awake}
		if usual, ok := d.SleepUsual[n.Date]; ok {
			night.Usual = &usual
		}
		nights = append(nights, night)
	}
	recovery := recoveryInputs(d)
	in := map[string]any{
		"Steps": d.Steps, "Cal": d.Cal, "Exercise": d.Exercise, "SpO2": d.SpO2, "VO2": d.VO2, "Resp": d.Resp,
		"HRV": recovery.hrv, "RHR": recovery.rhr, "NightWindow": recovery.night, "SleepNights": nights,
		"SleepRegularityIndex": d.SleepRegularityIndex, "SleepRegularityNights": d.SleepRegularityNights,
	}
	asOf := map[string]string{}
	for _, metric := range []string{"step_count", "active_energy", "apple_exercise_time", "blood_oxygen_saturation",
		"vo2_max", "respiratory_rate", "heart_rate_variability", "resting_heart_rate"} {
		asOf[metric] = d.LatestDate(metric)
	}
	asOf["heart_rate_variability"], asOf["resting_heart_rate"] = recovery.hrvDate, recovery.rhrDate
	in["AsOf"] = asOf
	// The displayed night's stages: a published night owns them through the
	// readiness evidence, an ordinary night through its own aligned values.
	if rec := recordedNights(alignedSleepSeries(d, alignedWindowDays)); len(rec) > 0 {
		latest := rec[0]
		var deep, rem *float64
		if d.SleepStagesDateAligned {
			if e := d.ReadinessEvidence; e != nil && latest.Index == 0 {
				deep, rem = e.SleepDeep.Value, e.SleepREM.Value
			}
		} else {
			deep, rem = latest.Deep, latest.REM
		}
		in["LatestDeepH"], in["LatestRemH"] = deep, rem
	}
	return in
}

// renderSections localises the macro result into the dashboard sections, in
// display order. Only wording and number formatting happen here.
func renderSections(r *SectionResults, ls LangStrings) []BriefingSection {
	var out []BriefingSection
	for _, spec := range []struct{ key, title, icon string }{
		{"recovery", "sec_recovery", "battery"}, {"sleep", "sec_sleep", "moon"},
		{"activity", "sec_activity", "activity"}, {"cardio", "sec_cardio", "heart"},
	} {
		status, present := r.Statuses[spec.key]
		if !present {
			continue
		}
		sec := BriefingSection{Key: spec.key, Title: ls[spec.title], Icon: spec.icon, Status: status}
		if sum, ok := r.Summaries[spec.key]; ok {
			sec.Summary = renderSectionSummary(sum, ls)
		}
		for _, row := range r.Details[spec.key] {
			sec.Details = append(sec.Details, renderSectionDetail(row, ls))
		}
		if steps := r.Steps[spec.key]; len(steps) > 0 {
			sec.Steps = steps
			if spec.key == "sleep" || spec.key == "recovery" {
				sec.ExplanationKey = "section_" + spec.key
			}
		}
		out = append(out, sec)
	}
	return out
}

func renderSectionSummary(s SectionSummary, ls LangStrings) string {
	switch s.Key {
	case "sleep_summary_good", "sleep_summary_fair", "sleep_summary_low":
		return fmt.Sprintf(ls[s.Key], FormatHoursLS(s.Value, ls))
	case "act_summary_good", "act_summary_fair", "act_summary_low":
		label := fmt.Sprintf("%.0f", s.Value)
		if s.Value >= 1000 {
			label = formatNumber(int(s.Value))
		}
		return fmt.Sprintf(ls[s.Key], label)
	}
	return ls[s.Key]
}

func renderSectionDetail(row SectionDetailRow, ls LangStrings) BriefingDetail {
	v := math.NaN()
	if row.Value != nil {
		v = *row.Value
	}
	detail := BriefingDetail{Note: ls[row.Note], Trend: row.Trend, AsOf: row.AsOf}
	switch row.Key {
	case "steps":
		detail.Label, detail.Value = ls["lbl_steps"], fmt.Sprintf(ls["unit_steps_day"], fmtFloat(v, 0))
	case "cal":
		detail.Label, detail.Value = ls["lbl_active_cal"], fmtFloat(v, 0)+" kcal"
	case "exercise":
		detail.Label, detail.Value = ls["lbl_exercise"], fmt.Sprintf(ls["unit_min_day"], fmtFloat(v, 0))
	case "spo2":
		detail.Label, detail.Value = ls["lbl_blood_o2"], fmtFloat(v, 1)+"%"
	case "vo2":
		detail.Label, detail.Value = ls["lbl_vo2"], fmtFloat(v, 1)+" ml/kg/min"
	case "resp":
		detail.Label, detail.Value = ls["lbl_resp"], fmtFloat(v, 1)+" br/min"
	case "hrv":
		detail.Label, detail.Value = recoveryLabel(ls, "lbl_hrv", row.Extra.Night), fmtFloat(v, 0)+" ms"
	case "rhr":
		detail.Label, detail.Value = recoveryLabel(ls, "lbl_resting_hr", row.Extra.Night), fmtFloat(v, 0)+" bpm"
	case "duration":
		detail.Label, detail.Value = ls["lbl_duration"], fmt.Sprintf(ls["unit_hrs_night"], FormatHoursLS(v, ls))
	case "deep":
		detail.Label, detail.Value = ls["lbl_deep_sleep"], fmt.Sprintf(ls["unit_pct_total"], v)
	case "rem":
		detail.Label, detail.Value = ls["lbl_rem"], fmt.Sprintf(ls["unit_pct_total"], v)
	case "regularity":
		detail.Label = ls["lbl_sleep_regularity"]
		if row.Extra.SRI {
			detail.Value = fmt.Sprintf("SRI %.0f", v)
			if n := row.Extra.Nights; n > 0 && n < 14 {
				detail.Value = fmt.Sprintf("SRI %.0f (n=%d)", v, n)
			}
		} else {
			detail.Value = fmt.Sprintf("±%.1fh", v)
		}
	}
	return detail
}
