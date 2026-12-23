package api

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"health-receiver/internal/explain"
	"health-receiver/internal/health"
)

// Screen configuration contract (plan docs/ai-plans/2026-12-11-server-driven-blocks.md).
//
// GET /api/screens/{key} returns one screen as a hero block plus an ordered
// list of body blocks. The server computes every value and writes every text;
// the client only lays blocks out. Evolution follows internal/explain: open
// type strings, clients skip unknown blocks and ignore unknown fields, and
// there is no version negotiation. A published block type is frozen: its
// required fields, their meaning and units never change. Only optional fields
// whose absence still renders correctly may be added; a different meaning gets
// a new type name. Extensible string fields therefore carry no schema enum.

// Screen keys served by GET /api/screens/{key}.
const (
	ScreenKeySleep   = "sleep"
	ScreenKeyEnergy  = "energy"
	ScreenKeyTrends  = "trends"
	ScreenKeySection = "section"
	ScreenKeyToday   = "today"
	ScreenKeyMetric  = "metric"
	// ScreenKeyWidget is the short form of Today for a phone widget.
	ScreenKeyWidget = "widget"
)

// ScreenKeys lists every screen key the operation serves.
var ScreenKeys = []string{ScreenKeySleep, ScreenKeyEnergy, ScreenKeyTrends, ScreenKeySection, ScreenKeyToday, ScreenKeyMetric, ScreenKeyWidget}

// Screen catalog versions. A client asks for a version with ?catalog=N; without
// it the server only composes blocks of catalog v1. A value above
// ScreenCatalogMax is treated as ScreenCatalogMax.
const (
	ScreenCatalogV1  = 1
	ScreenCatalogV2  = 2
	ScreenCatalogV3  = 3
	ScreenCatalogV4  = 4
	ScreenCatalogV5  = 5
	ScreenCatalogV6  = 6
	ScreenCatalogV7  = 7
	ScreenCatalogV8  = 8
	ScreenCatalogV9  = 9
	ScreenCatalogV10 = 10
	ScreenCatalogMax = ScreenCatalogV10
)

// Block types of catalog v1.
const (
	ScreenBlockRing         = "ring"
	ScreenBlockValueCards   = "value_cards"
	ScreenBlockBreakdown    = "breakdown"
	ScreenBlockChartStacked = "chart_stacked"
	ScreenBlockList         = "list"
	ScreenBlockInsightSlot  = "insight_slot"
)

// Block types added by catalog v2. Servers send them only to clients that
// asked for catalog 2 or higher.
const (
	ScreenBlockRingRow   = "ring_row"
	ScreenBlockChartLine = "chart_line"
	ScreenBlockChartBar  = "chart_bar"
	ScreenBlockText      = "text"
	ScreenBlockStat      = "stat"
	ScreenBlockCallout   = "callout"
	ScreenBlockTileGrid  = "tile_grid"
)

// Block states. Unknown states mean ready.
const (
	ScreenStateReady       = "ready"
	ScreenStatePreliminary = "preliminary"
)

// Action kinds. v1 has only open_explanation; clients ignore other kinds.
const ScreenActionOpenExplanation = "open_explanation"

// Navigation kinds of catalog v2. Clients drop navigations of other kinds.
const (
	ScreenNavigationOpenScreen = "open_screen"
	ScreenNavigationOpenMetric = "open_metric"
)

// Chart units for axis tick labels. Unknown units render plain numbers.
// Catalog v1 charts use hours and minutes; v2 documents the rest.
const (
	ScreenUnitHours   = "hours"
	ScreenUnitMinutes = "minutes"
	ScreenUnitPercent = "percent"
	ScreenUnitScore   = "score"
	ScreenUnitBPM     = "bpm"
	ScreenUnitMS      = "ms"
	ScreenUnitCount   = "count"
	ScreenUnitKcal    = "kcal"
	ScreenUnitSteps   = "steps"
	ScreenUnitKm      = "km"
	ScreenUnitCelsius = "celsius"
	ScreenUnitNumber  = "number"
)

// Sleep stage identifiers used by breakdown segments and chart series.
const (
	ScreenStageDeep        = "deep"
	ScreenStageCore        = "core"
	ScreenStageREM         = "rem"
	ScreenStageUnspecified = "unspecified"
	ScreenStageAwake       = "awake"
)

