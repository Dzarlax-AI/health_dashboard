package health

import "time"

// RawMetrics holds pre-fetched time-series data for all health metrics.
// Values are ordered most-recent-first. All []float64 slices come from 30-day windows.
// StepsWithDates and HRVWithDates are from a 7-day window for the correlation chart.
type RawMetrics struct {
	LastDate string
	// Daily is the date-aligned source used by AI interpretation. Unlike the
	// legacy metric slices below, missing values remain nil on their calendar
	// day instead of being compacted away. This prevents a prior day's HRV,
	// sleep, or activity value from being compared with another metric from a
	// different day.
	Daily []DailyHealthMetrics `json:"daily,omitempty"`
	HRV   []float64
	RHR   []float64
	Sleep []float64
	Deep  []float64
	REM   []float64
	Awake []float64
	// NightSleep and Nap are written by the iOS client (health-sync) when
	// it can decompose sessions into one main night vs. naps. Only the
	// most-recent day is consumed today (dashboard sleep card override +
	// nap badge); slice form is kept consistent with the other sleep
	// fields so future trend uses fall in naturally. Empty when the iOS
	// app hasn't synced new-format data yet — caller must fall back to
	// `Sleep` in that case.
	NightSleep       []float64
	NightSleepByDate []DatedSample `json:"-"`
	// SleepUsual is the usual sleep in hours by wake date (usual_hours of
	// grid_sleep_days); a date without one has no entry.
	SleepUsual map[string]float64 `json:"-"`
	// A published sleep block explicitly owns presence and absence of each
	// current-night stage in ReadinessEvidence.
	SleepStagesDateAligned bool `json:"-"`
	Nap                    []float64
	// NapToday is today's nap_total only (0 when no nap today). Separate
	// from Nap[0] because the slice filters qty>0 — the latest entry can
	// be from any prior day someone napped, which would mis-attribute the
	// dashboard nap badge to today.
	NapToday  float64
	Steps     []float64
	Cal       []float64
	Exercise  []float64
	SpO2      []float64
	VO2       []float64
	Resp      []float64
	WristTemp []float64
	// For correlation chart
	StepsWithDates []DatedSample
	HRVWithDates   []DatedSample

	// Intraday partial-day totals — used by Energy Bank to drain capacity in
	// proportion to today's accumulating activity. Read from hourly_metrics
	// where SUBSTRING(hour,1,10) = today, source-deduplicated.
	StepsToday        float64
	ActiveEnergyToday float64
	// Chronic 28-day averages (excluding today) — denominators for ACWR-style
	// load ratio (Gabbett 2016). Read from daily_scores.
	StepsChronic28d        float64
	ActiveEnergyChronic28d float64

	// SleepRegularityIndex (Phillips & Czeisler 2017) over a rolling 14-day
	// window of minute-level sleep state. Range 0–100 (negative theoretically
	// possible but practically unseen). Higher = more consistent sleep/wake
	// times. Nil when the user does not yet have ≥7 days of per-segment
	// sleep data (HAE midnight-summary nights cannot drive this — only iOS
	// per-segment pushes can — see Todoist 6gXg6hFjPwmJXchf for the iOS
	// task). Tier mapping per UK Biobank 2025 (ref 33 in SCORING.md): >75
	// green, 50–75 amber, <50 red.
	SleepRegularityIndex *float64
	// SleepRegularityNights is the number of distinct calendar days that
	// contributed minute-level state to the SRI computation. Surfaced so
	// the section detail can render "(n=12)" when partial.
	SleepRegularityNights int

	// ReadinessEvidence is the date-aligned serving-safety input for today's
	// readiness. It prevents compressed metric slices from shifting a prior
	// day's value into today's acute slot when today's data is missing.
	ReadinessEvidence *ReadinessEvidenceInput

	// Readiness formula 5 night series (plan 2026-12-08-readiness-v5-night-window.md).
	// NightWindow marks RawMetrics built by a night-window reader: the readiness
	// input then carries NightHR/NightHRV (newest first, one value per night, one
	// cohort, at most the 30 calendar days D-29..D) instead of the HRV/RHR day
	// series. None of these fields is serialised.
	NightWindow     bool         `json:"-"`
	NightHR         []NightValue `json:"-"`
	NightHRV        []NightValue `json:"-"`
	NightHRVQuality string       `json:"-"`
	// DeviceSleep is the sleep of formula 9; nil when no pass has built the device nights, and sleep is then
	// the day totals of Sleep and Daily.
	DeviceSleep *DeviceSleepSeries `json:"-"`
	// EnergyNight is the night-series input of the Energy verdict (HRV z, heart-rate z); nil when the night
	// window was not loaded.
	EnergyNight *EnergyNightVitals `json:"-"`
	// LatestNightHR / LatestNightHRV are the display-only "latest eligible night"
	// values (any age, any cohort, never later than LastDate); nil when no night
	// ever qualified. They never enter the score.
	LatestNightHR  *LatestNight `json:"-"`
	LatestNightHRV *LatestNight `json:"-"`
}

// DeviceSleepSeries is the hours asleep of the night of LastDate and the 29 before it as one device recorded
// them, newest first, nil on a day without a night of that device. Nights is empty when LastDate has no sleep.
type DeviceSleepSeries struct {
	Source string
	Nights []*float64
}

// NightValue is one night of a readiness formula 5 channel: the median of the eligible points of the
// night window, keyed by the wake date. The receipt of formula 5 carries these objects.
type NightValue struct {
	Date          string  `json:"date"` // wake date YYYY-MM-DD
	Value         float64 `json:"value"`
	N             int     `json:"n"`
	CoverageH     float64 `json:"coverage_h"`
	Device        string  `json:"device"`
	Epoch         string  `json:"epoch"`
	Method        string  `json:"method"`
	PointsVersion string  `json:"points_version"`
}

// LatestNight is the newest eligible night of a channel with its date (display only).
type LatestNight struct {
	Value  float64
	Date   string // wake date
	N      int
	Source string // device (source name)
}

