package ui

import (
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

func attachEnergyDetail(v *api.ScreenView, b *health.BriefingResponse, pts []storage.EnergySnapshotPoint) {
	bank := b.DisplayEnergyBank()
	if bank == nil || b.Date == "" || bank.ValueDate != "" || slices.Contains(bank.Flags, "missing_sleep_input") {
		return
	}
	e := explain.PresentScreenEnergy(b.Date, bank, explain.DefaultCatalog, v.Lang)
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
		return
	}
	v.Timeline = energyTimeline(b.Date, v.Lang, bank.Current, pts)
}

func energyTimeline(date, lang string, current int, pts []storage.EnergySnapshotPoint) []api.ScreenEnergyDay {
	today, err := time.Parse(time.DateOnly, date)
	if err != nil || len(pts) == 0 {
		return nil
	}
	labels := map[string][2]string{"ru": {"Сегодня", "Вчера"}, "en": {"Today", "Yesterday"}, "sr": {"Danas", "Juče"}}[lang]
	latest := pts[len(pts)-1]
	if !usableEnergyPoint(latest) || latest.TS.Format(time.DateOnly) != date || max(0, min(100, latest.Bank)) != current {
		return nil
	}
	var days []api.ScreenEnergyDay
	for i := 0; i < 3; i++ {
		d := today.AddDate(0, 0, -i)
		day := api.ScreenEnergyDay{Date: d.Format(time.DateOnly), Label: d.Format("02.01")}
		if i < 2 {
			day.Label = labels[i]
		}
		for _, p := range pts {
			if p.TS.Format(time.DateOnly) != day.Date || p.FormulaVersion != latest.FormulaVersion || !usableEnergyPoint(p) {
				continue
			}
			point := api.ScreenEnergyPoint{Time: p.TS.Format("15:04"), Value: max(0, min(100, p.Bank))}
			if n := len(day.Points); n > 0 && point.Time <= day.Points[n-1].Time {
				// Keep the latest observation for a repeated local minute (including DST).
				index, _ := slices.BinarySearchFunc(day.Points, point.Time, func(p api.ScreenEnergyPoint, s string) int { return strings.Compare(p.Time, s) })
				day.Points = day.Points[:index]
			}
			day.Points = append(day.Points, point)
		}
		if i == 0 && (len(day.Points) == 0 || day.Points[len(day.Points)-1].Value != current) {
			return nil
		}
		if len(day.Points) > 0 {
			days = append(days, day)
		}
	}
	return days
}

func usableEnergyPoint(p storage.EnergySnapshotPoint) bool {
	return !slices.ContainsFunc(p.Flags, func(s string) bool {
		return s == "missing_sleep_input" || s == "backfilled" || s == "activity_pending" || s == "energy_stale"
	})
}
