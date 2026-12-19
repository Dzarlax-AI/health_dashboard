// Package screens composes server-driven screens (docs/ai-plans/2026-12-11-server-driven-blocks.md).
// It is pure: callers read the data, the composer picks blocks, texts and
// numbers. Missing data produces no block, never a zero or a placeholder.
package screens

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
)

// SleepInput is everything BuildSleep needs.
type SleepInput struct {
	Lang        string
	GeneratedAt time.Time
	// Latest is the newest night, nil when the profile has none.
	Latest *clientapi.SleepNight
	// Comparison is the duration comparison for Latest's wake date; nil when
	// the comparison setting is off.
	Comparison *health.SleepDurationComparison
	// Nights is the 90-day range of nights for the stages chart.
	Nights []clientapi.SleepNight
	// Briefing is the capture the night card is built from; nil leaves the card out.
	Briefing *health.BriefingResponse
	// ClientCatalog is the catalog the client asked for. Below 2 the night card
	// carries no links: released clients of catalog 1 do not know them.
	ClientCatalog int
	// Catalog supplies texts; nil means the built-in presentation catalog.
	Catalog *dbtmetrics.PresentationCatalog
}

var stageOrder = []string{
	clientapi.ScreenStageDeep, clientapi.ScreenStageCore, clientapi.ScreenStageREM,
	clientapi.ScreenStageUnspecified, clientapi.ScreenStageAwake,
}

func (t texts) stage(stage string) string {
	s, _ := t.catalog.ShortName("sleep_"+stage, t.lang)
	return s
}

func stageHours(n clientapi.SleepNight, stage string) *float64 {
	switch stage {
	case clientapi.ScreenStageDeep:
		return n.DeepHours
	case clientapi.ScreenStageCore:
		return n.CoreHours
	case clientapi.ScreenStageREM:
		return n.REMHours
	case clientapi.ScreenStageUnspecified:
		if n.UnspecifiedHours != nil && *n.UnspecifiedHours > 0 {
			return n.UnspecifiedHours
		}
		return nil
	case clientapi.ScreenStageAwake:
		return n.AwakeHours
	}
	return nil
}

func hoursToMinutes(h float64) int { return int(math.Round(h * 60)) }

// BuildSleep composes the Sleep screen.
func BuildSleep(in SleepInput) clientapi.ScreenView {
	lang := supportedLang(in.Lang)
	catalog := in.Catalog
	if catalog == nil {
		catalog = dbtmetrics.Presentation()
	}
	tx := newTexts(catalog, clientapi.ScreenKeySleep, lang)
	view := clientapi.ScreenView{
		Key: clientapi.ScreenKeySleep, Enabled: true, Lang: lang,
		Title:       tx.text("title"),
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339),
		Blocks:      []clientapi.ScreenBlock{},
	}
	if in.Latest == nil {
		return view
	}
	night := *in.Latest
	date := night.Date
	view.Date = date
	view.Labels = &clientapi.ScreenLabels{Preliminary: tx.text("preliminary")}
	state := ""
	if in.Comparison.Preliminary() {
		state = clientapi.ScreenStatePreliminary
	}

	view.Hero = sleepHero(tx, in, night, state)
	hasData := view.Hero != nil

	add := func(b clientapi.ScreenBlock) {
		view.Blocks = append(view.Blocks, b)
		hasData = true
	}
	if b := sleepNight(newTexts(catalog, clientapi.ScreenKeyToday, lang), in, date, state); b != nil {
		add(*b)
	}
	// One device per night: when the hero's canonical night comes from
	// another source than the per-night values, those values are left out.
	sameDevice := !heroDeviceDiffers(in.Comparison, night)
	if sameDevice {
		if b := sleepCards(tx, night, state); b != nil {
			add(*b)
		}
	}
	insightAt := len(view.Blocks)
	if sameDevice {
		if b := sleepStructure(tx, night, state); b != nil {
			add(*b)
		}
	}
	skip := ""
	if !sameDevice {
		skip = date // the night's point would show the other device
	}
	if b := sleepStagesChart(tx, in.Nights, skip); b != nil {
		add(*b)
	}
	if sameDevice {
		if b := sleepSource(tx, night); b != nil {
			add(*b)
		}
	}
	if hasData {
		slot := clientapi.ScreenBlock{ID: "sleep.insight", Type: clientapi.ScreenBlockInsightSlot,
			InsightSlot: &clientapi.ScreenInsightSlot{Slot: "sleep"}}
		view.Blocks = slices.Insert(view.Blocks, insightAt, slot)
	}
	return view
}