// LatestNightValue is the transport form of LatestNight: the newest eligible night of a channel with
// its wake date, for display only. It never enters the score and is omitted when no night qualified
// (never a 0 or an average).
type LatestNightValue struct {
	Value     float64 `json:"value"`
	NightDate string  `json:"night_date"` // wake date YYYY-MM-DD
	N         int     `json:"n"`
	Source    string  `json:"source,omitempty"`
}

// Transport returns the wire form of the latest night, nil when there is none.
func (l *LatestNight) Transport() *LatestNightValue {
	if l == nil {
		return nil
	}
	return &LatestNightValue{Value: l.Value, NightDate: l.Date, N: l.N, Source: l.Source}
}

// Readiness component bases of formula 5: a score over all three components is full, over two partial.
const (
	ReadinessBasisFull    = "full"
	ReadinessBasisPartial = "partial"
	// ReadinessWindowNight marks a component computed from the night window (formula 5).
	ReadinessWindowNight = "night"
)

// DailyHealthMetrics contains all AI-facing daily values for one calendar
// date. Pointer fields distinguish a missing measurement from a measured
// value without shifting neighbouring days in the series.
type DailyHealthMetrics struct {
	Date        string   `json:"date"`
	HRV         *float64 `json:"hrv,omitempty"`
	RHR         *float64 `json:"rhr,omitempty"`
	Sleep       *float64 `json:"sleep,omitempty"`
	Deep        *float64 `json:"deep,omitempty"`
	REM         *float64 `json:"rem,omitempty"`
	Core        *float64 `json:"core,omitempty"`
	Unspecified *float64 `json:"unspecified,omitempty"`
	Awake       *float64 `json:"awake,omitempty"`
	Steps       *float64 `json:"steps,omitempty"`
	Calories    *float64 `json:"calories,omitempty"`
	Exercise    *float64 `json:"exercise,omitempty"`
	SpO2        *float64 `json:"spo2,omitempty"`
	VO2         *float64 `json:"vo2,omitempty"`
	Resp        *float64 `json:"resp,omitempty"`
	WristTemp   *float64 `json:"wrist_temp,omitempty"`
}

// MorningInsightEvidence is the provider-neutral, auditable input for the
// single structured AI briefing call. Verdict and Action are resolved by
// server policy before the model is called; the model may explain them but
// never replace them.
type MorningInsightEvidence struct {
	FactContext        *InsightFactContext               `json:"fact_context,omitempty"`
	NightSleep         *MorningReportSleep               `json:"night_sleep,omitempty"`
	PreliminaryOptions *PreliminaryMorningInsightOptions `json:"preliminary_explanations,omitempty"`
	Date               string                            `json:"date"`
	Verdict            string                            `json:"verdict"`
	VerdictLabel       string                            `json:"verdict_label"`
	VerdictReason      string                            `json:"verdict_reason"`
	Action             string                            `json:"action"`
	Reasons            []MorningInsightReason            `json:"reasons"`
	Sections           []MorningInsightSection           `json:"sections"`
	Daily              []DailyHealthMetrics              `json:"daily"`
	EnergyBank         *EnergyBank                       `json:"energy_bank,omitempty"`
	Readiness          MorningReadinessContext           `json:"readiness"`
}

// PreliminaryMorningInsightOptions are server-authored statements the AI may
// select while the current sleep record is still preliminary. The provider
// returns only an ID; persistence uses the matching server text.
type PreliminaryMorningInsightOptions struct {
	Activity []MorningInsightOption `json:"activity"`
	Recovery []MorningInsightOption `json:"recovery"`
}

type MorningInsightOption struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// MorningInsightSection preserves the localized rule-based section result
// that the model may explain. Details are server-computed facts, not model
// suggestions.
type MorningInsightSection struct {
	Key     string           `json:"key"`
	Status  string           `json:"status"`
	Summary string           `json:"summary"`
	Details []BriefingDetail `json:"details"`
}

