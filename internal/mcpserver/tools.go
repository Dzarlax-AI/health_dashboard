package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
)

func registerMetricTools(s *server.MCPServer, _ DBResolver) {
	s.AddTool(newReadOnlyTool("get_health_briefing",
		mcp.WithDescription("Get a full daily health briefing with readiness score, server-owned readiness_serving freshness/confidence metadata, sleep analysis, recovery, activity, cardio sections, EnergyBank, and health alerts (week shifts of breathing rate and wrist temperature from the daily insight findings). verdict is the one conclusion of the day, the same the app and the reports show: title and reason, whose last sentence is the advice. Do not add another recommendation; use today_guidance only when verdict is absent. energy_bank.action_verdict is the input before dashboard caps. Keep the date on energy_latest and readiness_latest. Best starting point for consumers that must not guess missing/stale/low-coverage states."),
		mcp.WithString("lang", mcp.Description("Response language: en, ru, sr (default: en)")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		lang := req.GetString("lang", "en")
		db := ctxdb.FromContext(ctx)
		briefing, err := db.GetHealthBriefingContext(ctx, lang)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		db.AttachInsightVerdict(ctx, briefing, lang, time.Now(), storage.NotifyConfig{})
		return jsonResult(briefing)
	})

	s.AddTool(newReadOnlyTool("get_ai_briefing",
		mcp.WithDescription("Get the AI-assisted morning wellness explanation for a given date. The server computes the verdict and health facts; the active AI provider produces one concise SYNTHESIS explanation. Legacy dates may still contain the older SLEEP, YESTERDAY, RECOVERY, and RECOMMENDATION format. Returns a \"No AI briefing available for <date>\" message if no briefing was generated."),
		mcp.WithString("date", mcp.Description("Date YYYY-MM-DD (default: today)")),
		mcp.WithString("lang", mcp.Description("Language: en, ru, sr (default: en). Returns cached briefing matching this language.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		db := ctxdb.FromContext(ctx)
		date := req.GetString("date", db.Today())
		lang := req.GetString("lang", "en")
		blocks, _ := db.ConcludeAIBlocks(ctx, db.GetAIBlocks(date, lang), date, lang, time.Now())
		insight := storage.CombineAIBlocks(blocks)
		if insight == "" {
			return mcp.NewToolResultText("No AI briefing available for " + date), nil
		}
		return jsonResult(map[string]string{"date": date, "lang": lang, "insight": insight})
	})

	s.AddTool(newReadOnlyTool("get_readiness_history",
		mcp.WithDescription("Get daily composite readiness scores (0–100) and server-derived readiness bands for the last N days. For today's freshness/confidence contract, use get_health_briefing and read readiness_serving."),
		mcp.WithNumber("days", mcp.Description("Number of recent days (1–365, default: 30)")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		days := storage.ReadinessHistoryDays(req.GetInt("days", storage.DefaultReadinessHistoryDays))
		pts, err := ctxdb.FromContext(ctx).GetReadinessHistoryContext(ctx, days)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(map[string]any{"days": days, "points": pts})
	})

	s.AddTool(newReadOnlyTool("list_metrics",
		mcp.WithDescription("List all available health metrics with record counts and date ranges. Call this first to discover what data is available."),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		metrics, err := ctxdb.FromContext(ctx).ReadMetricCatalog(ctx, false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if len(metrics) == 0 {
			metrics = nil
		}
		return jsonResult(metrics)
	})

	s.AddTool(newReadOnlyTool("get_dashboard",
		mcp.WithDescription("Get today's health summary: steps, calories, heart rate, SpO2, HRV, sleep and more. Includes trend vs yesterday. A card without a value today shows the newest earlier non-zero daily value (searching the 31 latest earlier days that have non-zero data), so a more recent day whose total resolved to zero is skipped; its date field says which day the value belongs to."),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		cards, err := ctxdb.FromContext(ctx).GetDashboard()
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(cards)
	})

	s.AddTool(newReadOnlyTool("get_metric_data",
		mcp.WithDescription("Get time series data for a single health metric. Use bucket='day' for trends, 'hour' for intraday patterns, 'minute' for raw resolution."),
		mcp.WithString("metric", mcp.Required(), mcp.Description("Metric name, e.g. heart_rate, step_count, sleep_total")),
		mcp.WithString("from", mcp.Required(), mcp.Description("Start date YYYY-MM-DD")),
		mcp.WithString("to", mcp.Required(), mcp.Description("End date YYYY-MM-DD")),
		mcp.WithString("bucket", mcp.Description("minute, hour, day (default: day)")),
		mcp.WithString("agg", mcp.Description("AVG, SUM, MAX, MIN (default: auto based on metric type)")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		metric := req.GetString("metric", "")
		from := req.GetString("from", "")
		to := req.GetString("to", "")
		bucket := req.GetString("bucket", "day")
		aggFunc := storage.CurrentMetricAggregation(metric, req.GetString("agg", ""))
		points, err := ctxdb.FromContext(ctx).MetricDataForContractContext(ctx, metric, from, to+" 23:59:59", bucket, aggFunc, false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(map[string]any{"metric": metric, "bucket": bucket, "agg": aggFunc, "count": len(points), "points": points})
	})

	s.AddTool(newReadOnlyTool("summarize_metric",
		mcp.WithDescription("Statistical summary for a metric over recent days: avg, min, max, count + daily breakdown. Good for quick trend analysis. "+unfinishedDayNote),
		mcp.WithString("metric", mcp.Required(), mcp.Description("Metric name, e.g. heart_rate, step_count")),
		mcp.WithNumber("days", mcp.Description("Number of recent days (default: 7)")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		metric := req.GetString("metric", "")
		days := req.GetInt("days", 7)
		db := ctxdb.FromContext(ctx)
		stats, err := db.SummarizeMetric(metric, days)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		out := struct {
			*storage.MetricStats
			UnfinishedDay string `json:"unfinished_day,omitempty"`
		}{MetricStats: stats}
		if day := db.UnfinishedDay(metric); day != "" {
			if _, today := storage.SplitUnfinishedDay(stats.Daily, day); today != nil {
				out.UnfinishedDay = day
			}
		}
		return jsonResult(out)
	})

}

func registerAnalysisTools(s *server.MCPServer, _ DBResolver) {
	s.AddTool(newReadOnlyTool("compare_periods",
		mcp.WithDescription("Compare daily averages between date ranges. SUM metrics retain totals but change_pct compares averages per measured day. Today's unfinished total of a SUM metric (sleep aside) is left out of values, averages, min, max and the day counts; the period then names it in excluded_unfinished_day. Temperature changes use absolute units only. A period with no data returns value/min/max null with status \"no_data\" (never 0) and change_pct is null; days_with_data, days_in_period, coverage and avg_per_day_with_data show how much of the period was measured."),
		mcp.WithString("metric", mcp.Required(), mcp.Description("Metric name, e.g. heart_rate, step_count")),
		mcp.WithString("period_a_from", mcp.Required(), mcp.Description("Period A start date YYYY-MM-DD")),
		mcp.WithString("period_a_to", mcp.Required(), mcp.Description("Period A end date YYYY-MM-DD")),
		mcp.WithString("period_b_from", mcp.Required(), mcp.Description("Period B start date YYYY-MM-DD")),
		mcp.WithString("period_b_to", mcp.Required(), mcp.Description("Period B end date YYYY-MM-DD")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		metric := req.GetString("metric", "")
		aFromStr := req.GetString("period_a_from", "")
		aToStr := req.GetString("period_a_to", "")
		bFromStr := req.GetString("period_b_from", "")
		bToStr := req.GetString("period_b_to", "")

		agg := "AVG"
		if storage.UsesCurrentMetricSum(metric) {
			agg = "SUM"
		}

		// Daily points come from the day-bucket read, which handles multi-device
		// dedup. dbt computes the period totals or means, min/max and change_pct.
		db := ctxdb.FromContext(ctx)
		aPoints, err := db.MetricDataForContractContext(ctx, metric, aFromStr, aToStr+" 23:59:59", "day", agg, false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		bPoints, err := db.MetricDataForContractContext(ctx, metric, bFromStr, bToStr+" 23:59:59", "day", agg, false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		day := db.UnfinishedDay(metric)
		aPoints, _ = storage.SplitUnfinishedDay(aPoints, day)
		bPoints, _ = storage.SplitUnfinishedDay(bPoints, day)
		aVals, bVals, changePct, err := db.MCPPeriodCompare(ctx, storage.UsesCurrentMetricSum(metric), aPoints, bPoints)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		out := buildPeriodCompare(metric, agg, aFromStr, aToStr, bFromStr, bToStr, aVals, bVals, changePct)
		excludeUnfinishedDay(out, day)
		return jsonResult(out)
	})

	s.AddTool(newReadOnlyTool("get_sleep_summary",
		mcp.WithDescription("Get sleep breakdown by phase (deep, REM, core, unspecified, awake, total) per wake date for a date range. `total` is all sleep of the day; `night` is the main night alone and `nap` the daytime naps (omitted when unknown). `unspecified` is coarse asleep time from sources without per-stage tracking (RingConn, iPhone Sleep Schedule, older Apple Watch) and is 0 on Apple Watch nights with stage data. Values are deduplicated across devices."),
		mcp.WithString("from", mcp.Required(), mcp.Description("Start date YYYY-MM-DD")),
		mcp.WithString("to", mcp.Required(), mcp.Description("End date YYYY-MM-DD")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		from := req.GetString("from", "")
		to := req.GetString("to", "")
		nights, err := ctxdb.FromContext(ctx).GetSleepSummary(from, to)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(map[string]any{"from": from, "to": to, "nights": nights})
	})

	s.AddTool(newReadOnlyTool("find_anomalies",
		mcp.WithDescription("Find unusual days relative to the prior 28 calendar days (median and scaled MAD, at least 14 dates). Constant baselines are unscored. Mean and stddev describe the requested period only. This is a descriptive screen."),
		mcp.WithString("metric", mcp.Required(), mcp.Description("Metric name, e.g. heart_rate, hrv, step_count")),
		mcp.WithString("from", mcp.Required(), mcp.Description("Start date YYYY-MM-DD")),
		mcp.WithString("to", mcp.Required(), mcp.Description("End date YYYY-MM-DD")),
		mcp.WithNumber("sigma", mcp.Description("Threshold in scaled median absolute deviations (default 2.0)")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		metric := req.GetString("metric", "")
		from := req.GetString("from", "")
		to := req.GetString("to", "")
		sigma := req.GetFloat("sigma", 2.0)
		start, err := time.Parse(time.DateOnly, from)
		finish, endErr := time.Parse(time.DateOnly, to)
		if err != nil || endErr != nil || finish.Before(start) || !(sigma > 0) {
			return mcp.NewToolResultError("Expected an ordered date range and a positive sigma"), nil
		}
		history := start.AddDate(0, 0, -30).Format(time.DateOnly)

		agg := "AVG"
		if storage.UsesCurrentMetricSum(metric) {
			agg = "SUM"
		}
		db := ctxdb.FromContext(ctx)
		points, err := db.MetricDataForContractContext(ctx, metric, history, to+" 23:59:59", "day", agg, false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		scan, err := db.MCPDailyAnomalies(ctx, points, sigma, from)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if len(scan.Points) == 0 {
			return mcp.NewToolResultText("not enough data points to detect anomalies"), nil
		}

		type anomaly struct {
			BaselineN int      `json:"baseline_n"`
			Median    *float64 `json:"baseline_median"`
			Date      string   `json:"date"`
			Value     float64  `json:"value"`
			ZScore    float64  `json:"z_score"`
			Type      string   `json:"type"`
		}
		var anomalies []anomaly
		for _, p := range scan.Points {
			if !p.IsAnomaly {
				continue
			}
			anomalies = append(anomalies, anomaly{BaselineN: p.BaselineN, Median: p.Median, Date: p.Date, Value: p.Value, ZScore: p.Z, Type: p.Kind})
		}

		return jsonResult(map[string]any{
			"metric": metric, "from": from, "to": to,
			"mean": scan.Mean, "stddev": scan.StdDev,
			"sigma": sigma, "anomalies": anomalies, "method": "prior_30d_median_scaled_mad", "scored_days": scan.Scored, "unscored_days": len(scan.Points) - scan.Scored,
		})
	})

	s.AddTool(newReadOnlyTool("get_weekly_summary",
		mcp.WithDescription("Weekly aggregates for one or more metrics. Good for spotting week-over-week trends. "+unfinishedDayNote),
		mcp.WithString("metrics", mcp.Required(), mcp.Description("Comma-separated metric names, e.g. 'step_count,heart_rate,sleep_total'")),
		mcp.WithString("from", mcp.Required(), mcp.Description("Start date YYYY-MM-DD")),
		mcp.WithString("to", mcp.Required(), mcp.Description("End date YYYY-MM-DD")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		metricsStr := req.GetString("metrics", "")
		from := req.GetString("from", "")
		to := req.GetString("to", "")

		metricList := strings.Split(metricsStr, ",")
		result := map[string]any{}
		db := ctxdb.FromContext(ctx)

		type weekData struct {
			Week       string  `json:"week"`
			Value      float64 `json:"value"`
			DataPoints int     `json:"data_points"`
		}
		for _, metric := range metricList {
			metric = strings.TrimSpace(metric)
			if metric == "" {
				continue
			}
			agg := "AVG"
			if storage.UsesCurrentMetricSum(metric) {
				agg = "SUM"
			}
			// Daily points come from the day-bucket read (multi-device dedup);
			// dbt groups them into ISO weeks and sums or averages each week.
			points, err := db.MetricDataForContractContext(ctx, metric, from, to+" 23:59:59", "day", agg, false)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("%s: %v", metric, err)), nil
			}
			day := db.UnfinishedDay(metric)
			points, today := storage.SplitUnfinishedDay(points, day)
			weekRows, err := db.MCPWeeklySummary(ctx, storage.UsesCurrentMetricSum(metric), points)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("%s: %v", metric, err)), nil
			}
			var weeks []weekData
			for _, w := range weekRows {
				weeks = append(weeks, weekData{Week: w.Week, Value: w.Value, DataPoints: w.DataPoints})
			}
			entry := map[string]any{"agg": agg, "weeks": weeks}
			if today != nil {
				entry["excluded_unfinished_day"] = day
			}
			result[metric] = entry
		}
		return jsonResult(map[string]any{"from": from, "to": to, "data": result})
	})

	s.AddTool(newReadOnlyTool("get_personal_records",
		mcp.WithDescription("Highest (max_value) and lowest (min_value) daily values ever recorded for each metric, with the date they occurred. A high value is not better for every metric: good_direction (higher_better, lower_better, target_band, neutral) says how to read them. best_*/worst_* are kept only for higher_better metrics, where best is the maximum. SUM metrics show daily totals (with multi-device dedup); AVG metrics show daily averages. Today's unfinished total of a SUM metric (sleep aside) is never a minimum; it can be the maximum already, marked max_is_unfinished_day."),
		mcp.WithString("metric", mcp.Description("Filter to a single metric. If omitted, returns records for all metrics.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		metric := storage.CanonicalMetricName(req.GetString("metric", ""))
		db := ctxdb.FromContext(ctx)

		// Get list of metrics to process.
		metrics, err := db.ReadMetricCatalog(ctx, false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		var records []personalRecord

		for _, m := range metrics {
			if metric != "" && m.Name != metric {
				continue
			}
			// Use GetMetricData with day bucket — handles dedup correctly.
			minDate, maxDate, rerr := db.GetMetricDateRange(m.Name)
			if rerr != nil || minDate == "" {
				continue
			}
			agg := "AVG"
			if storage.UsesCurrentMetricSum(m.Name) {
				agg = "SUM"
			}
			points, derr := db.MetricDataForContractContext(ctx, m.Name, minDate, maxDate+" 23:59:59", "day", agg, false)
			if derr != nil || len(points) == 0 {
				continue
			}
			// dbt picks the highest and lowest day; ties go to the earliest day.
			finished, today := storage.SplitUnfinishedDay(points, db.UnfinishedDay(m.Name))
			rec, ok, err := db.MCPPersonalRecord(ctx, finished)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if !ok {
				continue
			}
			records = append(records, newPersonalRecord(m.Name, withUnfinishedMax(rec, today)))
			records[len(records)-1].MaxIsUnfinished = today != nil && records[len(records)-1].MaxDate == today.Date
		}
		return jsonResult(records)
	})
}

// periodStats is one period of compare_periods. value, min and max are null
// (never 0) when the period has no data; the other fields are additive.
type periodStats struct {
	From              string   `json:"from"`
	To                string   `json:"to"`
	Value             *float64 `json:"value"`
	Min               *float64 `json:"min"`
	Max               *float64 `json:"max"`
	DataPoints        int      `json:"data_points"`
	Status            string   `json:"status,omitempty"` // "ok" or "no_data"
	Reason            string   `json:"reason,omitempty"`
	DaysWithData      int      `json:"days_with_data"`
	DaysInPeriod      int      `json:"days_in_period"`
	Coverage          *float64 `json:"coverage,omitempty"` // days_with_data / days_in_period
	AvgPerDayWithData *float64 `json:"avg_per_day_with_data"`
	// ExcludedDay is today when the period holds it and its total still grows.
	ExcludedDay string `json:"excluded_unfinished_day,omitempty"`
}

const unfinishedDayNote = "For a SUM metric (sleep aside) today's total is still growing: it is left out of averages and minimums and named in the output; a maximum already reached today counts."

// withUnfinishedMax lets today's total be the record once it is above every
// finished day.
func withUnfinishedMax(rec storage.MCPRecord, today *storage.DataPoint) storage.MCPRecord {
	if today != nil && today.Qty > rec.MaxValue {
		rec.MaxValue, rec.MaxDate = today.Qty, today.Date
	}
	return rec
}

// excludeUnfinishedDay counts a period that holds the unfinished day without it.
func excludeUnfinishedDay(out map[string]any, day string) {
	if day == "" {
		return
	}
	for _, key := range []string{"period_a", "period_b"} {
		p, ok := out[key].(periodStats)
		if !ok || day < p.From || day > p.To || p.DaysInPeriod == 0 {
			continue
		}
		p.ExcludedDay = day
		p.DaysInPeriod--
		p.Coverage = nil
		if p.DaysInPeriod > 0 {
			c := float64(p.DaysWithData) / float64(p.DaysInPeriod)
			p.Coverage = &c
		}
		out[key] = p
	}
}

func periodDays(from, to string) int {
	f, err1 := time.Parse("2006-01-02", from)
	t, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil || t.Before(f) {
		return 0
	}
	return int(t.Sub(f).Hours()/24+0.5) + 1
}

func newPeriodStats(from, to string, v storage.MCPPeriodValues) periodStats {
	p := periodStats{
		From: from, To: to, Value: v.Value, Min: v.Min, Max: v.Max,
		DataPoints: v.DataPoints, DaysWithData: v.DaysWithData,
		DaysInPeriod: periodDays(from, to), AvgPerDayWithData: v.AvgPerDay,
		Status: "ok",
	}
	if v.DataPoints == 0 || v.Value == nil {
		p.Status, p.Reason = "no_data", "no data in this period"
	}
	if p.DaysInPeriod > 0 {
		c := float64(v.DaysWithData) / float64(p.DaysInPeriod)
		p.Coverage = &c
	}
	return p
}

func buildPeriodCompare(metric, agg, aFrom, aTo, bFrom, bTo string, aVals, bVals storage.MCPPeriodValues, changePct *float64) map[string]any {
	a := newPeriodStats(aFrom, aTo, aVals)
	b := newPeriodStats(bFrom, bTo, bVals)
	out := map[string]any{
		"metric": metric, "agg": agg,
		"period_a": a, "period_b": b, "change_pct": changePct,
	}
	out["change_basis"] = "average_per_measured_day"
	if a.AvgPerDayWithData != nil && b.AvgPerDayWithData != nil {
		out["change_absolute"] = *b.AvgPerDayWithData - *a.AvgPerDayWithData
		if strings.Contains(strings.ToLower(metric), "temperature") {
			out["change_pct"] = nil
			out["change_reason"] = "temperature uses an arbitrary zero"
			return out
		}
	}
	if changePct == nil {
		switch {
		case a.Status == "no_data" && b.Status == "no_data":
			out["change_reason"] = "no data in both periods"
		case a.Status == "no_data":
			out["change_reason"] = "no data in period A"
		case b.Status == "no_data":
			out["change_reason"] = "no data in period B"
		default:
			out["change_reason"] = "period A value is 0, percent change is undefined"
		}
	}
	return out
}

// personalRecord is one metric of get_personal_records. max/min are neutral; best/worst (best = max) are set only
// for a metric whose catalog good_direction is higher_better (science audit stage 7, baselines F26): for resting
// heart rate, breathing, weight or sleep a higher value is not better.
type personalRecord struct {
	Metric   string  `json:"metric"`
	MaxValue float64 `json:"max_value"`
	MaxDate  string  `json:"max_date"`
	// MaxIsUnfinished says that the maximum is today's total so far.
	MaxIsUnfinished bool     `json:"max_is_unfinished_day,omitempty"`
	MinValue        float64  `json:"min_value"`
	MinDate         string   `json:"min_date"`
	GoodDirection   string   `json:"good_direction,omitempty"`
	BestValue       *float64 `json:"best_value,omitempty"`
	BestDate        string   `json:"best_date,omitempty"`
	WorstValue      *float64 `json:"worst_value,omitempty"`
	WorstDate       string   `json:"worst_date,omitempty"`
}

func newPersonalRecord(metric string, rec storage.MCPRecord) personalRecord {
	out := personalRecord{Metric: metric, MaxValue: rec.MaxValue, MaxDate: rec.MaxDate, MinValue: rec.MinValue, MinDate: rec.MinDate}
	if entry, ok := dbtmetrics.Presentation().Resolve(metric); ok {
		out.GoodDirection = entry.GoodDirection
	}
	if out.GoodDirection == "higher_better" {
		hi, lo := rec.MaxValue, rec.MinValue
		out.BestValue, out.BestDate, out.WorstValue, out.WorstDate = &hi, rec.MaxDate, &lo, rec.MinDate
	}
	return out
}
