package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// insight_day on the Go side (design docs/ai-plans/2026-12-06-insights-v2-design.md,
// plan section 5.3 and 5.4). It writes insight.WriteFormulaVersion and reads every insight.ReadableFormulaVersions. Go only collects the receipt inputs and reads the
// published result by the exact input hash; dbt is the only calculator (the
// sleep need and the typical wake time included, since /2).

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

// Reportable reports whether a report (morning, evening, delivery record) may speak from this revision:
// only the exact or the delivered one. A published stand-in is for display in the app only.
func (r *InsightDayRevision) Reportable() bool {
	return r != nil && (r.Source == insight.SourceExact || r.Source == insight.SourceDelivered)
}

// Delivery builds the record for report_history.context.insight.
func (r *InsightDayRevision) Delivery() *InsightDelivery {
	if !r.Reportable() || r.Result == nil {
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
	if !b.ReadinessNoScore() {
		// Formula 4: a day without a score has no readiness observation.
		readiness := b.ReadinessToday
		in.Readiness = &readiness
	}
	if b.EnergyBank != nil && b.EnergyBank.ActionVerdict != health.InsufficientData {
		in.Energy = &insight.Energy{EOD: b.EnergyBank.MorningLevel, Capacity: b.EnergyBank.Capacity}
	}

	// Resting heart rate and HRV (insight_day/5, science audit S4-1): the night series of the readiness
	// formula 5, one value per wake date (night heart rate median, night SDNN median), loaded once for
	// the whole window. A night that is absent or ambiguous is an absent point: no daily fallback
	// (S4-6). The keys stay resting_hr and hrv. The night of the receipt day before the noon commitment
	// is provisional and the receipt says so (S4-5).
	//
	// The whole night block comes from the rows the grid pass stored (grid_daily_nights, rule 9); a
	// window the pass has not covered is computed from the raw points with the same result.
	stored, covered, err := s.storedNightRange(ctx, from, b.Date)
	if err != nil {
		return nil, fmt.Errorf("insight stored nights: %w", err)
	}
	var nightSeries *NightSeries
	if covered {
		nightSeries = storedNightSeries(from, b.Date, stored)
	} else if nightSeries, err = s.NightSeriesContext(ctx, from, b.Date); err != nil {
		return nil, fmt.Errorf("insight night series: %w", err)
	}
	anchors := map[string]*NightObservation{}
	for _, ch := range []struct{ key, channel string }{{"resting_hr", health.NightChannelHR}, {"hrv", health.NightChannelHRV}} {
		// One device: the one the latest night is read from.
		var anchor *NightObservation
		for i := 0; i < insightDayWindowDays && anchor == nil; i++ {
			anchor = nightSeries.Observation(day.AddDate(0, 0, -i).Format(time.DateOnly), ch.channel)
		}
		anchors[ch.channel] = anchor
		for d := day.AddDate(0, 0, -(insightDayWindowDays - 1)); !d.After(day); d = d.AddDate(0, 0, 1) {
			date := d.Format(time.DateOnly)
			o := nightSeries.CohortObservation(date, anchor)
			if o == nil || o.Value <= 0 {
				continue
			}
			in.Series[ch.key] = append(in.Series[ch.key], insight.Point{Date: date, Value: o.Value})
			if date == b.Date && o.Provisional {
				in.Provisional = append(in.Provisional, ch.key)
			}
		}
	}

	// insight_day/7 (science audit, stage 5): the monitor judges resting_hr and hrv against the readiness
	// night baseline of the tile day (health.BuildNightBaseline over the same night series), not against
	// its own median/MAD of the receipt series. The baseline is snapshotted here so the result stays a pure
	// function of the receipt and the monitor cannot drift from readiness.
	// Each baseline is of the device the series is read from, so a value never meets another device's norm.
	in.NightBaselines = insight.NightBaselines(day, func(date, channel string) health.NightBaseline {
		return nightSeries.CohortBaseline(date, channel, anchors[channel])
	})

	// Watch freshness is separate evidence: a daily value today keeps the watch from reading as silent
	// when the night had too little coverage for a night series point.
	var dayRHR, dayHRV *float64
	if err := s.pool.QueryRow(ctx, `SELECT rhr_avg, hrv_avg FROM daily_scores WHERE date = $1`, b.Date).Scan(&dayRHR, &dayHRV); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("insight pulse today: %w", err)
	}
	in.PulseToday = (dayRHR != nil && *dayRHR > 0) || (dayHRV != nil && *dayHRV > 0)

	// Night vitals: raw points of the main-sleep window; dbt averages
	// breathing and SpO2; the wrist temperature series carries the raw point.
	// With the device nights at hand each vital is the night value of one device, the one the latest
	// night is read from: a change of device must not read as a shift of the person.
	vitals, byDevice, err := s.deviceVitals(ctx, from, b.Date, nightChannelResp, nightChannelSpO2, nightChannelWrist)
	if err != nil {
		return nil, fmt.Errorf("insight device vitals: %w", err)
	}
	var points []NightMetricPoint
	if byDevice {
		for _, c := range []struct{ channel, metric string }{{nightChannelSpO2, InsightNightSpO2}, {nightChannelResp, InsightNightRespiratoryRate}, {nightChannelWrist, WristTemperatureMetric}} {
			for _, n := range oneDevice(vitals[c.channel]) {
				points = append(points, NightMetricPoint{WakeDate: n.Date, Metric: c.metric, Value: n.Value})
			}
		}
	} else if covered {
		points, err = storedNightPoints(stored, from, b.Date)
	} else {
		points, err = s.NightWindowObservedMetricPoints(ctx, from, b.Date, InsightNightRespiratoryRate, InsightNightSpO2, WristTemperatureMetric)
	}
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
	var nights []insightNightRow
	for nightRows.Next() {
		var n insightNightRow
		if err := nightRows.Scan(&n.date, &n.status, &n.minutes, &n.source, &n.epoch, &n.algorithm, &n.finalization, &n.usual, &n.usualNights); err != nil {
			nightRows.Close()
			return nil, err
		}
		nights = append(nights, n)
	}
	nightRows.Close()
	if err := nightRows.Err(); err != nil {
		return nil, err
	}
	applyInsightNights(in, nights, day)

	// Raw inputs of the typical wake time (insight_typical_wake_v1): the local
	// wake minutes of the last 14 days, as stored.
	wakes, err := recordedWakeTimes(ctx, s.pool, b.Date, 14, loc)
	if err != nil {
		return nil, fmt.Errorf("insight wake times: %w", err)
	}
	in.WakeTimes = wakes
	goal, goalErr := s.GetEffectiveSleepGoal(ctx, b.Date)
	if goalErr != nil {
		return nil, fmt.Errorf("insight sleep goal: %w", goalErr)
	}
	if goal != nil && goal.Hours > 0 {
		hours := goal.Hours
		in.SleepGoalH = &hours
	}

	shown, err := s.insightShown(ctx, day.AddDate(0, 0, -insightShownDays).Format(time.DateOnly), day.AddDate(0, 0, -1).Format(time.DateOnly))
	if err != nil {
		return nil, fmt.Errorf("insight shown: %w", err)
	}
	in.Shown = shown
	return in, nil
}