// ScreenInsightSlots are the Today Insights slots a v1 client can embed.
var ScreenInsightSlots = []string{"sleep", "recovery", "energy"}

// ScreenInsightSlotToday is the Today slot, available from catalog v2.
const ScreenInsightSlotToday = "today"

// ScreenContractNote is published as the OpenAPI description of the operation.
const ScreenContractNote = "Returns one screen: an optional hero block (rendered at the top together with the page header) and the ordered body blocks. " +
	"Block types of catalog v1: ring, value_cards, breakdown, chart_stacked, list, insight_slot. Each block carries common fields and exactly one payload object named like its type. " +
	"Catalog v2 (request with catalog=2; absent or 1 means v1, a larger unknown value is treated as the server maximum) adds ring_row (also allowed as hero), chart_line, chart_bar, text, stat, callout, tile_grid, " +
	"the navigation field (kind open_screen or open_metric) on blocks, list rows, value cards, ring_row items and tiles, tone/action on list rows and tone/trend/action on value cards, the insight slot today, " +
	"and the view fields catalog, params, range and refresh_after_seconds. Catalog v3 adds list.collapsed for a disclosure initially closed and labelled by the block title. Catalog v4 places the Today insight slot after the verdict and labels partial rings. Catalog v5 combines the Today slot and verdict and adds an expandable workout feed under the activity hero. Catalog v6 adds the metric screen with a sparse, daily metric_series and optional explanatory text. Catalog v7 extends metric_series to signed values, labelled records and empty windows with last_available. Catalog v8 embeds the matching energy or recovery explanation and optional energy timeline. Catalog v9 adds optional localized panels to sleep, energy, activity and cardio. Catalog v10 adds the comparison block (the last completed period against the previous equal period, with per-row status and day coverage) and chart_line.coverage_text, used by the trends overview; catalogs 2-9 receive the same overview as text, list and chart captions. Each addition requires its catalog version or higher. " +
	"Clients MUST skip block types they do not know or whose required payload fields are missing, MUST keep the order of the remaining blocks, and MUST ignore unknown fields. " +
	"A navigation that is incomplete or of an unknown kind is dropped; the block stays. " +
	"A response whose blocks are all unrenderable is a failed response for caching purposes; an explicitly empty blocks array without a hero means there is no data yet. " +
	"Every number shown to the reader is a pre-formatted, server-localized string; numeric fields only size arcs, bars and chart marks. " +
	"Published block types are frozen: new optional fields may be added, a different meaning gets a new type. " +
	"state is ready (default) or preliminary; tone is positive, negative, neutral, warning or info; trend is up, down or flat; " +
	"unit is hours, minutes, percent, score, bpm, ms, count, kcal, steps, km, celsius or number; stage is deep, core, rem, unspecified or awake; " +
	"icon is moon, wake, gauge, watch, ring, phone, heart, activity, leaf, energy, thermometer, lungs, bolt, walk, waveform, drop, bed, safety, trend_up, calendar or stack; " +
	"action.kind is open_explanation. Unknown values of these open strings fall back to the neutral default. " +
	"enabled=false means the screen configuration is off for this profile or the screen needs a newer catalog than requested: clients drop any stored copy and show their built-in screen."

// ScreenView is the response of GET /api/screens/{key}.
type ScreenView struct {
	Panels      []explain.ExplanationView `json:"panels,omitempty"`
	Explanation *explain.ExplanationView  `json:"explanation,omitempty"`
	Timeline    []ScreenEnergyDay         `json:"timeline,omitempty"`
	Key         string                    `json:"key"`
	// Enabled is false when the screen configuration is off for the profile.
	Enabled bool   `json:"enabled"`
	Lang    string `json:"lang,omitempty"`
	Title   string `json:"title,omitempty"`
	// Date is the tenant-local date of the data the screen shows (YYYY-MM-DD).
	Date string `json:"date,omitempty"`
	// GeneratedAt is the RFC 3339 time the server built the response.
	GeneratedAt string        `json:"generated_at,omitempty"`
	Labels      *ScreenLabels `json:"labels,omitempty"`
	// Hero is rendered at the top together with the page header.
	Hero *ScreenBlock `json:"hero,omitempty"`
	// Blocks are rendered top to bottom. Always present; empty when there is no data.
	Blocks   []ScreenBlock       `json:"blocks"`
	Workouts *health.WorkoutFeed `json:"workouts,omitempty"`
	// Catalog is the catalog version the server used. Present only when the request asked for catalog 2 or more.
	Catalog int `json:"catalog,omitempty"`
	// Params echoes the normalized screen parameters. Present only with catalog 2 or more.
	Params map[string]string `json:"params,omitempty"`
	// Range describes the period switch the client draws under the hero.
	Range *ScreenRange `json:"range,omitempty"`
	// RefreshAfterSeconds hints when to request the screen again, for example while an AI slot is being prepared.
	RefreshAfterSeconds int `json:"refresh_after_seconds,omitempty"`
}

