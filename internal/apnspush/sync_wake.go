package apnspush

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/google/uuid"

	"health-receiver/internal/storage"
)

// KindSyncWake is a silent push: it shows nothing and gives the app about 30
// seconds to send new readings. It is not an Inbox item, so it has no row in
// push_deliveries, no category preference and no retry; the next one follows by
// the rule below.
const KindSyncWake = "sync_wake"

const (
	// SyncWakeAfter is how long the app may be silent before it is woken.
	SyncWakeAfter = 2 * time.Hour
	// The phone is locked at night and Apple Health cannot be read then.
	syncWakeFirstHour = 6
	syncWakeTTL       = time.Hour
	syncWakesPerDay   = 9
	// All phones of a profile together; the lifecycle does other work too.
	syncWakeBatchTimeout = 20 * time.Second
)

// syncWakeInterval spaces the pushes that got no answer. Apple allows two or
// three an hour and holds back an app that is woken in vain; the relay allows
// 30 deliveries a day, reports included.
func syncWakeInterval(unanswered int) time.Duration {
	switch {
	case unanswered < 3:
		return time.Hour
	case unanswered < 12:
		return 3 * time.Hour
	default: // The app is force-quit or removed.
		return 24 * time.Hour
	}
}

// syncWakeDue decides whether to wake the app now, and returns the state to
// save before the push goes out. local is the time in the person's time zone.
func syncWakeDue(local, lastReceipt time.Time, state storage.SyncWakeState) (storage.SyncWakeState, bool) {
	if local.Hour() < syncWakeFirstHour || local.Sub(lastReceipt) < SyncWakeAfter {
		return state, false
	}
	day := local.Format("2006-01-02")
	if state.Day != day {
		state.Day, state.SentThatDay = day, 0
	}
	if state.SentThatDay >= syncWakesPerDay {
		return state, false
	}
	if lastReceipt.After(state.LastSent) {
		state.Unanswered = 0 // The app has synced since.
	} else if local.Sub(state.LastSent) < syncWakeInterval(state.Unanswered-1) {
		return state, false
	}
	return storage.SyncWakeState{LastSent: local.UTC(), Unanswered: state.Unanswered + 1, Day: day, SentThatDay: state.SentThatDay + 1}, true
}

// BuildSyncWakePayload constructs the silent payload. Apple requires aps to
// hold only content-available.
func BuildSyncWakePayload(bindingID uuid.UUID) ([]byte, error) {
	return json.Marshal(map[string]any{
		"aps":    map[string]any{"content-available": 1},
		"v":      1,
		"kind":   KindSyncWake,
		"reg_id": bindingID.String(),
	})
}

// WakeSilentApp sends a silent push to the phones of one tenant when the app
// has sent nothing for a while. It runs on every tick of the minute lifecycle.
func WakeSilentApp(ctx context.Context, db *storage.DB, sender TransportSender, defaults storage.NotifyConfig, now time.Time) error {
	if db == nil || sender == nil || !storage.IsAPNSPushEnabled(db) {
		return nil
	}
	last, ok, err := db.LastAppReceipt(ctx)
	if err != nil || !ok || now.Sub(last) < SyncWakeAfter {
		return err
	}
	state, err := db.SyncWakeState(ctx)
	if err != nil {
		return err
	}
	local := now.In(storage.ResolveReportLocation(db.GetNotifyConfig(defaults).Timezone))
	next, due := syncWakeDue(local, last, state)
	if !due {
		return nil
	}
	devices, err := db.ListPushDevices(ctx)
	if err != nil {
		return err
	}
	var active []storage.PushDevice
	for _, d := range devices {
		if d.Enabled && d.InvalidatedAt == nil && now.Sub(d.LastSeenAt) < storage.PushDeviceStaleTTL {
			active = append(active, d)
		}
	}
	if len(active) == 0 {
		return nil
	}
	// Saved first: a restart must not send the same push again.
	if err := db.SaveSyncWakeState(next); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, syncWakeBatchTimeout)
	defer cancel()
	for i, d := range active {
		if i > 0 && (ctx.Err() != nil || !storage.IsAPNSPushEnabled(db)) {
			break
		}
		result := sendSyncWake(ctx, sender, d, now)
		log.Printf("apns: sync wake silent_for=%s unanswered=%d result=%s", now.Sub(last).Round(time.Minute), next.Unanswered, result)
	}
	return nil
}

func sendSyncWake(ctx context.Context, sender TransportSender, d storage.PushDevice, now time.Time) string {
	apnsID, expires := uuid.New(), now.Add(syncWakeTTL)
	if d.TransportMode == storage.PushTransportRelay {
		relay, ok := sender.(RelayTransportSender)
		if !ok || d.RelayGrantSecret == "" {
			return "transport_mode_mismatch"
		}
		// The relay requires an item id for every kind; this one names nothing.
		res, err := relay.SendRelay(ctx, RelayDeliveryRequest{
			GrantSecret: d.RelayGrantSecret, Kind: KindSyncWake, Locale: d.Locale, InboxItemID: uuid.NewString(),
			RegID: d.BindingID.String(), APNsID: apnsID.String(), ExpiresAt: expires.Unix(),
		})
		if err != nil {
			return "transport_ambiguous"
		}
		// A dead grant is not disabled here: the next visible delivery does it
		// under its registration checks.
		return res.Outcome + " " + res.Reason
	}
	if _, relayOnly := sender.(*RelayClient); relayOnly {
		return "transport_mode_mismatch"
	}
	payload, err := BuildSyncWakePayload(d.BindingID)
	if err != nil {
		return "invalid_payload"
	}
	res, err := sender.Send(ctx, d.APNsEnv, d.APNsToken, apnsID.String(), "background", KindSyncWake, 5, expires, payload)
	if err != nil {
		return "transport_ambiguous"
	}
	if res.Status == 200 {
		return RelayOutcomeAccepted
	}
	return res.Reason
}
