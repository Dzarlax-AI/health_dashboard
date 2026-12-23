package apnspush

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"health-receiver/internal/storage"
)

func TestSyncWakeDue(t *testing.T) {
	loc := time.FixedZone("local", 3600)
	noon := time.Date(2026, 12, 23, 12, 0, 0, 0, loc)
	at := func(hours float64) time.Time { return noon.Add(time.Duration(hours * float64(time.Hour))) }
	for _, tc := range []struct {
		name       string
		now, last  time.Time
		state      storage.SyncWakeState
		due        bool
		unanswered int
	}{
		{"recent data", noon, at(-1.9), storage.SyncWakeState{}, false, 0},
		{"two hours of silence", noon, at(-2), storage.SyncWakeState{}, true, 1},
		{"night, the phone is locked", at(-6.5), at(-14), storage.SyncWakeState{}, false, 0},
		{"morning after a silent night", at(-6), at(-14), storage.SyncWakeState{}, true, 1},
		{"no answer yet", noon, at(-5), storage.SyncWakeState{LastSent: at(-0.9), Unanswered: 1}, false, 1},
		{"second attempt after an hour", noon, at(-5), storage.SyncWakeState{LastSent: at(-1), Unanswered: 1}, true, 2},
		{"after three in vain every three hours", noon, at(-9), storage.SyncWakeState{LastSent: at(-2.9), Unanswered: 4}, false, 4},
		{"every three hours", noon, at(-9), storage.SyncWakeState{LastSent: at(-3), Unanswered: 4}, true, 5},
		{"a removed app gets one a day", noon, at(-90), storage.SyncWakeState{LastSent: at(-23), Unanswered: 13}, false, 13},
		{"an answer starts anew", noon, at(-2.5), storage.SyncWakeState{LastSent: at(-3), Unanswered: 13}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, due := syncWakeDue(tc.now, tc.last, tc.state)
			if due != tc.due || next.Unanswered != tc.unanswered {
				t.Fatalf("due=%v unanswered=%d, want %v %d", due, next.Unanswered, tc.due, tc.unanswered)
			}
			if due && !next.LastSent.Equal(tc.now) {
				t.Fatalf("last sent = %v", next.LastSent)
			}
		})
	}
}

// Reports share the daily limit of the relay (30), so wakes must leave room.
func TestSyncWakesPerDayStayBounded(t *testing.T) {
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	last, state, perDay := start.Add(-3*time.Hour), storage.SyncWakeState{}, map[int]int{}
	for m := 0; m < 14*24*60; m++ {
		now := start.Add(time.Duration(m) * time.Minute)
		if next, due := syncWakeDue(now, last, state); due {
			state = next
			perDay[now.YearDay()+now.Year()*366]++
		}
	}
	total := 0
	for day, n := range perDay {
		total += n
		if n > 9 {
			t.Fatalf("day %d: %d wakes", day, n)
		}
	}
	if total < 14 || total > 40 {
		t.Fatalf("total=%d in two weeks", total)
	}
}

// Every answer starts the count anew, but the daily limit stays.
func TestSyncWakeDailyLimitOutlivesAnswers(t *testing.T) {
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	last, state, sent := start.Add(-3*time.Hour), storage.SyncWakeState{}, 0
	for m := 0; m < 24*60; m++ {
		now := start.Add(time.Duration(m) * time.Minute)
		next, due := syncWakeDue(now, last, state)
		if due {
			state, sent = next, sent+1
			if state.Unanswered == 3 {
				last = now.Add(time.Minute)
			}
		}
	}
	if sent != syncWakesPerDay {
		t.Fatalf("sent=%d", sent)
	}
	if _, due := syncWakeDue(start.Add(30*time.Hour), last, state); !due {
		t.Fatal("the next day must start with a new limit")
	}
}

type wakeCall struct {
	pushType, collapse string
	priority           int
	payload            []byte
}

type wakeTransport struct {
	calls []wakeCall
	relay []RelayDeliveryRequest
}