// MorningInsightReason is a localized, rule-based fact selected for the
// compact morning report. Key and Section are stable machine identifiers.
type MorningInsightReason struct {
	Key      string `json:"key"`
	Section  string `json:"section"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
}

type MorningReadinessContext struct {
	Score      int    `json:"score"`
	RawScore   int    `json:"raw_score"`
	Label      string `json:"label"`
	Confidence string `json:"confidence,omitempty"`
	Status     string `json:"status,omitempty"`
	CapReason  string `json:"cap_reason,omitempty"`
	// Date is the day Score belongs to when it differs from the evidence day.
	Date string `json:"date,omitempty"`
}

// DatedSample is a single metric data point paired with its calendar date.
type DatedSample struct {
	Date string
	Val  float64
}

// DatedValue is a value together with the day it was measured. Clients show
// the date when it is not the profile's today.
type DatedValue struct {
	Value float64 `json:"value"`
	Date  string  `json:"date"` // YYYY-MM-DD
}

type BriefingDetail struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Note  string `json:"note"`
	Trend string `json:"trend"` // "up", "down", "stable"
	// AsOf is the day (YYYY-MM-DD) of the row that supplied Value. Always
	// set when known; clients show it only when it is not today.
	AsOf string `json:"as_of,omitempty"`
}

type BriefingSection struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Icon   string `json:"icon"`
	Status string `json:"status"` // "good", "fair", "low"
	// StatusLabel is the localized rendering of Status for clients
	// (especially iOS) that should not maintain a parallel i18n table
	// for server enums. Populated by EnrichLabels at briefing time.
	StatusLabel string           `json:"status_label,omitempty"`
	Summary     string           `json:"summary"`
	Details     []BriefingDetail `json:"details"`
	// ExplanationKey is section_sleep or section_recovery when GET
	// /api/explanations/{key} can explain the status; absent otherwise.
	ExplanationKey string `json:"explanation_key,omitempty"`
	// Steps are the scored parts behind the status, from briefing_section_notes_v1.
	Steps []SectionStep `json:"steps,omitempty"`
}

// SectionStep is one scored part of a section status: the measured value, the
// points it earned and the most it could. Aux is a second number of the part
// (the HRV tolerance in percent).
type SectionStep struct {
	Key    string   `json:"key"`
	Value  *float64 `json:"value,omitempty"`
	Aux    *float64 `json:"aux,omitempty"`
	Points int      `json:"points"`
	Max    int      `json:"max"`
}

type CorrelationPoint struct {
	Date string  `json:"date"`
	Load float64 `json:"load"`
	HRV  float64 `json:"hrv"`
}

type Insight struct {
	Text string `json:"text"`
	Type string `json:"type"` // "positive" or "warning"
}

type SleepSourceSummary struct {
	Source      string  `json:"source"`
	Total       float64 `json:"total"`
	Deep        float64 `json:"deep"`
	REM         float64 `json:"rem"`
	Core        float64 `json:"core"`
	Unspecified float64 `json:"unspecified,omitempty"`
	Awake       float64 `json:"awake"`
}

type SleepAnalysis struct {
	Nights      int                  `json:"nights"`
	TotalAvg    float64              `json:"total_avg"`
	LatestTotal *float64             `json:"latest_total,omitempty"`
	LatestDate  string               `json:"latest_date,omitempty"`
	DeepAvg     float64              `json:"deep_avg"`
	REMAvg      float64              `json:"rem_avg"`
	AwakeAvg    float64              `json:"awake_avg"`
	Efficiency  float64              `json:"efficiency"`
	Sources     []SleepSourceSummary `json:"sources,omitempty"`
}

const (
	SleepQualityConfidenceFinal   = "final"
	SleepQualityConfidencePartial = "partial"
	SleepQualityConfidenceMissing = "missing"
	SleepQualityConfidenceLow     = "low"
)

// ActivityVsUsual compares the newest daily total with the median of the 28
// prior days (BaselineAvg, at least 10 of them) through the same observed hour for today. Date is the day of Value,
// which is the latest value, not necessarily today. Clients draw it as is.
type ActivityVsUsual struct {
	Value        float64 `json:"value"`
	BaselineAvg  float64 `json:"baseline_avg"`
	BaselineDays int     `json:"baseline_days"`
	PctOfUsual   int     `json:"pct_of_usual"`
	// ProgressPct is the gauge fill: PctOfUsual capped at 100.
	ProgressPct int    `json:"progress_pct"`
	Date        string `json:"date"` // YYYY-MM-DD
}

// SleepTile is what the dashboard sleep tile shows (dbt macro sleep_tile_v1):
// the score when there is one, otherwise the latest recorded night with its
// own date, never an average. Mode "none" means there is nothing to show.
type SleepTile struct {
	Mode  string  `json:"mode" jsonschema:"enum=score,enum=duration,enum=none"`
	Value float64 `json:"value,omitempty"` // score percent, or hours for mode duration
	Date  string  `json:"date,omitempty"`  // YYYY-MM-DD the value belongs to
}

// SleepQualityBreakdown exposes the factors behind the existing EnergyBank
// SleepQuality score. Pointer components stay nil when the source did not
// provide enough stage data, so API consumers cannot confuse missing input
// with a measured zero.
type SleepQualityBreakdown struct {
	ScorePct      *int   `json:"score_pct,omitempty"`
	DurationPct   int    `json:"duration_pct"`
	ContinuityPct *int   `json:"continuity_pct,omitempty"`
	StructurePct  *int   `json:"structure_pct,omitempty"`
	Confidence    string `json:"confidence"`
	// ExplanationKey is "sleep_score" when GET /api/explanations/sleep_score
	// can explain this score. Set by the transport handler, never stored.
	ExplanationKey string `json:"explanation_key,omitempty"`
}

// DashboardTodayGuidance is the single prescriptive message shown in the
// dashboard hero after EnergyBank overrides and safety caps have settled.
type DashboardTodayGuidance struct {
	Action     string     `json:"action"`
	Label      string     `json:"label"`
	Summary    string     `json:"summary"`
	Reason     string     `json:"reason"`
	Confidence string     `json:"confidence"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

type MetricCard struct {
	Name   string `json:"name"`
	Metric string `json:"metric"`
	Value  string `json:"value"`
	Unit   string `json:"unit"`
	// Badge is an optional small annotation rendered next to the value —
	// e.g. "+45m nap" on the sleep card when the user napped today.
	// Empty string means no badge.
	Badge string `json:"badge,omitempty"`
	// Existing single-baseline trend (vs full 30-day average) — kept for
	// backwards-compatibility with the current dashboard template.
	TrendPct    float64 `json:"trend_pct"`
	TrendLabel  string  `json:"trend_label"`
	TrendStatus string  `json:"trend_status"`
	// Bevel-style dual baseline view: short-term (7d) and long-term (30d)
	// deltas displayed side-by-side so users see both acute response and
	// longer-term drift (Altini 2021, Beattie 2024).
	Trend7dPct     float64 `json:"trend_7d_pct"`
	Trend7dLabel   string  `json:"trend_7d_label,omitempty"`
	Trend7dStatus  string  `json:"trend_7d_status,omitempty"`
	Trend30dPct    float64 `json:"trend_30d_pct"`
	Trend30dLabel  string  `json:"trend_30d_label,omitempty"`
	Trend30dStatus string  `json:"trend_30d_status,omitempty"`
	// AsOf is the day (YYYY-MM-DD) of the row that supplied Value (the
	// newest recorded day for this metric, which may be older than today).
	AsOf string `json:"as_of,omitempty"`
}

// ReadinessPoint is a single historical readiness data point.
// Band is the same stable enum key used on BriefingResponse — exposed
// here too so consumers of /api/readiness-history (and the MCP
// `get_readiness_history` tool) don't have to reapply the threshold
// logic locally. Per-call cost is negligible (one ReadinessBand()
// switch per row), and it keeps the "single source of truth" property
// from drifting between endpoints.
//
// NoScore marks a date whose components did not make a score (formula 4:
// no_components / insufficient_components). Such a point is stored as NULL in
// daily_scores, never as 0 or a neutral 70, and is not served: the released iOS
// app decodes every point strictly, so the history response simply has no point
// for that date. Score is meaningless when NoScore is set.
type ReadinessPoint struct {
	Date    string `json:"date"`
	Score   int    `json:"score"`
	Band    string `json:"band,omitempty"`
	NoScore bool   `json:"-"`
}

// ScoredReadinessPoints drops the points without a score.
func ScoredReadinessPoints(points []ReadinessPoint) []ReadinessPoint {
	out := make([]ReadinessPoint, 0, len(points))
	for _, p := range points {
		if !p.NoScore {
			out = append(out, p)
		}
	}
	return out
}

// Alert is a health anomaly notification (not a score component).
type Alert struct {
	Text     string `json:"text"`
	Severity string `json:"severity"` // "warning", "critical"
	Metric   string `json:"metric"`   // "respiratory_rate", "wrist_temperature", "hrv_cv"
}

// IllnessSuspicion is an experimental, evidence-bound signal for acute
// same-day patterns that are consistent with illness or respiratory stress.
// It is not a diagnosis; EnergyBank may only use it for conservative safety
// caps, never to make a more aggressive recommendation.
type IllnessSuspicion struct {
	Date         string                  `json:"date"`
	Confidence   string                  `json:"confidence"` // none | low | moderate | high
	Pattern      string                  `json:"pattern,omitempty"`
	Reason       string                  `json:"reason"`
	Experimental bool                    `json:"experimental"`
	Signals      []IllnessEvidenceSignal `json:"signals,omitempty"`
	StressFlags  []string                `json:"stress_flags,omitempty"`
}

// IllnessEvidenceSignal is a single auditable contributor to
// IllnessSuspicion. Missing/warmup channels can appear here with Status set
// so clients do not mistake absent evidence for normal evidence.
type IllnessEvidenceSignal struct {
	Metric          string               `json:"metric"`
	Kind            string               `json:"kind"`      // metric | spo2_cluster | stress_flag | subjective
	Role            string               `json:"role"`      // primary | support | context
	Category        string               `json:"category"`  // respiratory | oxygen | autonomic | temperature | sleep | subjective | stress_flag
	Direction       string               `json:"direction"` // high | low | present | missing
	Strength        string               `json:"strength"`  // weak | mild | strong | missing | warmup
	Status          string               `json:"status"`    // ok | missing | warmup | stale | confounded
	Contributes     bool                 `json:"contributes"`
	Value           *float64             `json:"value,omitempty"`
	Baseline        *float64             `json:"baseline,omitempty"`
	DeltaAbs        *float64             `json:"delta_abs,omitempty"`
	ZScore          *float64             `json:"z_score,omitempty"`
	Unit            string               `json:"unit,omitempty"`
	Method          string               `json:"method,omitempty"`
	ActivityContext string               `json:"activity_context,omitempty"` // normal | high | unknown
	Evidence        string               `json:"evidence"`
	Sources         []SpO2SourceEvidence `json:"sources,omitempty"`
}

// IllnessEvidenceInput is the date-aligned input shape for
// ComputeIllnessSuspicion. Storage owns constructing this for the evaluated
// local date; callers must not infer acute evidence from compressed
// RawMetrics slice indexes.
type IllnessEvidenceInput struct {
	Date                 string
	RespiratoryRate      *MetricEvidenceInput
	SpO2Average          *MetricEvidenceInput
	SpO2LowCluster       *SpO2ClusterEvidence
	SpO2LowLevel         *string // low readings against the usual share; nil: the fixed counts
	RHR                  *MetricEvidenceInput
	HRV                  *MetricEvidenceInput
	SleepDisruption      *MetricEvidenceInput
	SustainedHRLoad      *MetricEvidenceInput
	WristTempDeviation   *MetricEvidenceInput
	StressFlags          []string
	SubjectiveCheckin    *SubjectiveCheckinSummary
	ObjectivePatternDays int
	AutonomicPatternDays int
}

type MetricEvidenceInput struct {
	Metric          string
	Value           float64
	Baseline        float64
	ZScore          float64
	Unit            string
	Method          string
	Status          string // ok | missing | warmup | stale; only ok may classify (never as normal)
	ActivityContext string // normal | high | unknown; used by sustained_hr_load
	// Personal load thresholds of sustained_hr_load (illness_hr_load_v2); nil: the fixed 1.5 / 2.0.
	LoadMildThreshold   *float64
	LoadStrongThreshold *float64
}

type SpO2ClusterEvidence struct {
	Status        string // ok | missing | warmup
	ValidReadings int
	Below94Count  int
	Below92Count  int
	Min           float64
	Avg           float64
	Sources       []SpO2SourceEvidence
}

type SpO2SourceEvidence struct {
	Source       string  `json:"source"`
	Count        int     `json:"count"`
	Below94Count int     `json:"below_94_count"`
	Below92Count int     `json:"below_92_count"`
	Min          float64 `json:"min"`
	Avg          float64 `json:"avg"`
	Window       string  `json:"window,omitempty"` // sleep | daytime | mixed | unknown
}

// HeadlineSignal is the most notable cross-metric signal of the day.
// Surfaced at the top of the briefing so a single insight doesn't get
// buried among "all good" section cards. Built on the converging-evidence
// principle (Meeusen 2013, Plews 2014, MDPI HF 2025): single-metric "good"
// in the presence of multiple stress signals is clinically misleading.
type HeadlineSignal struct {
	// Semantic key for UI: "stress", "sleep_debt", "elevated_rhr",
	// "depressed_hrv", "good_recovery", "stable" (or empty if no headline).
	Key      string                `json:"key"`
	Severity string                `json:"severity"`          // "warning", "info", "positive"
	Title    string                `json:"title"`             // short one-liner
	Detail   string                `json:"detail"`            // 1-2 sentence explanation citing concrete numbers
	Metrics  []HeadlineMetricDelta `json:"metrics,omitempty"` // contributing deltas
}

// EnergyLoadInputs retains the exact inputs selected for this briefing's
// activity and overnight stress indices. Activity sums without samples are
// zero in the legacy solver, so the presenter cannot infer measured inactivity.
type EnergyLoadInputs struct {
	Date              string
	Steps, UsualSteps float64
	Kcal, UsualKcal   float64
	HRVZ, RHRZ        *float64
}

// EnergyBank is a Bevel-inspired prescriptive metric: the user's "energy
// budget" for the day. Capacity is set at briefing time from sleep + recovery
// scores, drains throughout the day from observed activity (ACWR-style ratio
// vs 28-day chronic) and autonomic stress (one-sided HRV/RHR z-scores), and
// maps to a plain-language action verdict via Plews-style HRV-guided thresholds.
//
// Headline answers "what's notable today?"; EnergyBank answers "what should
// you do?". Intentionally a separate field so the two signals stay legible.
type EnergyBank struct {
	LoadInputs *EnergyLoadInputs `json:"-"`
	Capacity   int               `json:"capacity"` // 0-100, set at briefing time
	// MorningLevel is the morning level exactly as the energy snapshot
	// recorded it (0-100). Unlike Capacity it is never rebuilt from the
	// clamped current value plus drain; nil when it was not recorded.
	MorningLevel *int `json:"morning_level,omitempty"`
	Current      int  `json:"current"` // 0-100, capacity - drain
	// FillPct is the ring fill: round(Current / Capacity * 100). Nil when
	// Capacity is 0 or the energy display macro did not run. Optional, so
	// older clients ignore it.
	FillPct    *int `json:"fill_pct,omitempty"`
	DrainSoFar int  `json:"drain_so_far"` // 0-100, total accumulated drain
	// Strain is the activity load of the unified grid (DaySignals: load_pct
	// rounded, not capped, 100 = a usual whole day; else load_f4). Stress is
	// the night autonomic stress of the wake date on the grid (100 x min(1,
	// (max(0, night RHR z) + max(0, -night HRV z)) / 2)); the daytime stress
	// index is DaySignals.DayStress. Both are required ints for released
	// clients, so when the grid has no value they keep the legacy formula 4
	// numbers. The energy computation never reads these presented values.
	Strain        int    `json:"strain"`
	Stress        int    `json:"stress"`
	ActionVerdict string `json:"action_verdict"` // enum: push_hard|moderate|active_recovery|rest|insufficient_data
	// VerdictLabel is the localized short rendering of ActionVerdict.
	// Populated by EnrichLabels so iOS / other consumers don't need a
	// parallel i18n map for energy_verdict_<verdict>.
	VerdictLabel string `json:"verdict_label,omitempty"`
	// VerdictSeverity is the closed-vocabulary classification of the
	// verdict (one of: critical|warning|info|neutral|pending|good).
	// Same vocabulary as FlagDetail.Severity so iOS uses a single
	// severity → DS token map across both surfaces. Empty when the
	// verdict has no mapping (treated as neutral by clients).
	VerdictSeverity string                `json:"verdict_severity,omitempty"`
	VerdictReason   string                `json:"verdict_reason"` // localised one-sentence rationale
	Components      []EnergyBankComponent `json:"components,omitempty"`
	// HRVZRaw is today's HRV z-score against personal baseline (negative =
	// vagal depression = parasympathetic underactivity). Exposed because
	// downstream consumers — the storage-layer v2 override block, the AI
	// prompt path — re-evaluate the verdict on different bank inputs
	// (v1 current vs v2 bank) and need the same HRV gate the energy
	// kernel used. Persisting it on the struct keeps "what HRV state
	// drove this verdict" auditable instead of recomputing it from raw
	// HRV in every caller.
	HRVZRaw float64 `json:"hrv_z_raw"`
	// HRVZAbsent is true when there is no night HRV z (no night, or its baseline is still warming). HRVZRaw is
	// then 0 and must not be read as "normal"; the verdict ignores the HRV gate. Optional on the wire.
	HRVZAbsent bool `json:"hrv_z_absent,omitempty"`
	// RestoreDelta and SnapshotComponents come from the same energy result
	// that supplied Current, Capacity and DrainSoFar (the stored snapshot or
	// the rollout bank). They are not part of the API; the "Why?" explanation
	// reads them so it never mixes numbers of two calculations. nil when that
	// result does not carry them.
	RestoreDelta       *int               `json:"-"`
	SnapshotComponents map[string]float64 `json:"-"`
	// DisplayBand is the energy_display_v1 band for Current (good|medium|
	// low|critical). Not part of the API; Level reads it.
	DisplayBand string `json:"-"`
	// Flags is the v2.0 imputed-data set plus the §4.3 v2.2 stress
	// flags computed by the storage orchestrator. Currently populated:
	//   - imputed_sleep        (v2.0; formula 4 and older history)
	//   - missing_sleep_input  (formula 5: no night, the bank holds)
	//   - efficiency_unknown   (formula 5: awake time not recorded)
	//   - duration_only        (formula 5: total known, no deep/rem)
	//   - imputed_activity     (v2.0)
	//   - stale_stress         (§0 blocker 3 — HR coverage < 8h awake, day ended)
	//   - data_accruing        (§0 blocker 3 — HR coverage < 8h awake, day still in progress)
	//   - calibration_warmup   (§4.1 — PersonalBaseline still in 3-6 sample range)
	//   - acute_stress             (§4.3 — any hour z>+2 in awake window)
	//   - sustained_load           (§4.3 — ≥4h consecutive z>+1)
	//   - illness_signature        (§4.3 — temp ↑ AND resp ↑ AND HRV ↓, each >1 SD)
	//   - recovery_debt            (§4.3 — overnight HRV ↓ >1 SD AND overnight RHR ↑ >0.5 SD)
	//
	// Hero UI renders this list as a single colour-coded indicator
	// with expand-on-tap detail; AI verdict layer reads it to override
	// push_hard recommendation on illness_signature.
	Flags []string `json:"flags,omitempty"`
	// FlagDetails is the localized rendering of Flags for consumers that
	// shouldn't maintain a parallel i18n table. One entry per flag; the
	// stable Key matches the corresponding entry in Flags. Label and
	// Description are empty strings for flags without a localization
	// (e.g. imputed_* or future server-only flags) so clients can
	// detect "no localization yet" without rendering a missing tile.
	FlagDetails []FlagDetail `json:"flag_details,omitempty"`
	// ValueDate is the ISO date the number comes from. Set only while today's
	// bank is held (flag missing_sleep_input): then Current is the last
	// non-held value and clients show it "as of" this date. Absent otherwise.
	ValueDate string `json:"value_date,omitempty"`
	// Availability is "final" when the morning basis of the day (the night) has arrived and the
	// day's data is arriving, "preliminary" otherwise (EnergyAvailability). A preliminary bank is
	// still shown with its date; missing hours never lower it. Optional on the wire.
	Availability string `json:"availability,omitempty"`
	// AvailabilityReason says why the bank is preliminary: night_pending (no night yet; the value
	// is the last measured one, see ValueDate) or activity_pending (no activity data of the day
	// has arrived; the remaining bank is the morning capacity). Empty when final.
	AvailabilityReason string `json:"availability_reason,omitempty"`
	// AvailabilityLabel is the localized quiet label of a preliminary bank («предварительно»).
	AvailabilityLabel string `json:"availability_label,omitempty"`
	// ExplanationKey is "energy" when GET /api/explanations/energy can explain
	// this bank. Set by the transport handler, never stored.
	ExplanationKey string `json:"explanation_key,omitempty"`
}

// FlagDetail carries the stable key alongside its localized rendering so
// downstream UIs can render a chip without needing a parallel i18n map.
// Built by EnrichLabels from the EnergyBank.Flags list; consumers that
// need raw enum values keep reading Flags.
type FlagDetail struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
	// Severity is a closed-vocabulary classification (one of:
	// critical|warning|info|neutral|pending|good) so iOS maps
	// severity → DS colour token instead of key → token. A new
	// server-side flag automatically renders with the correct
	// visual emphasis without an iOS update. Empty when the flag
	// has no mapping yet (treated as default neutral by clients).
	Severity string `json:"severity,omitempty"`
}