// sleepNight is the "Night" card of Today for the night on this screen: values
// of other nights are left out, and so is the duration the hero shows.
func sleepNight(tx texts, in SleepInput, date, state string) *clientapi.ScreenBlock {
	if in.Briefing == nil {
		return nil
	}
	b := *in.Briefing
	// The night on this screen may be yesterday's after midnight: its own date,
	// not today's, decides whether its recovery is preliminary.
	rows, preliminary := nightRows(tx, b, cmp.Or(b.Date, b.Today), false)
	rows = slices.DeleteFunc(rows, func(r clientapi.ScreenListRow) bool { return r.AsOf != date })
	if in.ClientCatalog < clientapi.ScreenCatalogV2 {
		for i := range rows {
			rows[i].Navigation, rows[i].Action = nil, nil
		}
	}
	return nightBlock(tx, "sleep.night", rows, preliminary && date == b.Date || state != "")
}

// heroDeviceDiffers reports whether the hero shows the comparison's canonical
// duration from a named source other than the night's selected source.
func heroDeviceDiffers(c *health.SleepDurationComparison, night clientapi.SleepNight) bool {
	if c == nil || c.DurationMinutes == nil || *c.DurationMinutes <= 0 || c.Source == "" || night.Source == nil {
		return false
	}
	return strings.TrimSpace(c.Source) != strings.TrimSpace(*night.Source)
}

func sleepHero(tx texts, in SleepInput, night clientapi.SleepNight, state string) *clientapi.ScreenBlock {
	ring := clientapi.ScreenRing{Tone: "neutral"}
	c := in.Comparison
	switch {
	case c != nil && c.Status == health.SleepComparisonAvailable &&
		c.DurationMinutes != nil && *c.DurationMinutes > 0 && c.ReferenceMinutes != nil && *c.ReferenceMinutes > 0:
		duration, reference := *c.DurationMinutes, *c.ReferenceMinutes
		delta := duration - reference
		if c.DeltaMinutes != nil {
			delta = *c.DeltaMinutes
		}
		ring.ValueText = formatDuration(duration, tx.lang)
		abs := delta
		if abs < 0 {
			abs = -abs
		}
		args := []string{"delta", formatDuration(abs, tx.lang)}
		switch health.SleepDurationCaption(delta) {
		case health.SleepCaptionLess:
			ring.Caption = tx.fill("delta_less", args...)
		case health.SleepCaptionMore:
			ring.Caption = tx.fill("delta_more", args...)
		default:
			ring.Caption = tx.text("delta_usual")
		}
		fraction := math.Round(math.Min(math.Max(float64(duration)/float64(reference), 0), 1)*100) / 100
		ring.Fraction = &fraction
	case c != nil && c.DurationMinutes != nil && *c.DurationMinutes > 0:
		// No reference (insufficient history, ineligible night): still the
		// canonical duration the explanation shows, without an arc.
		ring.ValueText = formatDuration(*c.DurationMinutes, tx.lang)
		ring.Caption = tx.text("hero_duration_caption")
	case night.AsleepHours != nil:
		ring.ValueText = formatDuration(hoursToMinutes(*night.AsleepHours), tx.lang)
		ring.Caption = tx.text("hero_duration_caption")
	default:
		return nil
	}
	ring.AccessibilityLabel = tx.fill("hero_accessibility", "value", ring.ValueText, "caption", ring.Caption)
	hero := &clientapi.ScreenBlock{ID: "sleep.hero", Type: clientapi.ScreenBlockRing, AsOf: night.Date, State: state, Ring: &ring}
	if c != nil {
		hero.Action = &clientapi.ScreenAction{Kind: clientapi.ScreenActionOpenExplanation,
			Key: health.SleepDurationExplanationKey, Date: night.Date, Label: tx.text("why")}
	}
	return hero
}

