package api

import (
	"math"
	"sort"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// SleepNight is one wake date of the per-night sleep series. Durations are
// hours with the same convention as the sleep_* metrics: asleep_hours is the
// source-reported asleep time (not time in bed) and awake_hours is awake time
// inside the sleep period. Stage fields are omitted when the metric has no
// value for that date.
//
// Efficiency is the canonical server verdict from the dbt macro
// recovery_sleep_assessment_v1 (percent, one decimal, the unit of Today's
// sleep.efficiency). It is omitted when the night is not eligible;
// efficiency_eligible and efficiency_reason say why. Clients must not
// recompute it from the hour fields.
//
// Coverage, InBedHours and StagePct come from the dbt macro
// sleep_night_composition_v1. Coverage says how much of the asleep time the
// source staged: complete (stages add up to the total), partial (a gap larger
// than 0.08 h is reported as unspecified) or coarse (the source reported no
// real stages, so all asleep time is unspecified). InBedHours is asleep plus
// awake time. StagePct is each stage's share of asleep time in percent, with
// the gap and coarse time counted as unspecified. All three are omitted when
// the night has neither a total nor any stage time.
type SleepNight struct {
	Date             string   `json:"date"`
	AsleepHours      *float64 `json:"asleep_hours,omitempty"`
	AwakeHours       *float64 `json:"awake_hours,omitempty"`
	DeepHours        *float64 `json:"deep_hours,omitempty"`
	REMHours         *float64 `json:"rem_hours,omitempty"`
	CoreHours        *float64 `json:"core_hours,omitempty"`
	UnspecifiedHours *float64 `json:"unspecified_hours,omitempty"`
	// Source is the stored name of the one device/source the server selected
	// for this night (the one asleep_hours comes from), using the canonical
	// sleep cross-validation pick. Omitted when the night's source cannot be
	// named (no hourly data, or several sources tie on the picked total).
	Source *string `json:"source,omitempty"`
	// StagesMeasured is true when the selected source reported at least one of
	// deep, rem or core for the night, and false when it reported only
	// unspecified or total sleep. Omitted when Source is omitted. When false,
	// deep_hours, rem_hours and core_hours are omitted; a stage value of 0 is
	// only returned when the source actually reported it.
	StagesMeasured   *bool          `json:"stages_measured,omitempty"`
	Efficiency       *float64       `json:"efficiency,omitempty"`
	EfficiencyValid  bool           `json:"efficiency_eligible"`
	EfficiencyReason string         `json:"efficiency_reason"`
	Coverage         *string        `json:"coverage,omitempty" jsonschema:"enum=complete,enum=partial,enum=coarse"`
	InBedHours       *float64       `json:"in_bed_hours,omitempty"`
	StagePct         *SleepStagePct `json:"stage_pct,omitempty"`
}

// SleepStagePct is each stage's share of the night's asleep time, in percent.
type SleepStagePct struct {
	Deep        float64 `json:"deep"`
	REM         float64 `json:"rem"`
	Core        float64 `json:"core"`
	Unspecified float64 `json:"unspecified"`
}

// SleepNightsResponse is the whole sleep-night series for a wake-date range,
// ascending by date, so a client needs one call instead of one per stage.
type SleepNightsResponse struct {
	From   string       `json:"from"`
	To     string       `json:"to"`
	Nights []SleepNight `json:"nights"`
}

// SleepNightMetricSeries holds the day-bucket series of each sleep_* metric
// exactly as /api/metrics/data serves them.
type SleepNightMetricSeries struct {
	Total, Deep, REM, Core, Unspecified, Awake []storage.DataPoint
	// Sources is the canonical per-wake-date source pick with that source's own
	// stage sums (storage.DB.SleepNightSources). Optional: without it the
	// source and stages_measured fields are omitted.
	Sources map[string]storage.SleepNightSource
	// Assessments is the dbt verdict per wake date (storage.DB.AssessSleepNights
	// over SleepNightRows). A night without one is reported as no data.
	Assessments map[string]storage.SleepNightAssessment
}

// SleepNightRows joins the metric series by wake date (ascending) into the
// per-night inputs of the dbt sleep assessment. A night with a named source
// takes its stage values from that source alone.
func SleepNightRows(s SleepNightMetricSeries) []health.SleepRow {
	rows, _, dates := joinSleepNights(s)
	out := make([]health.SleepRow, len(dates))
	for i, date := range dates {
		out[i] = *rows[date]
	}
	return out
}

// NewSleepNightsResponse joins the metric series by wake date and attaches the
// dbt verdict (s.Assessments) per night.
func NewSleepNightsResponse(from, to string, s SleepNightMetricSeries) SleepNightsResponse {
	rows, sources, dates := joinSleepNights(s)
	nights := make([]SleepNight, 0, len(dates))
	for _, date := range dates {
		r := rows[date]
		assessment, ok := s.Assessments[date]
		if !ok {
			assessment.Efficiency = health.SleepEfficiencyResult{EligibilityReason: health.SleepEligibilityDataMissing}
		}
		verdict := assessment.Efficiency
		night := SleepNight{
			Date:             date,
			AsleepHours:      r.Total,
			AwakeHours:       r.Awake,
			DeepHours:        r.Deep,
			REMHours:         r.REM,
			CoreHours:        r.Core,
			UnspecifiedHours: r.Unspecified,
			EfficiencyValid:  verdict.Eligible,
			EfficiencyReason: verdict.EligibilityReason,
			InBedHours:       assessment.InBedHours,
		}
		if assessment.Coverage != "" {
			coverage := assessment.Coverage
			night.Coverage = &coverage
		}
		if p := assessment.StagePct; p != nil {
			night.StagePct = &SleepStagePct{Deep: p.Deep, REM: p.REM, Core: p.Core, Unspecified: p.Unspecified}
		}
		if src, ok := sources[date]; ok {
			name := src.Source
			measured := r.Deep != nil || r.REM != nil || r.Core != nil
			night.Source, night.StagesMeasured = &name, &measured
		}
		if verdict.Efficiency != nil {
			pct := math.Round(*verdict.Efficiency*100*10) / 10
			night.Efficiency = &pct
		}
		nights = append(nights, night)
	}
	return SleepNightsResponse{From: from, To: to, Nights: nights}
}

func joinSleepNights(s SleepNightMetricSeries) (map[string]*health.SleepRow, map[string]storage.SleepNightSource, []string) {
	rows := map[string]*health.SleepRow{}
	row := func(date string) *health.SleepRow {
		r, ok := rows[date]
		if !ok {
			r = &health.SleepRow{Date: date}
			rows[date] = r
		}
		return r
	}
	assign := func(points []storage.DataPoint, set func(*health.SleepRow, *float64)) {
		for _, p := range points {
			if p.Date == "" || math.IsNaN(p.Qty) || math.IsInf(p.Qty, 0) {
				continue
			}
			v := p.Qty
			set(row(p.Date), &v)
		}
	}
	assign(s.Total, func(r *health.SleepRow, v *float64) { r.Total = v })
	assign(s.Deep, func(r *health.SleepRow, v *float64) { r.Deep = v })
	assign(s.REM, func(r *health.SleepRow, v *float64) { r.REM = v })
	assign(s.Core, func(r *health.SleepRow, v *float64) { r.Core = v })
	assign(s.Unspecified, func(r *health.SleepRow, v *float64) { r.Unspecified = v })
	assign(s.Awake, func(r *health.SleepRow, v *float64) { r.Awake = v })

	// A night with a named source takes its stage values from that source
	// alone, so the source, stages_measured and the stage fields agree.
	sources := map[string]storage.SleepNightSource{}
	for date, src := range s.Sources {
		r, ok := rows[date]
		if !ok || src.Source == "" {
			continue
		}
		sources[date] = src
		finite := func(v *float64) *float64 {
			if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
				return nil
			}
			return v
		}
		r.Deep, r.REM, r.Core = finite(src.Deep), finite(src.REM), finite(src.Core)
		r.Unspecified, r.Awake = finite(src.Unspecified), finite(src.Awake)
	}

	dates := make([]string, 0, len(rows))
	for date := range rows {
		dates = append(dates, date)
	}
	sort.Strings(dates)
	return rows, sources, dates
}

