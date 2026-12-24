package api

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"health-receiver/internal/explain"
	"health-receiver/internal/storage"
)

// Catalog v2 of the screen contract. Everything here is additive: published v1
// types keep their required fields and only gain optional ones. A server
// sends this content only to clients requesting catalog 2 or higher.

// ScreenNavigation is a tap target that opens another screen or a metric.
// It is separate from ScreenAction, which stays open_explanation only.
// Clients drop a navigation with an unknown kind or missing fields and keep
// the block.
type ScreenNavigation struct {
	// Kind is open_screen or open_metric. Unknown kinds are dropped.
	Kind  string `json:"kind"`
	Label string `json:"label"`
	// Screen is the target screen key, for open_screen.
	Screen string `json:"screen,omitempty"`
	// Params are the target screen parameters, for open_screen.
	Params map[string]string `json:"params,omitempty"`
	// Metric is the metric key, for open_metric.
	Metric string `json:"metric,omitempty"`
	// Monitor carries the monitor context of the metric detail, for open_metric.
	Monitor *ScreenMonitor `json:"monitor,omitempty"`
}

// ScreenMonitor is the context a metric detail shows in monitor mode. Band is
// in chart units and is omitted when the tile geometry differs from the chart
// (wrist temperature: the tile is a deviation, the chart is absolute degrees).
type ScreenMonitor struct {
	Key             string      `json:"key"`
	Title           string      `json:"title,omitempty"`
	ValueText       string      `json:"value_text,omitempty"`
	StateText       string      `json:"state_text,omitempty"`
	RangeText       string      `json:"range_text,omitempty"`
	AsOf            string      `json:"as_of,omitempty"`
	ExplanationKey  string      `json:"explanation_key,omitempty"`
	ExplanationDate string      `json:"explanation_date,omitempty"`
	Band            *ScreenBand `json:"band,omitempty"`
}

// ScreenBand is a normal range in chart units.
type ScreenBand struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

// ScreenBadge is a short labelled tag.
type ScreenBadge struct {
	Text string `json:"text"`
	Tone string `json:"tone,omitempty"`
}

// ScreenRingRow is a row of one to three rings, for example the Today hero.
// It may be a hero in catalog 2.
type ScreenRingRow struct {
	Items []ScreenRingItem `json:"items"`
}

// ScreenRingItem is one ring of a ring row.
type ScreenRingItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	ValueText string `json:"value_text"`
	// ValueShortText replaces ValueText only where that cannot be read in full,
	// such as a round widget: "12k" for 12,900 steps. Absent means ValueText
	// is short enough. Screen readers always get ValueText.
	ValueShortText string `json:"value_short_text,omitempty"`
	// Fraction in [0, 1] fills the arc; absent means no arc.
	Fraction   *float64          `json:"fraction,omitempty"`
	Caption    string            `json:"caption,omitempty"`
	Tone       string            `json:"tone,omitempty"`
	AsOf       string            `json:"as_of,omitempty"`
	Navigation *ScreenNavigation `json:"navigation,omitempty"`
	Action     *ScreenAction     `json:"action,omitempty"`
}

// ScreenChartLine is a line chart over dates with one or more series.
type ScreenChartLine struct {
	// Unit is hours, minutes, percent, score, bpm, ms, count, kcal, steps, km, celsius or number.
	Unit   string              `json:"unit"`
	Series []ScreenValueSeries `json:"series"`
	Points []ScreenValuePoint  `json:"points"`
	// Area fills the area under the lines.
	Area               bool        `json:"area,omitempty"`
	Axis               *ScreenAxis `json:"axis,omitempty"`
	Band               *ScreenBand `json:"band,omitempty"`
	Caption            string      `json:"caption,omitempty"`
	AccessibilityLabel string      `json:"accessibility_label,omitempty"`
	// Compact draws a sparkline without axes.
	Compact bool `json:"compact,omitempty"`
	// CoverageText (catalog v10) says how many days of the range have a value,
	// for example "23 of 30 days". Missing days are gaps, never zeros.
	CoverageText string `json:"coverage_text,omitempty"`
}