// ScreenRange is a period switch: the client requests the screen again with
// Param set to one of Options.
type ScreenRange struct {
	Param    string `json:"param"`
	Options  []int  `json:"options"`
	Selected int    `json:"selected"`
}

// ScreenLabels are shared server-localized labels of the screen.
type ScreenLabels struct {
	// Preliminary is the one quiet label shown on blocks with state preliminary.
	Preliminary string `json:"preliminary,omitempty"`
}

// ScreenBlock is one block. Exactly one payload field, named like Type, is set.
type ScreenBlock struct {
	// ID is stable across responses, for example "sleep.hero".
	ID string `json:"id"`
	// Type is one of ring, value_cards, breakdown, chart_stacked, list, insight_slot (v1) or ring_row, chart_line, chart_bar, text, stat, callout, tile_grid (v2). Skip unknown types.
	Type  string `json:"type"`
	Title string `json:"title,omitempty"`
	// AsOf is the tenant-local date of the block's value (YYYY-MM-DD).
	AsOf string `json:"as_of,omitempty"`
	// State is ready (default) or preliminary.
	State  string        `json:"state,omitempty"`
	Action *ScreenAction `json:"action,omitempty"`
	// Navigation (catalog v2) opens another screen or a metric when the block is tapped.
	Navigation *ScreenNavigation `json:"navigation,omitempty"`

	Ring         *ScreenRing         `json:"ring,omitempty"`
	ValueCards   *ScreenValueCards   `json:"value_cards,omitempty"`
	Breakdown    *ScreenBreakdown    `json:"breakdown,omitempty"`
	ChartStacked *ScreenChartStacked `json:"chart_stacked,omitempty"`
	List         *ScreenList         `json:"list,omitempty"`
	InsightSlot  *ScreenInsightSlot  `json:"insight_slot,omitempty"`

	// Payloads of catalog v2.
	RingRow      *ScreenRingRow      `json:"ring_row,omitempty"`
	ChartLine    *ScreenChartLine    `json:"chart_line,omitempty"`
	ChartBar     *ScreenChartBar     `json:"chart_bar,omitempty"`
	Text         *ScreenText         `json:"text,omitempty"`
	Stat         *ScreenStat         `json:"stat,omitempty"`
	Callout      *ScreenCallout      `json:"callout,omitempty"`
	MetricSeries *ScreenMetricSeries `json:"metric_series,omitempty"`
	// Comparison (catalog v10) is the payload of type comparison.
	Comparison *ScreenComparison `json:"comparison,omitempty"`
	TileGrid   *ScreenTileGrid   `json:"tile_grid,omitempty"`
}

// ScreenAction is a tap target. Clients render an explicit control labelled Label.
type ScreenAction struct {
	// Kind is open_explanation. Unknown kinds are not actionable.
	Kind string `json:"kind"`
	// Key is an explanation key of GET /api/explanations/{key}.
	Key   string `json:"key"`
	Date  string `json:"date"`
	Label string `json:"label"`
}

// ScreenRing is a gauge with a pre-formatted value and caption.
type ScreenRing struct {
	ValueText string `json:"value_text"`
	Caption   string `json:"caption"`
	// Fraction in [0, 1] fills the arc; absent means no arc.
	Fraction           *float64 `json:"fraction,omitempty"`
	Tone               string   `json:"tone,omitempty"`
	AccessibilityLabel string   `json:"accessibility_label,omitempty"`
}

// ScreenValueCards is a row of one to three value cards.
type ScreenValueCards struct {
	Items []ScreenValueCard `json:"items"`
}

