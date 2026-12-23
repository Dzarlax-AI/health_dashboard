package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// WidgetAutomationName marks an upload made by the widget of the iOS app
// (header automation-name). The widget sends only part of the data, so its
// uploads do not count as a sync of the app.
const WidgetAutomationName = "widget"

const settingSyncWake = "_sync_wake_v1"

// SyncWakeState remembers the silent pushes sent since the app last synced.
type SyncWakeState struct {
	LastSent   time.Time `json:"last_sent"`
	Unanswered int       `json:"unanswered"`
	// Day (local) and SentThatDay hold the daily limit, which an answer does
	// not reset.
	Day         string `json:"day"`
	SentThatDay int    `json:"sent_that_day"`
}

// LastAppReceipt returns when the app last sent data; false when it never did.
// The scan goes back along the primary key and stops at the first upload that is
// not the widget's.
func (s *DB) LastAppReceipt(ctx context.Context) (time.Time, bool, error) {
	var at time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT received_at FROM health_records
		 WHERE automation_name IS DISTINCT FROM $1
		 ORDER BY id DESC LIMIT 1`, WidgetAutomationName).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read last app receipt: %w", err)
	}
	return at, true, nil
}

// SyncWakeState reads the saved state. A damaged value is an error: treating
// it as empty would send a push every minute.
func (s *DB) SyncWakeState(ctx context.Context) (SyncWakeState, error) {
	var state SyncWakeState
	raw, err := s.GetSettingStrictContext(ctx, settingSyncWake)
	if err != nil || raw == "" {
		return state, err
	}
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return state, fmt.Errorf("decode sync wake state: %w", err)
	}
	return state, nil
}

func (s *DB) SaveSyncWakeState(state SyncWakeState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.SaveSettings(map[string]string{settingSyncWake: string(raw)})
}
