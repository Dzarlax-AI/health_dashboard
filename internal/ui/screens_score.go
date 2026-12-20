package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func attachRecoveryDetail(v *api.ScreenView, b *health.BriefingResponse) {
	if b == nil || b.ReadinessExplanation == nil || v.Hero == nil || v.Hero.Action == nil || v.Hero.Action.Key != explain.KeyReadiness || b.Date != v.Hero.AsOf || b.Date != b.ReadinessExplanation.Date {
		return
	}
	r := b.ReadinessExplanation
	if r.Reader != "morning" || r.FormulaVersion <= 0 || r.Displayed != b.ReadinessDisplayScore || r.RawScore != b.ReadinessRawScore || r.Confidence != b.ReadinessConfidence || r.CapReason != b.ReadinessCapReason || health.VerifyReadinessExplanation(*r) != nil {
		return
	}
	e := explain.PresentScreenReadiness(*r, explain.DefaultCatalog, v.Lang)
	if e.Value.Text == v.Hero.Ring.ValueText {
		v.Explanation = &e
	}
}

// attachEnergyDetail adds the explanation of the live ring. The hourly
// timeline is separate (attachEnergyTimeline): it does not need today's bank.
func attachEnergyDetail(v *api.ScreenView, b *health.BriefingResponse) {
	bank := b.DisplayEnergyBank()
	if bank == nil || b.Date == "" || bank.ValueDate != "" || slices.Contains(bank.Flags, "missing_sleep_input") {
		return
	}
	e := explain.PresentScreenEnergy(energyExplanation(b, bank), bank, explain.DefaultCatalog, v.Lang)
	if v.Hero == nil || v.Hero.Action == nil || v.Hero.Action.Key != e.Key || v.Hero.AsOf != e.Date || e.Value.Text != v.Hero.Ring.ValueText {
		return
	}
	v.Explanation = &e
	if slices.Contains(bank.Flags, "activity_pending") {
		for _, block := range v.Blocks {
			if block.ID == "energy.balance" && block.ValueCards != nil {
				items := block.ValueCards.Items
				if len(items) > 0 {
					items[len(items)-1].ValueText = explain.NewTexts(explain.DefaultCatalog, v.Lang).Get("score.pending")
				}
			}
		}
	}
}

// liveEnergyPoint is the ring value for the timeline's last point, or nil
// when the live bank is absent, held from another day or flagged unusable.
func liveEnergyPoint(b *health.BriefingResponse, date string) *int {
	bank := b.DisplayEnergyBank()
	if bank == nil || b.Date == "" || b.Date != date || bank.ValueDate != "" {
		return nil
	}
	for _, f := range bank.Flags {
		if f == "missing_sleep_input" || f == "backfilled" || f == "activity_pending" || f == "energy_stale" {
			return nil
		}
	}
	v := max(0, min(100, bank.Current))
	return &v
}

// energyTimeline builds the three-day series from grid hours (immutable, one
// point per hour at the end of the hour) and appends the live "now" point only
// when it is strictly later than the last grid hour. Past hours do not depend
// on the live bank. live == nil drops only the live point.
func energyTimeline(date, lang string, hours []storage.GridEnergyHour, live *int, now time.Time, loc *time.Location) []api.ScreenEnergyDay {
	today, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return nil
	}
	if loc == nil {
		loc = time.UTC
	}
	labels := map[string][2]string{"ru": {"Сегодня", "Вчера"}, "en": {"Today", "Yesterday"}, "sr": {"Danas", "Juče"}}[lang]
	// A held night, stale bank, backfilled or activity-pending hour is not a
	// measurement: it is left out, as the live point is (liveEnergyPoint).
	kept := hours[:0:0]
	for _, h := range hours {
		if storage.GridEnergyPlottable(h.Flags) {
			kept = append(kept, h)
		}
	}
	hours = kept
	var lastEnd time.Time
	for _, h := range hours {
		if end := h.HourUTC.Add(time.Hour); end.After(lastEnd) {
			lastEnd = end
		}
	}
	var days []api.ScreenEnergyDay
	for i := 0; i < 3; i++ {
		d := today.AddDate(0, 0, -i)
		day := api.ScreenEnergyDay{Date: d.Format(time.DateOnly), Label: d.Format("02.01")}
		if i < 2 {
			day.Label = labels[i]
		}
		for _, h := range hours {
			if h.Date != day.Date {
				continue
			}
			clock := fmt.Sprintf("%02d:00", h.LocalHour+1)
			if h.LocalHour >= 23 {
				clock = "23:59"
			}
			point := api.ScreenEnergyPoint{Time: clock, Value: max(0, min(100, h.Bank))}
			if n := len(day.Points); n > 0 && point.Time <= day.Points[n-1].Time {
				// Keep the latest observation for a repeated local hour (DST).
				index, _ := slices.BinarySearchFunc(day.Points, point.Time, func(p api.ScreenEnergyPoint, s string) int { return strings.Compare(p.Time, s) })
				day.Points = day.Points[:index]
			}
			day.Points = append(day.Points, point)
		}
		if i == 0 && live != nil && now.After(lastEnd) {
			if local := now.In(loc); local.Format(time.DateOnly) == day.Date {
				clock := local.Format("15:04")
				if n := len(day.Points); n == 0 || clock > day.Points[n-1].Time {
					day.Points = append(day.Points, api.ScreenEnergyPoint{Time: clock, Value: *live})
				}
			}
		}
		if len(day.Points) > 0 {
			days = append(days, day)
		}
	}
	return days
}