// MetricDataSummary describes the points of a MetricDataResponse so clients do
// not recompute it. last is the newest bucket value; avg, min and max are over
// the bucket values (qty) in the response, each already aggregated with
// aggregation; avg is the unweighted mean of those bucket values.
type MetricDataSummary struct {
	Last float64 `json:"last"`
	// Sum adds the bucket values; it means something only for aggregation SUM.
	Sum         *float64 `json:"sum,omitempty"`
	Avg         float64  `json:"avg"`
	Min         float64  `json:"min"`
	Max         float64  `json:"max"`
	Points      int      `json:"points"`
	Aggregation string   `json:"aggregation"`
	Rule        string   `json:"rule" jsonschema:"enum=unweighted_mean_of_bucket_values"`
}

// NewMetricDataSummary returns nil when there are no usable points.
func NewMetricDataSummary(points []storage.DataPoint, aggregation string) *MetricDataSummary {
	n := 0
	var sum, lo, hi, last float64
	for _, p := range points {
		if math.IsNaN(p.Qty) || math.IsInf(p.Qty, 0) {
			continue
		}
		if n == 0 {
			lo, hi = p.Qty, p.Qty
		}
		lo, hi = math.Min(lo, p.Qty), math.Max(hi, p.Qty)
		sum += p.Qty
		last = p.Qty
		n++
	}
	if n == 0 {
		return nil
	}
	return &MetricDataSummary{
		Last: last, Sum: &sum, Avg: sum / float64(n), Min: lo, Max: hi,
		Points: n, Aggregation: aggregation, Rule: "unweighted_mean_of_bucket_values",
	}
}

