package health

import (
	"fmt"
)

func scoreSleep(d RawMetrics, ls LangStrings) *BriefingSection {
	// Calendar-aligned nights with recorded sleep, newest first. Stage and
	// awake values are read from the same night as its duration; the legacy
	// per-metric slices are compacted independently and cannot be paired.
	nights := recordedNights(alignedSleepSeries(d, alignedWindowDays))
	if len(nights) == 0 {
		return nil
	}
	durations := make([]float64, len(nights))
	for i, night := range nights {
		durations[i] = *night.Sleep
	}
	sec := &BriefingSection{Key: "sleep", Title: ls["sec_sleep"], Icon: "moon"}
	recentNights := nights[:min(3, len(nights))]
	recent := avg(durations[:len(recentNights)])

	score := 0
	if recent >= 7 {
		score += 3
	} else if recent >= 6 {
		score += 2
	} else if recent >= 5 {
		score += 1
	}

	// Deep share and wake time need all three recent nights to carry the
	// value; a night without stages is not filled from another night.
	pairedRecent := func(pick func(sleepNight) *float64) ([]float64, bool) {
		if len(recentNights) < 3 {
			return nil, false
		}
		out := make([]float64, 0, len(recentNights))
		for _, night := range recentNights {
			v := pick(night)
			if v == nil {
				return nil, false
			}
			out = append(out, *v)
		}
		return out, true
	}
	deepPct := 0.0
	if deep, ok := pairedRecent(func(n sleepNight) *float64 { return n.Deep }); ok && recent > 0 {
		deepPct = avg(deep) / recent * 100
		if deepPct >= 15 {
			score += 2
		} else if deepPct >= 10 {
			score += 1
		}
	}

	if awake, ok := pairedRecent(func(n sleepNight) *float64 { return n.Awake }); ok {
		if avg(awake) < 0.5 {
			score++
		}
	}

	// Sleep regularity. Two paths:
	//
	//   - Primary: Sleep Regularity Index (SRI, Phillips & Czeisler 2017).
	//     0–100, higher = more consistent sleep/wake times. Tier mapping
	//     per UK Biobank 2025 (SCORING.md ref 33): >75 protective (+1),
	//     50–75 neutral, <50 clinically irregular. Computed in storage
	//     from per-segment minute-level data (14-day rolling window).
	//
	//   - Fallback: stddev of nightly duration. Used when SRI cannot be
	//     computed (HAE midnight-summary nights only — see Todoist
	//     6gXg6hFjPwmJXchf for the iOS task to push per-segment data).
	//     Threshold (≤0.5h SD = +1) was the legacy heuristic; kept only so
	//     long-time HAE users without iOS pushes still get a regularity
	//     read.
	sleepSD := 0.0
	if d.SleepRegularityIndex != nil {
		if *d.SleepRegularityIndex >= 75 {
			score++
		}
	} else if len(durations) >= 10 {
		sleepSD = stddev(durations)
		if sleepSD <= 0.5 {
			score++
		}
	}

	// Display values use the most recent recorded night; scoring uses the
	// 3-night average above. Its stage shares come from the same night.
	latest := nights[0]
	todaySleep := *latest.Sleep

	// Status floor: never claim "good" when the 3-day average is under 6h, even
	// if deep%/regularity points pile up. Otherwise the summary ("you're sleeping
	// well") contradicts the duration bullet ("less than usual") and the
	// objective number.
	switch {
	case score >= 5 && recent >= 6.0:
		sec.Status = "good"
		sec.Summary = fmt.Sprintf(ls["sleep_summary_good"], FormatHoursLS(recent, ls))
	case recent >= 6 || (score >= 3 && recent >= 5):
		sec.Status = "fair"
		sec.Summary = fmt.Sprintf(ls["sleep_summary_fair"], FormatHoursLS(recent, ls))
	default:
		sec.Status = "low"
		sec.Summary = fmt.Sprintf(ls["sleep_summary_low"], FormatHoursLS(recent, ls))
	}

	// Note describes today's value vs the usual sleep — same horizon as the displayed
	// number. Using `pct` (3-day avg vs usual) here produced contradictions
	// like "7.0h/night (less than usual)" when today (7.0) > 3d-avg (6.7).
	usual, known := d.SleepUsual[latest.Date]
	todayPct := pctChange(todaySleep, usual)
	durationNote := ls["sleep_dur_stable"]
	if !known {
		durationNote = ""
	} else if todayPct > 5 {
		durationNote = ls["sleep_dur_more"]
	} else if todayPct < -5 {
		durationNote = ls["sleep_dur_less"]
	}
	sec.Details = append(sec.Details, BriefingDetail{
		Label: ls["lbl_duration"], Value: fmt.Sprintf(ls["unit_hrs_night"], FormatHoursLS(todaySleep, ls)),
		Note: durationNote, Trend: trend(todayPct, false), AsOf: latest.Date,
	})

	// For a published night, the current values (including a confirmed
	// zero) come only from that night's block, and only when the displayed
	// night is the LastDate night.
	var showDeep, showREM bool
	todayDeepPct, todayRemPct := 0.0, 0.0
	if d.SleepStagesDateAligned {
		showDeep, showREM = false, false
		if evidence := d.ReadinessEvidence; evidence != nil && todaySleep > 0 && latest.Index == 0 {
			if stage := evidence.SleepDeep.Value; stage != nil {
				todayDeepPct, showDeep = *stage/todaySleep*100, true
			}
			if stage := evidence.SleepREM.Value; stage != nil {
				todayRemPct, showREM = *stage/todaySleep*100, true
			}
		}
	} else {
		// Display availability follows the displayed night's own stages, not
		// the coverage of the 3-night scoring window (deepPct).
		showDeep, showREM = false, false
		if todaySleep > 0 && latest.Deep != nil {
			todayDeepPct, showDeep = *latest.Deep/todaySleep*100, true
		}
		if todaySleep > 0 && latest.REM != nil {
			todayRemPct, showREM = *latest.REM/todaySleep*100, true
		}
	}
	if showDeep {
		dNote := ls["sleep_deep_good"]
		if todayDeepPct < 15 {
			dNote = ls["sleep_deep_low"]
		}
		deepTrend := "down"
		if todayDeepPct >= 15 {
			deepTrend = "up"
		}
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_deep_sleep"], Value: fmt.Sprintf(ls["unit_pct_total"], todayDeepPct),
			Note: dNote, Trend: deepTrend, AsOf: latest.Date,
		})
	}
	if showREM {
		rNote := ls["sleep_rem_good"]
		if todayRemPct < 20 {
			rNote = ls["sleep_rem_low"]
		}
		remTrend := "stable"
		if todayRemPct >= 20 {
			remTrend = "up"
		}
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_rem"], Value: fmt.Sprintf(ls["unit_pct_total"], todayRemPct),
			Note: rNote, Trend: remTrend, AsOf: latest.Date,
		})
	}

	if d.SleepRegularityIndex != nil {
		// Tier per UK Biobank 2025 (SCORING.md ref 33).
		sri := *d.SleepRegularityIndex
		regNote := ls["sleep_reg_moderate"]
		regTrend := "stable"
		switch {
		case sri >= 75:
			regNote = ls["sleep_reg_regular"]
			regTrend = "up"
		case sri < 50:
			regNote = ls["sleep_reg_irregular"]
			regTrend = "down"
		}
		val := fmt.Sprintf("SRI %.0f", sri)
		if d.SleepRegularityNights > 0 && d.SleepRegularityNights < 14 {
			val = fmt.Sprintf("SRI %.0f (n=%d)", sri, d.SleepRegularityNights)
		}
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_sleep_regularity"], Value: val,
			Note: regNote, Trend: regTrend,
		})
	} else if len(durations) >= 10 {
		regNote := ls["sleep_reg_moderate"]
		regTrend := "stable"
		if sleepSD <= 0.5 {
			regNote = ls["sleep_reg_regular"]
			regTrend = "up"
		} else if sleepSD > 1.0 {
			regNote = ls["sleep_reg_irregular"]
			regTrend = "down"
		}
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_sleep_regularity"], Value: fmt.Sprintf("±%.1fh", sleepSD),
			Note: regNote, Trend: regTrend,
		})
	}
	return sec
}