func (w *wakeTransport) Send(_ context.Context, _, _, _, pushType, collapse string, priority int, _ time.Time, payload []byte) (Result, error) {
	w.calls = append(w.calls, wakeCall{pushType, collapse, priority, payload})
	return Result{Status: 200}, nil
}

func (w *wakeTransport) SendRelay(_ context.Context, req RelayDeliveryRequest) (RelayDeliveryResult, error) {
	w.relay = append(w.relay, req)
	return RelayDeliveryResult{Status: 200, Outcome: RelayOutcomeAccepted}, nil
}

func TestWakeSilentAppSendsOneSilentPush(t *testing.T) {
	t.Setenv("APNS_PUSH_ENABLED", "")
	db, pool, cleanup := setupPushWorkerTestDB(t, "sync_wake")
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC", storage.SettingAPNSPushEnabled: "true"}); err != nil {
		t.Fatal(err)
	}
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	receipt := func(at time.Time, automation any) {
		t.Helper()
		if _, err := pool.Exec(ctx, "INSERT INTO health_records (received_at, automation_name, payload) VALUES ($1, $2, '{}')", at, automation); err != nil {
			t.Fatal(err)
		}
	}
	tr := &wakeTransport{}
	wake := func(now time.Time, want int) {
		t.Helper()
		if err := WakeSilentApp(ctx, db, tr, storage.NotifyConfig{}, now); err != nil {
			t.Fatal(err)
		}
		if len(tr.calls) != want {
			t.Fatalf("at %s: %d pushes, want %d", now.Format("15:04"), len(tr.calls), want)
		}
	}
	dev, err := db.UpsertPushDevice(ctx, storage.UpsertPushDeviceInput{DeviceID: uuid.New(), APNsToken: strings.Repeat("a", 64),
		APNsEnv: storage.PushEnvProduction, BundleID: DefaultTopic, Locale: "ru"})
	if err != nil {
		t.Fatal(err)
	}
	wake(noon, 0) // Never sent anything: nothing to resume.
	receipt(noon.Add(-3*time.Hour), nil)
	// The widget is not the app, however many times it has sent.
	if _, err := pool.Exec(ctx, "INSERT INTO health_records (received_at, automation_name, payload) SELECT $1, $2, '{}' FROM generate_series(1, 600)",
		noon.Add(-time.Minute), storage.WidgetAutomationName); err != nil {
		t.Fatal(err)
	}
	wake(noon, 1)
	wake(noon.Add(time.Minute), 1)
	receipt(noon.Add(30*time.Minute), nil)
	wake(noon.Add(2*time.Hour), 1)
	wake(noon.Add(150*time.Minute), 2)

	call := tr.calls[0]
	var payload map[string]any
	if err := json.Unmarshal(call.payload, &payload); err != nil {
		t.Fatal(err)
	}
	aps, _ := payload["aps"].(map[string]any)
	if call.pushType != "background" || call.priority != 5 || len(aps) != 1 || payload["reg_id"] != dev.BindingID.String() {
		t.Fatalf("not a silent push: %+v %s", call, call.payload)
	}
	if err := db.SaveSettings(map[string]string{storage.SettingAPNSPushEnabled: "false"}); err != nil {
		t.Fatal(err)
	}
	wake(noon.Add(8*time.Hour), 2)
}

func TestSyncWakeThroughRelay(t *testing.T) {
	tr := &wakeTransport{}
	d := storage.PushDevice{BindingID: uuid.New(), TransportMode: storage.PushTransportRelay, RelayGrantSecret: "s", Locale: "en"}
	if got := sendSyncWake(context.Background(), tr, d, time.Now()); !strings.HasPrefix(got, RelayOutcomeAccepted) || len(tr.relay) != 1 {
		t.Fatalf("result=%q calls=%d", got, len(tr.relay))
	}
	if r := tr.relay[0]; r.Kind != KindSyncWake || r.Title != "" || r.Body != "" || r.InboxItemID == "" || r.RegID != d.BindingID.String() {
		t.Fatalf("relay request %+v", r)
	}
}