// VerdictBands holds the per-user calibrated thresholds for translating
// the EnergyBank "current" (v1) or "bank" (v2) score into an action
// verdict. Personal bands are derived from the user's own
// energy_snapshots percentile distribution once enough data exists;
// before then the formula falls back to documented defaults derived
// from a single reference user's 459-day distribution (see
// DefaultV2VerdictBands).
//
// Source records the broad calibration family for backward-compatible
// clients. CalibrationMode carries the precise mode so mixed-formula
// warmup and default warmup are not hidden behind the legacy "personal"
// / "default" labels. NDataPoints is retained for compatibility and
// means distinct eligible local dates used for returned non-default
// bands, never raw snapshot rows. In default modes it stays zero; use
// LatestFormulaDays and CompatibleFormulaDays for warmup diagnostics.
type VerdictBands struct {
	Rest                  int    `json:"rest"`                    // ≤ this → rest
	Recovery              int    `json:"recovery"`                // ≤ this → active_recovery
	PushHard              int    `json:"push_hard"`               // ≥ this AND HRV gate → push_hard
	Source                string `json:"source"`                  // "personal" | "default" | "manual"
	NDataPoints           int    `json:"n_data_points"`           // distinct eligible dates used for non-default bands
	CalibrationMode       string `json:"calibration_mode"`        // personal_latest_formula | personal_mixed_formula_warmup | provisional_compatible_formula_warmup | default_warmup | default
	UsedDays              int    `json:"used_days"`               // distinct eligible dates used for returned non-default bands
	LatestFormulaDays     int    `json:"latest_formula_days"`     // distinct eligible dates for current formula
	CompatibleFormulaDays int    `json:"compatible_formula_days"` // distinct eligible dates after compatibility whitelist
	// Formula is the bands formula: 2 calibrates on morning capacity (Energy revision 6) and pairs
	// with energy_guidance_v2; 0 or 1 is the end-of-day bank scale of energy_guidance_v1.
	Formula int `json:"-"`
}

