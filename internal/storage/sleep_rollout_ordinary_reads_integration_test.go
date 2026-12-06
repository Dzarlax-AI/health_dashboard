package storage

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"health-receiver/internal/testdb"
)

// The revision-bound rollback keeps the projection on the inactive
// publication, so a previously projected date still answers from it. The
// fenced return to ordinary reads removes it; a new process (new pool) and the
// running one then answer exactly as a tenant outside the rollout.
func TestSleepOrdinaryReadsAfterRevisionBoundRollback(t *testing.T) {
	f := newEligibilityFixture(t)
	f.seedReadinessHistory()
	f.readyRevisionBound()
	db := f.projectionDB(t)
	ctx := context.Background()
	from, through := f.day(-2), f.day(0)
	f.switchAndExpect(db, true, from, through, RolloutModePrepare, RolloutModeServe)
	f.switchAndExpect(db, false, from, through, RolloutModeServe, RolloutModePrepare)
	plain := &DB{pool: f.admin}
	legacy, err := plain.GetSleepSummary(f.day(-6), f.day(0))
	if err != nil {
		t.Fatal(err)
	}
	nightOf := func(nights []SleepNight, date string) float64 {
		for _, n := range nights {
			if n.Date == date {
				return n.Total
			}
		}
		return -1
	}

	// Before: the rolled-back publication still projects day -1.
	before, err := db.GetSleepSummary(f.day(-6), f.day(0))
	if err != nil || nightOf(before, f.day(-1)) != 2 || nightOf(legacy, f.day(-1)) == 2 {
		t.Fatalf("before: projected %v legacy %v err %v", nightOf(before, f.day(-1)), nightOf(legacy, f.day(-1)), err)
	}

	plan, err := db.PlanRolloutOrdinaryReads(ctx, RolloutNodeSleep, f.tenant)
	if err != nil || plan.Mode != RolloutModePrepare || len(plan.Changes) != 2 || plan.Evidence == "" ||
		plan.Publication == nil || plan.Publication.Active || len(plan.Publication.Detail) == 0 || plan.PreparedProjection == nil {
		t.Fatalf("plan %+v %v", plan, err)
	}

	// A settings change after the plan blocks the transition and writes nothing.
	f.exec(`UPDATE settings SET value=jsonb_set(value::jsonb,'{sources}','["watch","ring"]')::text WHERE key=$1`, SleepGoProjectionSetting)
	snapshot := f.rolloutSettingsSnapshot()
	if _, err := db.ReturnRolloutToOrdinaryReads(ctx, RolloutNodeSleep, f.tenant, plan.Evidence); !errors.Is(err, ErrSleepRolloutEvidenceChanged) {
		t.Fatalf("stale plan must be refused, got %v", err)
	}
	if after := f.rolloutSettingsSnapshot(); !reflect.DeepEqual(snapshot, after) {
		t.Fatalf("refused transition wrote settings: %v -> %v", snapshot, after)
	}

	plan, err = db.PlanRolloutOrdinaryReads(ctx, RolloutNodeSleep, f.tenant)
	if err != nil {
		t.Fatal(err)
	}
	// An upload accepted after the plan, still pending, and a dirty cache date
	// each hold the cutover until the ordinary inputs catch up; the plan's
	// evidence stays valid.
	f.exec(`INSERT INTO health_records(content_type,payload,processing_status) VALUES ('application/json','{}','pending')`)
	snapshot = f.rolloutSettingsSnapshot()
	if _, err := db.ReturnRolloutToOrdinaryReads(ctx, RolloutNodeSleep, f.tenant, plan.Evidence); !errors.Is(err, ErrSleepOrdinaryReadsNotCaughtUp) {
		t.Fatalf("pending upload must hold the cutover, got %v", err)
	}
	f.exec(`UPDATE health_records SET processing_status='complete' WHERE processing_status='pending'`)
	f.setting(cacheMaintenanceSettingKey, `{"version":1,"generation":1,"dirty":{"`+f.day(-1)+`":1}}`)
	if _, err := db.ReturnRolloutToOrdinaryReads(ctx, RolloutNodeSleep, f.tenant, plan.Evidence); !errors.Is(err, ErrSleepOrdinaryReadsNotCaughtUp) {
		t.Fatalf("dirty date must hold the cutover, got %v", err)
	}
	if after := f.rolloutSettingsSnapshot(); !reflect.DeepEqual(snapshot, after) {
		t.Fatalf("held transition wrote settings: %v -> %v", snapshot, after)
	}
	f.exec(`DELETE FROM settings WHERE key=$1`, cacheMaintenanceSettingKey)
	result, err := db.ReturnRolloutToOrdinaryReads(ctx, RolloutNodeSleep, f.tenant, plan.Evidence)
	if err != nil || !result.Applied {
		t.Fatalf("%+v %v", result, err)
	}
	var stillPrepared int
	if err := f.admin.QueryRow(ctx, `SELECT COUNT(*) FROM settings WHERE key=$1`, SleepGoProjectionSetting).Scan(&stillPrepared); err != nil || stillPrepared != 0 {
		t.Fatalf("prepared projection kept: %d %v", stillPrepared, err)
	}
	publication, err := (sleepRolloutProducer{}).Publication(ctx, f.admin)
	if err != nil || publication == nil || publication.Active || publication.Detail != nil {
		t.Fatalf("publication after %+v %v", publication, err)
	}
	if mode, err := (sleepRolloutProducer{}).Mode(ctx, f.admin); err != nil || mode != RolloutModePrepare {
		t.Fatalf("mode %q %v", mode, err)
	}
	transition := f.lastTransition()
	if transition.Kind != RolloutOrdinaryReadsKind || transition.From != RolloutModePrepare || transition.To != RolloutModePrepare ||
		transition.Evidence != plan.Evidence || transition.Publication.Detail != nil || transition.WindowFrom != from {
		t.Fatalf("transition %+v", transition)
	}

	// The operator trace after the rollback: the stored inactive publication
	// still opens the briefing snapshot (it keeps historical Energy
	// observations) but answers from legacy; history and summary are unhandled.
	f.expectRolledBackTrace(db)

	// The running process and a restarted one (a new pool) read ordinary inputs.
	restartedPool, err := testdb.NewPool(ctx, f.dsn, f.schema)
	if err != nil {
		t.Fatal(err)
	}
	defer restartedPool.Close()
	restarted := &DB{pool: restartedPool, sleepRolloutTenant: true}
	for name, reader := range map[string]*DB{"running": db, "restarted": restarted} {
		got, err := reader.GetSleepSummary(f.day(-6), f.day(0))
		if err != nil || !reflect.DeepEqual(got, legacy) {
			t.Fatalf("%s: summary %v, want %v (%v)", name, got, legacy, err)
		}
		handled, trace, err := reader.readSleepRolloutSnapshotTraced(ctx, true, func(*DB, SleepRolloutPublication) error { return nil })
		if err != nil || handled || trace.Path != ServingPathLegacy {
			t.Fatalf("%s: active reader handled=%v trace=%+v err=%v", name, handled, trace, err)
		}
		gotHistory, _, err := reader.GetReadinessHistoryWithProvenance(ctx, 7)
		if err != nil {
			t.Fatal(err)
		}
		wantHistory, _, err := plain.GetReadinessHistoryWithProvenance(ctx, 7)
		if err != nil || !reflect.DeepEqual(gotHistory, wantHistory) {
			t.Fatalf("%s: history %v, want %v (%v)", name, gotHistory, wantHistory, err)
		}
	}

	// Nothing left to change: the transition is a recorded no-op.
	again, err := db.PlanRolloutOrdinaryReads(ctx, RolloutNodeSleep, f.tenant)
	if err != nil || len(again.Changes) != 0 {
		t.Fatalf("second plan %+v %v", again, err)
	}
	if result, err := db.ReturnRolloutToOrdinaryReads(ctx, RolloutNodeSleep, f.tenant, again.Evidence); err != nil || result.Applied {
		t.Fatalf("no-op %+v %v", result, err)
	}
	if f.lastTransition().Evidence != plan.Evidence {
		t.Fatal("a no-op must not record a transition")
	}
}