// ReadinessChange is the score change across the returned readiness window:
// last point minus first point (points ascending by date).
type ReadinessChange struct {
	FromDate  string `json:"from_date"`
	ToDate    string `json:"to_date"`
	FromScore int    `json:"from_score"`
	ToScore   int    `json:"to_score"`
	Delta     int    `json:"delta"`
}

// NewReadinessChange returns nil unless the window has at least two points.
// Dates without a score are skipped.
func NewReadinessChange(points []health.ReadinessPoint) *ReadinessChange {
	scored := health.ScoredReadinessPoints(points)
	if len(scored) < 2 {
		return nil
	}
	first, last := scored[0], scored[len(scored)-1]
	return &ReadinessChange{
		FromDate: first.Date, ToDate: last.Date,
		FromScore: first.Score, ToScore: last.Score, Delta: last.Score - first.Score,
	}
}

// MetricDataSummaryFromSeries builds the summary of a metric response from the
// dbt series summary (storage.SeriesSummary). It returns nil when the series
// had no usable point.
func MetricDataSummaryFromSeries(s storage.SeriesSummary, ok bool, aggregation string) *MetricDataSummary {
	if !ok || s.Points == 0 {
		return nil
	}
	return &MetricDataSummary{
		Last: s.Last, Sum: &s.Sum, Avg: s.Avg, Min: s.Min, Max: s.Max,
		Points: s.Points, Aggregation: aggregation, Rule: "unweighted_mean_of_bucket_values",
	}
}

// ReadinessChangeFromSeries builds the window change from the dbt series
// summary of the readiness scores. It returns nil below two points.
func ReadinessChangeFromSeries(s storage.SeriesSummary, ok bool) *ReadinessChange {
	if !ok || !s.HasChange {
		return nil
	}
	return &ReadinessChange{
		FromDate: s.FirstDate, ToDate: s.LastDate,
		FromScore: int(s.First), ToScore: int(s.Last), Delta: int(s.Delta),
	}
}
