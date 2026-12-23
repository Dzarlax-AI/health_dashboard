package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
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
}

// LastAppReceipt returns when the app last sent data; false when it never did.
// Like dashboardLastUpdatedSQL it reads only the newest ids. The window is wider
// because uploads of the widget are skipped.
func (s *DB) LastAppReceipt(ctx context.Context) (time.Time, bool, error) {
	var at *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT MAX(received_at) FROM (
			SELECT received_at, automation_name FROM health_records ORDER BY id DESC LIMIT 500) newest
		 WHERE automation_name IS DISTINCT FROM $1`, WidgetAutomationName).Scan(&at)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read last app receipt: %w", err)
	}
	if at == nil {
		return time.Time{}, false, nil
	}
	return *at, true, nil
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
