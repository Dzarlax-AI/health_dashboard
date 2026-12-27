package storage

import (
	"context"
	"encoding/json"
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

var briefingMetricsQuery = `with series as (
    select ''::text as profile,0 as capture,s.metric,x.ordinal,x.value,$14::float8 as usual
    from (values ('step_count',$1::float8[]),('resting_heart_rate',$2::float8[]),
       ('heart_rate_variability',$3::float8[]),('respiratory_rate',$4::float8[]),
       ($5::text,$6::float8[])) s(metric,observations)
    cross join lateral unnest(s.observations) with ordinality x(value,ordinal)
), weekly_inputs as (
    select ''::text as profile,0 as capture,$7::float8[] as sleep,$8::float8[] as deep,$9::float8[] as rem,$10::float8[] as awake
), trends as (` + dbtmetrics.BriefingMetricTrendsSQL + `), weekly as (` + dbtmetrics.WeeklySleepAnalysisSQL + `)
, captures as (select 0 as capture,''::text as profile,$11::jsonb as evidence), section_inputs as (select 0 as capture,''::text as profile,jsonb_build_object('raw',$12::jsonb,'headline',$13::text) as inputs),
section_result as (` + dbtmetrics.BriefingSectionsSQL + `), section_notes_inputs as (
    select r.profile,r.capture,i.inputs,r.sections,r.components,r.fractions,r.sleep
    from section_result r join section_inputs i using (profile,capture)
), notes_result as (` + dbtmetrics.BriefingSectionNotesSQL + `), quality_result as (` + dbtmetrics.DashboardSleepQualitySQL + `)
select (select coalesce(jsonb_object_agg(metric,jsonb_build_object(
    'Pct7',pct7,'Pct30',pct30,'Status7',status7,'Status30',status30,
    'Has7',coalesce(baseline7<>0,false),'Has30',coalesce(usual<>0,false))),'{}'::jsonb) from trends where current_value is not null),
    weekly_sleep, quality,sections,overall,details,summaries,steps
    from weekly cross join quality_result cross join section_result cross join notes_result`

// briefingMetrics evaluates the dated card trends, the weekly sleep summary,
// the sleep quality and the section results. headline is the headline key the
// recovery status is made coherent with.
func (s *DB) briefingMetrics(ctx context.Context, d *health.RawMetrics, headline string) (map[string]health.MetricTrend, *health.SleepAnalysis, *health.SleepQualityBreakdown, *health.SectionResults, error) {
	metric, _ := d.SleepCardSeries()
	today := s.TodayContext(ctx)
	steps, rhr, hrv, resp, cardSleep := d.CardTrendSeries(today)
	var usualSleep *float64
	if v, ok := d.SleepUsual[d.LastDate]; ok {
		usualSleep = &v
	}
	var trends map[string]health.MetricTrend
	var weekly *health.SleepAnalysis
	var quality health.SleepQualityBreakdown
	evidence, err := s.qualityEvidenceJSON(ctx, d.ReadinessEvidence)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	sectionInput, err := json.Marshal(health.SectionInputs(d.FinishedActivity(today)))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	var results health.SectionResults
	// The weekly summary reads calendar-aligned nights (nil = no data).
	sleep, deep, rem, awake := health.WeeklySleepInputs(*d)
	key := ""
	if e := d.ReadinessEvidence; len(d.Daily) == 0 && e != nil && !evidenceHasOtherSourceDate(e, d.LastDate) {
		// No observation in the window: the evidence holds no date but its own,
		// so the result does not depend on it.
		undated := strings.ReplaceAll(string(evidence), `"`+d.LastDate+`"`, `""`)
		key = evalMemoKey("briefing", steps, rhr, hrv, resp, metric, cardSleep, usualSleep, sleep, deep, rem, awake, undated, json.RawMessage(sectionInput), headline)
	}
	if m, ok := gridEvalMemoGet[briefingMetricResults](ctx, s, key); ok {
		return m.trends, m.weekly, &m.quality, &m.sections, nil
	}
	err = s.pool.QueryRow(ctx, briefingMetricsQuery, steps, rhr, hrv, resp, metric, cardSleep, sleep, deep, rem, awake, json.RawMessage(evidence), json.RawMessage(sectionInput), headline, usualSleep).
		Scan(&trends, &weekly, &quality, &results.Statuses, &results.Overall, &results.Details, &results.Summaries, &results.Steps)
	if err == nil {
		gridEvalMemoPut(ctx, s, key, briefingMetricResults{trends, weekly, quality, results})
	}
	return trends, weekly, &quality, &results, err
}

// briefingMetricResults is one briefingMetrics result kept for an equal input
// of the same grid pass. The grid only stores it: nothing may modify it.
type briefingMetricResults struct {
	trends   map[string]health.MetricTrend
	weekly   *health.SleepAnalysis
	quality  health.SleepQualityBreakdown
	sections health.SectionResults
}

func evidenceHasOtherSourceDate(e *health.ReadinessEvidenceInput, date string) bool {
	for _, c := range []health.ReadinessComponentEvidence{e.HRV, e.RHR, e.OvernightHR, e.SleepDuration, e.SleepQuality,
		e.SleepDeep, e.SleepREM, e.SleepCore, e.SleepAwake, e.Respiratory} {
		if c.SourceDate != "" && c.SourceDate != date {
			return true
		}
	}
	return false
}

// qualityEvidenceJSON marshals the readiness evidence for the sleep quality SQL
// and adds the user's manual sleep goal effective on the evidence date as
// SleepNeed (hours). Without a goal the SQL uses 7 h (audit sleep #6).
func (s *DB) qualityEvidenceJSON(ctx context.Context, e *health.ReadinessEvidenceInput) ([]byte, error) {
	raw, err := json.Marshal(e)
	if err != nil || e == nil || e.Date == "" {
		return raw, err
	}
	goal, err := s.GetEffectiveSleepGoal(ctx, e.Date)
	if err != nil || goal == nil || !(goal.Hours > 0) {
		return raw, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	need, err := json.Marshal(health.ReadinessComponentEvidence{Metric: "sleep_need", Value: &goal.Hours, Present: true, Freshness: health.ReadinessFreshnessOK})
	if err != nil {
		return nil, err
	}
	fields["SleepNeed"] = need
	return json.Marshal(fields)
}

func (s *DB) dashboardSleepQuality(ctx context.Context, d *health.RawMetrics) (*health.SleepQualityBreakdown, error) {
	evidence, err := s.qualityEvidenceJSON(ctx, d.ReadinessEvidence)
	if err != nil {
		return nil, err
	}
	var result health.SleepQualityBreakdown
	const inputs = "with captures as (select 0 as capture,''::text as profile,$1::jsonb as evidence), evaluated as ("
	err = s.pool.QueryRow(ctx, inputs+dbtmetrics.DashboardSleepQualitySQL+") select quality from evaluated", json.RawMessage(evidence)).Scan(&result)
	return &result, err
}