// insightNightRow is one row of insightSleepNightsSQL.
type insightNightRow struct {
	date, status, source, epoch, algorithm, finalization string
	minutes                                              *int
	usual                                                *float64
	usualNights                                          int
}

// applyInsightNights puts the sleep nights of the window D-44..D into the
// receipt: the duration series, the nights with enough history, the anchor night
// (the night of the day, else the latest) and the nights of D-30..D-1 as raw
// material of the sleep need. Rows come ordered by date, a comparable night
// first; one night per date counts. Nothing is calculated here: the usual
// duration is the one stored in grid_sleep_days.
func applyInsightNights(in *insight.Inputs, rows []insightNightRow, day time.Time) {
	seen := map[string]bool{}
	var anchor *insight.SleepNight
	historyFrom := day.AddDate(0, 0, -30).Format(time.DateOnly)
	for _, r := range rows {
		if seen[r.date] || r.minutes == nil || (r.status != "available" && r.status != "insufficient_history") {
			continue
		}
		seen[r.date] = true
		hours := float64(*r.minutes) / 60
		in.Series["sleep_duration"] = append(in.Series["sleep_duration"], insight.Point{Date: r.date, Value: hours})
		if r.status == "available" {
			in.SleepNights = append(in.SleepNights, r.date)
		}
		night := insight.SleepNight{Date: r.date, Hours: hours, Status: r.status, Finalization: r.finalization,
			Source: r.source, Epoch: r.epoch, Algorithm: r.algorithm}
		if anchor == nil || r.date >= anchor.Date {
			anchor = &night
			in.SleepUsual = &insight.SleepUsual{Hours: r.usual, Nights: r.usualNights}
		}
		if r.date >= historyFrom && r.date < in.Date {
			in.SleepHistory = append(in.SleepHistory, night)
		}
	}
	in.SleepAnchor = anchor
}