// ScreenChartBar is a bar chart over dates; with Stacked the series stack.
type ScreenChartBar struct {
	Unit               string              `json:"unit"`
	Series             []ScreenValueSeries `json:"series"`
	Points             []ScreenValuePoint  `json:"points"`
	Stacked            bool                `json:"stacked,omitempty"`
	Area               bool                `json:"area,omitempty"`
	Axis               *ScreenAxis         `json:"axis,omitempty"`
	Band               *ScreenBand         `json:"band,omitempty"`
	Caption            string              `json:"caption,omitempty"`
	AccessibilityLabel string              `json:"accessibility_label,omitempty"`
	Compact            bool                `json:"compact,omitempty"`
}

// ScreenValueSeries is one chart series.
type ScreenValueSeries struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// ColorToken is a design-system token key; unknown tokens render neutral.
	ColorToken string `json:"color_token,omitempty"`
}

// ScreenValuePoint is one date. A missing series key is a gap, never zero.
type ScreenValuePoint struct {
	Date   string             `json:"date"`
	Values map[string]float64 `json:"values"`
	// Text is the pre-formatted value shown for a selected point.
	Text string `json:"text,omitempty"`
}

// ScreenAxis fixes the value axis; an absent bound is chosen by the client.
type ScreenAxis struct {
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
}

// ScreenText is one or more paragraphs of plain text.
type ScreenText struct {
	Title      string   `json:"title,omitempty"`
	Paragraphs []string `json:"paragraphs"`
}

// ScreenStat is a single labelled number.
type ScreenStat struct {
	ValueText string       `json:"value_text"`
	Label     string       `json:"label"`
	Caption   string       `json:"caption,omitempty"`
	Badge     *ScreenBadge `json:"badge,omitempty"`
	AsOf      string       `json:"as_of,omitempty"`
}

// ScreenCallout is a highlighted verdict with optional lines and a note.
type ScreenCallout struct {
	Title      string            `json:"title"`
	Body       string            `json:"body,omitempty"`
	Badge      *ScreenBadge      `json:"badge,omitempty"`
	Lines      []string          `json:"lines,omitempty"`
	Tone       string            `json:"tone,omitempty"`
	Note       string            `json:"note,omitempty"`
	Navigation *ScreenNavigation `json:"navigation,omitempty"`
	Action     *ScreenAction     `json:"action,omitempty"`
}

// ScreenTileGrid is a grid of metric tiles, for example the Today monitor.
type ScreenTileGrid struct {
	Tiles []ScreenTile `json:"tiles"`
}

// ScreenTile is one tile of a tile grid.
type ScreenTile struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	ValueText string `json:"value_text"`
	// ValueShortText is ValueText without its unit (a percent sign stays), for a
	// place as small as a watch face. Screen readers always get ValueText.
	ValueShortText string `json:"value_short_text,omitempty"`
	// Fraction in [0, 1] fills an arc; absent means no arc.
	Fraction  *float64 `json:"fraction,omitempty"`
	Icon      string   `json:"icon,omitempty"`
	StateText string   `json:"state_text,omitempty"`
	Tone      string   `json:"tone,omitempty"`
	// Range is the tile geometry: where Value sits between Low and High.
	Range      *ScreenTileRange  `json:"range,omitempty"`
	RangeText  string            `json:"range_text,omitempty"`
	Note       string            `json:"note,omitempty"`
	AsOf       string            `json:"as_of,omitempty"`
	Navigation *ScreenNavigation `json:"navigation,omitempty"`
	Action     *ScreenAction     `json:"action,omitempty"`
}

// ScreenTileRange is the numeric tile geometry.
type ScreenTileRange struct {
	Low   float64 `json:"low"`
	High  float64 `json:"high"`
	Value float64 `json:"value"`
}