// Level is the energy_display_v1 band (critical|low|medium|good) of the bank,
// so the dashboard can pick a colour and a plain-language explanation. The
// macro owns the thresholds; a bank the macro has not evaluated has no band
// and Level is empty.
func (e *EnergyBank) Level() string {
	if e == nil {
		return ""
	}
	return e.DisplayBand
}

// EnergyBankComponent breaks down the capacity/strain/stress numbers so the
// dashboard and AI briefing can show *why* the verdict is what it is.
type EnergyBankComponent struct {
	Name  string `json:"name"` // morning_capacity | activity_load | autonomic_stress
	Value int    `json:"value"`
	Note  string `json:"note"` // free-form provenance ("steps 8200 vs 28d avg 7400")
}

// HeadlineMetricDelta carries the concrete number behind a headline:
// metric name, today's value, baseline, and the deviation expressed
// both as absolute and as z-score (preferred per Plews 2014, Dial 2025).
type HeadlineMetricDelta struct {
	Metric   string  `json:"metric"`
	Value    float64 `json:"value"`
	Baseline float64 `json:"baseline"`
	DeltaAbs float64 `json:"delta_abs"` // value - baseline, in metric's native unit
	DeltaPct float64 `json:"delta_pct"`
	ZScore   float64 `json:"z_score"`
	Unit     string  `json:"unit"`
}

