package insight

import (
	"strconv"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// OxygenDay is the SpO2 of a date outside the night average (dbt macro
// oxygen_day_v1). Value is nil without an awake reading; LowThreshold and
// LowCount are set only when low readings repeat.
type OxygenDay struct {
	Value        *float64
	At           time.Time // in the profile time zone
	LowThreshold *int
	LowCount     *int
}

// AddOxygenDay completes the SpO2 tile of date. The night average stays the
// tile value and the only one compared with the personal range. Without a night
// the awake reading stands in, labelled so and never judged.
func AddOxygenDay(tiles []health.InsightMonitorTile, day OxygenDay, date, lang string) {
	r := renderer{c: dbtmetrics.Presentation(), lang: lang}
	for i := range tiles {
		t := &tiles[i]
		if t.Key != "spo2" {
			continue
		}
		var notes []string
		if day.Value != nil {
			value, at := r.valueText(t.Key, *day.Value), day.At.Format("15:04")
			if t.AsOf == date && t.Value != nil {
				notes = append(notes, r.text("monitor.note.awake", "value", value, "time", at))
			} else {
				v := *day.Value
				t.Value, t.ValueText, t.AsOf = &v, value, date
				t.State, t.StateLabel = "insufficient", r.text("monitor.state.awake", "time", at)
				t.UsualLow, t.UsualHigh, t.RangeText = nil, nil, ""
				t.Adverse, t.Favorable, t.Note, t.ExplanationKey = false, false, "", ""
			}
		}
		if day.LowThreshold != nil && day.LowCount != nil {
			notes = append(notes, r.text("monitor.note.low_repeated",
				"value", r.valueText(t.Key, float64(*day.LowThreshold)), "total", strconv.Itoa(*day.LowCount)))
		}
		if t.Note != "" {
			notes = append([]string{t.Note}, notes...)
		}
		t.Note = strings.Join(notes, " · ")
	}
}