// insightSleepNightsSQL reads every night of the window with the comparison
// status of the main-night duration pilot, preferring a comparable night when a
// wake date has several sources.
var insightSleepNightsSQL = `
	with ` + leadNightReferenceSQL("$1::text", "$2::text") + `
	select n.wake_date, status, duration_minutes, n.source, n.source_epoch, n.algorithm_version, n.finalization_state,
	       r.reference_hours, r.eligible_nights
	  from lead_nights n
	  join lead_reference r using (wake_date,source,source_epoch,algorithm_version)
	` + dbtmetrics.SleepDurationComparisonFieldsSQL() + `
	 where n.wake_date between $1 and $2
	 order by n.wake_date, (status = 'available') desc, duration_minutes desc nulls last`

// recordedWakeTimes lists the wakings of the nights of grid_sleep_days on the days
// dates before beforeDate as local minutes after midnight, the newest first. It is the
// receipt input of the typical wake time; dbt takes the median (insight_typical_wake_v1).
func recordedWakeTimes(ctx context.Context, queryer wakeQueryer, beforeDate string, days int, loc *time.Location) ([]insight.WakeTime, error) {
	rows, err := queryer.Query(ctx, `SELECT date, wake_at FROM grid_sleep_days
		WHERE wake_at IS NOT NULL AND date < $1 AND date >= $2 ORDER BY date DESC`, beforeDate, subtractDays(beforeDate, days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []insight.WakeTime
	for rows.Next() {
		var date string
		var wake time.Time
		if err := rows.Scan(&date, &wake); err != nil {
			return nil, err
		}
		local := wake.In(loc)
		out = append(out, insight.WakeTime{Date: date, Minutes: local.Hour()*60 + local.Minute()})
	}
	return out, rows.Err()
}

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

// PublishedSleepNeed reads only the exact published result. Opening a chart
// must not create a receipt, queue work or reuse a different night's target.
func (s *DB) PublishedSleepNeed(ctx context.Context, b *health.BriefingResponse) (*insight.ResultSleepNeed, error) {
	if b == nil || s.profileGraphSchema != "" {
		return nil, nil
	}
	in, err := s.CollectInsightDayInputs(ctx, b)
	if err != nil || in == nil || in.Date != b.Date {
		return nil, err
	}
	raw, err := in.Canonical()
	if err != nil {
		return nil, err
	}
	hash, err := s.insightInputHash(ctx, raw, insight.WriteFormulaVersion)
	if err != nil {
		return nil, err
	}
	result, _, err := s.readInsightResult(ctx, in.Date, hash)
	if err != nil || result == nil {
		return nil, err
	}
	return result.SleepNeed, nil
}

func (s *DB) insightInputHash(ctx context.Context, raw []byte, version int) (string, error) {
	var hash string
	err := s.pool.QueryRow(ctx, insightHashSQL, json.RawMessage(raw), version).Scan(&hash)
	return hash, err
}

// recordInsightReceipt stores the receipt and returns its exact hash. enabled
// is false when decision capture is off (nothing is written then).
func (s *DB) recordInsightReceipt(ctx context.Context, in *insight.Inputs) (hash string, enabled bool, queuedAt time.Time, err error) {
	return s.recordInsightReceiptVersion(ctx, in, insight.WriteFormulaVersion)
}

// recordInsightReceiptVersion is recordInsightReceipt for an explicit formula
// version (the /1 end-to-end check writes a /1 receipt).
func (s *DB) recordInsightReceiptVersion(ctx context.Context, in *insight.Inputs, version int) (hash string, enabled bool, queuedAt time.Time, err error) {
	raw, err := in.Canonical()
	if err != nil {
		return "", false, queuedAt, err
	}
	if hash, err = s.insightInputHash(ctx, raw, version); err != nil {
		return "", false, queuedAt, err
	}
	if ctx.Value(noDecisionJournalKey{}) != nil {
		return hash, false, queuedAt, nil
	}
	// A failed probe is an error; "disabled" is only a confirmed false.
	if err := s.pool.QueryRow(ctx, decisionCaptureProbeSQL).Scan(&enabled); err != nil {
		return hash, false, queuedAt, fmt.Errorf("insight capture probe: %w", err)
	}
	if !enabled {
		return hash, false, queuedAt, nil
	}
	if _, err = s.pool.Exec(ctx, `
		INSERT INTO hdbt_decision_inputs(metric,decision_key,input_hash,captured_at,formula_version,inputs,result)
		VALUES ('insight_day',$1,$2,statement_timestamp(),$4,$3::jsonb,'{"authority":"dbt"}'::jsonb)
		ON CONFLICT (metric,decision_key,input_hash) DO NOTHING`, in.Date, hash, json.RawMessage(raw), version); err != nil {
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
		if errors.Is(err, insight.ErrIncompletePresentation) {
			// fail closed: a block that misses a rule reads as unpublished (the fallback verdict)
			return nil, false, nil
		}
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

// InsightDay returns the insight_day revision the surfaces show for the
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
	rev.DesiredHash, rev.QueuedAt = hash, queuedAt
	// A result is awaited only when an enrolled worker can publish it: an
	// unenrolled profile still captures receipts, but notification paths must
	// not hold reports for a publication that cannot come.
	if enabled {
		if rev.Writable, err = s.insightWorkerEnrolled(ctx); err != nil {
			return rev, err
		}
	}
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
			if facts, err := s.deliveredUpdateFacts(ctx, in.Date, delivered.InputHash); err != nil {
				log.Printf("insight day: read delivered revision %s: %v", delivered.InputHash, err)
			} else {
				rev.UpdateReason = insight.UpdateReason(result, in, facts, delivered.FindingKeys)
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
	if rev.Result == nil {
		// Nothing exact or delivered yet (a sync just queued a new receipt): the latest published revision
		// of the same day and policy stands in for display, so the monitor does not blank while the worker
		// calculates. It is never delivered and never fresh.
		if hash, err := s.latestPublishedInsightHash(ctx, in.Date, in.PolicyRev); err != nil {
			log.Printf("insight day: latest published revision: %v", err)
		} else if hash != "" {
			if old, at, err := s.readInsightResult(ctx, in.Date, hash); err == nil && old != nil {
				rev.Source, rev.Result, rev.CapturedAt = insight.SourcePublished, old, at
				rev.InputHash = hash
			} else if err != nil {
				return rev, err
			}
		}
	}
	rev.applyPublishedSleepFields()
	return rev, nil
}

// applyPublishedSleepFields fills the receipt's SleepNeedH and TypicalWakeMin
// (the fields the presenter reads) from the published result, never from Go
// arithmetic. A /2 result carries them; a /1 result (a delivered revision of an
// earlier release) carries the same facts in its evening block. Without a
// result they stay empty, so no bedtime line appears before publication.
func (r *InsightDayRevision) applyPublishedSleepFields() {
	if r.Inputs == nil || r.Result == nil {
		return
	}
	r.Inputs.SleepNeedH, r.Inputs.SleepNeedBasis, r.Inputs.TypicalWakeMin = nil, "", nil
	res := r.Result
	if res.SleepNeed != nil && res.SleepNeed.Hours != nil {
		r.Inputs.SleepNeedH, r.Inputs.SleepNeedBasis = res.SleepNeed.Hours, res.SleepNeed.Basis
	} else if res.Version == 1 && res.Evening != nil {
		hours := res.Evening.SleepNeedH
		r.Inputs.SleepNeedH, r.Inputs.SleepNeedBasis = &hours, res.Evening.Basis
	}
	if res.TypicalWakeMin != nil {
		r.Inputs.TypicalWakeMin = res.TypicalWakeMin
	} else if res.Version == 1 && res.Evening != nil {
		wake := res.Evening.WakeMin
		r.Inputs.TypicalWakeMin = &wake
	}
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

// deliveredUpdateFacts are the facts the "what changed" rules compare for the
// delivered revision: the ones its /3 result published, else (an earlier
// formula version) the ones derived from its receipt. dbt declares the rules
// and decides the facts of a /3 result; the receipt fallback exists only for
// revisions delivered before /3.
func (s *DB) deliveredUpdateFacts(ctx context.Context, date, hash string) (map[string]*float64, error) {
	old, _, err := s.readInsightResult(ctx, date, hash)
	if err != nil {
		return nil, err
	}
	if old != nil && old.Version >= 3 && old.Presentation != nil {
		return old.Presentation.Update.Facts, nil
	}
	prev, err := s.readInsightInputs(ctx, date, hash)
	if err != nil {
		return nil, err
	}
	return insight.UpdateFactsFromInputs(prev), nil
}

// InsightDayView resolves the revision of the briefing and renders it in lang.
// Readiness and the decision come from the briefing capture, never from the
// result, so the number next to "Why?" is always the explained one.
//
// The morning clock only picks what to show while no night has arrived: before
// the usual wake time (the receipt's typical wake time, else the morning report
// time) the night, past it and before the cap the preliminary verdict.
func (s *DB) InsightDayView(ctx context.Context, b *health.BriefingResponse, lang string, now time.Time, morning MorningClock) (*insight.View, *InsightDayRevision, error) {
	local := now.In(s.reportTZLocationContext(ctx))
	view, rev, err := s.baseInsightDayView(ctx, b, lang, local, morning)
	if err == nil {
		s.applyDayConclusion(ctx, view, b.Date, lang, local)
	}
	return view, rev, err
}

func (s *DB) baseInsightDayView(ctx context.Context, b *health.BriefingResponse, lang string, now time.Time, morning MorningClock) (*insight.View, *InsightDayRevision, error) {
	rev, err := s.InsightDay(ctx, b)
	if err != nil {
		return nil, rev, err
	}
	in := insight.RenderInput{
		Lang: lang, Now: now, Source: rev.Source, InputHash: rev.InputHash, Result: rev.Result,
		Decision: b.DailyDecision, Readiness: b.ReadinessToday, NoReadiness: b.ReadinessNoScore(),
		PastMorningCap: rev.Delivered != nil || !now.Before(morning.Cap),
		CapturedAt:     rev.CapturedAt, Delivered: rev.Delivered, UpdateReason: rev.UpdateReason, UpdatedAt: rev.CapturedAt,
		AssessedAt: rev.CapturedAt, WatchSilent: s.watchSilent(ctx, now), MorningReportMin: morning.ReportMin,
	}
	if rev.Inputs != nil {
		in.TypicalWakeMin, in.SleepNeedH = rev.Inputs.TypicalWakeMin, rev.Inputs.SleepNeedH
	}
	if rev.Delivered != nil && rev.Delivered.CapturedAt != nil {
		in.AssessedAt = rev.Delivered.CapturedAt
		in.RecalculatedAt = rev.CapturedAt
	}
	return insight.Render(in), rev, nil
}

// watchSilent reports whether HRV and resting heart rate were last written
// longer ago than the watch threshold (36 hours, held by the macro
// data_freshness_v1, the same one the reports use for the "watch is off"
// banner). Unknown freshness (no readings ever, or a failed lookup) is not
// evidence of silence.
func (s *DB) watchSilent(ctx context.Context, now time.Time) bool {
	watch := s.DataFreshnessContext(ctx, now).Watch
	return watch.Known && watch.Stale
}

// insightWorkerEnrolled reports whether the tenant's dbt worker is enrolled
// (hdbt_state.shadow_enabled), the same gate the published-result reads use.
func (s *DB) insightWorkerEnrolled(ctx context.Context) (bool, error) {
	var enrolled bool
	err := s.pool.QueryRow(ctx, `select coalesce((select shadow_enabled from hdbt_state where singleton), false)`).Scan(&enrolled)
	if err != nil {
		return false, fmt.Errorf("insight worker enrollment: %w", err)
	}
	return enrolled, nil
}

// latestPublishedInsightHash is the input hash of the most recently captured published insight_day result
// of date whose policy revision is policyRev ("" when there is none).
func (s *DB) latestPublishedInsightHash(ctx context.Context, date, policyRev string) (string, error) {
	hash, _, err := withPublishedDecision(ctx, s, func(db *DB) (string, bool, error) {
		var h string
		err := db.pool.QueryRow(ctx, `
			SELECT r.input_hash
			  FROM hdbt_decision_results r
			  JOIN hdbt_decision_inputs i USING (metric,decision_key,input_hash)
			 WHERE r.metric='insight_day' AND r.decision_key=$1 AND r.formula_version = ANY($3)
			   AND i.inputs->>'policy_rev' = $2
			   AND `+decisionPublishedReadPredicate+`
			 ORDER BY i.captured_at DESC
			 LIMIT 1`, date, policyRev, insight.ReadableFormulaVersions).Scan(&h)
		return h, err == nil, err // no rows reads as a miss in withPublishedDecision
	})
	return hash, err
}
