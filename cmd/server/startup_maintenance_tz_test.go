package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"health-receiver/internal/storage"
)

type fakeMaintenanceDB struct {
	tz      string
	tzErr   error
	runs    int
	runTZ   string
	runFail error
	opts    int
}

func (f *fakeMaintenanceDB) GetSettingStrict(key string) (string, error) {
	if key != "timezone" {
		return "", errors.New("unexpected setting " + key)
	}
	return f.tz, f.tzErr
}

func (f *fakeMaintenanceDB) RunCacheMaintenance(_ context.Context, tz string, _ func([]string) error, opts ...storage.MaintenanceOption) error {
	f.runs++
	f.runTZ = tz
	f.opts = len(opts)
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

// An unset zone (no setting, no default) runs maintenance in "UTC" for the
// writers but with absorption disabled; a configured zone keeps absorption.
func TestStartupMaintenanceUnsetZoneDisablesAbsorption(t *testing.T) {
	for _, tc := range []struct {
		name, stored, def string
		wantOpts          int
	}{
		{"unset", "", "", 1},
		{"stored", "Europe/Belgrade", "", 0},
		{"default", "", "Europe/Paris", 0},
	} {
		db := &fakeMaintenanceDB{tz: tc.stored}
		if err := runStartupCacheMaintenance(context.Background(), db, storage.NotifyConfig{Timezone: tc.def}, "health_"+tc.name, nil); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if db.opts != tc.wantOpts {
			t.Fatalf("%s: maintenance options = %d, want %d", tc.name, db.opts, tc.wantOpts)
		}
	}
}

// With the zone unset the repair cutoff is the process-local date, as
// tenantLocalNow always used: a host ahead of UTC just after local midnight is
// already on the next day. A configured zone still wins over the process zone.
func TestRepairWindowUnsetZoneUsesProcessLocalDate(t *testing.T) {
	origLocal, origClock := time.Local, repairClock
	t.Cleanup(func() { time.Local, repairClock = origLocal, origClock })
	time.Local = time.FixedZone("ahead", 2*3600)
	repairClock = func() time.Time { return time.Date(2024, 1, 31, 22, 30, 0, 0, time.UTC) } // 00:30 local on the 1st

	db := &fakeMaintenanceDB{}
	tz, now, err := tenantRepairWindow(db, storage.NotifyConfig{}, "health_unset_window")
	if err != nil {
		t.Fatal(err)
	}
	if tz != "UTC" {
		t.Fatalf("writer zone = %q, want UTC", tz)
	}
	if got := now.Format("2006-01-02"); got != "2024-02-01" {
		t.Fatalf("unset-zone repair cutoff = %s, want the process-local date 2024-02-01", got)
	}

	db = &fakeMaintenanceDB{tz: "America/New_York"}
	if _, now, err = tenantRepairWindow(db, storage.NotifyConfig{}, "health_set_window"); err != nil {
		t.Fatal(err)
	}
	if got := now.Format("2006-01-02"); got != "2024-01-31" {
		t.Fatalf("configured-zone repair cutoff = %s, want 2024-01-31", got)
	}
}