type BriefingResponse struct {
	Date string `json:"date"`
	// Today is the profile's local calendar day (YYYY-MM-DD). Date is the
	// newest day with data, which can be earlier.
	Today string `json:"today,omitempty"`
	// ReadinessLatest and EnergyLatest carry the newest known readiness score
	// and current energy with their day, whenever any value exists (also when
	// it is today's). Clients compare the date with Today.
	ReadinessLatest *DatedValue `json:"readiness_latest,omitempty"`
	EnergyLatest    *DatedValue `json:"energy_latest,omitempty"`
	// SleepScoreLatest is the newest known sleep score (0-100) with its wake date.
	SleepScoreLatest *DatedValue `json:"sleep_score_latest,omitempty"`
	// LoadLatest is the newest known activity load with its day, as an uncapped
	// percent of a usual full day (100 = a usual day, unified grid load_pct).
	LoadLatest     *DatedValue       `json:"load_latest,omitempty"`
	Greeting       string            `json:"greeting"`
	Overall        string            `json:"overall"` // "good", "fair", "low"
	Headline       *HeadlineSignal   `json:"headline,omitempty"`
	Sections       []BriefingSection `json:"sections"`
	Highlights     []BriefingDetail  `json:"highlights"`
	ReadinessScore int               `json:"readiness_score"` // 7-day sliding window
	// ReadinessBand is the stable enum key ("optimal" / "fair" / "low")
	// derived from ReadinessScore via the canonical ReadinessBand()
	// helper. Surfaced server-side so iOS / other consumers don't
	// reimplement the thresholds locally (which drift — see issue #83
	// item #4). ReadinessLabel is the language-specific rendering of
	// the same band; clients pick one or both.
	ReadinessBand  string `json:"readiness_band"`
	ReadinessLabel string `json:"readiness_label"`
	ReadinessTip   string `json:"readiness_tip"`
	// ReadinessRawScore is the uncapped numeric formula output. Existing
	// ReadinessScore remains the display score for compatibility and safety.
	ReadinessRawScore     int    `json:"readiness_raw_score"`
	ReadinessDisplayScore int    `json:"readiness_display_score"`
	ReadinessConfidence   string `json:"readiness_confidence,omitempty"`
	ReadinessCapReason    string `json:"readiness_cap_reason,omitempty"`
	// ReadinessProvenance is the origin of the displayed readiness score: "go"
	// or "dbt" (published dbt projection with no later Go change). Omitted on
	// paths that do not record it, such as sleep-rollout briefings.
	ReadinessProvenance string                      `json:"readiness_provenance,omitempty"`
	ReadinessComponents []ReadinessComponentSummary `json:"readiness_components,omitempty"`
	// ReadinessComponentsPresent names the components that produced a z in the
	// score (hrv, rhr, sleep; formula 4) and ReadinessPresentWeight is their
	// summed nominal weight. Informational: a score needs at least two components.
	ReadinessComponentsPresent []string `json:"readiness_components_present,omitempty"`
	ReadinessPresentWeight     *float64 `json:"readiness_present_weight,omitempty"`
	// Formula 5 (night window), all optional. ReadinessComponentsUsed of ReadinessComponentsTotal
	// components made the score; ReadinessComponentsBasis is "full" (3 of 3) or "partial" (2 of 3,
	// the label "по 2 из 3"). A partial basis is a renormalised score, never a penalty.
	// ReadinessBaselineWarming names the night channels (hrv, rhr) that have last night's value but
	// whose personal baseline still needs nights. LatestNightHR / LatestNightHRV are the newest eligible
	// night values with their wake date, as of the briefing day, for display only.
	ReadinessComponentsUsed  *int              `json:"readiness_components_used,omitempty"`
	ReadinessComponentsTotal *int              `json:"readiness_components_total,omitempty"`
	ReadinessComponentsBasis string            `json:"readiness_components_basis,omitempty" jsonschema:"enum=full,enum=partial"`
	ReadinessBaselineWarming []string          `json:"readiness_baseline_warming,omitempty"`
	LatestNightHR            *LatestNightValue `json:"latest_night_hr,omitempty"`
	LatestNightHRV           *LatestNightValue `json:"latest_night_hrv,omitempty"`
	// ReadinessServing is the canonical serving/freshness contract for
	// dashboards, MCP clients, and future confidence UI. The older
	// top-level readiness_confidence/readiness_cap_reason/components fields
	// remain for compatibility, but clients should prefer this grouped
	// object when they need to render freshness or uncertainty states.
	ReadinessServing *ReadinessServingState `json:"readiness_serving,omitempty"`
	// ReadinessExplanation is the optional, reconstructable breakdown of the
	// displayed readiness score. No handler populates it yet.
	ReadinessExplanation *ReadinessExplanation `json:"readiness_explanation,omitempty"`
	// ReadinessExplanationKey is "readiness" exactly when GET
	// /api/explanations/readiness can explain this score. Clients show a
	// "Why?" affordance only when it is present.
	ReadinessExplanationKey string `json:"readiness_explanation_key,omitempty"`
	RecoverySource          string `json:"recovery_source,omitempty"`
	RecoveryPct             int    `json:"recovery_pct,omitempty"`
	ReadinessToday          int    `json:"readiness_today,omitempty"` // today only vs baseline
	// ReadinessTodayBand mirrors ReadinessBand for the today-only score.
	ReadinessTodayBand  string `json:"readiness_today_band,omitempty"`
	ReadinessTodayLabel string `json:"readiness_today_label,omitempty"`
	// Correlation and Insights are retired (decision D2): the server no longer
	// fills them and sends null. The fields stay so that released clients and
	// the generated contract keep decoding the response.
	Correlation []CorrelationPoint `json:"correlation"`
	Insights    []Insight          `json:"insights"`
	// Alerts are the week-shift findings of breathing and wrist temperature of
	// the day's insight_day revision (set by the API handler, the reports and
	// the MCP tool; GetHealthBriefing leaves them empty).
	Alerts                []Alert                `json:"alerts,omitempty"`
	Sleep                 *SleepAnalysis         `json:"sleep"`
	SleepQuality          *SleepQualityBreakdown `json:"sleep_quality,omitempty"`
	SleepRegularityIndex  *float64               `json:"sleep_regularity_index,omitempty"`
	SleepRegularityNights int                    `json:"sleep_regularity_nights,omitempty"`
	MetricCards           []MetricCard           `json:"metric_cards"`
	EnergyBank            *EnergyBank            `json:"energy_bank,omitempty"`
	EnergyBankCurrent     *int                   `json:"energy_bank_current,omitempty"`
	EnergyBankStatus      string                 `json:"energy_bank_status,omitempty"`
	// DaySignals is the day of the unified grid (load and daytime stress with
	// the date and hour they are as of): today's latest completed hour, else
	// the latest past day with a value. EnergyBank.Strain / Stress carry the
	// same numbers. Optional: absent when the grid has no day yet.
	DaySignals    *DaySignals             `json:"day_signals,omitempty"`
	TodayGuidance *DashboardTodayGuidance `json:"today_guidance,omitempty"`

	// SleepDurationComparison explains the tenant-local wake date in the Today response.
	SleepDurationComparison *SleepDurationComparison `json:"sleep_duration_comparison,omitempty"`
	// SleepTile is the server's choice for the dashboard sleep tile.
	SleepTile *SleepTile `json:"sleep_tile,omitempty"`

	// DailyDecision is the versioned action boundary consumed by native
	// clients. It mirrors the final conservative TodayGuidance after all
	// safety caps have settled; AI may explain it but cannot replace it.
	DailyDecision *DailyDecision `json:"daily_decision,omitempty"`
	// Verdict is the insight_day verdict of the day (title by time of day, one
	// reason, one action) built from the same capture as ReadinessToday. The
	// label and reason of DailyDecision carry the same text for released
	// clients. Optional: absent on paths that do not resolve the revision.
	Verdict            *InsightVerdict            `json:"verdict,omitempty"`
	IllnessSuspicion   *IllnessSuspicion          `json:"illness_suspicion,omitempty"`
	ContextAnnotations []ContextAnnotationSummary `json:"context_annotations,omitempty"`
	// SubjectiveCheckin is the morning self-report (one-tap).
	// Populated from subjective_checkins when a row exists for today
	// in the tenant's REPORT_TZ. nil when no row — dashboard renders
	// nothing in that case (silence-is-good convention matches the
	// stress-flags row).
	SubjectiveCheckin *SubjectiveCheckinSummary `json:"subjective_checkin,omitempty"`
	// AIInsight is the Gemini-generated narrative cached in `ai_briefings`.
	// Populated by the API handler (not by GetHealthBriefing), so it stays
	// optional and doesn't pollute internal-use callers of BriefingResponse.
	AIInsight string `json:"ai_insight,omitempty"`
	// RawMetrics is a private, in-process carry for deriving bounded B1
	// aggregates from date-aligned Daily values. It is never part of the API
	// response or provider payload.
	RawMetrics *RawMetrics `json:"-"`
}