func sleepCards(tx texts, night clientapi.SleepNight, state string) *clientapi.ScreenBlock {
	var items []clientapi.ScreenValueCard
	if night.Efficiency != nil {
		items = append(items, clientapi.ScreenValueCard{Title: tx.text("efficiency"),
			ValueText: formatPercent(*night.Efficiency), Icon: "gauge"})
	}
	if night.AwakeHours != nil {
		items = append(items, clientapi.ScreenValueCard{Title: tx.text("awake"),
			ValueText: formatDuration(hoursToMinutes(*night.AwakeHours), tx.lang), Icon: "wake"})
	}
	if len(items) == 0 {
		return nil
	}
	return &clientapi.ScreenBlock{ID: "sleep.cards", Type: clientapi.ScreenBlockValueCards, AsOf: night.Date, State: state,
		ValueCards: &clientapi.ScreenValueCards{Items: items}}
}

func sleepStructure(tx texts, night clientapi.SleepNight, state string) *clientapi.ScreenBlock {
	var segments []clientapi.ScreenSegment
	for _, stage := range stageOrder {
		h := stageHours(night, stage)
		if h == nil {
			continue
		}
		minutes := hoursToMinutes(*h)
		segments = append(segments, clientapi.ScreenSegment{Stage: stage, Label: tx.stage(stage),
			Value: float64(minutes), ValueText: formatDuration(minutes, tx.lang)})
	}
	note := ""
	if night.StagesMeasured != nil && !*night.StagesMeasured {
		note = tx.text("stages_not_measured")
	}
	if len(segments) == 0 && note == "" {
		return nil
	}
	return &clientapi.ScreenBlock{ID: "sleep.structure", Type: clientapi.ScreenBlockBreakdown, Title: tx.text("structure_title"),
		AsOf: night.Date, State: state, Breakdown: &clientapi.ScreenBreakdown{Segments: segments, Note: note}}
}

func sleepStagesChart(tx texts, nights []clientapi.SleepNight, skipDate string) *clientapi.ScreenBlock {
	sorted := append([]clientapi.SleepNight(nil), nights...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Date < sorted[j].Date })
	var points []clientapi.ScreenStackedPoint
	present := map[string]bool{}
	seen := map[string]bool{}
	for _, n := range sorted {
		if seen[n.Date] || n.Date == skipDate {
			continue
		}
		seen[n.Date] = true
		values := map[string]float64{}
		for _, stage := range stageOrder {
			if h := stageHours(n, stage); h != nil {
				values[stage] = *h // the canonical hours, unrounded
				present[stage] = true
			}
		}
		if len(values) == 0 {
			continue
		}
		p := clientapi.ScreenStackedPoint{Date: n.Date, Values: values}
		if n.AsleepHours != nil {
			p.Text = formatDuration(hoursToMinutes(*n.AsleepHours), tx.lang)
		}
		points = append(points, p)
	}
	if len(points) == 0 {
		return nil
	}
	if len(points) > 90 {
		points = points[len(points)-90:]
	}
	var series []clientapi.ScreenChartSeries
	for _, stage := range stageOrder {
		if present[stage] {
			series = append(series, clientapi.ScreenChartSeries{Stage: stage, Label: tx.stage(stage)})
		}
	}
	chart := &clientapi.ScreenChartStacked{Unit: clientapi.ScreenUnitHours, Series: series, Points: points}
	if last := points[len(points)-1]; last.Text != "" {
		chart.AccessibilityLabel = tx.fill("stages_chart_accessibility", "date", formatDayMonth(last.Date, tx.lang), "value", last.Text)
	}
	return &clientapi.ScreenBlock{ID: "sleep.stages_chart", Type: clientapi.ScreenBlockChartStacked,
		Title: tx.text("stages_chart_title"), ChartStacked: chart}
}

func sleepSource(tx texts, night clientapi.SleepNight) *clientapi.ScreenBlock {
	if night.Source == nil || strings.TrimSpace(*night.Source) == "" {
		return nil
	}
	name := strings.TrimSpace(*night.Source)
	// Same rule as the built-in iOS Sleep screen (SleepView.sourceIcon).
	icon := "watch"
	switch lower := strings.ToLower(name); {
	case strings.Contains(lower, "watch"), strings.Contains(lower, "ultra"):
		icon = "watch"
	case strings.Contains(lower, "ring"):
		icon = "ring"
	case strings.Contains(lower, "iphone"):
		icon = "phone"
	}
	return &clientapi.ScreenBlock{ID: "sleep.source", Type: clientapi.ScreenBlockList, Title: tx.text("source_title"),
		AsOf: night.Date, List: &clientapi.ScreenList{Rows: []clientapi.ScreenListRow{{Title: name, Icon: icon}}}}
}