func TestSleepOrdinaryReadsRefusesServe(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	db := f.projectionDB(t)
	f.switchAndExpect(db, true, f.day(-2), f.day(0), RolloutModePrepare, RolloutModeServe)
	if _, err := db.PlanRolloutOrdinaryReads(context.Background(), RolloutNodeSleep, f.tenant); err == nil {
		t.Fatal("serve must be rolled back first")
	}
	if _, err := db.ReturnRolloutToOrdinaryReads(context.Background(), RolloutNodeSleep, f.tenant, "x"); err == nil {
		t.Fatal("serve must be rolled back first")
	}
}

// Without a publication, a prepared projection alone is removed too.
func TestSleepOrdinaryReadsPreparedProjectionOnly(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	db := f.projectionDB(t)
	ctx := context.Background()
	if handled, err := db.withActiveSleepRollout(ctx, func(*DB, SleepRolloutPublication) error { return nil }); err != nil || !handled {
		t.Fatalf("prepared projection must answer before: %v %v", handled, err)
	}
	plan, err := db.PlanRolloutOrdinaryReads(ctx, RolloutNodeSleep, f.tenant)
	if err != nil || plan.Publication != nil || len(plan.Changes) != 1 || plan.Changes[0] != OrdinaryReadsDeletePreparedProjection {
		t.Fatalf("%+v %v", plan, err)
	}
	if _, err := db.ReturnRolloutToOrdinaryReads(ctx, RolloutNodeSleep, f.tenant, plan.Evidence); err != nil {
		t.Fatal(err)
	}
	if handled, err := db.withActiveSleepRollout(ctx, func(*DB, SleepRolloutPublication) error { return nil }); err != nil || handled {
		t.Fatalf("ordinary reads after: %v %v", handled, err)
	}
	if transition := f.lastTransition(); transition.Kind != RolloutOrdinaryReadsKind || transition.Publication.Node != "" {
		t.Fatalf("transition %+v", transition)
	}
}