// ScreenValueCard is one value card.
type ScreenValueCard struct {
	Title     string `json:"title"`
	ValueText string `json:"value_text"`
	// Icon is a client icon key (moon, wake, gauge, watch, ring, phone, heart, activity, leaf, energy, thermometer, lungs, bolt, walk, waveform, drop, bed, safety, trend_up, calendar, stack). Unknown keys show no icon.
	Icon     string `json:"icon,omitempty"`
	Subtitle string `json:"subtitle,omitempty"`
	AsOf     string `json:"as_of,omitempty"`
	State    string `json:"state,omitempty"`
	// Tone, Trend, Navigation and Action are catalog v2 additions. Trend is up, down or flat.
	Tone       string            `json:"tone,omitempty"`
	Trend      string            `json:"trend,omitempty"`
	Navigation *ScreenNavigation `json:"navigation,omitempty"`
	Action     *ScreenAction     `json:"action,omitempty"`
}

// ScreenBreakdown splits one value into parts, for example one night into stages.
// It is rendered when it has segments or a note.
type ScreenBreakdown struct {
	Segments []ScreenSegment `json:"segments,omitempty"`
	// Note is shown with or without segments, for example "stages not measured".
	Note string `json:"note,omitempty"`
}

// ScreenSegment is one part of a breakdown.
type ScreenSegment struct {
	Stage string `json:"stage"`
	Label string `json:"label"`
	// Value is the part's size in minutes, only for proportions.
	Value     float64 `json:"value"`
	ValueText string  `json:"value_text"`
}

// ScreenChartStacked is a stacked bar chart over dates (sleep stages per night).
// The stack order is the order of Series; up to 90 points, clients slice ranges locally.
type ScreenChartStacked struct {
	// Unit of the point values for axis labels: hours or minutes.
	Unit               string               `json:"unit"`
	Series             []ScreenChartSeries  `json:"series"`
	Points             []ScreenStackedPoint `json:"points"`
	Caption            string               `json:"caption,omitempty"`
	AccessibilityLabel string               `json:"accessibility_label,omitempty"`
}

// ScreenChartSeries is one stacked series.
type ScreenChartSeries struct {
	Stage string `json:"stage"`
	Label string `json:"label"`
}

// ScreenStackedPoint is one date. A missing stage key is a gap, never zero.
type ScreenStackedPoint struct {
	Date   string             `json:"date"`
	Values map[string]float64 `json:"values"`
	// Text is the pre-formatted total shown for a selected point.
	Text string `json:"text,omitempty"`
}

// ScreenList is a list of rows.
type ScreenList struct {
	Rows []ScreenListRow `json:"rows"`
	// Collapsed renders the list as an initially closed disclosure labelled by the block title.
	Collapsed bool `json:"collapsed,omitempty"`
}

// ScreenListRow is one row of a list.
type ScreenListRow struct {
	Title     string `json:"title"`
	ValueText string `json:"value_text,omitempty"`
	Subtitle  string `json:"subtitle,omitempty"`
	Icon      string `json:"icon,omitempty"`
	AsOf      string `json:"as_of,omitempty"`
	// Tone, Navigation and Action are catalog v2 additions.
	Tone       string            `json:"tone,omitempty"`
	Navigation *ScreenNavigation `json:"navigation,omitempty"`
	Action     *ScreenAction     `json:"action,omitempty"`
}

// ScreenInsightSlot embeds the client's existing Today Insights section for a slot.
type ScreenInsightSlot struct {
	// Slot is sleep, recovery or energy; today from catalog v2.
	Slot string `json:"slot"`
}

// Validate reports whether the server may send the view to a client of
// catalog v1. The server never emits a block a v1 client would have to skip,
// nor any catalog v2 content.
func (v ScreenView) Validate() error { return v.ValidateCatalog(ScreenCatalogV1) }

