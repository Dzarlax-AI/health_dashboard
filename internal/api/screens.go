package api

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"health-receiver/internal/explain"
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
const ScreenKeySleep = "sleep"

// ScreenKeys lists every screen key the operation serves.
var ScreenKeys = []string{ScreenKeySleep}

// Block types of catalog v1.
const (
	ScreenBlockRing         = "ring"
	ScreenBlockValueCards   = "value_cards"
	ScreenBlockBreakdown    = "breakdown"
	ScreenBlockChartStacked = "chart_stacked"
	ScreenBlockList         = "list"
	ScreenBlockInsightSlot  = "insight_slot"
)

// Block states. Unknown states mean ready.
const (
	ScreenStateReady       = "ready"
	ScreenStatePreliminary = "preliminary"
)

// Action kinds. v1 has only open_explanation; clients ignore other kinds.
const ScreenActionOpenExplanation = "open_explanation"

// Chart units for axis tick labels. Unknown units render plain numbers.
const (
	ScreenUnitHours   = "hours"
	ScreenUnitMinutes = "minutes"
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

// ScreenContractNote is published as the OpenAPI description of the operation.
const ScreenContractNote = "Returns one screen: an optional hero block (rendered at the top together with the page header) and the ordered body blocks. " +
	"Block types of catalog v1: ring, value_cards, breakdown, chart_stacked, list, insight_slot. Each block carries common fields and exactly one payload object named like its type. " +
	"Clients MUST skip block types they do not know or whose required payload fields are missing, MUST keep the order of the remaining blocks, and MUST ignore unknown fields. " +
	"A response whose blocks are all unrenderable is a failed response for caching purposes; an explicitly empty blocks array without a hero means there is no data yet. " +
	"Every number shown to the reader is a pre-formatted, server-localized string; numeric fields only size arcs, bars and chart marks. " +
	"Published block types are frozen: new optional fields may be added, a different meaning gets a new type. " +
	"state is ready (default) or preliminary; tone is positive, negative, neutral, warning or info; unit is hours or minutes; stage is deep, core, rem, unspecified or awake; " +
	"action.kind is open_explanation. Unknown values of these open strings fall back to the neutral default. " +
	"enabled=false means the screen configuration is off for this profile: clients drop any stored copy and show their built-in screen."

// ScreenView is the response of GET /api/screens/{key}.
type ScreenView struct {
	Key string `json:"key"`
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
	Blocks []ScreenBlock `json:"blocks"`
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
	// Type is one of ring, value_cards, breakdown, chart_stacked, list, insight_slot. Skip unknown types.
	Type  string `json:"type"`
	Title string `json:"title,omitempty"`
	// AsOf is the tenant-local date of the block's value (YYYY-MM-DD).
	AsOf string `json:"as_of,omitempty"`
	// State is ready (default) or preliminary.
	State  string        `json:"state,omitempty"`
	Action *ScreenAction `json:"action,omitempty"`

	Ring         *ScreenRing         `json:"ring,omitempty"`
	ValueCards   *ScreenValueCards   `json:"value_cards,omitempty"`
	Breakdown    *ScreenBreakdown    `json:"breakdown,omitempty"`
	ChartStacked *ScreenChartStacked `json:"chart_stacked,omitempty"`
	List         *ScreenList         `json:"list,omitempty"`
	InsightSlot  *ScreenInsightSlot  `json:"insight_slot,omitempty"`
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
	// Icon is a client icon key (moon, wake, gauge, watch, ring, phone). Unknown keys show no icon.
	Icon     string `json:"icon,omitempty"`
	Subtitle string `json:"subtitle,omitempty"`
	AsOf     string `json:"as_of,omitempty"`
	State    string `json:"state,omitempty"`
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
}

// ScreenListRow is one row of a list.
type ScreenListRow struct {
	Title     string `json:"title"`
	ValueText string `json:"value_text,omitempty"`
	Subtitle  string `json:"subtitle,omitempty"`
	Icon      string `json:"icon,omitempty"`
	AsOf      string `json:"as_of,omitempty"`
}

// ScreenInsightSlot embeds the client's existing Today Insights section for a slot.
type ScreenInsightSlot struct {
	// Slot is sleep, recovery or energy.
	Slot string `json:"slot"`
}

// Validate reports whether the server may send the view. The server never
// emits a block a v1 client would have to skip.
func (v ScreenView) Validate() error {
	var errs []error
	if v.Key == "" {
		errs = append(errs, errors.New("key is empty"))
	}
	if v.Blocks == nil {
		errs = append(errs, errors.New("blocks must be present"))
	}
	if !v.Enabled {
		if v.Hero != nil || len(v.Blocks) > 0 {
			errs = append(errs, errors.New("a disabled screen carries no blocks"))
		}
		return errors.Join(errs...)
	}
	if v.Hero != nil {
		if v.Hero.Type != ScreenBlockRing {
			errs = append(errs, fmt.Errorf("hero: type %q, want ring", v.Hero.Type))
		}
		if err := v.Hero.Validate(); err != nil {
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
		if err := b.Validate(); err != nil {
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

// Validate checks the common fields and the payload of one block.
func (b ScreenBlock) Validate() error {
	if b.ID == "" {
		return errors.New("id is empty")
	}
	payloads := 0
	for _, set := range []bool{b.Ring != nil, b.ValueCards != nil, b.Breakdown != nil, b.ChartStacked != nil, b.List != nil, b.InsightSlot != nil} {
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
		a := b.Action
		if a.Kind != ScreenActionOpenExplanation || !slices.Contains(explain.Keys, a.Key) || !isDate(a.Date) || a.Label == "" {
			return errors.New("action must be an open_explanation with a known key, a YYYY-MM-DD date and a label")
		}
	}
	switch b.Type {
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
		for _, row := range l.Rows {
			if row.Title == "" {
				return errors.New("list row needs a title")
			}
		}
	case ScreenBlockInsightSlot:
		if b.InsightSlot == nil || !slices.Contains(ScreenInsightSlots, b.InsightSlot.Slot) {
			return errors.New("insight_slot needs a v1 slot (sleep, recovery, energy)")
		}
	default:
		return fmt.Errorf("type %q is not in catalog v1", b.Type)
	}
	return nil
}