// ScreenNavigationTarget is one open_screen destination of the navigation
// contract: its parameters and their allowed values. It is independent of
// which screen keys the server serves today.
type ScreenNavigationTarget struct {
	// Params maps each allowed parameter name to its allowed values.
	Params map[string][]string
	// Required lists the parameters that must be present.
	Required []string
}

// ScreenNavigationTargets is the closed table of open_screen destinations.
var ScreenNavigationTargets = map[string]ScreenNavigationTarget{
	"sleep":  {},
	"today":  {},
	"trends": {Params: map[string][]string{"days": {"7", "30", "90"}}},
	"energy": {Params: map[string][]string{"days": {"7", "14", "30"}}},
	"section": {
		Params:   map[string][]string{"section": {"cardio", "activity", "recovery", "sleep"}, "days": {"7", "30", "90"}},
		Required: []string{"section"},
	},
}

// ScreenMonitorMetrics maps a monitor series key to the metric its
// open_metric navigation opens (the iOS TodayMonitorChart mapping).
var ScreenMonitorMetrics = map[string]string{
	"resting_hr":       "resting_heart_rate",
	"hrv":              "heart_rate_variability",
	"respiratory_rate": "respiratory_rate",
	"wrist_temp":       "wrist_temperature",
	"spo2":             "blood_oxygen_saturation",
}

func validateNavigationTarget(screen string, params map[string]string) error {
	target, ok := ScreenNavigationTargets[screen]
	if !ok {
		return fmt.Errorf("navigation screen %q is unknown", screen)
	}
	for name, value := range params {
		allowed, ok := target.Params[name]
		if !ok {
			return fmt.Errorf("navigation to %s has no param %q", screen, name)
		}
		if !slices.Contains(allowed, value) {
			return fmt.Errorf("navigation to %s: param %s=%q is not allowed", screen, name, value)
		}
	}
	for _, name := range target.Required {
		if params[name] == "" {
			return fmt.Errorf("navigation to %s needs param %q", screen, name)
		}
	}
	return nil
}

func (v ScreenView) validateViewFieldsV2(catalog int) []error {
	var errs []error
	if v.Catalog != catalog {
		errs = append(errs, fmt.Errorf("catalog is %d, want %d", v.Catalog, catalog))
	}
	for key, value := range v.Params {
		if key == "" || value == "" {
			errs = append(errs, errors.New("params carry no empty keys or values"))
			break
		}
	}
	if r := v.Range; r != nil {
		if r.Param != "days" {
			errs = append(errs, errors.New(`range.param must be "days"`))
		} else if v.Params["days"] != strconv.Itoa(r.Selected) {
			errs = append(errs, errors.New("range needs params.days equal to the selected option"))
		}
		if r.Param == "" || len(r.Options) == 0 || !slices.Contains(r.Options, r.Selected) {
			errs = append(errs, errors.New("range needs a param, options and a selected option among them"))
		}
		for _, option := range r.Options {
			if option <= 0 {
				errs = append(errs, errors.New("range options are positive"))
				break
			}
		}
	}
	if v.RefreshAfterSeconds < 0 {
		errs = append(errs, errors.New("refresh_after_seconds is not negative"))
	}
	return errs
}

func validateItemExtras(nav *ScreenNavigation, action *ScreenAction) error {
	if nav != nil {
		if err := nav.validate(); err != nil {
			return err
		}
	}
	if action != nil {
		return validateAction(action)
	}
	return nil
}

