package storage

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func (f *eligibilityFixture) projectionDB(t *testing.T) *DB {
	t.Helper()
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	return &DB{pool: f.admin, sleepRolloutTenant: true}
}

func TestServingTraceMixedWhenBaselineIsPartlyProjected(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	db := f.projectionDB(t)
	for _, offset := range []int{0, 5} { // inside the window and past it
		date := f.day(offset)
		handled, trace, err := db.readSleepRolloutSnapshotTraced(context.Background(), true, func(unit *DB, publication SleepRolloutPublication) error {
			_, _, err := unit.loadReaderSleepWindow(context.Background(), date, publication)
			return err
		})
		if err != nil || !handled {
			t.Fatalf("offset %d: handled=%v err=%v", offset, handled, err)
		}
		if trace.Path != ServingPathMixed || trace.Node != RolloutNodeSleep || trace.Publication != nil {
			t.Fatalf("offset %d: %+v", offset, trace)
		}
		if len(trace.Dates) != rolloutReadinessBaselineDays+1 {
			t.Fatalf("offset %d: %d dates marked", offset, len(trace.Dates))
		}
		for day := -2; day <= 0; day++ {
			want := ServingPathProjection
			if f.day(day) > date || f.day(day) < f.day(offset-rolloutReadinessBaselineDays) {
				continue
			}
			if got := trace.Dates[f.day(day)]; got != want {
				t.Fatalf("offset %d: %s traced %q, want %q", offset, f.day(day), got, want)
			}
		}
		if trace.Dates[f.day(offset-rolloutReadinessBaselineDays)] != ServingPathLegacy {
			t.Fatalf("offset %d: the oldest baseline date must be legacy: %+v", offset, trace.Dates)
		}
	}
}

func TestServingTraceFullyProjectedSummary(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	db := f.projectionDB(t)
	var nights []SleepNight
	handled, trace, err := db.readSleepRolloutSnapshotTraced(context.Background(), true, func(unit *DB, publication SleepRolloutPublication) error {
		var err error
		nights, err = unit.servedSleepSummary(context.Background(), publication, f.day(-2), f.day(0))
		return err
	})
	if err != nil || !handled || len(nights) != 3 {
		t.Fatalf("handled=%v nights=%d err=%v", handled, len(nights), err)
	}
	if trace.Path != ServingPathProjection || len(trace.Dates) != 3 {
		t.Fatalf("%+v", trace)
	}
	for _, night := range nights {
		if trace.Dates[night.Date] != ServingPathProjection {
			t.Fatalf("%s: %q", night.Date, trace.Dates[night.Date])
		}
	}
}

func TestServingTraceSummaryMarksLegacyNightsOutsideTheWindow(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	db := f.projectionDB(t)
	f.exec(`WITH r AS (INSERT INTO health_records (content_type, payload) VALUES ('application/json', '{}') RETURNING id)
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source)
		SELECT r.id, 'sleep_total', 'hr', $1, 7, 'Watch' FROM r`, f.day(-4)+" 07:00:00 +0000")
	handled, trace, err := db.readSleepRolloutSnapshotTraced(context.Background(), true, func(unit *DB, publication SleepRolloutPublication) error {
		_, err := unit.servedSleepSummary(context.Background(), publication, f.day(-4), f.day(0))
		return err
	})
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if trace.Path != ServingPathMixed || trace.Dates[f.day(-4)] != ServingPathLegacy || trace.Dates[f.day(-1)] != ServingPathProjection {
		t.Fatalf("%+v", trace)
	}
}

func TestServingTraceUnhandledRequestIsLegacy(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, "prepare")
	db := f.projectionDB(t)
	called := false
	handled, trace, err := db.readSleepRolloutSnapshotTraced(context.Background(), true, func(*DB, SleepRolloutPublication) error {
		called = true
		return nil
	})
	if err != nil || handled || called || trace == nil || trace.Path != ServingPathLegacy || len(trace.Dates) != 0 || trace.Publication != nil {
		t.Fatalf("handled=%v called=%v trace=%+v err=%v", handled, called, trace, err)
	}
}

func TestServingTraceRolledBackDateIsLegacy(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	from, through := f.day(-2), f.day(0)
	f.switchAndExpect(db, true, from, through, RolloutModePrepare, RolloutModeServe)
	f.switchAndExpect(db, false, from, through, RolloutModeServe, RolloutModeOff)
	// A rolled-back publication still sits in the window but answers from legacy.
	f.exec(`INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count) VALUES ('heart_rate',$1,'watch',60,1)`, f.day(-1)+" 12:00")
	response, handled, trace, err := db.sleepRolloutBriefingTraced("en", false)
	if err != nil || !handled || response == nil {
		t.Fatalf("handled=%v response=%v err=%v", handled, response != nil, err)
	}
	if trace.Path != ServingPathLegacy || trace.Dates[f.day(-1)] != ServingPathLegacy || trace.Publication == nil || trace.Publication.Active {
		t.Fatalf("%+v", trace)
	}
}