type ContextAnnotationSummary struct {
	Date           string  `json:"date"`
	DetectedReason string  `json:"detected_reason"`
	Category       string  `json:"category"`
	SleepHours     float64 `json:"sleep_hours,omitempty"`
	BaselineAvg    float64 `json:"baseline_avg,omitempty"`
	ZScore         float64 `json:"z_score,omitempty"`
}

const (
	ReadinessConfidenceFinal       = "final"
	ReadinessConfidenceProvisional = "provisional"
	ReadinessConfidenceLow         = "low"

	ReadinessFreshnessOK      = "ok"
	ReadinessFreshnessMissing = "missing"
	ReadinessFreshnessStale   = "stale"

	ReadinessServingFresh        = "fresh"
	ReadinessServingMissing      = "missing"
	ReadinessServingStale        = "stale"
	ReadinessServingDataAccruing = "data_accruing"
	ReadinessServingLowCoverage  = "low_coverage"
	ReadinessServingCapped       = "capped"

	ReadinessRecoverySourceLegacyAlias = "readiness_legacy_alias"
)

type ReadinessEvidenceInput struct {
	Date              string
	HRV               ReadinessComponentEvidence
	RHR               ReadinessComponentEvidence
	OvernightHR       ReadinessComponentEvidence
	SleepDuration     ReadinessComponentEvidence
	SleepQuality      ReadinessComponentEvidence
	SleepDeep         ReadinessComponentEvidence
	SleepREM          ReadinessComponentEvidence
	SleepCore         ReadinessComponentEvidence
	SleepAwake        ReadinessComponentEvidence
	Respiratory       ReadinessComponentEvidence
	IllnessConfidence string
	IllnessPattern    string
	CheckinStatus     string
	CheckinAnswer     string
}

