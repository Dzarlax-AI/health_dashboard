package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// insight_day on the Go side (design docs/ai-plans/2026-12-06-insights-v2-design.md,
// plan section 5.3 and 5.4). It writes /1 and reads /1 and /2. Go only collects the receipt inputs and reads the
// published result by the exact input hash; dbt is the only calculator.

const (
	insightDayWindowDays = 45 // D-44..D
	insightShownDays     = 14

	insightMetric = "insight_day"
)

// InsightDelivery is the record written into report_history.context.insight
// when a morning report is archived. It is the only source of "shown".
type InsightDelivery struct {
	DecisionKey     string                 `json:"decision_key"`
	InputHash       string                 `json:"input_hash"`
	PolicyRev       string                 `json:"policy_rev"`
	Source          string                 `json:"source"`
	Mode            string                 `json:"mode,omitempty"`
	ReasonFindingID string                 `json:"reason_finding_id,omitempty"`
	CapturedAt      *time.Time             `json:"captured_at,omitempty"`
	FindingKeys     []string               `json:"finding_keys"`
	Findings        []InsightDeliveryEntry `json:"findings"`
}

// InsightDeliveryEntry is one card or chronic line of the delivered revision.
type InsightDeliveryEntry struct {
	FindingKey string `json:"finding_key"`
	Direction  string `json:"direction,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Novelty    string `json:"novelty,omitempty"`
}

// InsightDayRevision is the revision a surface shows.
type InsightDayRevision struct {
	Date string
	// InputHash is the hash of the revision that is displayed (the exact one,
	// or the delivered one standing in); DesiredHash is the hash of the current
	// receipt, whose result may still be pending. Empty InputHash means nothing
	// is displayed (fallback).
	InputHash   string
	DesiredHash string
	PolicyRev   string
	// Source is exact, delivered or fallback (insight.Source*).
	Source string
	Result *insight.Result
	// Writable says a receipt was (or could be) queued, so a result is expected.
	Writable bool
	// QueuedAt is the capture time of the current receipt (zero when none was written).
	QueuedAt   time.Time
	CapturedAt *time.Time
	Inputs     *insight.Inputs
	// Delivered is today's morning delivery, when there was one.
	Delivered    *insight.Delivered
	DeliveredRaw *InsightDelivery
	UpdateReason string
}

// Fresh reports whether the desired input hash is published.
func (r *InsightDayRevision) Fresh() bool { return r != nil && r.Source == insight.SourceExact }

// Delivery builds the record for report_history.context.insight.
func (r *InsightDayRevision) Delivery() *InsightDelivery {
	if r == nil || r.Source == insight.SourceFallback || r.Result == nil {
		return nil
	}
	d := &InsightDelivery{DecisionKey: r.Date, InputHash: r.InputHash, PolicyRev: r.PolicyRev, Source: r.Source,
		Mode: r.Result.Verdict.Mode, ReasonFindingID: r.Result.Verdict.ReasonFindingID, CapturedAt: r.CapturedAt,
		FindingKeys: []string{}, Findings: []InsightDeliveryEntry{}}
	for _, f := range r.Result.Findings {
		d.FindingKeys = append(d.FindingKeys, f.FindingKey)
		d.Findings = append(d.Findings, InsightDeliveryEntry{f.FindingKey, f.Direction, f.Kind, f.Novelty})
	}
	for _, l := range r.Result.Lines {
		d.FindingKeys = append(d.FindingKeys, l.FindingKey)
		d.Findings = append(d.Findings, InsightDeliveryEntry{l.FindingKey, l.Direction, l.Kind, "chronic"})
	}
	return d
}

// The hash covers the formula version, so receipts of different versions never
// share an identity. For version 1 it equals the pre-v30 hash.
const insightHashSQL = `select encode(sha256(convert_to(jsonb_build_array($2::int,$1::jsonb)::text,'UTF8')),'hex')`

// CollectInsightDayInputs gathers the receipt of the briefing's day. It
// returns nil when the briefing does not describe the profile's today.
func (s *DB) CollectInsightDayInputs(ctx context.Context, b *health.BriefingResponse) (*insight.Inputs, error) {
	if b == nil || b.DailyDecision == nil || b.Date == "" || b.Date != s.TodayContext(ctx) {
		return nil, nil
	}
	loc := s.reportTZLocationContext(ctx)
	day, err := time.ParseInLocation(time.DateOnly, b.Date, loc)
	if err != nil {
		return nil, err
	}
	from := day.AddDate(0, 0, -(insightDayWindowDays - 1)).Format(time.DateOnly)
	in := &insight.Inputs{
		Date: b.Date, PolicyRev: dbtmetrics.InsightPolicyRevision(), Mode: b.DailyDecision.Mode,
		IllnessConfidence: "none", Series: map[string][]insight.Point{}, NightPoints: map[string][]insight.Point{},
	}
	if b.IllnessSuspicion != nil && b.IllnessSuspicion.Confidence != "" {
		in.IllnessConfidence = b.IllnessSuspicion.Confidence
	}
	readiness := b.ReadinessToday
	in.Readiness = &readiness
	if b.EnergyBank != nil {
		in.Energy = &insight.Energy{EOD: b.EnergyBank.MorningLevel, Capacity: b.EnergyBank.Capacity}
	}

	// Resting heart rate and HRV: daily means of the aggregate cache (points
	// with quality <> 'ok' are already left out when the hours are built).
	rows, err := s.pool.Query(ctx, `SELECT date, rhr_avg, hrv_avg FROM daily_scores WHERE date >= $1 AND date <= $2 ORDER BY date`, from, b.Date)
	if err != nil {
		return nil, fmt.Errorf("insight series: %w", err)
	}
	for rows.Next() {
		var date string
		var rhr, hrv *float64
		if err := rows.Scan(&date, &rhr, &hrv); err != nil {
			rows.Close()
			return nil, err
		}
		if rhr != nil && *rhr > 0 {
			in.Series["resting_hr"] = append(in.Series["resting_hr"], insight.Point{Date: date, Value: *rhr})
		}
		if hrv != nil && *hrv > 0 {
			in.Series["hrv"] = append(in.Series["hrv"], insight.Point{Date: date, Value: *hrv})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Night vitals: raw points of the main-sleep window; dbt averages
	// breathing and SpO2; the wrist temperature series carries the raw point.
	points, err := s.NightWindowObservedMetricPoints(ctx, from, b.Date, InsightNightRespiratoryRate, InsightNightSpO2, "wrist_temperature")
	if err != nil {
		return nil, fmt.Errorf("insight night points: %w", err)
	}
	for _, p := range points {
		switch p.Metric {
		case InsightNightRespiratoryRate:
			in.NightPoints["respiratory_rate"] = append(in.NightPoints["respiratory_rate"], insight.Point{Date: p.WakeDate, Value: p.Value})
		case InsightNightSpO2:
			in.NightPoints["spo2"] = append(in.NightPoints["spo2"], insight.Point{Date: p.WakeDate, Value: p.Value})
		default:
			// The wrist temperature is one sleeping sample per night: the raw
			// ok-quality point goes into the series as is (dbt keeps the last
			// item of a day). No arithmetic happens in Go.
			in.Series["wrist_temp"] = append(in.Series["wrist_temp"], insight.Point{Date: p.WakeDate, Value: p.Value})
		}
	}

	// Sleep: duration of nights with a comparable status; sleep_nights lists
	// those with status available (an eligible night with enough history).
	nightRows, err := s.pool.Query(ctx, insightSleepNightsSQL, from, b.Date)
	if err != nil {
		return nil, fmt.Errorf("insight sleep nights: %w", err)
	}
	seen := map[string]bool{}
	type baselineNight struct {
		date, source, epoch, algorithm, finalization string
		hours                                        float64
	}
	var baseline []baselineNight
	var cohort *baselineNight // the night of the day (else the latest night) fixes the cohort
	for nightRows.Next() {
		var date, status, source, epoch, algorithm, finalization string
		var minutes *int
		if err := nightRows.Scan(&date, &status, &minutes, &source, &epoch, &algorithm, &finalization); err != nil {
			nightRows.Close()
			return nil, err
		}
		if seen[date] || minutes == nil || (status != "available" && status != "insufficient_history") {
			continue
		}
		seen[date] = true
		in.Series["sleep_duration"] = append(in.Series["sleep_duration"], insight.Point{Date: date, Value: float64(*minutes) / 60})
		if status == "available" {
			in.SleepNights = append(in.SleepNights, date)
		}
		night := baselineNight{date, source, epoch, algorithm, finalization, float64(*minutes) / 60}
		if cohort == nil || date >= cohort.date {
			cohort = &night
		}
		// The "usual" sleep need: comparable, finalized nights of D-30..D-1
		// (today's night and nights without enough history do not count). The
		// cohort filter below keeps one source, epoch and algorithm.
		if status == "available" && finalization == "final" && date >= day.AddDate(0, 0, -30).Format(time.DateOnly) && date < b.Date {
			baseline = append(baseline, night)
		}
	}
	nightRows.Close()
	if err := nightRows.Err(); err != nil {
		return nil, err
	}
	var durations []float64
	for _, n := range baseline {
		if cohort != nil && n.source == cohort.source && n.epoch == cohort.epoch && n.algorithm == cohort.algorithm {
			durations = append(durations, n.hours)
		}
	}

	if minutes, ok, err := s.typicalDerivedWakeMinutes(b.Date, 14, loc); err == nil && ok {
		in.TypicalWakeMin = &minutes
	}
	goal, goalErr := s.GetEffectiveSleepGoal(ctx, b.Date)
	if goalErr != nil {
		return nil, fmt.Errorf("insight sleep goal: %w", goalErr)
	}
	if goal != nil && goal.Hours > 0 {
		hours := goal.Hours
		in.SleepNeedH, in.SleepNeedBasis = &hours, "goal"
	} else if len(durations) >= 7 {
		sort.Float64s(durations)
		median := durations[len(durations)/2]
		if len(durations)%2 == 0 {
			median = (durations[len(durations)/2-1] + durations[len(durations)/2]) / 2
		}
		median = insight.Round3(median)
		in.SleepNeedH, in.SleepNeedBasis = &median, "usual"
	}

	shown, err := s.insightShown(ctx, day.AddDate(0, 0, -insightShownDays).Format(time.DateOnly), day.AddDate(0, 0, -1).Format(time.DateOnly))
	if err != nil {
		return nil, fmt.Errorf("insight shown: %w", err)
	}
	in.Shown = shown
	return in, nil
}

// insightSleepNightsSQL reads every night of the window with the comparison
// status of the main-night duration pilot, preferring a comparable night when a
// wake date has several sources.
var insightSleepNightsSQL = `
	select n.wake_date, status, duration_minutes, n.source, n.source_epoch, n.algorithm_version, n.finalization_state
	  from completed_night_sleep n
	  join sleep_duration_reference_v1 r using (wake_date,source,source_epoch,algorithm_version)
	` + dbtmetrics.SleepDurationComparisonFieldsSQL() + `
	 where n.wake_date between $1 and $2
	 order by n.wake_date, (status = 'available') desc, duration_minutes desc nulls last`

// insightShown lists the findings delivered in the morning reports of earlier
// days, from report_history.context.insight. The latest delivery of a day wins.
func (s *DB) insightShown(ctx context.Context, from, to string) ([]insight.Shown, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (h.local_date) h.local_date, h.context->'insight'->'findings'
		  FROM report_history h
		 WHERE h.kind='morning' AND NOT h.is_preview AND h.local_date BETWEEN $1 AND $2
		   AND jsonb_typeof(h.context->'insight'->'findings')='array'
		   AND (EXISTS (SELECT 1 FROM report_delivery_attempts a WHERE a.report_id=h.id AND a.status='sent')
		        OR EXISTS (SELECT 1 FROM inbox_items i WHERE i.report_id=h.id))
		 ORDER BY h.local_date, h.prepared_at DESC, h.id DESC`, from, to)
	if err != nil {
		var missing interface{ SQLState() string }
		if errors.As(err, &missing) && missing.SQLState() == "42P01" {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []insight.Shown
	for rows.Next() {
		var date string
		var raw json.RawMessage
		if err := rows.Scan(&date, &raw); err != nil {
			return nil, err
		}
		var entries []InsightDeliveryEntry
		if json.Unmarshal(raw, &entries) != nil {
			continue
		}
		for _, e := range entries {
			if e.FindingKey != "" {
				out = append(out, insight.Shown{Date: date, FindingKey: e.FindingKey, Direction: e.Direction, Kind: e.Kind})
			}
		}
	}
	return out, rows.Err()
}

// recordInsightReceipt stores the receipt and returns its exact hash. enabled
// is false when decision capture is off (nothing is written then).
func (s *DB) recordInsightReceipt(ctx context.Context, in *insight.Inputs) (hash string, enabled bool, queuedAt time.Time, err error) {
	raw, err := in.Canonical()
	if err != nil {
		return "", false, queuedAt, err
	}
	if err := s.pool.QueryRow(ctx, insightHashSQL, json.RawMessage(raw), insight.WriteFormulaVersion).Scan(&hash); err != nil {
		return "", false, queuedAt, err
	}
	// A failed probe is an error; "disabled" is only a confirmed false.
	if err := s.pool.QueryRow(ctx, decisionCaptureProbeSQL, SettingDecisionCapture).Scan(&enabled); err != nil {
		return hash, false, queuedAt, fmt.Errorf("insight capture probe: %w", err)
	}
	if !enabled {
		return hash, false, queuedAt, nil
	}
	if _, err = s.pool.Exec(ctx, `
		INSERT INTO hdbt_decision_inputs(metric,decision_key,input_hash,captured_at,formula_version,inputs,result)
		VALUES ('insight_day',$1,$2,statement_timestamp(),$4,$3::jsonb,'{"authority":"dbt"}'::jsonb)
		ON CONFLICT (metric,decision_key,input_hash) DO NOTHING`, in.Date, hash, json.RawMessage(raw), insight.WriteFormulaVersion); err != nil {
		return hash, false, queuedAt, err
	}
	// The receipt's own capture time: how long its result has been awaited.
	err = s.pool.QueryRow(ctx, `SELECT captured_at FROM hdbt_decision_inputs WHERE metric='insight_day' AND decision_key=$1 AND input_hash=$2`, in.Date, hash).Scan(&queuedAt)
	return hash, err == nil, queuedAt, err
}

// readInsightResult reads the published result of one exact hash, with the
// capture time of its receipt. A blocked receipt reads as missing. The hash
// identifies the formula version, so a result of any readable version is
// accepted (a delivered revision may predate a writer switch); its schema must
// name the version of its own row, else it reads as missing.
func (s *DB) readInsightResult(ctx context.Context, date, hash string) (*insight.Result, *time.Time, error) {
	var raw json.RawMessage
	var captured time.Time
	var formulaVersion int
	res, found, err := withPublishedDecision(ctx, s, func(db *DB) (*insight.Result, bool, error) {
		err := db.pool.QueryRow(ctx, `
			SELECT r.result, i.captured_at, r.formula_version
			  FROM hdbt_decision_results r
			  JOIN hdbt_decision_inputs i USING (metric,decision_key,input_hash)
			 WHERE r.metric='insight_day' AND r.decision_key=$1 AND r.formula_version = ANY($3) AND r.input_hash=$2
			   AND `+decisionPublishedReadPredicate, date, hash, insight.ReadableFormulaVersions).Scan(&raw, &captured, &formulaVersion)
		if err != nil {
			return nil, false, err
		}
		parsed, err := insight.ParseResult(raw)
		if err == nil && parsed.Version != formulaVersion {
			return nil, false, nil
		}
		return parsed, err == nil, err
	})
	if err != nil || !found {
		return nil, nil, err
	}
	return res, &captured, nil
}

func (s *DB) readInsightInputs(ctx context.Context, date, hash string) (*insight.Inputs, error) {
	var raw json.RawMessage
	err := s.pool.QueryRow(ctx, `SELECT inputs FROM hdbt_decision_inputs WHERE metric='insight_day' AND decision_key=$1 AND input_hash=$2`, date, hash).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var in insight.Inputs
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	return &in, nil
}

// deliveredInsight reads the revision recorded with today's morning delivery.
func (s *DB) deliveredInsight(ctx context.Context, date string) (*InsightDelivery, error) {
	g, err := s.LastDeliveredGuidance(ctx, date, "morning")
	if err != nil || g == nil {
		return nil, err
	}
	var doc struct {
		Insight *InsightDelivery `json:"insight"`
	}
	if json.Unmarshal(g.Context, &doc) != nil || doc.Insight == nil || doc.Insight.InputHash == "" {
		return nil, nil
	}
	return doc.Insight, nil
}

// InsightDay returns the insight_day/1 revision the surfaces show for the
// briefing (plan 5.3): the result of the exact desired input hash; until it is
// published the revision of today's morning delivery; without a delivery the
// fallback, which carries only the briefing's verdict and readiness.
func (s *DB) InsightDay(ctx context.Context, b *health.BriefingResponse) (*InsightDayRevision, error) {
	rev := &InsightDayRevision{Source: insight.SourceFallback}
	if b != nil {
		rev.Date = b.Date
	}
	if s.profileGraphSchema != "" {
		return rev, nil
	}
	in, err := s.CollectInsightDayInputs(ctx, b)
	if err != nil || in == nil {
		return rev, err
	}
	rev.Inputs, rev.PolicyRev = in, in.PolicyRev
	hash, enabled, queuedAt, err := s.recordInsightReceipt(ctx, in)
	if err != nil {
		return rev, err
	}
	rev.DesiredHash, rev.Writable, rev.QueuedAt = hash, enabled, queuedAt
	delivered, derr := s.deliveredInsight(ctx, in.Date)
	if derr != nil {
		log.Printf("insight day: read delivery: %v", derr)
	}
	result, captured, err := s.readInsightResult(ctx, in.Date, hash)
	if err != nil {
		return rev, err
	}
	if delivered != nil {
		rev.DeliveredRaw = delivered
		rev.Delivered = &insight.Delivered{Mode: delivered.Mode, ReasonFindingID: delivered.ReasonFindingID, CapturedAt: delivered.CapturedAt, FindingKeys: delivered.FindingKeys}
	}
	switch {
	case result != nil:
		rev.Source, rev.Result, rev.CapturedAt = insight.SourceExact, result, captured
		rev.InputHash = hash
		if delivered != nil && delivered.InputHash != hash {
			if prev, err := s.readInsightInputs(ctx, in.Date, delivered.InputHash); err != nil {
				log.Printf("insight day: read delivered receipt %s: %v", delivered.InputHash, err)
			} else {
				rev.UpdateReason = deriveUpdateReason(prev, in, result, delivered)
			}
		}
	case delivered != nil && delivered.PolicyRev == in.PolicyRev:
		if old, at, err := s.readInsightResult(ctx, in.Date, delivered.InputHash); err == nil && old != nil {
			rev.Source, rev.Result, rev.CapturedAt = insight.SourceDelivered, old, at
			rev.InputHash = delivered.InputHash
		} else if err != nil {
			return rev, err
		}
	}
	return rev, nil
}

// EnsureInsightReceipt queues the receipt of the briefing's day. It is a no-op
// outside the profile's today and when decision capture is off.
func (s *DB) EnsureInsightReceipt(ctx context.Context, b *health.BriefingResponse) error {
	if s.profileGraphSchema != "" {
		return nil
	}
	in, err := s.CollectInsightDayInputs(ctx, b)
	if err != nil || in == nil {
		return err
	}
	_, _, _, err = s.recordInsightReceipt(ctx, in)
	return err
}

// deriveUpdateReason says what changed between the delivered inputs and the
// current ones, in the order the owner cares about.
func deriveUpdateReason(prev, cur *insight.Inputs, res *insight.Result, delivered *InsightDelivery) string {
	for _, f := range res.Findings {
		if f.FindingKey == "illness_like" && !insightContains(delivered.FindingKeys, "illness_like") {
			return "illness_signal"
		}
	}
	last := func(in *insight.Inputs) (insight.Point, bool) {
		for _, p := range in.Series["sleep_duration"] {
			if p.Date == in.Date {
				return p, true
			}
		}
		return insight.Point{}, false
	}
	a, aok := last(prev)
	b, bok := last(cur)
	if aok != bok || (aok && insight.Round3(a.Value) != insight.Round3(b.Value)) {
		return "sleep_corrected"
	}
	if prev.Readiness != nil && cur.Readiness != nil && *prev.Readiness != *cur.Readiness {
		return "recovery_changed"
	}
	return "other"
}

func insightContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// InsightDayView resolves the revision of the briefing and renders it in lang.
// Readiness and the decision come from the briefing capture, never from the
// result, so the number next to "Why?" is always the explained one.
//
// The morning clock only picks what to show while no night has arrived: before
// the usual wake time (the receipt's typical wake time, else the morning report
// time) the night, past it and before the cap the preliminary verdict.
func (s *DB) InsightDayView(ctx context.Context, b *health.BriefingResponse, lang string, now time.Time, morning MorningClock) (*insight.View, *InsightDayRevision, error) {
	rev, err := s.InsightDay(ctx, b)
	if err != nil {
		return nil, rev, err
	}
	local := now.In(s.reportTZLocationContext(ctx))
	in := insight.RenderInput{
		Lang: lang, Now: local, Source: rev.Source, InputHash: rev.InputHash, Result: rev.Result,
		Decision: b.DailyDecision, Readiness: b.ReadinessToday,
		PastMorningCap: rev.Delivered != nil || !now.Before(morning.Cap),
		CapturedAt:     rev.CapturedAt, Delivered: rev.Delivered, UpdateReason: rev.UpdateReason, UpdatedAt: rev.CapturedAt,
		AssessedAt: rev.CapturedAt, WatchSilent: s.watchSilent(ctx, now), MorningReportMin: morning.ReportMin,
	}
	if rev.Inputs != nil {
		in.TypicalWakeMin, in.SleepNeedH = rev.Inputs.TypicalWakeMin, rev.Inputs.SleepNeedH
	}
	if rev.Delivered != nil && rev.Delivered.CapturedAt != nil {
		in.AssessedAt = rev.Delivered.CapturedAt
	}
	return insight.Render(in), rev, nil
}

// insightWatchSilence is the freshness threshold of the watch (HRV and resting
// heart rate), the same 36 hours the reports use for the "watch is off" banner.
const insightWatchSilence = 36 * time.Hour

// watchSilent reports whether HRV and resting heart rate were last written
// longer ago than the threshold. Unknown freshness (no readings ever, or a
// failed lookup) is not evidence of silence.
func (s *DB) watchSilent(ctx context.Context, now time.Time) bool {
	seen := s.MetricsLastSeenContext(ctx, "heart_rate_variability", "resting_heart_rate")
	if len(seen) == 0 {
		return false
	}
	for _, t := range seen {
		if now.Sub(t) <= insightWatchSilence {
			return false
		}
	}
	return true
}