func (n *ScreenNavigation) validate() error {
	if n.Label == "" {
		return errors.New("navigation needs a label")
	}
	switch n.Kind {
	case ScreenNavigationOpenScreen:
		if n.Screen == "" {
			return errors.New("open_screen navigation needs a screen")
		}
		if n.Metric != "" || n.Monitor != nil {
			return errors.New("open_screen navigation carries no metric or monitor")
		}
		if err := validateNavigationTarget(n.Screen, n.Params); err != nil {
			return err
		}
	case ScreenNavigationOpenMetric:
		if n.Metric == "" {
			return errors.New("open_metric navigation needs a metric")
		}
		if n.Screen != "" || n.Params != nil {
			return errors.New("open_metric navigation carries no screen or params")
		}
		if m := n.Monitor; m != nil {
			if !storage.IsMonitorSeriesKey(m.Key) {
				return fmt.Errorf("monitor key %q is not a monitor series key", m.Key)
			}
			if want := ScreenMonitorMetrics[m.Key]; n.Metric != want {
				return fmt.Errorf("monitor %s opens metric %q, not %q", m.Key, want, n.Metric)
			}
			if m.Key == "wrist_temp" && m.Band != nil {
				return errors.New("wrist_temp monitor carries no band")
			}
			if m.AsOf != "" && !isDate(m.AsOf) {
				return errors.New("monitor as_of must be YYYY-MM-DD")
			}
			if m.ExplanationKey != "" && !slices.Contains(explain.Keys, m.ExplanationKey) {
				return errors.New("monitor explanation_key is not a known key")
			}
			if m.ExplanationDate != "" && !isDate(m.ExplanationDate) {
				return errors.New("monitor explanation_date must be YYYY-MM-DD")
			}
			if m.Band != nil {
				if err := m.Band.validate(); err != nil {
					return fmt.Errorf("monitor %w", err)
				}
			}
		}
	default:
		return fmt.Errorf("navigation kind %q is unknown", n.Kind)
	}
	return nil
}

func (b *ScreenBand) validate() error {
	if !finite(b.Low) || !finite(b.High) || b.Low > b.High {
		return errors.New("band needs finite low <= high")
	}
	return nil
}

func validFraction(f *float64) bool {
	return f == nil || (!math.IsNaN(*f) && *f >= 0 && *f <= 1)
}