func TestServingTracePublicationChangesBetweenRequests(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	read := func() *ServingTrace {
		t.Helper()
		_, trace, err := db.readSleepRolloutSnapshotTraced(context.Background(), false, func(unit *DB, publication SleepRolloutPublication) error {
			_, _, err := unit.loadReaderSleepWindow(context.Background(), f.day(0), publication)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return trace
	}
	before := read()
	f.switchAndExpect(db, true, f.day(-2), f.day(0), RolloutModePrepare, RolloutModeServe)
	after := read()
	// Before the switch nothing is published, so the request is unhandled.
	if before.Publication != nil || len(before.Dates) != 0 || after.Publication == nil || !after.Publication.Active {
		t.Fatalf("before=%+v after=%+v", before.Publication, after.Publication)
	}
	for day := -2; day <= 0; day++ {
		if after.Dates[f.day(day)] != ServingPathServed {
			t.Fatalf("%s: %q", f.day(day), after.Dates[f.day(day)])
		}
	}
	if after.Path != ServingPathMixed {
		t.Fatalf("window plus legacy baseline is mixed, got %s", after.Path)
	}
}

// The trace only observes: every served reader returns the same bytes with the
// trace attached and detached.
func TestServingTraceDoesNotChangeResponses(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	db := f.projectionDB(t)
	f.exec(`INSERT INTO daily_scores(date,sleep_total,sleep_core,sleep_deep,sleep_rem,sleep_awake,hrv_avg,rhr_avg,calories)
		SELECT (CURRENT_DATE+i)::text,8,5.8,1,1.2,0.3,55,57,550 FROM generate_series(-40,0) i ON CONFLICT (date) DO NOTHING`)
	now := time.Now()
	capture := func(detach bool) []string {
		var out []string
		add := func(v any, err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, string(raw))
		}
		handled, err := db.withActiveSleepRollout(context.Background(), func(unit *DB, publication SleepRolloutPublication) error {
			if detach {
				unit.servingTrace = nil
			}
			ctx := context.Background()
			add(unit.servedSleepSummary(ctx, publication, f.day(-6), f.day(0)))
			add(unit.servedSleepReadinessHistory(ctx, publication, 7))
			add(unit.servedSleepEnergyHistory(ctx, publication, "UTC", 96, now))
			return nil
		})
		if err != nil || !handled {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
		return out
	}
	traced, detached := capture(false), capture(true)
	if !slices.Equal(traced, detached) {
		t.Fatalf("responses differ with the trace attached:\n%q\n%q", traced, detached)
	}
}

func TestServingTraceLegacyHistoryMarksTheDayBeforeToo(t *testing.T) {
	f := newEligibilityFixture(t)
	f.projection(-40, -38, "watch")
	for offset := -40; offset <= -38; offset++ {
		f.ownedDay(offset, true)
	}
	db := f.projectionDB(t)
	f.exec(`WITH r AS (INSERT INTO health_records (content_type, payload) VALUES ('application/json', '{}') RETURNING id)
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		SELECT r.id, m.name, m.unit, (CURRENT_DATE+i)::text||' 07:00:00 +0000', m.qty, 'Watch', 'ok'
		FROM r, generate_series(-70,0) i,
		(VALUES ('heart_rate_variability','ms',55),('resting_heart_rate','bpm',57),('sleep_total','hr',8)) m(name,unit,qty)`)
	f.exec(`INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count) VALUES ('heart_rate',$1,'watch',60,1)`, f.day(0)+" 12:00")
	handled, trace, err := db.readSleepRolloutSnapshotTraced(context.Background(), true, func(unit *DB, publication SleepRolloutPublication) error {
		points, err := unit.servedSleepReadinessHistory(context.Background(), publication, 2)
		if len(points) != 2 {
			t.Fatalf("points %+v", points)
		}
		return err
	})
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	// Both output dates are more than 30 days past the projection: legacy only,
	// and the preceding day of the first one feeds its score as well.
	for _, offset := range []int{-2, -1, 0} {
		if trace.Dates[f.day(offset)] != ServingPathLegacy {
			t.Fatalf("%s: %+v", f.day(offset), trace.Dates)
		}
	}
	if trace.Path != ServingPathLegacy {
		t.Fatalf("path %s dates %+v", trace.Path, trace.Dates)
	}
}