// The operator trace labels each reader's dates and turns to the ordinary path
// after the return to ordinary reads.
func TestSleepServingTraceReport(t *testing.T) {
	f := newEligibilityFixture(t)
	f.seedReadinessHistory()
	f.readyRevisionBound()
	db := f.projectionDB(t)
	ctx := context.Background()
	report, err := db.TraceSleepServing(ctx, 7)
	if err != nil || len(report.Reads) != 3 || report.Today != f.day(0) || !report.Flags.GoProjection {
		t.Fatalf("%+v %v", report, err)
	}
	for _, read := range report.Reads {
		if !read.Handled || read.Dates[f.day(-1)] != ServingPathProjection {
			t.Fatalf("%s: %+v", read.Reader, read)
		}
	}
	if report.Reads[2].Reader != "sleep_summary" || report.Reads[2].Dates[f.day(-6)] != ServingPathLegacy {
		t.Fatalf("summary %+v", report.Reads[2])
	}
	plan, err := db.PlanRolloutOrdinaryReads(ctx, RolloutNodeSleep, f.tenant)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReturnRolloutToOrdinaryReads(ctx, RolloutNodeSleep, f.tenant, plan.Evidence); err != nil {
		t.Fatal(err)
	}
	report, err = db.TraceSleepServing(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range report.Reads {
		if read.Handled || read.Path != ServingPathLegacy || len(read.Dates) != 0 {
			t.Fatalf("%s after ordinary reads: %+v", read.Reader, read)
		}
	}
}

func (f *eligibilityFixture) expectRolledBackTrace(db *DB) {
	f.t.Helper()
	report, err := db.TraceSleepServing(context.Background(), 7)
	if err != nil || len(report.Reads) != 3 {
		f.t.Fatalf("%+v %v", report, err)
	}
	for _, read := range report.Reads {
		wantHandled := read.Reader == "briefing"
		if read.Handled != wantHandled || read.Path != ServingPathLegacy {
			f.t.Fatalf("%s after rollback: %+v", read.Reader, read)
		}
		for date, path := range read.Dates {
			if path != ServingPathLegacy {
				f.t.Fatalf("%s: %s answered from %s after rollback", read.Reader, date, path)
			}
		}
		if wantHandled && (read.Publication == nil || read.Publication.Active || read.Publication.Detail != nil) {
			f.t.Fatalf("briefing publication after rollback: %+v", read.Publication)
		}
	}
}

// The legacy-switch rollback leaves the same operator-visible state.
func TestSleepServingTraceAfterLegacyRollback(t *testing.T) {
	f := newEligibilityFixture(t)
	f.seedReadinessHistory()
	f.legacy(-2, -2)
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	f.switchAndExpect(db, true, f.day(-2), f.day(0), RolloutModePrepare, RolloutModeServe)
	served, err := db.TraceSleepServing(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range served.Reads {
		if !read.Handled || read.Dates[f.day(-1)] != ServingPathServed {
			t.Fatalf("%s while serving: %+v", read.Reader, read)
		}
	}
	f.switchAndExpect(db, false, f.day(-2), f.day(0), RolloutModeServe, RolloutModeOff)
	f.expectRolledBackTrace(db)
}
