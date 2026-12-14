package screens

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
)

// TodayInput contains the finished responses of the briefing and Today insights routes.
type TodayInput struct {
	Catalog     int
	Lang        string
	GeneratedAt time.Time
	Briefing    health.BriefingResponse
	Insights    api.TodayInsightsResponse
}

// BuildToday composes the verdict layout even when the insight has no verdict yet.
func BuildToday(in TodayInput) api.ScreenView {
	lang := supportedLang(in.Lang)
	tx := newTexts(dbtmetrics.Presentation(), api.ScreenKeyToday, lang)
	b, i := in.Briefing, in.Insights
	date := cmp.Or(b.Today, b.Date)
	if i.DailyInsightSnapshot != nil {
		date = cmp.Or(i.Date, date)
	}
	view := api.ScreenView{
		Key: api.ScreenKeyToday, Enabled: true, Catalog: max(in.Catalog, api.ScreenCatalogV2),
		Lang: lang, Title: tx.text("title"), Date: date,
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339), RefreshAfterSeconds: 120,
	}
	view.Hero = &api.ScreenBlock{ID: "today.hero", Type: api.ScreenBlockRingRow, AsOf: date, RingRow: &api.ScreenRingRow{Items: todayRings(tx, b, date, in.Catalog)}}
	if i.Verdict != nil {
		view.Blocks = append(view.Blocks, todayVerdict(tx, i.Verdict, i.Evening))
	}
	slot := api.ScreenBlock{ID: "today.insight", Type: api.ScreenBlockInsightSlot, InsightSlot: &api.ScreenInsightSlot{Slot: api.ScreenInsightSlotToday}}
	if in.Catalog >= api.ScreenCatalogV4 {
		view.Blocks = append(view.Blocks, slot)
	}
	var rows []api.ScreenListRow
	for _, f := range i.Findings {
		rows = append(rows, todayFinding(tx, f, date, false))
	}
	for _, f := range i.Lines {
		rows = append(rows, todayFinding(tx, f, date, true))
	}
	if len(rows) > 0 {
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "today.findings", Type: api.ScreenBlockList, Title: tx.text("findings"), List: &api.ScreenList{Rows: rows}})
	}
	monitor := api.ScreenBlock{ID: "today.monitor", Title: tx.text("monitor")}
	if len(i.Monitor) > 0 {
		monitor.Type = api.ScreenBlockTileGrid
		monitor.TileGrid = &api.ScreenTileGrid{}
		for _, m := range i.Monitor {
			monitor.TileGrid.Tiles = append(monitor.TileGrid.Tiles, todayTile(tx, m, date))
		}
	} else {
		monitor.Type = api.ScreenBlockText
		monitor.Text = &api.ScreenText{Paragraphs: []string{tx.text("empty_monitor")}}
	}
	view.Blocks = append(view.Blocks, monitor)
	if len(b.Alerts) > 0 {
		var critical, watch []api.ScreenListRow
		for _, a := range b.Alerts {
			row := api.ScreenListRow{Title: a.Text, Tone: "warning"}
			if strings.EqualFold(a.Severity, "critical") {
				row.Tone = "negative"
				critical = append(critical, row)
			} else {
				watch = append(watch, row)
			}
		}
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "today.alerts", Type: api.ScreenBlockList, Title: tx.text("alerts"), List: &api.ScreenList{Rows: append(critical, watch...)}})
	}
	if in.Catalog < api.ScreenCatalogV4 {
		view.Blocks = append(view.Blocks, slot)
	}
	return view
}

func todayExplanation(tx texts, key, date string) *api.ScreenAction {
	if date == "" || !slices.Contains(explain.Keys, key) {
		return nil
	}
	return &api.ScreenAction{Kind: api.ScreenActionOpenExplanation, Key: key, Date: date, Label: tx.text("why")}
}

func todayDestination(kind, id, label string) *api.ScreenNavigation {
	n := &api.ScreenNavigation{Kind: api.ScreenNavigationOpenScreen, Screen: kind, Label: label}
	switch kind {
	case "energy", "sleep":
	case "section":
		if !slices.Contains(api.ScreenNavigationTargets["section"].Params["section"], id) {
			return nil
		}
		n.Params = map[string]string{"section": id}
	default:
		return nil
	}
	return n
}

