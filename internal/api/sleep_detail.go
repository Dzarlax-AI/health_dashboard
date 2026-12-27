package api

import (
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// MetricCatalogItem keeps stable series identifiers separate from localized
// presentation. Count remains the number of hourly cache rows, not raw samples.
type MetricCatalogItem struct {
	Name         string `json:"name"`
	DisplayName  string `json:"display_name"`
	Units        string `json:"units"`
	Count        int    `json:"count"`
	Min          string `json:"min"`
	Max          string `json:"max"`
	UnitStatus   string `json:"unit_status,omitempty" jsonschema:"enum=known,enum=unknown,enum=mixed"`
	VariantLabel string `json:"variant_label,omitempty"`
	// AxisMin and AxisMax are an optional fixed chart scale hint from metric
	// metadata (the presentation catalog axis_hint). Both are omitted when the metric has
	// no sensible fixed scale; clients then auto-scale.
	AxisMin *float64 `json:"axis_min,omitempty"`
	AxisMax *float64 `json:"axis_max,omitempty"`
	// The fields below come from the metric presentation catalog and are
	// omitted for metrics it does not describe in depth. name stays the
	// machine id; display_name is the reader-facing name.
	ShortName string `json:"short_name,omitempty"`
	// Plain says in one sentence what the metric is.
	Plain string `json:"plain,omitempty"`
	// GoodWhen says which direction is good, in plain words.
	GoodWhen string `json:"good_when,omitempty"`
	// GoodDirection is the machine form of GoodWhen.
	GoodDirection string `json:"good_direction,omitempty" jsonschema:"enum=lower_better,enum=higher_better,enum=target_band,enum=neutral"`
	UnitLabel     string `json:"unit_label,omitempty"`
}

type SectionCatalogueEntry struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Icon     string `json:"icon"`
}

type SectionsResponse struct {
	Sections []SectionCatalogueEntry `json:"sections"`
}

type MetricQuantityResponse struct {
	Metric string                        `json:"metric"`
	Bucket string                        `json:"bucket"`
	Agg    string                        `json:"agg"`
	Points []storage.MetricQuantityPoint `json:"points"`
	// Provenance is "dbt" or "go" for daily step sums; omitted for other metrics.
	Provenance string `json:"provenance,omitempty"`
	// Summary is the server's summary of Points, the same as in the full view.
	// Omitted when there are no points.
	Summary *MetricDataSummary `json:"summary,omitempty"`
	// From and To echo the resolved inclusive date window (YYYY-MM-DD) after
	// applying days, defaults and the account time zone. Omitted for range=all.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// AxisMin and AxisMax: see MetricCatalogItem.
	AxisMin *float64 `json:"axis_min,omitempty"`
	AxisMax *float64 `json:"axis_max,omitempty"`
}

type MetricDataResponse struct {
	Metric         string                     `json:"metric"`
	Bucket         string                     `json:"bucket"`
	Agg            string                     `json:"agg"`
	BySource       bool                       `json:"by_source,omitempty"`
	Points         []storage.DataPoint        `json:"points,omitempty"`
	PointsBySource []storage.SourceDataPoints `json:"points_by_source,omitempty"`
	// Summary is the server's last/avg/min/max over Points. Omitted for
	// by_source responses and when there are no points.
	Summary *MetricDataSummary `json:"summary,omitempty"`
	// SummaryBySource is the same summary of each series in PointsBySource,
	// keyed by source. There is no summary across sources: adding or averaging
	// devices that measured the same time would count it twice.
	SummaryBySource map[string]MetricDataSummary `json:"summary_by_source,omitempty"`
	// From and To echo the resolved inclusive date window (YYYY-MM-DD) after
	// applying days, defaults and the account time zone.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// AxisMin and AxisMax: see MetricCatalogItem.
	AxisMin *float64 `json:"axis_min,omitempty"`
	AxisMax *float64 `json:"axis_max,omitempty"`
}

type MetricRangeResponse struct {
	Min string `json:"min"`
	Max string `json:"max"`
}

type SectionDetail struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Trend string `json:"trend"`
	Note  string `json:"note,omitempty"`
	// AsOf is the day (YYYY-MM-DD) the value was measured. Present whenever
	// known; clients show it only when it is not the profile's today.
	AsOf string `json:"as_of,omitempty"`
}

type SectionChart struct {
	Metric    string `json:"metric,omitempty"`
	Agg       string `json:"agg,omitempty"`
	Label     string `json:"label"`
	Unit      string `json:"unit,omitempty"`
	Color     string `json:"color,omitempty"`
	ColorDark string `json:"color_dark,omitempty"`
	// ColorToken names the design-system colour of the chart's domain so
	// native clients can theme it themselves. color and color_dark remain
	// the canonical hex fallbacks. Domain mapping: heart-rate metrics (HRV,
	// resting HR) -> heart; blood oxygen, VO2 max and respiratory rate ->
	// cardio; steps, energy and exercise -> activity; sleep stages -> sleep;
	// the readiness series -> readiness.
	ColorToken string `json:"color_token,omitempty" jsonschema:"enum=heart,enum=cardio,enum=activity,enum=sleep,enum=readiness,enum=warn,enum=good,enum=danger"`
	Type       string `json:"type,omitempty"`
	Stacked    bool   `json:"stacked,omitempty"`
	Virtual    bool   `json:"virtual,omitempty"`
}

type SectionExplain struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type SectionResponse struct {
	Key      string           `json:"key"`
	Title    string           `json:"title"`
	Summary  string           `json:"summary"`
	Details  []SectionDetail  `json:"details"`
	Charts   []SectionChart   `json:"charts"`
	Explains []SectionExplain `json:"explains"`
	// ActivityVsUsual is set for the activity section: the newest daily step
	// total against up to 30 earlier days, aligned by observed hour for today.
	Workouts        *health.WorkoutFeed     `json:"workouts,omitempty"`
	ActivityVsUsual *health.ActivityVsUsual `json:"activity_vs_usual,omitempty"`
}
