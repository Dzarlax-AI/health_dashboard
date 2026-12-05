package api

import "health-receiver/internal/storage"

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
}

type SectionChart struct {
	Metric    string `json:"metric,omitempty"`
	Agg       string `json:"agg,omitempty"`
	Label     string `json:"label"`
	Unit      string `json:"unit,omitempty"`
	Color     string `json:"color,omitempty"`
	ColorDark string `json:"color_dark,omitempty"`
	Type      string `json:"type,omitempty"`
	Stacked   bool   `json:"stacked,omitempty"`
	Virtual   bool   `json:"virtual,omitempty"`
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
}
