package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/illness_channels_v1.sql
var illnessChannelsMacro string

//go:embed macros/illness_pattern_days_v1.sql
var illnessPatternDaysMacro string

//go:embed macros/illness_hr_load_v1.sql
var illnessHRLoadMacro string

//go:embed macros/illness_stress_flags_v1.sql
var illnessStressFlagsMacro string

//go:embed macros/illness_metric_signals_v1.sql
var illnessMetricSignalsMacro string

//go:embed macros/illness_pattern_signals_v1.sql
var illnessPatternSignalsMacro string

//go:embed macros/illness_signals_v1.sql
var illnessSignalsMacro string

func withInputs(macro, inputs string) string {
	return strings.ReplaceAll(macroBody(macro), "{{ inputs }}", inputs)
}

// IllnessChannelsSQL turns raw estimator facts into dated metric evidence.
// inputs has one row per (day,key): day text, key text (resp|rhr|hrv|temp|spo2|sleep),
// metric, unit, the channel estimator (ch_present, ch_ok, ch_state, ch_age_ns,
// ch_median, ch_mad_sd, ch_n, ch_today) and the daily_scores estimator
// (daily_present, daily_value, daily_source, daily_vals, daily_dates, daily_suffix).
// It returns day,key,estimator(channel|daily|picked),metric,unit,value,baseline,
// z_score,status,method,n. The channel z is (today-median)/MAD, the daily z uses
// the 30-day mean and population SD with n>=7, and picked is the estimator with
// the better status, then the larger sample.
func IllnessChannelsSQL(inputs string) string { return withInputs(illnessChannelsMacro, inputs) }

// IllnessPatternDaysSQL counts the days on which a primary respiratory/oxygen
// signal and an autonomic/temperature support signal were both present. inputs
// is the IllnessChannelsSQL output for the evaluated day and the days before it.
func IllnessPatternDaysSQL(inputs string) string { return withInputs(illnessPatternDaysMacro, inputs) }

// IllnessHRLoadSQL classifies the activity context of each day's sustained HR
// load and counts the strong, normal-activity load days. inputs has day,
// load_state (ok|stale|missing), load_value, steps, steps_base, cal, cal_base.
func IllnessHRLoadSQL(inputs string) string { return withInputs(illnessHRLoadMacro, inputs) }

// IllnessStressFlagsSQL drops the illness_signature flag unless the temperature,
// respiration and HRV channel baselines are all fresh. inputs has day, flags,
// temp_status, resp_status, hrv_status.
func IllnessStressFlagsSQL(inputs string) string { return withInputs(illnessStressFlagsMacro, inputs) }

// IllnessMetricSignalsSQL and IllnessPatternSignalsSQL evaluate one evidence
// document per (profile,capture) into ordered signals: thresholds, SpO2
// cluster, autonomic prodrome, persistence, stress flags and check-in.
// inputs has profile, capture, doc jsonb.
func IllnessMetricSignalsSQL(inputs string) string {
	return withInputs(illnessMetricSignalsMacro, inputs)
}

// IllnessPatternSignalsSQL: see IllnessMetricSignalsSQL.
func IllnessPatternSignalsSQL(inputs string) string {
	return withInputs(illnessPatternSignalsMacro, inputs)
}

// IllnessSignalsSQL assembles signal rows (profile,capture,ord,sub,signal,ops;
// a row with null signal keeps a signal-less capture) into the ordered signals
// array that IllnessSuspicionSQL classifies.
func IllnessSignalsSQL(inputs string) string { return withInputs(illnessSignalsMacro, inputs) }

// IllnessEvaluationSQL evaluates one evidence document ($1, jsonb; see
// health.IllnessSignalsDoc) into the ordered signals array plus the
// classification: it returns signals, confidence and pattern.
func IllnessEvaluationSQL() string {
	return `with docs as (
	select ''::text as profile, ''::text as capture, $1::jsonb as doc
), metric_signals as (` + "\n" + IllnessMetricSignalsSQL("docs") + `
), pattern_signals as (` + "\n" + IllnessPatternSignalsSQL("docs") + `
), all_signals as (
	select profile, capture, ord, sub, signal, ops from metric_signals
	union all select profile, capture, ord, sub, signal, ops from pattern_signals
	union all select profile, capture, 0, 0, null::jsonb, null::jsonb from docs
), assembled as (` + "\n" + IllnessSignalsSQL("all_signals") + `
), decision as (` + "\n" + IllnessSuspicionSQL("assembled") + `
)
select a.signals, d.confidence, d.pattern from assembled a join decision d using (profile, capture)`
}
