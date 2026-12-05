package storage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

var errTestTransitionHook = errors.New("transition hook failed")

const rolloutTransitionSleepKey = "rollout_transition_v1:sleep"

// rolloutSettingsSnapshot returns the three rows a switch may change; an absent
// row is reported as such so that rollback is checked byte for byte.
func (f *eligibilityFixture) rolloutSettingsSnapshot() map[string]string {
	f.t.Helper()
	out := map[string]string{}
	for _, key := range []string{SleepRolloutModeSetting, sleepRolloutPublicationSetting, rolloutTransitionSleepKey} {
		var value string
		err := f.admin.QueryRow(context.Background(), `SELECT value FROM settings WHERE key=$1`, key).Scan(&value)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			out[key] = "<absent>"
		case err != nil:
			f.t.Fatal(err)
		default:
			out[key] = value
		}
	}
	return out
}

func (f *eligibilityFixture) lastTransition() RolloutTransition {
	f.t.Helper()
	var raw string
	if err := f.admin.QueryRow(context.Background(), `SELECT value FROM settings WHERE key=$1`, rolloutTransitionSleepKey).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	var transition RolloutTransition
	if err := json.Unmarshal([]byte(raw), &transition); err != nil {
		f.t.Fatal(err)
	}
	return transition
}

// switchAndExpect audits through the producer, proves that a failing hook rolls
// every setting back, then switches for real and checks the recorded transition.
func (f *eligibilityFixture) switchAndExpect(db *DB, active bool, from, through string, wantFrom, wantTo RolloutMode) RolloutPublication {
	f.t.Helper()
	ctx := context.Background()
	audit, err := db.AuditRollout(ctx, RolloutNodeSleep, f.tenant, from, through)
	if err != nil {
		f.t.Fatal(err)
	}
	if audit.Node != RolloutNodeSleep || audit.Evidence == "" || len(audit.Report) == 0 {
		f.t.Fatalf("audit: %+v", audit)
	}
	before := f.rolloutSettingsSnapshot()
	failing := func(pgx.Tx, string, string, SleepRolloutPublication) error { return errTestTransitionHook }
	if _, err := db.switchSleepRollout(ctx, f.tenant, from, through, audit.Evidence, active, failing); !errors.Is(err, errTestTransitionHook) {
		f.t.Fatalf("a failing hook must fail the switch, got %v", err)
	}
	after := f.rolloutSettingsSnapshot()
	for key, value := range before {
		if after[key] != value {
			f.t.Fatalf("%s changed despite the failed hook: %q -> %q", key, value, after[key])
		}
	}
	// A hook that errors after the settings upsert has run must also roll back
	// the transition row it wrote itself.
	late := func(tx pgx.Tx, previous, mode string, p SleepRolloutPublication) error {
		if err := recordRolloutTransition(ctx, tx, RolloutTransition{Node: RolloutNodeSleep, Tenant: f.tenant, From: RolloutMode(previous), To: RolloutMode(mode)}); err != nil {
			return err
		}
		return errTestTransitionHook
	}
	if _, err := db.switchSleepRollout(ctx, f.tenant, from, through, audit.Evidence, active, late); !errors.Is(err, errTestTransitionHook) {
		f.t.Fatalf("a failing late hook must fail the switch, got %v", err)
	}
	after = f.rolloutSettingsSnapshot()
	for key, value := range before {
		if after[key] != value {
			f.t.Fatalf("%s changed despite the failed late hook: %q -> %q", key, value, after[key])
		}
	}

	publication, err := db.SwitchRollout(ctx, RolloutNodeSleep, f.tenant, from, through, audit.Evidence, active)
	if err != nil {
		f.t.Fatal(err)
	}
	changed := f.rolloutSettingsSnapshot()
	for key, value := range before {
		if changed[key] == value {
			f.t.Fatalf("%s was not written by the successful switch", key)
		}
	}
	transition := f.lastTransition()
	if transition.Node != RolloutNodeSleep || transition.Tenant != f.tenant || transition.From != wantFrom || transition.To != wantTo ||
		transition.WindowFrom != from || transition.WindowThrough != through || transition.Evidence != audit.Evidence ||
		transition.At.IsZero() || transition.Publication.Active != active {
		f.t.Fatalf("transition %+v, want %s -> %s", transition, wantFrom, wantTo)
	}
	if publication.Node != RolloutNodeSleep || publication.Active != active || publication.Tenant != f.tenant || publication.Evidence == "" {
		f.t.Fatalf("publication %+v", publication)
	}
	return publication
}

