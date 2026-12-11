package storage

import (
	"context"
	"reflect"
	"testing"

	"health-receiver/internal/health"
)

func TestSleepDurationComparisonContext(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	const wake = "2026-10-26"

	got, err := db.SleepDurationComparisonContext(ctx, wake)
	if err != nil || got != nil {
		t.Fatalf("setting off: got %+v, %v; want nil, nil", got, err)
	}
	if err := db.SaveSettings(map[string]string{sleepComparisonSetting: "true"}); err != nil {
		t.Fatal(err)
	}
	got, err = db.SleepDurationComparisonContext(ctx, wake)
	if err != nil || got == nil || got.Status != health.SleepComparisonNoNight {
		t.Fatalf("no night: got %+v, %v", got, err)
	}
	if legacy := db.GetSleepDurationComparison(ctx, wake); !reflect.DeepEqual(legacy, got) {
		t.Fatalf("wrapper differs: %+v vs %+v", legacy, got)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if f, err := db.SleepDurationComparisonContext(cancelled, wake); err == nil || f != nil {
		t.Fatalf("db failure must surface as error, got %+v, %v", f, err)
	}
	if f := db.GetSleepDurationComparison(cancelled, wake); f == nil || f.Status != health.SleepComparisonUnavailable {
		t.Fatalf("wrapper must fold failure into unavailable, got %+v", f)
	}
}
