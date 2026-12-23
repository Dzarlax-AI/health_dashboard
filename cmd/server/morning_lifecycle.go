package main

import (
	"context"
	"log"
	"sync"
	"time"

	"health-receiver/internal/apnspush"
	"health-receiver/internal/notify"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// morningLifecycleDue recovers a scheduled report after restart and keeps an
// existing check-in alive independently of the report scheduler's next timer.
func morningLifecycleDue(cfg notify.Config, now time.Time, reportSent, hasCheckin bool) bool {
	loc := reportTimezone(cfg)
	now = now.In(loc)
	if now.Hour() < 5 {
		return false
	}
	if reportSent {
		return now.Hour() < 20
	}
	if hasCheckin && now.Hour() < 20 {
		return true
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	scheduled := cfg.NextMorning(midnight.Add(-time.Nanosecond))
	return !now.Before(scheduled) || !now.Before(cfg.MorningCapTime(now))
}

func runMorningLifecycle(ctx context.Context, db *storage.DB, mgr *tenants.Manager, reg *registry.Registry, schema string, defaults storage.NotifyConfig, apnsSender apnspush.TransportSender) {
	tick := func() {
		// Expiry is persistence-only and must run through quiet hours and restart.
		if err := expireOverdueMorningCheckins(db, mgr.CheckinSendMuFor(schema), time.Now()); err != nil {
			log.Printf("check-in: overdue expiry: %v", err)
		}
		if err := apnspush.ProcessTenantDeliveries(ctx, db, apnsSender, defaults, time.Now(), 20); err != nil {
			log.Printf("apns: process deliveries: %v", err)
		}
		cfg := db.GetNotifyConfig(defaults)
		ncfg := buildNotifyCfg(db, cfg)
		now := time.Now().In(reportTimezone(ncfg))
		today := now.Format("2006-01-02")
		row, err := db.GetCanonicalTodayCheckin(today)
		// A check-in read failure must not block the report lane.
		if err != nil {
			log.Printf("morning lifecycle: check-in state unavailable: %v", err)
		}
		reportDone := morningReportDoneForLifecycle(db, today)
		if morningLifecycleDue(ncfg, now, reportDone, row != nil) || (!reportDone && morningAIShouldPrewarm(ncfg, now, false)) {
			makeMorningTrigger(ctx, db, mgr.MorningSendMuFor(schema), mgr, reg, schema, defaults, apnsSender)()
		}
		// Last: a slow push service must not delay a report.
		if err := apnspush.WakeSilentApp(ctx, db, apnsSender, defaults, time.Now()); err != nil {
			log.Printf("apns: sync wake: %v", err)
		}
	}
	tick()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}

func morningReportDoneForLifecycle(db *storage.DB, today string) bool {
	// A historical delivery that already settled today's morning report keeps
	// the slot closed so a later publication never produces a duplicate card.
	return db.HasSettledMorningReport(today) || db.HasPublishedMorningInboxReport(today)
}

// runTenantCheckinCycle shares only its own lock with answer persistence, so
// a slow check-in publication cannot hold the report's delivery lock.
func runTenantCheckinCycle(db *storage.DB, mgr *tenants.Manager, schema string, cfg notify.Config, now time.Time, eligible bool) {
	if now.Hour() < 5 || now.Hour() >= 20 {
		return
	}
	today := now.Format("2006-01-02")
	checkinMu := mgr.CheckinSendMuFor(schema)
	if checkinMu != nil {
		checkinMu.Lock()
		defer checkinMu.Unlock()
	}
	row, err := db.GetCanonicalTodayCheckin(today)
	if err != nil {
		log.Printf("check-in: read: %v", err)
		return
	}

	if row == nil && eligible {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _, _, ensureErr := db.EnsureCanonicalCheckinPrompt(ctx, today, now, notify.CheckinPromptExpiry(now))
		cancel()
		if ensureErr != nil {
			log.Printf("check-in: ensure inbox prompt: %v", ensureErr)
			return
		}
		return
	}
	// Crash between commit and card publication: ensure the inbox card exists
	// for a pre-existing row.
	if row != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _, _, ensureErr := db.EnsureCanonicalCheckinPrompt(ctx, today, row.PromptedAt, row.ExpiresAt)
		cancel()
		if ensureErr != nil {
			log.Printf("check-in: sync inbox card: %v", ensureErr)
		}
	}

	if row != nil && row.Status == storage.CheckinStatusPrompted && !now.Before(row.ExpiresAt) {
		if _, err := db.ExpireCanonicalCheckin(today, now); err != nil {
			log.Printf("check-in: expire: %v", err)
			return
		}
	}
	if notify.CheckinPending(row, now) {
		return
	}
	// This gate proceeds when a report WAS sent, so the fail-closed boolean
	// would turn a database error into a prompt. Treat an error as "not sent".
	sentMorning, sentErr := db.HasSentMorningReportErr(today)
	if sentErr != nil {
		log.Printf("morning follow-up: sent check failed: %v", sentErr)
		return
	}
	if !sentMorning && !db.HasPublishedMorningInboxReport(today) {
		return
	}
	if !trySendWakeFeedbackAfterMorning(db, today, now) {
		trySendContextPromptAfterMorning(db, today, now)
	}
}

const morningAIWaitBudget = 3 * time.Minute

type morningAIWaitKey struct {
	db   *storage.DB
	lang string
}
type morningAIWaitEntry struct {
	date     string
	deadline time.Time
}

var morningAIWaits = struct {
	sync.Mutex
	entries map[morningAIWaitKey]morningAIWaitEntry
}{entries: make(map[morningAIWaitKey]morningAIWaitEntry)}

// morningAIAllowsReport waits via scheduler ticks, never by blocking the
// check-in lane. The first eligible tick starts a fixed, non-sliding budget.
func morningAIAllowsReport(enabled, ready, failed bool, now, deadline time.Time) bool {
	return !enabled || ready || failed || !now.Before(deadline)
}

func morningAIReportDeadline(db *storage.DB, lang, date string, now time.Time) time.Time {
	morningAIWaits.Lock()
	defer morningAIWaits.Unlock()
	key := morningAIWaitKey{db, lang}
	entry, ok := morningAIWaits.entries[key]
	if !ok || entry.date != date {
		entry = morningAIWaitEntry{date, now.Add(morningAIWaitBudget)}
		morningAIWaits.entries[key] = entry
	}
	return entry.deadline
}

func morningAIShouldPrewarm(cfg notify.Config, now time.Time, eligible bool) bool {
	if eligible {
		return true
	}
	loc := reportTimezone(cfg)
	local := now.In(loc)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	scheduled := cfg.NextMorning(midnight.Add(-time.Nanosecond))
	cap := cfg.MorningCapTime(local)
	if cap.Before(scheduled) {
		scheduled = cap
	}
	return !local.Before(scheduled.Add(-30 * time.Minute))
}

type overdueMorningCheckinStore interface{ ExpireOverdueCheckins(time.Time) error }

func expireOverdueMorningCheckins(store overdueMorningCheckinStore, mu *sync.Mutex, now time.Time) error {
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
	}
	return store.ExpireOverdueCheckins(now)
}

// morningInsightAllows holds the morning report until the insight_day revision
// of today's capture is published, so the report and the Today screen show the
// same text. It fails open: no capture, a revision that cannot be written, an
// error, or the shared wait deadline all let the report go (the report then
// uses the delivered or fallback revision).
func morningInsightAllows(ctx context.Context, db *storage.DB, lang string, now, deadline time.Time) bool {
	if !now.Before(deadline) {
		return true
	}
	briefing, err := db.GetHealthBriefingContext(ctx, lang)
	if err != nil || briefing == nil {
		return true
	}
	if err := db.EnsureInsightReceipt(ctx, briefing); err != nil {
		log.Printf("morning report: queue insight_day receipt: %v", err)
		return true
	}
	rev, err := db.InsightDay(ctx, briefing)
	if err != nil || rev == nil {
		return true
	}
	return rev.Fresh() || !rev.Writable
}