func todayRings(tx texts, b health.BriefingResponse, today string, catalog int) []api.ScreenRingItem {
	ring := func(id, screen, section string) api.ScreenRingItem {
		title := tx.text(id)
		return api.ScreenRingItem{ID: id, Title: title, ValueText: "—", Caption: tx.text("of_100"), Navigation: todayDestination(screen, section, title)}
	}
	score := func(r *api.ScreenRingItem, v float64, date, key string) {
		r.ValueText = formatNumber(math.Round(v), 0, tx.lang)
		fraction := min(1, max(0, v/100))
		r.Fraction = &fraction
		r.AsOf = date
		// Briefing explanation endpoints resolve the briefing day, even when
		// the published value they explain belongs to an earlier day.
		r.Action = todayExplanation(tx, key, b.Date)
	}
	energy := ring("energy", "energy", "")
	if bank := b.DisplayEnergyBank(); bank != nil {
		if bank.ValueDate == "" && slices.Contains(bank.Flags, "missing_sleep_input") {
			energy.Action = todayExplanation(tx, bank.ExplanationKey, b.Date)
		} else {
			score(&energy, float64(bank.Current), cmp.Or(bank.ValueDate, b.Date), bank.ExplanationKey)
		}
		if bank.MorningLevel != nil {
			energy.Caption += " · " + tx.fill("morning", "value", formatNumber(float64(*bank.MorningLevel), 0, tx.lang))
		}
	} else if latest := b.EnergyLatest; latest != nil {
		score(&energy, latest.Value, latest.Date, "")
	}
	recovery := ring("recovery", "section", "recovery")
	if b.ReadinessServing != nil && !b.ReadinessNoScore() && b.ReadinessServing.Status != health.ReadinessServingStale && b.ReadinessServing.Status != health.ReadinessServingMissing && b.Date != "" {
		score(&recovery, float64(b.ReadinessToday), b.Date, b.ReadinessExplanationKey)
	} else if b.ReadinessServing == nil && b.RecoveryPct != 0 {
		score(&recovery, float64(b.RecoveryPct), b.Date, b.ReadinessExplanationKey)
	} else if latest := b.ReadinessLatest; latest != nil {
		key := ""
		if latest.Date == b.Date {
			key = b.ReadinessExplanationKey
		}
		score(&recovery, latest.Value, latest.Date, key)
	}
	sleep := ring("sleep", "sleep", "")
	if q := b.SleepQuality; q != nil && q.ScorePct != nil && q.Confidence != health.SleepQualityConfidenceMissing {
		score(&sleep, float64(*q.ScorePct), b.Date, q.ExplanationKey)
	} else if tile := b.SleepTile; tile != nil && tile.Mode == "duration" {
		sleep.ValueText = formatDuration(hoursToMinutes(tile.Value), tx.lang)
		sleep.Caption = tx.text("sleep_time")
		sleep.AsOf = tile.Date
		if c := b.SleepDurationComparison; c != nil && c.WakeDate == tile.Date {
			sleep.Action = todayExplanation(tx, c.ExplanationKey, tile.Date)
		}
	}
	if catalog >= api.ScreenCatalogV4 {
		// An older observation keeps its date. Only qualify current scores,
		// never a duration, a missing value or an unrelated fallback.
		qualify := func(r *api.ScreenRingItem) {
			if r.Fraction != nil && r.AsOf == today {
				r.Caption = tx.text("partial_score")
			}
		}
		if bank := b.DisplayEnergyBank(); bank != nil && slices.ContainsFunc(bank.Flags, func(flag string) bool {
			switch flag {
			case "activity_pending", "imputed_sleep", "imputed_activity", "stale_stress", "data_accruing", "calibration_warmup", "duration_only", "efficiency_unknown":
				return true
			}
			return false
		}) {
			qualify(&energy)
		}
		if r := b.ReadinessServing; r != nil && r.Status != health.ReadinessServingStale && r.Status != health.ReadinessServingMissing && !b.ReadinessNoScore() && (b.ReadinessConfidence == health.ReadinessConfidenceProvisional || b.ReadinessConfidence == health.ReadinessConfidenceLow || r.Status == health.ReadinessServingDataAccruing || r.Status == health.ReadinessServingLowCoverage) {
			qualify(&recovery)
		}
		if q := b.SleepQuality; q != nil && (q.Confidence == health.SleepQualityConfidencePartial || q.Confidence == health.SleepQualityConfidenceLow) {
			qualify(&sleep)
		}
	}
	items := []api.ScreenRingItem{energy, recovery, sleep}
	for j := range items {
		r := &items[j]
		if r.AsOf != "" && r.AsOf != today {
			r.Title = tx.fill(r.ID+"_dated", "date", formatDayMonth(r.AsOf, tx.lang))
			r.Navigation.Label = r.Title
		}
	}
	return items
}