func (b ScreenBlock) validateV2() error {
	switch b.Type {
	case ScreenBlockRingRow:
		r := b.RingRow
		if r == nil || len(r.Items) == 0 || len(r.Items) > 3 {
			return errors.New("ring_row needs one to three items")
		}
		ids := map[string]bool{}
		for _, item := range r.Items {
			if item.ID == "" || item.Title == "" || item.ValueText == "" {
				return errors.New("ring_row item needs id, title and value_text")
			}
			if ids[item.ID] {
				return fmt.Errorf("ring_row item id %q repeats", item.ID)
			}
			ids[item.ID] = true
			if !validFraction(item.Fraction) {
				return errors.New("ring_row fraction outside [0, 1]")
			}
			if item.AsOf != "" && !isDate(item.AsOf) {
				return errors.New("ring_row as_of must be YYYY-MM-DD")
			}
			if err := validateItemExtras(item.Navigation, item.Action); err != nil {
				return fmt.Errorf("ring_row item %q: %w", item.ID, err)
			}
		}
	case ScreenBlockChartLine:
		c := b.ChartLine
		if c == nil {
			return errors.New("chart_line needs a payload")
		}
		return validateValueChart("chart_line", c.Unit, c.Series, c.Points, c.Axis, c.Band)
	case ScreenBlockChartBar:
		c := b.ChartBar
		if c == nil {
			return errors.New("chart_bar needs a payload")
		}
		return validateValueChart("chart_bar", c.Unit, c.Series, c.Points, c.Axis, c.Band)
	case ScreenBlockText:
		t := b.Text
		if t == nil || len(t.Paragraphs) == 0 {
			return errors.New("text needs paragraphs")
		}
		for _, p := range t.Paragraphs {
			if strings.TrimSpace(p) == "" {
				return errors.New("text paragraphs are not empty")
			}
		}
	case ScreenBlockStat:
		s := b.Stat
		if s == nil || s.ValueText == "" || s.Label == "" {
			return errors.New("stat needs value_text and label")
		}
		if s.Badge != nil && s.Badge.Text == "" {
			return errors.New("stat badge needs text")
		}
		if s.AsOf != "" && !isDate(s.AsOf) {
			return errors.New("stat as_of must be YYYY-MM-DD")
		}
	case ScreenBlockCallout:
		c := b.Callout
		if c == nil || c.Title == "" {
			return errors.New("callout needs a title")
		}
		if c.Badge != nil && c.Badge.Text == "" {
			return errors.New("callout badge needs text")
		}
		for _, line := range c.Lines {
			if strings.TrimSpace(line) == "" {
				return errors.New("callout lines are not empty")
			}
		}
		if err := validateItemExtras(c.Navigation, c.Action); err != nil {
			return fmt.Errorf("callout: %w", err)
		}
	case ScreenBlockTileGrid:
		g := b.TileGrid
		if g == nil || len(g.Tiles) == 0 {
			return errors.New("tile_grid needs tiles")
		}
		ids := map[string]bool{}
		for _, tile := range g.Tiles {
			if tile.ID == "" || tile.Title == "" || tile.ValueText == "" {
				return errors.New("tile needs id, title and value_text")
			}
			if ids[tile.ID] {
				return fmt.Errorf("tile id %q repeats", tile.ID)
			}
			ids[tile.ID] = true
			if r := tile.Range; r != nil && (!finite(r.Low) || !finite(r.High) || !finite(r.Value) || r.Low > r.High) {
				return fmt.Errorf("tile %q range needs finite low <= high and a value", tile.ID)
			}
			if !validFraction(tile.Fraction) {
				return fmt.Errorf("tile %q fraction outside [0, 1]", tile.ID)
			}
			if tile.AsOf != "" && !isDate(tile.AsOf) {
				return errors.New("tile as_of must be YYYY-MM-DD")
			}
			if err := validateItemExtras(tile.Navigation, tile.Action); err != nil {
				return fmt.Errorf("tile %q: %w", tile.ID, err)
			}
		}
	}
	return nil
}

func validateValueChart(name, unit string, series []ScreenValueSeries, points []ScreenValuePoint, axis *ScreenAxis, band *ScreenBand) error {
	if unit == "" || len(series) == 0 || points == nil {
		return fmt.Errorf("%s needs unit, series and points", name)
	}
	if len(points) > 90 {
		return fmt.Errorf("%s carries at most 90 points", name)
	}
	ids := map[string]bool{}
	for _, s := range series {
		if s.ID == "" || s.Label == "" {
			return fmt.Errorf("%s series needs id and label", name)
		}
		if ids[s.ID] {
			return fmt.Errorf("%s series id %q repeats", name, s.ID)
		}
		ids[s.ID] = true
	}
	dates := map[string]bool{}
	for _, p := range points {
		if !isDate(p.Date) || p.Values == nil {
			return fmt.Errorf("%s point needs a YYYY-MM-DD date and values", name)
		}
		if dates[p.Date] {
			return fmt.Errorf("%s point date %s repeats", name, p.Date)
		}
		dates[p.Date] = true
		for id, value := range p.Values {
			if !ids[id] {
				return fmt.Errorf("%s point value for unknown series %q", name, id)
			}
			if !finite(value) {
				return fmt.Errorf("%s values must be finite", name)
			}
		}
	}
	if axis != nil {
		if (axis.Min != nil && !finite(*axis.Min)) || (axis.Max != nil && !finite(*axis.Max)) ||
			(axis.Min != nil && axis.Max != nil && *axis.Min > *axis.Max) {
			return fmt.Errorf("%s axis needs finite min <= max", name)
		}
	}
	if band != nil {
		if err := band.validate(); err != nil {
			return fmt.Errorf("%s %w", name, err)
		}
	}
	return nil
}