type ReadinessComponentEvidence struct {
	Metric        string   `json:"metric"`
	Value         *float64 `json:"value,omitempty"`
	Present       bool     `json:"present"`
	EvaluatedDate string   `json:"evaluated_date,omitempty"`
	SourceDate    string   `json:"source_date,omitempty"`
	Freshness     string   `json:"freshness"`
	SampleCount   int      `json:"sample_count,omitempty"`
	Confidence    string   `json:"confidence,omitempty"`
	MissingReason string   `json:"missing_reason,omitempty"`
	// Window is "night" for a formula 5 night value; in-process only, never captured.
	Window string `json:"-"`
}

type ReadinessComponentSummary struct {
	Metric        string   `json:"metric"`
	Present       bool     `json:"present"`
	Freshness     string   `json:"freshness"`
	Confidence    string   `json:"confidence,omitempty"`
	SampleCount   int      `json:"sample_count,omitempty"`
	Value         *float64 `json:"value,omitempty"`
	MissingReason string   `json:"missing_reason,omitempty"`
	// Formula 5 (night window), optional: Window is "night"; NightDate the wake date of the night the
	// value comes from; CoverageH the hours of the night window with points; Device the source name;
	// Quality "final" (4 or more samples) or "limited" (3) for HRV. Quality is a machine field and is
	// not meant for a warning: 3 samples are a normal night value.
	Window    string   `json:"window,omitempty"`
	NightDate string   `json:"night_date,omitempty"`
	CoverageH *float64 `json:"coverage_h,omitempty"`
	Device    string   `json:"device,omitempty"`
	Quality   string   `json:"quality,omitempty" jsonschema:"enum=final,enum=limited"`
}

type ReadinessServingState struct {
	Status     string                      `json:"status"`
	Confidence string                      `json:"confidence"`
	Reason     string                      `json:"reason,omitempty"`
	Components []ReadinessComponentSummary `json:"components,omitempty"`
}

// SubjectiveCheckinSummary is the read-shape rendered into the
// dashboard hero. nil when no check-in row exists for today.
type SubjectiveCheckinSummary struct {
	Status string `json:"status"`           // prompted | answered | expired | late_answered
	Answer string `json:"answer,omitempty"` // great | ok | meh | sick (empty when status=prompted/expired)
}

// DaySignals is one day of the unified grid as the screens, the briefing and
// the AI facts read it: load and day stress with the hour they are as of.
// A missing number is nil (never 0). StressState is exactly one of "index",
// "preliminary", "accruing", "cold_baseline", "insufficient", "missing_steps".
type DaySignals struct {
	Date           string   `json:"date"`
	AsOfHour       *int     `json:"as_of_hour,omitempty"`
	Partial        bool     `json:"partial,omitempty"`
	LoadPct        *float64 `json:"load_pct,omitempty"`
	LoadF4         *int     `json:"load_f4,omitempty"`
	DayStress      *float64 `json:"day_stress,omitempty"`
	RestHours      *int     `json:"rest_hours,omitempty"`
	StressState    string   `json:"stress_state"`
	StressElevated bool     `json:"stress_elevated,omitempty"`
	StressFlags    []string `json:"stress_flags,omitempty"`
}