func todayVerdict(tx texts, v *health.InsightVerdict, evening *health.InsightEvening) api.ScreenBlock {
	c := &api.ScreenCallout{Title: cmp.Or(v.Title, tx.text("pending")), Body: v.Reason, Tone: "neutral"}
	if v.State == "preliminary" && v.Badge != "" {
		c.Badge = &api.ScreenBadge{Text: v.Badge, Tone: "info"}
	}
	if v.UpdateLabel != "" {
		c.Lines = append(c.Lines, v.UpdateLabel)
	}
	if v.AssessedLabel != "" {
		c.Lines = append(c.Lines, v.AssessedLabel)
	}
	if v.State != "night" && v.Action != nil && v.Action.Text != "" {
		c.Lines = append(c.Lines, v.Action.Text)
	}
	if evening != nil {
		c.Note = evening.Text
	}
	return api.ScreenBlock{ID: "today.verdict", Type: api.ScreenBlockCallout, Callout: c}
}

func todayFinding(tx texts, f health.InsightFinding, date string, compact bool) api.ScreenListRow {
	row := api.ScreenListRow{Title: f.Text, Navigation: todayDestination(f.Destination.Kind, f.Destination.ID, f.Text)}
	if !compact {
		row.Subtitle = f.Detail
	}
	switch {
	case f.Safety:
		row.Icon = "safety"
	case f.Kind == "trend_positive":
		row.Icon = "trend_up"
	case f.Kind == "multiday":
		row.Icon = "calendar"
	case f.Kind == "combined":
		row.Icon = "stack"
	default:
		row.Icon = "waveform"
	}
	if row.Navigation == nil {
		row.Action = todayExplanation(tx, f.ExplanationKey, date)
	}
	return row
}

var todayMonitorIcons = map[string]string{"resting_hr": "heart", "hrv": "waveform", "respiratory_rate": "lungs", "wrist_temp": "thermometer", "spo2": "drop", "sleep_duration": "bed"}

func todayTile(tx texts, m health.InsightMonitorTile, date string) api.ScreenTile {
	tile := api.ScreenTile{
		ID: m.Key, Title: m.Label, Icon: todayMonitorIcons[m.Key],
		StateText: m.StateLabel, RangeText: m.RangeText, Note: m.Note, AsOf: m.AsOf,
		ValueText: cmp.Or(m.ValueText, "—"), Tone: "neutral",
		Action: todayExplanation(tx, m.ExplanationKey, date),
	}
	if m.ValueText == "" && m.Value != nil {
		decimals := 0
		if *m.Value != math.Trunc(*m.Value) {
			decimals = 1
		}
		tile.ValueText = strings.TrimSpace(formatNumber(*m.Value, decimals, tx.lang) + " " + m.Unit)
	}
	if m.State == "above" || m.State == "below" {
		if m.Adverse {
			tile.Tone = "warning"
		} else if m.Favorable {
			tile.Tone = "positive"
		}
	}
	var band *api.ScreenBand
	if m.UsualLow != nil && m.UsualHigh != nil && *m.UsualLow <= *m.UsualHigh {
		if m.Key != "wrist_temp" {
			band = &api.ScreenBand{Low: *m.UsualLow, High: *m.UsualHigh}
		}
		if m.Value != nil {
			tile.Range = &api.ScreenTileRange{Low: *m.UsualLow, High: *m.UsualHigh, Value: *m.Value}
		}
	}
	if metric, ok := api.ScreenMonitorMetrics[m.Key]; ok {
		context := &api.ScreenMonitor{Key: m.Key, Title: m.Label, ValueText: tile.ValueText, StateText: m.StateLabel, RangeText: m.RangeText, AsOf: m.AsOf, Band: band}
		if tile.Action != nil {
			context.ExplanationKey = tile.Action.Key
			context.ExplanationDate = date
		}
		tile.Navigation = &api.ScreenNavigation{Kind: api.ScreenNavigationOpenMetric, Metric: metric, Label: m.Label, Monitor: context}
	} else if m.Key == "sleep_duration" {
		tile.Navigation = todayDestination("sleep", "", m.Label)
	}
	return tile
}
