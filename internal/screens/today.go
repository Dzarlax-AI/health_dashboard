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
	// While today is being calculated the screen shows an earlier day: its values
	// are dated against the real today, never called today's.
	day := cmp.Or(b.Today, date)
	view := api.ScreenView{
		Key: api.ScreenKeyToday, Enabled: true, Catalog: max(in.Catalog, api.ScreenCatalogV2),
		Lang: lang, Title: tx.text("title"), Date: date,
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339), RefreshAfterSeconds: 120,
	}
	view.Hero = &api.ScreenBlock{ID: "today.hero", Type: api.ScreenBlockRingRow, AsOf: date, RingRow: &api.ScreenRingRow{Items: todayRings(tx, b, day, in.Catalog)}}
	if stress := todayStress(tx, b.DaySignals, day); stress != nil {
		view.Blocks = append(view.Blocks, *stress)
	}
	if i.Verdict != nil {
		view.Blocks = append(view.Blocks, todayVerdict(tx, i.Verdict, i.Evening))
	}
	slot := api.ScreenBlock{ID: "today.insight", Type: api.ScreenBlockInsightSlot, InsightSlot: &api.ScreenInsightSlot{Slot: api.ScreenInsightSlotToday}}
	if in.Catalog >= api.ScreenCatalogV4 {
		view.Blocks = append(view.Blocks, slot)
	}
	if n := i.NormChange; n != nil {
		norm := &api.ScreenCallout{Title: n.Title, Body: n.Text, Tone: "neutral"}
		if n.Steps != "" {
			norm.Lines = []string{n.Steps}
		}
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "today.norm", Type: api.ScreenBlockCallout, AsOf: n.Date, Callout: norm})
	}
	if night := todayNight(tx, b, day); night != nil {
		view.Labels = &api.ScreenLabels{Preliminary: tx.text("preliminary")}
		view.Blocks = append(view.Blocks, *night)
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

// todayRings are energy now, the load of the day as a percent of a usual full
// day, and the sleep score of the last night. The load is not capped: the arc
// stops at 1 and the caption says the day is above the usual one. A missing
// value is a dash without an arc, never 0.
func todayRings(tx texts, b health.BriefingResponse, today string, catalog int) []api.ScreenRingItem {
	energy := api.ScreenRingItem{ID: "energy", Title: tx.text("energy"), ValueText: "—", Caption: tx.text("of_100"), Navigation: todayDestination("energy", "", tx.text("energy"))}
	setEnergy := func(v float64, date, key string) {
		fraction := min(1, max(0, v/100))
		energy.ValueText, energy.Fraction, energy.AsOf = formatNumber(math.Round(v), 0, tx.lang), &fraction, date
		// Briefing explanation endpoints resolve the briefing day, even when
		// the published value they explain belongs to an earlier day.
		energy.Action = todayExplanation(tx, key, b.Date)
	}
	if bank := b.DisplayEnergyBank(); bank != nil {
		if bank.ValueDate == "" && slices.Contains(bank.Flags, "missing_sleep_input") {
			energy.Action = todayExplanation(tx, bank.ExplanationKey, b.Date)
		} else {
			setEnergy(float64(bank.Current), cmp.Or(bank.ValueDate, b.Date), bank.ExplanationKey)
		}
		if bank.MorningLevel != nil {
			energy.Caption += " · " + tx.fill("morning", "value", formatNumber(float64(*bank.MorningLevel), 0, tx.lang))
		}
		// An older observation keeps its date: only a current value is qualified.
		if catalog >= api.ScreenCatalogV4 && energy.Fraction != nil && energy.AsOf == today && slices.ContainsFunc(bank.Flags, func(flag string) bool {
			switch flag {
			case "activity_pending", "imputed_sleep", "imputed_activity", "stale_stress", "data_accruing", "calibration_warmup", "duration_only", "efficiency_unknown":
				return true
			}
			return false
		}) {
			energy.Caption = tx.text("partial_score")
		}
	} else if latest := b.EnergyLatest; latest != nil {
		setEnergy(latest.Value, latest.Date, "")
	}

	// The released clients colour a ring by its id: "activity" is the load ring.
	load := api.ScreenRingItem{ID: "activity", Title: tx.text("load"), ValueText: "—", Navigation: todayDestination("energy", "", tx.text("load"))}
	if l := b.LoadLatest; l != nil {
		pct := max(0, math.Round(l.Value))
		fraction := min(1, pct/100)
		load.ValueText, load.Fraction, load.AsOf = formatPercent(pct), &fraction, l.Date
		load.Caption = tx.text("load_of_usual")
		if pct > 100 {
			load.Caption = tx.text("load_above")
		}
	}

	items := []api.ScreenRingItem{energy, load, todaySleepScore(tx, b, today, catalog)}
	for j, key := range []string{"energy_dated", "load_dated", "sleep_quality_dated"} {
		if r := &items[j]; r.AsOf != "" && r.AsOf != today {
			r.Title = tx.fill(key, "date", formatDayMonth(r.AsOf, tx.lang))
			r.Navigation.Label = r.Title
		}
	}
	return items
}

// todaySleepScore is the score of the last night, or the newest known one with
// its date. The duration and the recovery score are in todayNight.
func todaySleepScore(tx texts, b health.BriefingResponse, today string, catalog int) api.ScreenRingItem {
	ring := api.ScreenRingItem{ID: "sleep", Title: tx.text("sleep_quality"), ValueText: "—", Caption: tx.text("of_100"), Navigation: todayDestination("sleep", "", tx.text("sleep_quality"))}
	set := func(v float64, date, key string) {
		fraction := min(1, max(0, v/100))
		ring.ValueText, ring.Fraction, ring.AsOf = formatNumber(math.Round(v), 0, tx.lang), &fraction, date
		ring.Action = todayExplanation(tx, key, b.Date)
	}
	if q := b.SleepQuality; q != nil && q.ScorePct != nil && q.Confidence != health.SleepQualityConfidenceMissing {
		set(float64(*q.ScorePct), b.Date, q.ExplanationKey)
		if catalog >= api.ScreenCatalogV4 && b.Date == today && (q.Confidence == health.SleepQualityConfidencePartial || q.Confidence == health.SleepQualityConfidenceLow) {
			ring.Caption = tx.text("partial_score")
		}
	} else if latest := b.SleepScoreLatest; latest != nil {
		set(latest.Value, latest.Date, "")
	}
	return ring
}

// todayStress is shown only when today's daytime stress is really above the
// usual level (grid flag stress_elevated); any other state stays quiet here
// and is put in words on the Energy screen.
func todayStress(tx texts, s *health.DaySignals, today string) *api.ScreenBlock {
	if s == nil || !s.StressElevated || s.Date != today {
		return nil
	}
	title := tx.text("stress")
	return &api.ScreenBlock{ID: "today.stress", Type: api.ScreenBlockCallout, AsOf: s.Date, Callout: &api.ScreenCallout{
		Title: title, Tone: "warning", Badge: &api.ScreenBadge{Text: tx.text("stress_elevated"), Tone: "warning"}, Navigation: todayDestination("energy", "", title),
	}}
}

// todayNight is the morning card of Today.
func todayNight(tx texts, b health.BriefingResponse, today string) *api.ScreenBlock {
	rows, preliminary := nightRows(tx, b, today, true)
	return nightBlock(tx, "today.night", rows, preliminary)
}

func nightBlock(tx texts, id string, rows []api.ScreenListRow, preliminary bool) *api.ScreenBlock {
	if len(rows) == 0 {
		return nil
	}
	block := &api.ScreenBlock{ID: id, Type: api.ScreenBlockList, Title: tx.text("night"), List: &api.ScreenList{Rows: rows}}
	if preliminary {
		block.State = api.ScreenStatePreliminary
	}
	return block
}

type recoveryScore struct {
	value       float64
	date, key   string
	preliminary bool
}

// nightRecovery is the recovery score with its date, or the newest known one.
// Nil means the profile has no score at all.
func nightRecovery(b health.BriefingResponse, today string) *recoveryScore {
	if r := b.ReadinessServing; r != nil && !b.ReadinessNoScore() && r.Status != health.ReadinessServingStale && r.Status != health.ReadinessServingMissing && b.Date != "" {
		return &recoveryScore{value: float64(b.ReadinessToday), date: b.Date, key: b.ReadinessExplanationKey,
			preliminary: b.Date == today && (b.ReadinessConfidence == health.ReadinessConfidenceProvisional || b.ReadinessConfidence == health.ReadinessConfidenceLow || r.Status == health.ReadinessServingDataAccruing || r.Status == health.ReadinessServingLowCoverage)}
	}
	if b.ReadinessServing == nil && b.RecoveryPct != 0 {
		return &recoveryScore{value: float64(b.RecoveryPct), date: b.Date, key: b.ReadinessExplanationKey}
	}
	if latest := b.ReadinessLatest; latest != nil {
		key := ""
		if latest.Date == b.Date {
			key = b.ReadinessExplanationKey
		}
		return &recoveryScore{value: latest.Value, date: latest.Date, key: key}
	}
	return nil
}

// nightRows are the recovery score, then the night values it is made of, with
// their points in it. Today and Sleep build them here, so the two cannot
// disagree; Sleep leaves the duration out, its own card shows it.
// Each row carries the date of its own value; a value that does not exist has no row.
func nightRows(tx texts, b health.BriefingResponse, today string, withDuration bool) (rows []api.ScreenListRow, preliminary bool) {
	points := map[string]string{}
	if e := b.ReadinessExplanation; e != nil && e.Date == b.Date && e.Status == health.ExplanationStatusCalculated {
		for _, c := range e.Components {
			points[c.Key] = tx.fill("night_points", "value", explain.NewTexts(explain.DefaultCatalog, tx.lang).Num(c.Points, 1, true))
		}
	}
	// The contribution belongs to the night of the scored day only.
	contribution := func(key, date string) string {
		if date != b.Date {
			return ""
		}
		return points[key]
	}

	recovery := api.ScreenListRow{Title: tx.text("recovery"), Icon: "leaf", Navigation: todayDestination("section", "recovery", tx.text("recovery"))}
	if r := nightRecovery(b, today); r != nil {
		recovery.ValueText, recovery.AsOf = tx.fill("night_of_100", "value", formatNumber(math.Round(r.value), 0, tx.lang)), r.date
		recovery.Action = todayExplanation(tx, r.key, b.Date)
		preliminary = r.preliminary
	}
	if recovery.ValueText != "" {
		rows = append(rows, recovery)
	}

	sleep := api.ScreenListRow{Title: tx.text("night_sleep"), Icon: "moon", Navigation: todayDestination("sleep", "", tx.text("night_sleep"))}
	if c := b.SleepDurationComparison; withDuration && c != nil && c.DurationMinutes != nil && *c.DurationMinutes > 0 {
		sleep.ValueText, sleep.AsOf = formatDuration(*c.DurationMinutes, tx.lang), c.WakeDate
		sleep.Action = todayExplanation(tx, c.ExplanationKey, c.WakeDate)
		preliminary = preliminary || c.Preliminary() && c.WakeDate == today
	} else if tile := b.SleepTile; tile != nil && tile.Mode == "duration" && tile.Value > 0 {
		sleep.ValueText, sleep.AsOf = formatDuration(hoursToMinutes(tile.Value), tx.lang), tile.Date
	} else if a := b.Sleep; a != nil && a.LatestTotal != nil && *a.LatestTotal > 0 && a.LatestDate != "" {
		sleep.ValueText, sleep.AsOf = formatDuration(hoursToMinutes(*a.LatestTotal), tx.lang), a.LatestDate
	}
	if withDuration && sleep.ValueText != "" {
		sleep.Subtitle = contribution("sleep", sleep.AsOf)
		rows = append(rows, sleep)
	}

	vital := func(key, title, icon, unit, explanation string, v *health.LatestNightValue) {
		if v == nil || v.Value <= 0 {
			return
		}
		row := api.ScreenListRow{Title: tx.text(title), Icon: icon, AsOf: v.NightDate, Subtitle: contribution(key, v.NightDate),
			ValueText: tx.fill(unit, "value", formatNumber(math.Round(v.Value), 0, tx.lang))}
		if v.NightDate == b.Date && b.ReadinessExplanationKey != "" {
			row.Action = todayExplanation(tx, explanation, b.Date)
		}
		rows = append(rows, row)
	}
	vital("hrv", "night_hrv", "waveform", "night_ms", explain.KeyHRV, b.LatestNightHRV)
	vital("rhr", "night_hr", "heart", "night_bpm", explain.KeyRestingHR, b.LatestNightHR)
	return rows, preliminary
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