func TestRolloutLegacySwitchRecordsExactTransitionAndRollsBack(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	from, through := f.day(-2), f.day(0)

	if mode, err := (sleepRolloutProducer{}).Mode(context.Background(), f.admin); err != nil || mode != RolloutModePrepare {
		t.Fatalf("seeded mode %q %v", mode, err)
	}
	up := f.switchAndExpect(db, true, from, through, RolloutModePrepare, RolloutModeServe)
	if up.Detail != nil {
		t.Fatalf("a legacy publication has no projection detail: %s", up.Detail)
	}
	if mode, err := (sleepRolloutProducer{}).Mode(context.Background(), f.admin); err != nil || mode != RolloutModeServe {
		t.Fatalf("mode after serve %q %v", mode, err)
	}
	published, err := (sleepRolloutProducer{}).Publication(context.Background(), f.admin)
	if err != nil || published == nil || !published.Active || published.From != from || published.Boundary != up.Boundary {
		t.Fatalf("publication %+v %v", published, err)
	}
	f.switchAndExpect(db, false, from, through, RolloutModeServe, RolloutModeOff)
}

func TestRolloutRevisionBoundSwitchRecordsExactTransitionAndRollsBack(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	from, through := f.day(-2), f.day(0)

	up := f.switchAndExpect(db, true, from, through, RolloutModePrepare, RolloutModeServe)
	if len(up.Detail) == 0 {
		t.Fatal("a revision-bound publication carries its projection as detail")
	}
	// The rollback of this branch returns to prepare, never serve -> serve.
	f.switchAndExpect(db, false, from, through, RolloutModeServe, RolloutModePrepare)
}

func TestRolloutTransitionNeverRecordsServeToServe(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	f.switchAndExpect(db, true, f.day(-2), f.day(0), RolloutModePrepare, RolloutModeServe)
	if got := f.lastTransition(); got.From == got.To {
		t.Fatalf("the hook saw the mode after the upsert: %+v", got)
	}
}

func TestRolloutTransitionFromMissingModeIsOff(t *testing.T) {
	f := newEligibilityFixture(t)
	ctx := context.Background()
	tx, err := f.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key=$1`, SleepRolloutModeSetting); err != nil {
		t.Fatal(err)
	}
	var seen string
	hook := func(_ pgx.Tx, previous, mode string, _ SleepRolloutPublication) error {
		seen = previous + ">" + mode
		return errTestTransitionHook
	}
	if _, err := saveSleepRolloutPublication(ctx, tx, "prepare", SleepRolloutPublication{}, hook); !errors.Is(err, errTestTransitionHook) {
		t.Fatal(err)
	}
	if seen != "off>prepare" {
		t.Fatalf("hook saw %q", seen)
	}
}

// A change of inputs after the audit blocks the switch: the old evidence is
// refused with every setting byte-identical, and a fresh audit succeeds.
func (f *eligibilityFixture) staleEvidenceBlocksSwitch(db *DB, from, through, touch string) {
	f.t.Helper()
	ctx := context.Background()
	old, err := db.AuditRollout(ctx, RolloutNodeSleep, f.tenant, from, through)
	if err != nil || !old.Ready {
		f.t.Fatalf("audit %+v %v", old, err)
	}
	f.exec(touch) // content-neutral update: only the tuple version changes
	before := f.rolloutSettingsSnapshot()
	if _, err := db.SwitchRollout(ctx, RolloutNodeSleep, f.tenant, from, through, old.Evidence, true); !errors.Is(err, ErrSleepRolloutEvidenceChanged) {
		f.t.Fatalf("stale evidence must be refused, got %v", err)
	}
	after := f.rolloutSettingsSnapshot()
	for key, value := range before {
		if after[key] != value {
			f.t.Fatalf("%s changed by the refused switch: %q -> %q", key, value, after[key])
		}
	}
	fresh, err := db.AuditRollout(ctx, RolloutNodeSleep, f.tenant, from, through)
	if err != nil || !fresh.Ready || fresh.Evidence == old.Evidence {
		f.t.Fatalf("fresh audit %+v %v", fresh, err)
	}
	if _, err := db.SwitchRollout(ctx, RolloutNodeSleep, f.tenant, from, through, fresh.Evidence, true); err != nil {
		f.t.Fatal(err)
	}
	if transition := f.lastTransition(); transition.Evidence != fresh.Evidence || transition.To != RolloutModeServe {
		f.t.Fatalf("transition %+v", transition)
	}
}

func TestRolloutLegacyChangedInputBlocksSwitch(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	audit, err := db.AuditRollout(context.Background(), RolloutNodeSleep, f.tenant, f.day(-2), f.day(0))
	if err != nil || audit.Diff == nil || !audit.Diff.Equal() || audit.Diff.Matched != 3 {
		t.Fatalf("legacy audit carries a clean oracle diff: %+v %v", audit.Diff, err)
	}
	f.staleEvidenceBlocksSwitch(db, f.day(-2), f.day(0),
		`UPDATE sleep_rollout_daily SET sleep_seconds=sleep_seconds WHERE wake_date=`+"'"+f.day(-1)+"'::date")
}

func TestRolloutRevisionBoundChangedInputBlocksSwitch(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	db := &DB{pool: f.admin, sleepRolloutTenant: true}
	f.staleEvidenceBlocksSwitch(db, f.day(-2), f.day(0),
		`UPDATE sleep_rollout_results SET energy=energy WHERE day=`+"'"+f.day(-1)+"'::date")
}