// ValidateCatalog reports whether the server may send the view to a client
// that asked for the given catalog (1 for an absent catalog parameter).
func (v ScreenView) ValidateCatalog(catalog int) error {
	if catalog < ScreenCatalogV1 {
		catalog = ScreenCatalogV1
	}
	if catalog > ScreenCatalogMax {
		catalog = ScreenCatalogMax
	}
	v2 := catalog >= ScreenCatalogV2
	var errs []error
	if v.Panels != nil {
		if !v.Enabled || catalog < ScreenCatalogV9 || v.Catalog < ScreenCatalogV9 {
			errs = append(errs, errors.New("panels require catalog 9"))
		}
		seen := map[string]bool{}
		for _, panel := range v.Panels {
			valid := false
			switch v.Key {
			case ScreenKeySleep:
				valid = slices.Contains([]string{explain.KeySleepDuration, explain.KeySleepNeed, explain.KeySleepScore}, panel.Key)
			case ScreenKeyEnergy:
				valid = panel.Key == "strain" || panel.Key == "stress"
			case ScreenKeySection:
				valid = (panel.Key == "activity" || panel.Key == "cardio") && panel.Key == v.Params["section"]
			}
			_, err := time.Parse(time.DateOnly, panel.Date)
			if !valid || seen[panel.Key] || err != nil || panel.Lang != v.Lang || panel.Title == "" || len(panel.Blocks) == 0 || (v.Key != ScreenKeySection && v.Key != ScreenKeyEnergy && (v.Hero == nil || panel.Date != v.Hero.AsOf)) {
				errs = append(errs, errors.New("invalid screen panel"))
			}
			seen[panel.Key] = true
		}
	}
	// Energy panels carry the date of their own grid signal (phase 4), which may
	// differ from the ring's; an energy timeline of grid hours needs no
	// explanation (today's live bank may be absent).
	if v.Timeline != nil && (!v.Enabled || v.Key != ScreenKeyEnergy || catalog < ScreenCatalogV8 || v.Catalog < ScreenCatalogV8) {
		errs = append(errs, errors.New("timeline requires an enabled catalog 8 energy screen"))
	}
	if v.Explanation != nil {
		if !v.Enabled || catalog < ScreenCatalogV8 || v.Catalog < ScreenCatalogV8 || v.Hero == nil || v.Hero.Ring == nil {
			errs = append(errs, errors.New("score detail requires an enabled catalog 8 ring with explanation"))
		} else {
			e := v.Explanation
			valid := v.Key == ScreenKeyEnergy && e.Key == explain.KeyEnergy || v.Key == ScreenKeySection && v.Params["section"] == "recovery" && e.Key == explain.KeyReadiness && v.Timeline == nil
			if !valid || e.Date == "" || e.Date != v.Hero.AsOf || e.Lang != v.Lang || e.Value.Text != v.Hero.Ring.ValueText || len(e.Blocks) == 0 {
				errs = append(errs, errors.New("explanation does not match hero"))
			}
		}
	}
	if v.Workouts != nil && (!v.Enabled || v.Key != ScreenKeySection || v.Params["section"] != "activity" || catalog < ScreenCatalogV5 || v.Catalog < ScreenCatalogV5) {
		errs = append(errs, errors.New("workouts require an enabled catalog 5 activity section"))
	}
	if v.Key == "" {
		errs = append(errs, errors.New("key is empty"))
	}
	if v.Blocks == nil {
		errs = append(errs, errors.New("blocks must be present"))
	}
	if !v2 && (v.Catalog != 0 || v.Params != nil || v.Range != nil || v.RefreshAfterSeconds != 0) {
		errs = append(errs, errors.New("catalog, params, range and refresh_after_seconds need catalog 2"))
	}
	if v.Enabled {
		if err := v.validateMetricScreen(catalog); err != nil {
			errs = append(errs, err)
		}
	}
	if !v.Enabled {
		if v.Hero != nil || len(v.Blocks) > 0 {
			errs = append(errs, errors.New("a disabled screen carries no blocks"))
		}
		return errors.Join(errs...)
	}
	if v2 {
		errs = append(errs, v.validateViewFieldsV2(catalog)...)
	}
	if v.Hero != nil {
		if v.Hero.Type != ScreenBlockRing && !(v2 && v.Hero.Type == ScreenBlockRingRow) {
			want := "ring"
			if v2 {
				want = "ring or ring_row"
			}
			errs = append(errs, fmt.Errorf("hero: type %q, want %s", v.Hero.Type, want))
		}
		if err := v.Hero.ValidateCatalog(catalog); err != nil {
			errs = append(errs, fmt.Errorf("hero: %w", err))
		}
	}
	seen := map[string]bool{}
	if v.Hero != nil {
		seen[v.Hero.ID] = true
	}
	hasData := v.Hero != nil
	preliminary := v.Hero != nil && v.Hero.preliminary()
	for i, b := range v.Blocks {
		preliminary = preliminary || b.preliminary()
		if err := b.ValidateCatalog(catalog); err != nil {
			errs = append(errs, fmt.Errorf("block %d (%s): %w", i, b.ID, err))
		}
		if seen[b.ID] {
			errs = append(errs, fmt.Errorf("block %d: duplicate id %q", i, b.ID))
		}
		seen[b.ID] = true
		if b.Type != ScreenBlockInsightSlot {
			hasData = true
		}
	}
	if !hasData && len(v.Blocks) > 0 {
		errs = append(errs, errors.New("an insight slot needs at least one data block"))
	}
	if hasData && !isDate(v.Date) {
		errs = append(errs, errors.New("a screen with data needs its observation date"))
	}
	if preliminary && (v.Labels == nil || v.Labels.Preliminary == "") {
		errs = append(errs, errors.New("a preliminary block needs labels.preliminary"))
	}
	return errors.Join(errs...)
}

