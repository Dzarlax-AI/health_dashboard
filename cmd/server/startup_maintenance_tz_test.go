package main

import (
	"context"
	"errors"
	"testing"

	"health-receiver/internal/storage"
)

type fakeMaintenanceDB struct {
	tz      string
	tzErr   error
	runs    int
	runTZ   string
	runFail error
}

func (f *fakeMaintenanceDB) GetSettingStrict(key string) (string, error) {
	if key != "timezone" {
		return "", errors.New("unexpected setting " + key)
	}
	return f.tz, f.tzErr
}

func (f *fakeMaintenanceDB) RunCacheMaintenance(_ context.Context, tz string, _ func([]string) error) error {
	f.runs++
	f.runTZ = tz
	return f.runFail
}

// A failed timezone read must not start maintenance on the default zone: the
// error is returned for the requeue and nothing runs.
func TestStartupMaintenanceTimezoneReadErrorDoesNotRun(t *testing.T) {
	boom := errors.New("connection reset")
	db := &fakeMaintenanceDB{tzErr: boom}
	err := runStartupCacheMaintenance(context.Background(), db, storage.NotifyConfig{Timezone: "UTC"}, "health_test", nil)
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want the settings read error", err)
	}
	if db.runs != 0 {
		t.Fatalf("maintenance ran %d times after a failed timezone read", db.runs)
	}
}

// An absent setting keeps the fallback: the configured default, then UTC, and
// the run proceeds. A stored value wins.
func TestStartupMaintenanceTimezoneFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name, stored, def, want string
	}{
		{"stored", "Europe/Belgrade", "UTC", "Europe/Belgrade"},
		{"absent uses the default", "", "Europe/Paris", "Europe/Paris"},
		{"absent without a default uses UTC", "", "", "UTC"},
	} {
		db := &fakeMaintenanceDB{tz: tc.stored}
		if err := runStartupCacheMaintenance(context.Background(), db, storage.NotifyConfig{Timezone: tc.def}, "health_"+tc.name, nil); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if db.runs != 1 || db.runTZ != tc.want {
			t.Fatalf("%s: runs=%d tz=%q, want one run in %q", tc.name, db.runs, db.runTZ, tc.want)
		}
	}
}

// The maintenance error itself still reaches the caller's requeue.
func TestStartupMaintenanceReturnsRunnerError(t *testing.T) {
	boom := errors.New("maintenance failed")
	db := &fakeMaintenanceDB{tz: "UTC", runFail: boom}
	if err := runStartupCacheMaintenance(context.Background(), db, storage.NotifyConfig{}, "health_err", nil); !errors.Is(err, boom) {
		t.Fatalf("error = %v, want %v", err, boom)
	}
}
