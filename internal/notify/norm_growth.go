package notify

import (
	"context"
	"log"
	"time"

	"health-receiver/internal/storage"
)

func maybeFireNormGrowth(ctx context.Context, db *storage.DB, cfg Config, now time.Time) {
	loc := cfg.location()
	date := now.In(loc).Format(time.DateOnly)
	current, err := db.DayConclusionForDate(ctx, date)
	if err != nil {
		log.Printf("norm growth: read conclusion: %v", err)
		return
	}
	if current == nil {
		return
	}
	card, err := db.NormChange(ctx, date, cfg.Lang, current.Kind)
	if err != nil {
		log.Printf("norm growth: read card: %v", err)
		return
	}
	if card == nil || card.Direction != "up" {
		return
	}
	body := card.Title + "\n" + card.Text
	if card.Steps != "" {
		body += "\n" + card.Steps
	}
	// A hidden card can first appear tomorrow. Its shift still has the same key.
	key := storage.NormGrowthNudge + ":" + card.Date + ":" + card.Direction
	h := storage.ReportHistory{Kind: "proactive", LocalDate: date, Timezone: loc.String(), Language: cfg.Lang,
		PlainBody: body, FallbackReason: storage.NormGrowthNudge}
	if _, _, err := db.PublishProactiveToInbox(ctx, &h, "nudge:"+key, "proactive:"+key, nil, now, loc, storage.InboxKindNudge, 8*time.Hour); err != nil {
		log.Printf("norm growth: publish inbox: %v", err)
	}
}
