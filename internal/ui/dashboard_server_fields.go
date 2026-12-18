package ui

import (
	"context"
	"log"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// sleepTile asks the dbt sleep tile macro what the dashboard tile shows: the
// score when there is one, else the latest recorded night with its date.
func (h *Handler) sleepTile(ctx context.Context, db *storage.DB, b *health.BriefingResponse) *health.SleepTile {
	in := storage.SleepTileInput{ScoreDate: b.Date}
	if q := b.SleepQuality; q != nil {
		in.Confidence = q.Confidence
		if q.ScorePct != nil {
			score := float64(*q.ScorePct)
			in.ScorePct = &score
		}
	}
	if hours, date, err := latestSleepNight(ctx, db); err != nil {
		log.Printf("health briefing: latest sleep night: %v", err)
	} else if hours != nil {
		in.NightHours, in.NightDate = hours, date
	}
	tile, err := db.SleepTile(ctx, in)
	if err != nil {
		log.Printf("health briefing: sleep tile: %v", err)
		return nil
	}
	return tile
}

// latestSleepNight is the night /api/sleep/nights?latest=1 serves: the newest
// date with sleep_total, whatever its age, built by the same series reader and
// night builder. The grid pass stores it per date (grid rule 9); the series is
// read only before the pass has written today. hours is nil when there is no night.
func latestSleepNight(ctx context.Context, db *storage.DB) (hours *float64, date string, err error) {
	if h, d, ok, err := db.StoredLatestSleepNight(ctx); err != nil {
		// The series below still answers.
		log.Printf("health briefing: stored sleep night: %v", err)
	} else if ok {
		return &h, d, nil
	}
	_, newest, err := db.MetricDateRangeForContract("sleep_total", false)
	if err != nil || newest == "" {
		return nil, "", err
	}
	total, err := db.MetricDataForContractContext(ctx, "sleep_total", newest, newest+" 23:59:59", "day",
		storage.CurrentMetricAggregation("sleep_total", ""), false)
	if err != nil {
		return nil, "", err
	}
	resp := clientapi.NewSleepNightsResponse(newest, newest, clientapi.SleepNightMetricSeries{Total: total})
	if n := len(resp.Nights); n > 0 {
		return resp.Nights[n-1].AsleepHours, resp.Nights[n-1].Date, nil
	}
	return nil, "", nil
}

// The storage reader aligns partial dates before computing the comparison.
func (h *Handler) activityVsUsual(ctx context.Context, db *storage.DB) *health.ActivityVsUsual {
	today, err := time.Parse(time.DateOnly, db.TodayContext(ctx))
	if err != nil {
		return nil
	}
	v, err := db.StepActivityComparison(ctx, today)
	if err != nil {
		log.Printf("section activity: vs usual: %v", err)
		return nil
	}
	return v
}
