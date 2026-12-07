package ui

import (
	"context"
	"log"
	"time"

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
	if b.Sleep != nil && b.Sleep.LatestTotal != nil {
		in.NightHours = b.Sleep.LatestTotal
		in.NightDate = b.Sleep.LatestDate
	}
	tile, err := db.SleepTile(ctx, in)
	if err != nil {
		log.Printf("health briefing: sleep tile: %v", err)
		return nil
	}
	return tile
}

// activityVsUsual compares the newest daily step total with the 30 days
// before it. It reads the same 90 days of day-bucket SUM steps the web chart
// shows and leaves the arithmetic to the dbt macro activity_vs_usual_v1.
func (h *Handler) activityVsUsual(ctx context.Context, db *storage.DB) *health.ActivityVsUsual {
	today, err := time.Parse(time.DateOnly, db.TodayContext(ctx))
	if err != nil {
		return nil
	}
	from := today.AddDate(0, 0, -89).Format(time.DateOnly)
	points, err := db.MetricDataForContractContext(ctx, "step_count", from, today.Format(time.DateOnly)+" 23:59:59", "day", "SUM", false)
	if err != nil {
		log.Printf("section activity: steps: %v", err)
		return nil
	}
	v, err := db.ActivityVsUsual(ctx, points)
	if err != nil {
		log.Printf("section activity: vs usual: %v", err)
		return nil
	}
	return v
}
