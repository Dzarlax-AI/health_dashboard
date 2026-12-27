package health

import "fmt"

// usualBefore is the usual day of a daily total: the median of the 28 values before the
// last three, known from 10 of them (briefing_sections).
func usualBefore(vals []float64) (float64, bool) {
	var before []float64
	for _, v := range vals[min(3, len(vals)):min(31, len(vals))] {
		if v > 0 {
			before = append(before, v)
		}
	}
	if len(before) < 10 {
		return 0, false
	}
	return medianOf(before), true
}

// FinishedActivity is d without the steps, calories and exercise of today: the
// Activity section judges whole days, and a day that has only begun would pull
// the mean of the last three down.
func (d RawMetrics) FinishedActivity(today string) RawMetrics {
	if d.LastDate != today || len(d.Daily) == 0 || d.Daily[0].Date != today {
		return d
	}
	drop := func(series []float64, v *float64) []float64 {
		if v == nil || len(series) == 0 {
			return series
		}
		return series[1:]
	}
	row := d.Daily[0]
	d.Steps, d.Cal, d.Exercise = drop(d.Steps, row.Steps), drop(d.Cal, row.Calories), drop(d.Exercise, row.Exercise)
	row.Steps, row.Calories, row.Exercise = nil, nil, nil
	d.Daily = append([]DailyHealthMetrics{row}, d.Daily[1:]...)
	return d
}

func scoreActivity(d RawMetrics, ls LangStrings) *BriefingSection {
	if len(d.Steps) == 0 && len(d.Cal) == 0 {
		return nil
	}
	sec := &BriefingSection{Key: "activity", Title: ls["sec_activity"], Icon: "activity"}
	score, maxScore := 0, 0

	var stepsToday, stepsRecent float64
	if len(d.Steps) >= 3 {
		stepsRecent = avg(d.Steps[:min(3, len(d.Steps))])
		usual, known := usualBefore(d.Steps)
		pct := pctChange(stepsRecent, usual)
		if known {
			maxScore += 2
			if pct > -10 {
				score += 2
			} else if pct > -30 {
				score += 1
			}
		}
		// Display the latest finished day, score uses 3-day avg.
		stepsToday = d.Steps[0]
		note := ls["steps_note_normal"]
		if !known {
			note = ""
		} else if pct > 10 {
			note = ls["steps_note_good"]
		} else if pct < -20 {
			note = ls["steps_note_low"]
		}
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_steps"], Value: fmt.Sprintf(ls["unit_steps_day"], fmtFloat(stepsToday, 0)),
			Note: note, Trend: trend(pct, false), AsOf: d.LatestDate("step_count"),
		})
	}

	if len(d.Cal) >= 3 {
		calRecent := avg(d.Cal[:min(3, len(d.Cal))])
		usual, known := usualBefore(d.Cal)
		pct := pctChange(calRecent, usual)
		if known {
			maxScore += 2
			if pct > -10 {
				score += 2
			} else if pct > -30 {
				score += 1
			}
		}
		calNote := ls["cal_note_normal"]
		if !known {
			calNote = ""
		} else if pct > 10 {
			calNote = ls["cal_note_high"]
		} else if pct < -15 {
			calNote = ls["cal_note_low"]
		}
		// Display the latest finished day.
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_active_cal"], Value: fmtFloat(d.Cal[0], 0) + " kcal",
			Note: calNote, Trend: trend(pct, false), AsOf: d.LatestDate("active_energy"),
		})
	}

	if len(d.Exercise) >= 3 {
		exRecent := avg(d.Exercise[:min(3, len(d.Exercise))])
		{
			maxScore += 2
			if exRecent >= 30 {
				score += 2
			} else if exRecent >= 15 {
				score += 1
			}
		}
		exNote := ls["ex_note_low"]
		if exRecent >= 30 {
			exNote = ls["ex_note_good"]
		}
		exTrend := "down"
		if exRecent >= 30 {
			exTrend = "up"
		} else if exRecent >= 15 {
			exTrend = "stable"
		}
		// Display the latest finished day.
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_exercise"], Value: fmt.Sprintf(ls["unit_min_day"], fmtFloat(d.Exercise[0], 0)),
			Note: exNote, Trend: exTrend, AsOf: d.LatestDate("apple_exercise_time"),
		})
	}

	status := ""
	if maxScore > 0 {
		ratio := float64(score) / float64(maxScore)
		switch {
		case ratio >= 0.7:
			status = "good"
		case ratio >= 0.4:
			status = "fair"
		default:
			status = "low"
		}
	}
	if status != "" {
		// Summary text says "averaging X steps" — feed it the 3-day average,
		// not one day's count. Falls back to it only if we never set stepsRecent
		// (no steps data was available, which can't happen here since maxScore>0
		// implies at least one branch ran, but guard anyway).
		stepsForLabel := stepsRecent
		if stepsForLabel == 0 {
			stepsForLabel = stepsToday
		}
		stepsLabel := fmt.Sprintf("%.0f", stepsForLabel)
		if stepsForLabel >= 1000 {
			stepsLabel = formatNumber(int(stepsForLabel))
		}
		if status == "good" {
			sec.Status = "good"
			sec.Summary = fmt.Sprintf(ls["act_summary_good"], stepsLabel)
		} else if status == "fair" {
			sec.Status = "fair"
			sec.Summary = fmt.Sprintf(ls["act_summary_fair"], stepsLabel)
		} else {
			sec.Status = "low"
			sec.Summary = fmt.Sprintf(ls["act_summary_low"], stepsLabel)
		}
	}
	return sec
}