func (b ScreenBlock) preliminary() bool {
	if b.State == ScreenStatePreliminary {
		return true
	}
	if b.ValueCards != nil {
		for _, item := range b.ValueCards.Items {
			if item.State == ScreenStatePreliminary {
				return true
			}
		}
	}
	return false
}

func isDate(value string) bool {
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Format(time.DateOnly) == value
}

func validAmount(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// validateAction checks an open_explanation action.
func validateAction(a *ScreenAction) error {
	if a.Kind != ScreenActionOpenExplanation || !slices.Contains(explain.Keys, a.Key) || !isDate(a.Date) || a.Label == "" {
		return errors.New("action must be an open_explanation with a known key, a YYYY-MM-DD date and a label")
	}
	return nil
}

// Validate checks the common fields and the payload of one block for a client of catalog v1.
func (b ScreenBlock) Validate() error { return b.ValidateCatalog(ScreenCatalogV1) }

// ValidateCatalog checks the common fields and the payload of one block for
// a client that asked for the given catalog.
func (b ScreenBlock) ValidateCatalog(catalog int) error {
	v2 := catalog >= ScreenCatalogV2
	if b.ID == "" {
		return errors.New("id is empty")
	}
	payloads := 0
	for _, set := range []bool{b.Ring != nil, b.ValueCards != nil, b.Breakdown != nil, b.ChartStacked != nil, b.List != nil, b.InsightSlot != nil,
		b.RingRow != nil, b.ChartLine != nil, b.ChartBar != nil, b.Text != nil, b.Stat != nil, b.Callout != nil, b.TileGrid != nil, b.MetricSeries != nil, b.Comparison != nil} {
		if set {
			payloads++
		}
	}
	if payloads != 1 {
		return fmt.Errorf("want exactly one payload, got %d", payloads)
	}
	if b.AsOf != "" && !isDate(b.AsOf) {
		return errors.New("as_of must be YYYY-MM-DD")
	}
	if b.Action != nil {
		if err := validateAction(b.Action); err != nil {
			return err
		}
	}
	if b.Navigation != nil {
		if !v2 {
			return errors.New("navigation needs catalog 2")
		}
		if err := b.Navigation.validate(); err != nil {
			return err
		}
	}
	if b.ChartLine != nil && b.ChartLine.CoverageText != "" && catalog < ScreenCatalogV10 {
		return errors.New("chart_line.coverage_text needs catalog 10")
	}
	switch b.Type {
	case ScreenBlockComparison:
		if catalog < ScreenCatalogV10 || b.Comparison == nil {
			return errors.New("comparison requires a payload and catalog 10")
		}
		return b.Comparison.validate()
	case ScreenBlockMetricSeries:
		if catalog < ScreenCatalogV6 || b.MetricSeries == nil {
			return errors.New("metric_series requires a payload and catalog 6")
		}
		return b.MetricSeries.validate(catalog)
	case ScreenBlockRing:
		r := b.Ring
		if r == nil || r.ValueText == "" || r.Caption == "" {
			return errors.New("ring needs value_text and caption")
		}
		if r.Fraction != nil && (math.IsNaN(*r.Fraction) || *r.Fraction < 0 || *r.Fraction > 1) {
			return errors.New("ring fraction outside [0, 1]")
		}
	case ScreenBlockValueCards:
		c := b.ValueCards
		if c == nil || len(c.Items) == 0 || len(c.Items) > 3 {
			return errors.New("value_cards needs one to three items")
		}
		for _, item := range c.Items {
			if item.Title == "" || item.ValueText == "" {
				return errors.New("value card needs title and value_text")
			}
			if item.Tone != "" || item.Trend != "" || item.Navigation != nil || item.Action != nil {
				if !v2 {
					return errors.New("value card tone, trend, navigation and action need catalog 2")
				}
				if err := validateItemExtras(item.Navigation, item.Action); err != nil {
					return fmt.Errorf("value card %q: %w", item.Title, err)
				}
			}
		}
	case ScreenBlockBreakdown:
		d := b.Breakdown
		if d == nil || (len(d.Segments) == 0 && d.Note == "") {
			return errors.New("breakdown needs segments or a note")
		}
		for _, s := range d.Segments {
			if s.Stage == "" || s.Label == "" || s.ValueText == "" || !validAmount(s.Value) {
				return errors.New("breakdown segment needs stage, label, value_text and a non-negative value")
			}
		}
	case ScreenBlockChartStacked:
		c := b.ChartStacked
		if c == nil || c.Unit == "" || len(c.Series) == 0 || c.Points == nil {
			return errors.New("chart_stacked needs unit, series and points")
		}
		if len(c.Points) > 90 {
			return errors.New("chart_stacked carries at most 90 points")
		}
		for _, s := range c.Series {
			if s.Stage == "" || s.Label == "" {
				return errors.New("chart series needs stage and label")
			}
		}
		dates := map[string]bool{}
		for _, p := range c.Points {
			if !isDate(p.Date) || p.Values == nil {
				return errors.New("chart point needs a YYYY-MM-DD date and values")
			}
			if dates[p.Date] {
				return fmt.Errorf("chart point date %s repeats", p.Date)
			}
			dates[p.Date] = true
			for _, value := range p.Values {
				if !validAmount(value) {
					return errors.New("chart values must be finite and non-negative")
				}
			}
		}
	case ScreenBlockList:
		l := b.List
		if l == nil || len(l.Rows) == 0 {
			return errors.New("list needs rows")
		}
		if l.Collapsed && catalog < ScreenCatalogV3 {
			return errors.New("collapsed list needs catalog 3")
		}
		if l.Collapsed && strings.TrimSpace(b.Title) == "" {
			return errors.New("collapsed list needs a block title")
		}
		for _, row := range l.Rows {
			if row.Title == "" {
				return errors.New("list row needs a title")
			}
			if row.Tone != "" || row.Navigation != nil || row.Action != nil {
				if !v2 {
					return errors.New("list row tone, navigation and action need catalog 2")
				}
				if err := validateItemExtras(row.Navigation, row.Action); err != nil {
					return fmt.Errorf("list row %q: %w", row.Title, err)
				}
			}
		}
	case ScreenBlockInsightSlot:
		slot := ""
		if b.InsightSlot != nil {
			slot = b.InsightSlot.Slot
		}
		if !slices.Contains(ScreenInsightSlots, slot) && !(v2 && slot == ScreenInsightSlotToday) {
			if v2 {
				return errors.New("insight_slot needs a known slot (sleep, recovery, energy, today)")
			}
			return errors.New("insight_slot needs a v1 slot (sleep, recovery, energy)")
		}
	case ScreenBlockRingRow, ScreenBlockChartLine, ScreenBlockChartBar, ScreenBlockText, ScreenBlockStat, ScreenBlockCallout, ScreenBlockTileGrid:
		if !v2 {
			return fmt.Errorf("type %q needs catalog 2", b.Type)
		}
		return b.validateV2()
	default:
		return fmt.Errorf("type %q is not in the catalog", b.Type)
	}
	return nil
}

type ScreenEnergyDay struct {
	Date   string              `json:"date"`
	Label  string              `json:"label"`
	Points []ScreenEnergyPoint `json:"points"`
}
type ScreenEnergyPoint struct {
	Time  string `json:"time"`
	Value int    `json:"value"`
}
