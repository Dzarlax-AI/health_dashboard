package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var allCachePhases = cacheMaintenancePhaseOrder

// withVersionBump installs a version hook for the duration of a test step.
func withVersionBump(t testing.TB, bump func(*cacheMaintenanceVersions)) func() {
	t.Helper()
	old := cacheMaintenanceVersionsHook
	cacheMaintenanceVersionsHook = bump
	return func() { cacheMaintenanceVersionsHook = old }
}

// singleVersionBumps is every individual version the identity hashes, with the
// phases a bump of it must recompute.
var singleVersionBumps = []struct {
	name string
	bump func(*cacheMaintenanceVersions)
	want []string
	// componentOnly marks a version that only the sustained component hashes: the
	// identity text (frozen) does not move, so no run starts for it alone.
	componentOnly bool
}{
	{"aggregates", func(v *cacheMaintenanceVersions) { v.Aggregates += "+" }, allCachePhases, false},
	{"score", func(v *cacheMaintenanceVersions) { v.Score++ }, []string{"derived"}, false},
	{"auxiliary", func(v *cacheMaintenanceVersions) { v.Auxiliary++ }, []string{"sustained", "derived", "grid"}, false},
	{"energy", func(v *cacheMaintenanceVersions) { v.Energy++ }, []string{"derived", "grid"}, false},
	{"recovery formula", func(v *cacheMaintenanceVersions) { v.Recovery[0]++ }, []string{"recovery", "chronic"}, false},
	{"recovery feature", func(v *cacheMaintenanceVersions) { v.Recovery[1]++ }, []string{"recovery", "chronic"}, false},
	{"passive formula", func(v *cacheMaintenanceVersions) { v.Passive[0]++ }, []string{"passive"}, false},
	{"passive feature", func(v *cacheMaintenanceVersions) { v.Passive[1]++ }, []string{"passive"}, false},
	{"acute formula", func(v *cacheMaintenanceVersions) { v.Acute[0]++ }, []string{"acute", "chronic"}, false},
	{"acute feature", func(v *cacheMaintenanceVersions) { v.Acute[1]++ }, []string{"acute", "chronic"}, false},
	{"chronic formula", func(v *cacheMaintenanceVersions) { v.Chronic[0]++ }, []string{"chronic"}, false},
	{"chronic feature", func(v *cacheMaintenanceVersions) { v.Chronic[1]++ }, []string{"chronic"}, false},
	{"wake window", func(v *cacheMaintenanceVersions) { v.WakeWindow++ }, []string{"baseline", "sustained", "recovery", "chronic", "derived", "grid"}, false},
	{"energy z threshold", func(v *cacheMaintenanceVersions) { v.SustainedZ += 0.25 }, []string{"sustained", "derived", "grid"}, true},
}

func TestCacheMaintenanceIdentityTextIsFrozen(t *testing.T) {
	// The identity of an unchanged tree must not move with this refactor, or
	// every tenant would recompute everything at the release.
	parts := fmt.Sprintf("aggregates=%s\nscore=%d\nauxiliary=%d\nenergy=%d\nrecovery_stability=%d:%d\npassive_efficiency=%d:%d\nacute_risk=%d:%d\nchronic_load=%d:%d\ngrid=%d",
		AggregateContractChecksum(), ScoreVersion, AuxiliaryCacheVersion, DefaultEnergyConfig().FormulaVersion,
		recoveryStabilityFormulaVersion, recoveryStabilityFeatureVersion,
		passiveEfficiencyFormulaVersion, passiveEfficiencyFeatureVersion,
		acuteRiskFormulaVersion, acuteRiskFeatureVersion,
		chronicLoadFormulaVersion, chronicLoadFeatureVersion, gridRuleVersion)
	// Only the rules changed since the layer versions appeared add their text.
	parts += fmt.Sprintf("\ndevice_nights: device_nights=%d lead_device=%d night_pick=%d sleep_days=%d",
		deviceNightsRuleVersion, leadDeviceRuleVersion, nightDevicePickRuleVersion, sleepDaysRuleVersion)
	parts += "\ngrid_layer_readiness: readiness=1 illness=2 guidance=1 inputs=2 nights=3"
	parts += "\ngrid_layer_conclusions: conclusion=3 norm=1"
	parts += fmt.Sprintf("\nwake_window=%d", wakeWindowRuleVersion)
	sum := sha256.Sum256([]byte(parts))
	if got, want := CacheMaintenanceIdentity(), "sha256:"+hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("identity = %s, want %s", got, want)
	}
}

// TestCachePhaseGraph pins the producer -> consumer closure.
func TestCachePhaseGraph(t *testing.T) {
	for _, tc := range []struct {
		changed []string
		want    []string
	}{
		{[]string{"aggregates"}, allCachePhases},
		{[]string{"baseline"}, []string{"baseline", "sustained", "recovery", "chronic", "derived", "grid"}},
		{[]string{"sustained"}, []string{"sustained", "derived", "grid"}},
		{[]string{"recovery"}, []string{"recovery", "chronic"}},
		{[]string{"passive"}, []string{"passive"}},
		{[]string{"acute"}, []string{"acute", "chronic"}},
		{[]string{"chronic"}, []string{"chronic"}},
		{[]string{"derived"}, []string{"derived"}},
		{[]string{"recovery", "acute"}, []string{"recovery", "acute", "chronic"}},
		{[]string{"passive", "derived"}, []string{"passive", "derived"}},
		{nil, nil},
	} {
		changed := map[string]bool{}
		for _, p := range tc.changed {
			changed[p] = true
		}
		got := cacheMaintenancePhaseInvalidation(changed)
		want := orderedPhases(tc.want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("closure(%v) = %v, want %v", tc.changed, got, want)
		}
	}
	// Edges only name real phases, and only run forward in runner order, so the
	// graph is acyclic and a selection never needs a phase that already ran.
	index := map[string]int{}
	for i, p := range cacheMaintenancePhaseOrder {
		index[p] = i
	}
	for from, tos := range cacheMaintenancePhaseConsumers {
		for _, to := range tos {
			if _, ok := index[from]; !ok {
				t.Errorf("unknown producer %q", from)
			}
			if index[to] <= index[from] {
				t.Errorf("edge %s -> %s runs backwards", from, to)
			}
		}
	}
	// Aggregates feed every phase: a selection that is not the full set never
	// contains aggregates, so a selective run never reaches the absorption point.
	for _, p := range cacheMaintenancePhaseOrder[1:] {
		if got := cacheMaintenancePhaseInvalidation(map[string]bool{p: true}); got[0] == "aggregates" {
			t.Errorf("closure of %s contains aggregates", p)
		}
	}
}

func orderedPhases(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	set := map[string]bool{}
	for _, p := range in {
		set[p] = true
	}
	var out []string
	for _, p := range cacheMaintenancePhaseOrder {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

// TestCachePhaseComponentsFollowTheirOwnVersions checks every single-version
// bump against the phases it selects and that the identity moves with it.
func TestCachePhaseComponentsFollowTheirOwnVersions(t *testing.T) {
	base := currentCacheMaintenanceVersions()
	for _, tc := range singleVersionBumps {
		t.Run(tc.name, func(t *testing.T) {
			bumped := base
			tc.bump(&bumped)
			if changed := bumped.identity() != base.identity(); changed == tc.componentOnly {
				t.Fatalf("identity changed = %v, componentOnly = %v", changed, tc.componentOnly)
			}
			got := selectCachePhases(base.components(), bumped.components())
			if want := orderedPhases(tc.want); !reflect.DeepEqual(got, want) {
				t.Fatalf("selected %v, want %v", got, want)
			}
		})
	}
	if got := selectCachePhases(base.components(), base.components()); got != nil {
		t.Fatalf("equal components selected %v", got)
	}
	if got := selectCachePhases(nil, base.components()); got != nil {
		t.Fatalf("missing components selected %v", got)
	}
}

func TestCachePhasesDocIsStrictAndUntrustedOnCorruption(t *testing.T) {
	comps := currentCacheMaintenanceVersions().components()
	good := cachePhasesDoc{Version: 1, CompletedIdentity: "sha256:a", Components: comps,
		Selective: &cachePhasesSelective{TargetIdentity: "sha256:b", Phases: []string{"recovery", "chronic"}}}
	raw, err := encodeCachePhasesDoc(good)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := decodeCachePhasesDoc(raw); !ok || !reflect.DeepEqual(d, good) {
		t.Fatalf("round trip failed: %v %#v", ok, d)
	}
	nullSel := strings.Replace(raw, raw[strings.Index(raw, `"selective"`):len(raw)-1], `"selective":null`, 1)
	if d, ok := decodeCachePhasesDoc(nullSel); !ok || d.Selective != nil {
		t.Fatalf("null selective rejected: %v %s", ok, nullSel)
	}
	for name, bad := range map[string]string{
		"garbage":         "{broken",
		"empty":           "",
		"unknown field":   strings.TrimSuffix(raw, "}") + `,"extra":1}`,
		"trailing value":  raw + ` {}`,
		"wrong version":   strings.Replace(raw, `"version":1`, `"version":2`, 1),
		"partial comps":   `{"version":1,"completed_identity":"x","components":{"aggregates":"a"},"selective":null}`,
		"out of order":    strings.Replace(raw, `["recovery","chronic"]`, `["chronic","recovery"]`, 1),
		"unknown phase":   strings.Replace(raw, `["recovery","chronic"]`, `["recovery","bogus"]`, 1),
		"repeated phase":  strings.Replace(raw, `["recovery","chronic"]`, `["recovery","recovery"]`, 1),
		"empty phases":    strings.Replace(raw, `["recovery","chronic"]`, `[]`, 1),
		"empty target id": strings.Replace(raw, `"target_identity":"sha256:b"`, `"target_identity":""`, 1),
	} {
		if _, ok := decodeCachePhasesDoc(bad); ok {
			t.Errorf("%s: decoded, want untrusted", name)
		}
	}
}

func TestBeginPhasesStateSelectsOnlyFromTrustedIdleJournal(t *testing.T) {
	base := currentCacheMaintenanceVersions()
	bumped := base
	bumped.Score++
	completed := func(target string) (CacheMaintenanceState, cachePhasesDoc) {
		st := emptyCacheMaintenanceState()
		st.CompletedIdentity = base.identity()
		st.TargetIdentity = target
		if target != "" {
			st.Phase, st.FromDate, st.NextDate, st.EndDate = "chronic", "2024-01-01", "2024-02-01", "2024-03-01"
		}
		return st, cachePhasesDoc{Version: 1, CompletedIdentity: base.identity(), Components: base.components()}
	}
	t.Run("trusted idle", func(t *testing.T) {
		st, doc := completed("")
		if err := beginCacheMaintenancePhasesState(&st, &doc, bumped, "2024-01-01", "2024-03-01"); err != nil {
			t.Fatal(err)
		}
		if st.TargetIdentity != bumped.identity() || st.Phase != "derived" || st.FromDate != "2024-01-01" || st.NextDate != "2024-01-01" || st.EndDate != "2024-03-01" {
			t.Fatalf("state %#v", st)
		}
		if st.CompletedIdentity != base.identity() {
			t.Fatal("selective start moved the completed identity")
		}
		if doc.Selective == nil || doc.Selective.TargetIdentity != bumped.identity() || !reflect.DeepEqual(doc.Selective.Phases, []string{"derived"}) {
			t.Fatalf("selective %#v", doc.Selective)
		}
	})
	t.Run("stale completed identity", func(t *testing.T) {
		st, doc := completed("")
		doc.CompletedIdentity = "sha256:other"
		_ = beginCacheMaintenancePhasesState(&st, &doc, bumped, "2024-01-01", "2024-03-01")
		if st.Phase != "aggregates" || doc.Selective != nil {
			t.Fatalf("untrusted components gave %q %#v", st.Phase, doc.Selective)
		}
	})
	t.Run("interrupted foreign target", func(t *testing.T) {
		st, doc := completed("sha256:foreign")
		_ = beginCacheMaintenancePhasesState(&st, &doc, bumped, "2024-01-01", "2024-03-01")
		if st.Phase != "aggregates" || st.NextDate != "2024-01-01" || doc.Selective != nil {
			t.Fatalf("foreign target gave %q %q %#v", st.Phase, st.NextDate, doc.Selective)
		}
	})
	t.Run("full set stays a full run", func(t *testing.T) {
		st, doc := completed("")
		agg := base
		agg.Aggregates += "+"
		_ = beginCacheMaintenancePhasesState(&st, &doc, agg, "2024-01-01", "2024-03-01")
		if st.Phase != "aggregates" || doc.Selective != nil {
			t.Fatalf("aggregate bump gave %q %#v", st.Phase, doc.Selective)
		}
	})
	t.Run("resume keeps the selection", func(t *testing.T) {
		st, doc := completed("")
		_ = beginCacheMaintenancePhasesState(&st, &doc, bumped, "2024-01-01", "2024-03-01")
		before := cloneCachePhasesDoc(doc)
		stBefore := cloneCacheMaintenanceState(st)
		if err := beginCacheMaintenancePhasesState(&st, &doc, bumped, "2024-01-01", "2024-03-01"); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(doc, before) || !reflect.DeepEqual(st, stBefore) {
			t.Fatal("resume changed the journal")
		}
	})
}

func TestSelectionIsHonouredOnlyForItsOwnTarget(t *testing.T) {
	st := emptyCacheMaintenanceState()
	st.TargetIdentity, st.Phase = "sha256:t", "sustained"
	st.FromDate, st.NextDate, st.EndDate = "2024-01-01", "2024-01-01", "2024-01-31"
	doc := cachePhasesDoc{Version: 1, Components: map[string]string{},
		Selective: &cachePhasesSelective{TargetIdentity: "sha256:other", Phases: []string{"derived"}}}
	if err := skipUnselectedCachePhases(&st, &doc); err != nil {
		t.Fatal(err)
	}
	if st.Phase != "sustained" || st.NextDate != "2024-01-01" {
		t.Fatalf("a foreign selection moved the cursor: %q %q", st.Phase, st.NextDate)
	}
	doc.Selective.TargetIdentity = "sha256:t"
	if err := skipUnselectedCachePhases(&st, &doc); err != nil {
		t.Fatal(err)
	}
	if st.Phase != "derived" || st.NextDate != "2024-01-01" {
		t.Fatalf("own selection: %q %q", st.Phase, st.NextDate)
	}
	// Advancing past the last selected phase completes the run directly.
	if err := advanceCacheMaintenanceState(&st, ""); err != nil {
		t.Fatal(err)
	}
	if err := skipUnselectedCachePhases(&st, &doc); err != nil {
		t.Fatal(err)
	}
	if st.Phase != CacheMaintenancePhaseComplete || st.NextDate != "" {
		t.Fatalf("after derived: %q %q", st.Phase, st.NextDate)
	}
}

// ---- journal level, on a database -------------------------------------------

type legacyJournal struct { // the released binary's decode target
	Version           int               `json:"version"`
	CompletedIdentity string            `json:"completed_identity"`
	TargetIdentity    string            `json:"target_identity"`
	Phase             string            `json:"phase"`
	FromDate          string            `json:"from_date"`
	NextDate          string            `json:"next_date"`
	EndDate           string            `json:"end_date"`
	Generation        uint64            `json:"generation"`
	Dirty             map[string]uint64 `json:"dirty"`
	ForegroundDates   map[string]bool   `json:"foreground_dates"`
}

func readJournalRaw(t testing.TB, db *DB) string {
	t.Helper()
	var raw string
	if err := db.pool.QueryRow(context.Background(), `SELECT value FROM settings WHERE key=$1`, cacheMaintenanceSettingKey).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

// oldBinaryReads is what the deployed readers do with the v1 row: the released
// Go decodes it strictly, the dbt worker needs version 1 and an integer
// generation, the certified step read needs no target and the current identity.
func oldBinaryReads(t testing.TB, raw string) (legacyJournal, bool) {
	t.Helper()
	var j legacyJournal
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&j); err != nil {
		t.Fatalf("released decoder rejects the v1 row: %v\n%s", err, raw)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		t.Fatalf("v1 row has trailing data: %s", raw)
	}
	if j.Version != 1 {
		t.Fatalf("v1 version = %d", j.Version)
	}
	return j, j.TargetIdentity == "" && j.CompletedIdentity == CacheMaintenanceIdentity()
}

func readPhasesDoc(t testing.TB, db *DB) (cachePhasesDoc, bool) {
	t.Helper()
	var raw string
	err := db.pool.QueryRow(context.Background(), `SELECT value FROM settings WHERE key=$1`, cacheMaintenancePhasesSettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return emptyCachePhasesDoc(), false
	}
	if err != nil {
		t.Fatal(err)
	}
	d, ok := decodeCachePhasesDoc(raw)
	if !ok {
		t.Fatalf("phases document does not decode: %s", raw)
	}
	return d, true
}

const (
	jFrom = "2024-01-01"
	jTo   = "2024-01-31"
)

// completeAt runs a whole journal cycle (begin, all eight phases, finish) under
// the current version hook, as the runner does on an empty-cost tenant.
func completeAt(t testing.TB, ctx context.Context, db *DB) []string {
	t.Helper()
	state, err := db.BeginCacheMaintenance(ctx, jFrom, jTo)
	if err != nil {
		t.Fatal(err)
	}
	if state.TargetIdentity == "" {
		return nil
	}
	var seen []string
	for state.Phase != CacheMaintenancePhaseComplete {
		seen = append(seen, state.Phase)
		if state, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.FinishCacheMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	return seen
}

// oldBinaryRun is the released binary's journal behaviour, which is exactly the
// v1-only code path: its own identity, a full run, no knowledge of the phases key.
func oldBinaryRun(t testing.TB, ctx context.Context, db *DB, identity string, finish bool) {
	t.Helper()
	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, st *CacheMaintenanceState) error {
		return beginCacheMaintenanceState(st, identity, jFrom, jTo)
	}); err != nil {
		t.Fatal(err)
	}
	if !finish {
		if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, st *CacheMaintenanceState) error {
			return advanceCacheMaintenanceState(st, "2024-01-10")
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, st *CacheMaintenanceState) error {
		for st.Phase != CacheMaintenancePhaseComplete {
			if err := advanceCacheMaintenanceState(st, ""); err != nil {
				return err
			}
		}
		return finishCacheMaintenanceState(st)
	}); err != nil {
		t.Fatal(err)
	}
}

func scoreBump(v *cacheMaintenanceVersions) { v.Score++ }

func TestJournalOldV1OnlyJournalRunsFullOnce(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	oldBinaryRun(t, ctx, db, "sha256:released-binary", true) // a journal that never saw the phases key
	if _, ok := readPhasesDoc(t, db); ok {
		t.Fatal("phases key exists before the new binary ran")
	}
	if seen := completeAt(t, ctx, db); !reflect.DeepEqual(seen, allCachePhases) {
		t.Fatalf("first run on an old journal ran %v, want all eight", seen)
	}
	doc, ok := readPhasesDoc(t, db)
	if !ok || !reflect.DeepEqual(doc.Components, currentCacheMaintenanceVersions().components()) ||
		doc.CompletedIdentity != CacheMaintenanceIdentity() || doc.Selective != nil {
		t.Fatalf("phases after the full run: %v %#v", ok, doc)
	}
	// Once only: the same identity runs nothing, and a bump is now selective.
	if seen := completeAt(t, ctx, db); len(seen) != 0 {
		t.Fatalf("second run walked %v", seen)
	}
	defer withVersionBump(t, scoreBump)()
	if seen := completeAt(t, ctx, db); !reflect.DeepEqual(seen, []string{"derived"}) {
		t.Fatalf("score bump walked %v, want [derived]", seen)
	}
}

func TestJournalSelectiveRunCompletionRestoresCertifiedRead(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	completeAt(t, ctx, db)
	base := CacheMaintenanceIdentity()
	defer withVersionBump(t, scoreBump)()
	if CacheMaintenanceIdentity() == base {
		t.Fatal("bump did not change the identity")
	}
	state, err := db.BeginCacheMaintenance(ctx, jFrom, jTo)
	if err != nil {
		t.Fatal(err)
	}
	// During the run the journal has the shape a full run has, and the step
	// read is uncertified (target set, completed identity old).
	if state.TargetIdentity != CacheMaintenanceIdentity() || state.FromDate != jFrom || state.EndDate != jTo || state.CompletedIdentity != base {
		t.Fatalf("selective start %#v", state)
	}
	if _, certified := oldBinaryReads(t, readJournalRaw(t, db)); certified {
		t.Fatal("step read certified during a selective run")
	}
	for state.Phase != CacheMaintenancePhaseComplete {
		if state, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.FinishCacheMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	j, certified := oldBinaryReads(t, readJournalRaw(t, db))
	if !certified || j.CompletedIdentity != CacheMaintenanceIdentity() || j.TargetIdentity != "" {
		t.Fatalf("not certified after the selective run: %#v", j)
	}
	doc, _ := readPhasesDoc(t, db)
	if doc.Selective != nil || doc.CompletedIdentity != CacheMaintenanceIdentity() ||
		!reflect.DeepEqual(doc.Components, currentCacheMaintenanceVersions().components()) {
		t.Fatalf("phases after completion: %#v", doc)
	}
}

func TestJournalRollbackMidSelectiveRunThenReupgrade(t *testing.T) {
	ctx := context.Background()
	baseIdentity := CacheMaintenanceIdentity()
	for _, tc := range []struct {
		name         string
		oldIdentity  string // the rolled-back binary's identity
		oldFinishes  bool
		wantSelected bool // the re-upgrade may be selective again
	}{
		{"old binary with another identity finishes", "sha256:older-release", true, false},
		{"old binary interrupted", "sha256:older-release", false, false},
		{"old binary at the previous identity finishes", baseIdentity, true, true},
		{"old binary at the previous identity interrupted", baseIdentity, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			completeAt(t, ctx, db) // new binary, previous release
			restore := withVersionBump(t, scoreBump)
			defer restore()
			// New binary starts a selective run and is interrupted mid-cursor,
			// with no sync in between.
			state, err := db.BeginCacheMaintenance(ctx, jFrom, jTo)
			if err != nil {
				t.Fatal(err)
			}
			if state.Phase != "derived" {
				t.Fatalf("not selective: %q", state.Phase)
			}
			if _, err := db.AdvanceCacheMaintenance(ctx, "2024-01-12"); err != nil {
				t.Fatal(err)
			}
			// Rollback: the released binary runs its own identity.
			oldBinaryRun(t, ctx, db, tc.oldIdentity, tc.oldFinishes)
			// Re-upgrade.
			state, err = db.BeginCacheMaintenance(ctx, jFrom, jTo)
			if err != nil {
				t.Fatal(err)
			}
			if state.TargetIdentity != CacheMaintenanceIdentity() || state.NextDate != jFrom {
				t.Fatalf("re-upgrade did not restart the range: %#v", state)
			}
			doc, _ := readPhasesDoc(t, db)
			if tc.wantSelected {
				if state.Phase != "derived" || doc.Selective == nil {
					t.Fatalf("expected a selective run after the old binary finished at the trusted identity: %q %#v", state.Phase, doc.Selective)
				}
			} else if state.Phase != "aggregates" || doc.Selective != nil {
				t.Fatalf("expected a full run, got %q %#v", state.Phase, doc.Selective)
			}
			for state.Phase != CacheMaintenancePhaseComplete {
				if state, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.FinishCacheMaintenance(ctx); err != nil {
				t.Fatal(err)
			}
			if _, certified := oldBinaryReads(t, readJournalRaw(t, db)); !certified {
				t.Fatal("not certified at the end")
			}
		})
	}
}

func TestJournalOrdinarySyncDuringSelectiveRunKeepsProgress(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	completeAt(t, ctx, db)
	defer withVersionBump(t, func(v *cacheMaintenanceVersions) { v.Recovery[0]++ })()
	state, err := db.BeginCacheMaintenance(ctx, jFrom, jTo)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "recovery" {
		t.Fatalf("phase %q", state.Phase)
	}
	if state, err = db.AdvanceCacheMaintenance(ctx, "2024-01-20"); err != nil {
		t.Fatal(err)
	}
	selBefore, _ := readPhasesDoc(t, db)
	if err := db.MarkCacheDirty(ctx, []string{"2024-01-15"}); err != nil {
		t.Fatal(err)
	}
	after, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Phase != "recovery" || after.NextDate != "2024-01-20" || after.TargetIdentity != state.TargetIdentity ||
		after.Generation != state.Generation+1 || after.Dirty["2024-01-15"] != after.Generation {
		t.Fatalf("sync disturbed the cursor: %#v", after)
	}
	selAfter, _ := readPhasesDoc(t, db)
	if selAfter.Selective == nil || selBefore.Selective.TargetIdentity != selAfter.Selective.TargetIdentity ||
		!reflect.DeepEqual(selBefore.Selective.Phases, selAfter.Selective.Phases) || !selAfter.Selective.sealedAt(after) {
		t.Fatalf("sync changed the selection or left the seal stale: %#v -> %#v", selBefore, selAfter)
	}
	// The run continues through recovery and chronic only, the dirty date is
	// repaired by the ordinary path and then the run finishes.
	var seen []string
	for after.Phase != CacheMaintenancePhaseComplete {
		seen = append(seen, after.Phase)
		if after, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(seen, []string{"recovery", "chronic"}) {
		t.Fatalf("walked %v", seen)
	}
	if _, err := db.FinishCacheMaintenance(ctx); err == nil {
		t.Fatal("finished with a dirty date")
	}
	if err := db.CompleteCacheDirty(ctx, after.Dirty); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishCacheMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestJournalOldNewOldNewWithInterruptedCursorAndPollingWorker walks the
// rollout and rollback sequence with an interrupted cursor, newer dirty
// generations written by either binary, and a worker polling the v1 row after
// every step.
func TestJournalOldNewOldNewWithInterruptedCursorAndPollingWorker(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	var lastGeneration uint64
	poll := func(step string) legacyJournal {
		j, _ := oldBinaryReads(t, readJournalRaw(t, db))
		if j.Generation < lastGeneration {
			t.Fatalf("%s: generation regressed %d -> %d", step, lastGeneration, j.Generation)
		}
		lastGeneration = j.Generation
		return j
	}
	const old = "sha256:released-binary"
	oldBinaryRun(t, ctx, db, old, true)
	poll("old complete")
	completeAt(t, ctx, db) // new binary: full run (no phases key)
	poll("new complete")
	restore := withVersionBump(t, scoreBump)
	defer restore()
	// New binary: selective run, interrupted.
	if _, err := db.BeginCacheMaintenance(ctx, jFrom, jTo); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdvanceCacheMaintenance(ctx, "2024-01-09"); err != nil {
		t.Fatal(err)
	}
	poll("new selective interrupted")
	// Old binary accepts a correction while the selective cursor is pending, as
	// the released decoder and writer would: strict decode, bump, encode.
	raw := readJournalRaw(t, db)
	j, _ := oldBinaryReads(t, raw)
	j.Generation++
	j.Dirty = map[string]uint64{"2024-01-05": j.Generation}
	j.ForegroundDates = map[string]bool{"2024-01-05": true}
	out, _ := json.Marshal(j)
	if _, err := db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenanceSettingKey, string(out)); err != nil {
		t.Fatal(err)
	}
	if st, err := db.LoadCacheMaintenance(ctx); err != nil || st.Dirty["2024-01-05"] != j.Generation || st.Phase != "derived" {
		t.Fatalf("new code rejects a v1 row an old binary wrote: %v %#v", err, st)
	}
	poll("old correction")
	// Old binary starts its own full run (different identity) and is interrupted.
	oldBinaryRun(t, ctx, db, old, false)
	poll("old interrupted")
	// New binary returns: the target is foreign, so a full run, once.
	state, err := db.BeginCacheMaintenance(ctx, jFrom, jTo)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "aggregates" || state.NextDate != jFrom {
		t.Fatalf("return after rollback: %q %q", state.Phase, state.NextDate)
	}
	if doc, _ := readPhasesDoc(t, db); doc.Selective != nil {
		t.Fatalf("stale selection survived: %#v", doc.Selective)
	}
	// A newer dirty generation arrives mid-run; the cursor survives it.
	if err := db.MarkCacheDirty(ctx, []string{"2024-01-07"}); err != nil {
		t.Fatal(err)
	}
	poll("new full run, newer generation")
	var seen []string
	for state.Phase != CacheMaintenancePhaseComplete {
		seen = append(seen, state.Phase)
		if state, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(seen, allCachePhases) {
		t.Fatalf("full run walked %v", seen)
	}
	if err := db.CompleteCacheDirty(ctx, state.Dirty); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishCacheMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	if _, certified := oldBinaryReads(t, readJournalRaw(t, db)); !certified {
		t.Fatal("not certified")
	}
	poll("new complete again")
}

func TestJournalCorruptOrForeignPhasesKeyIsUntrustedNotAnError(t *testing.T) {
	ctx := context.Background()
	for name, raw := range map[string]string{
		"garbage":       "{broken",
		"unknown field": `{"version":1,"completed_identity":"x","components":{},"selective":null,"extra":1}`,
		"wrong version": `{"version":9,"completed_identity":"x","components":{},"selective":null}`,
		"not json":      "",
	} {
		t.Run(name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			completeAt(t, ctx, db)
			if _, err := db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenancePhasesSettingKey, raw); err != nil {
				t.Fatal(err)
			}
			defer withVersionBump(t, scoreBump)()
			if seen := completeAt(t, ctx, db); !reflect.DeepEqual(seen, allCachePhases) {
				t.Fatalf("walked %v, want a full run", seen)
			}
			if doc, ok := readPhasesDoc(t, db); !ok || doc.CompletedIdentity != CacheMaintenanceIdentity() {
				t.Fatalf("not repaired by the completed run: %v %#v", ok, doc)
			}
		})
	}
}

func TestJournalIdleCertifiedIdentityBackfillsComponents(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	oldBinaryRun(t, ctx, db, CacheMaintenanceIdentity(), true) // certified by a binary without the key
	if err := db.recordIdleCacheMaintenancePhases(ctx); err != nil {
		t.Fatal(err)
	}
	doc, ok := readPhasesDoc(t, db)
	if !ok || doc.CompletedIdentity != CacheMaintenanceIdentity() || len(doc.Components) != 8 {
		t.Fatalf("not backfilled: %v %#v", ok, doc)
	}
	var updated string
	if err := db.pool.QueryRow(ctx, `SELECT updated_at FROM settings WHERE key=$1`, cacheMaintenancePhasesSettingKey).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if err := db.recordIdleCacheMaintenancePhases(ctx); err != nil {
		t.Fatal(err)
	}
	var again string
	_ = db.pool.QueryRow(ctx, `SELECT updated_at FROM settings WHERE key=$1`, cacheMaintenancePhasesSettingKey).Scan(&again)
	if again != updated {
		t.Fatal("an idle run rewrote the document")
	}
	// A journal certified at another identity is never backfilled.
	if _, err := db.pool.Exec(ctx, `DELETE FROM settings`); err != nil {
		t.Fatal(err)
	}
	oldBinaryRun(t, ctx, db, "sha256:somewhere-else", true)
	if err := db.recordIdleCacheMaintenancePhases(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := readPhasesDoc(t, db); ok {
		t.Fatal("components written for a foreign identity")
	}
}

func TestJournalV1RowKeepsItsExactSchema(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	completeAt(t, ctx, db)
	defer withVersionBump(t, scoreBump)()
	if _, err := db.BeginCacheMaintenance(ctx, jFrom, jTo); err != nil {
		t.Fatal(err)
	}
	var generic map[string]json.RawMessage
	if err := json.Unmarshal([]byte(readJournalRaw(t, db)), &generic); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range generic {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"completed_identity", "dirty", "end_date", "foreground_dates", "from_date", "generation", "next_date", "phase", "target_identity", "version"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("v1 keys = %v, want %v", keys, want)
	}
	oldBinaryReads(t, readJournalRaw(t, db))
}

// ---- data level: selective vs full recompute --------------------------------

// startSelective completes a run, then begins a selective one for a recovery
// bump and moves its cursor into chronic.
func startSelectiveAtChronic(t testing.TB, ctx context.Context, db *DB) CacheMaintenanceState {
	t.Helper()
	completeAt(t, ctx, db)
	t.Cleanup(withVersionBump(t, func(v *cacheMaintenanceVersions) { v.Recovery[0]++ }))
	state, err := db.BeginCacheMaintenance(ctx, jFrom, jTo)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "recovery" {
		t.Fatalf("not selective: %q", state.Phase)
	}
	if state, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if state.Phase != "chronic" {
		t.Fatalf("cursor at %q, want chronic", state.Phase)
	}
	return state
}

// A saved selection that no longer matches what the diff demands must not be
// resumed: the phase it leaves out would be certified without being recomputed.
func TestJournalResumeRejectsSelectionThatWouldSkipAPhase(t *testing.T) {
	ctx := context.Background()
	for name, mutate := range map[string]func(*cachePhasesDoc){
		"sidecar lists only recovery": func(d *cachePhasesDoc) { d.Selective.Phases = []string{"recovery"} },
		"cursor phase not selected":   func(d *cachePhasesDoc) { d.Selective.Phases = []string{"derived"} },
		"base components moved on":    func(d *cachePhasesDoc) { d.Components["derived"] = "sha256:elsewhere" },
		"base identity moved on":      func(d *cachePhasesDoc) { d.CompletedIdentity = "sha256:elsewhere" },
	} {
		t.Run(name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			startSelectiveAtChronic(t, ctx, db)
			doc, _ := readPhasesDoc(t, db)
			mutate(&doc)
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenancePhasesSettingKey, string(raw)); err != nil {
				t.Fatal(err)
			}
			state, err := db.alignCacheMaintenanceSelection(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if state.Phase != "aggregates" || state.NextDate != jFrom {
				t.Fatalf("resume did not restart from aggregates: %q %q", state.Phase, state.NextDate)
			}
			if got, _ := readPhasesDoc(t, db); got.Selective != nil {
				t.Fatalf("selection survived: %#v", got.Selective)
			}
			// The full run that follows walks every phase.
			var seen []string
			for state.Phase != CacheMaintenancePhaseComplete {
				seen = append(seen, state.Phase)
				if state, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(seen, allCachePhases) {
				t.Fatalf("walked %v", seen)
			}
		})
	}
}

// Finishing a run whose selection was invalidated must not certify it.
func TestJournalFinishRefusesAnInvalidatedSelection(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	state := startSelectiveAtChronic(t, ctx, db)
	var err error
	for state.Phase != CacheMaintenancePhaseComplete {
		if state, err = db.AdvanceCacheMaintenance(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	legacyWrite(t, ctx, db, func(j *legacyJournal) { j.Generation++; j.Dirty = map[string]uint64{"2024-01-03": j.Generation} })
	if _, err := db.FinishCacheMaintenance(ctx); !errors.Is(err, errCacheSelectionInvalidated) {
		t.Fatalf("finish = %v, want invalidated", err)
	}
	if j, certified := oldBinaryReads(t, readJournalRaw(t, db)); certified || j.CompletedIdentity == CacheMaintenanceIdentity() {
		t.Fatal("an invalidated selective run was certified")
	}
}

// legacyWrite is a write by a binary that does not know the phases key: strict
// decode of the v1 row, change, encode, store.
func legacyWrite(t testing.TB, ctx context.Context, db *DB, change func(*legacyJournal)) {
	t.Helper()
	j, _ := oldBinaryReads(t, readJournalRaw(t, db))
	change(&j)
	out, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenanceSettingKey, string(out)); err != nil {
		t.Fatal(err)
	}
}

func TestJournalLegacyWriterBreaksTheSeal(t *testing.T) {
	ctx := context.Background()
	for name, steps := range map[string]func(t *testing.T, db *DB){
		"legacy marks a date dirty": func(t *testing.T, db *DB) {
			legacyWrite(t, ctx, db, func(j *legacyJournal) {
				j.Generation++
				j.Dirty = map[string]uint64{"2024-01-04": j.Generation}
				j.ForegroundDates = map[string]bool{"2024-01-04": true}
			})
		},
		"legacy marks and clears (generation moves)": func(t *testing.T, db *DB) {
			legacyWrite(t, ctx, db, func(j *legacyJournal) { j.Generation += 2 })
		},
		"legacy acknowledges an entry the new binary marked (generation unchanged)": func(t *testing.T, db *DB) {
			if err := db.MarkCacheDirty(ctx, []string{"2024-01-04"}); err != nil { // new binary: seal follows
				t.Fatal(err)
			}
			if st, _ := db.LoadCacheMaintenance(ctx); st.Dirty["2024-01-04"] == 0 {
				t.Fatal("no dirty entry")
			}
			legacyWrite(t, ctx, db, func(j *legacyJournal) { j.Dirty = map[string]uint64{} })
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			startSelectiveAtChronic(t, ctx, db)
			steps(t, db)
			state, err := db.alignCacheMaintenanceSelection(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if state.Phase != "aggregates" || state.NextDate != jFrom {
				t.Fatalf("foreign write did not restart the run: %q %q", state.Phase, state.NextDate)
			}
		})
	}
}

// Every write of the new binary keeps the seal, whichever writer it is.
func TestJournalNewBinaryWritersKeepTheSeal(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	startSelectiveAtChronic(t, ctx, db)
	sealed := func(step string) {
		t.Helper()
		st, err := db.LoadCacheMaintenance(ctx)
		if err != nil {
			t.Fatal(err)
		}
		doc, _ := readPhasesDoc(t, db)
		if doc.Selective == nil || !doc.Selective.sealedAt(st) {
			t.Fatalf("%s left the seal stale: %#v vs generation %d", step, doc.Selective, st.Generation)
		}
	}
	if err := db.MarkCacheDirty(ctx, []string{"2024-01-04"}); err != nil {
		t.Fatal(err)
	}
	sealed("MarkCacheDirty")
	captured, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteCacheDirty(ctx, captured); err != nil {
		t.Fatal(err)
	}
	sealed("CompleteCacheDirty")
	if err := db.MarkCacheDirty(ctx, []string{"2024-01-05", "2024-01-06"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdvanceCacheMaintenance(ctx, ""); err != nil {
		t.Fatal(err)
	}
	sealed("AdvanceCacheMaintenance")
	st, _ := db.LoadCacheMaintenance(ctx)
	if st.Phase != CacheMaintenancePhaseComplete {
		t.Fatalf("advance after chronic left %q (selection restarted?)", st.Phase)
	}
}

const (
	fxFrom = "2024-05-01"
	fxTo   = "2024-08-20"
	fxTZ   = "Europe/Belgrade"
)

// fxCorrection is the real source correction both arms of the oracle receive:
// these days' HRV readings are rewritten.
var fxCorrection = []string{"2024-07-02", "2024-07-03", "2024-07-04"}

type phaseFixture struct {
	db      *DB
	tables  map[string]string // table -> insertable column list
	baseOut map[string][]string
	units   map[string][][2]string // phase -> unit ranges of the last run
}

// newPhaseFixture seeds a few months of inputs, runs the real maintenance once,
// and snapshots EVERY table of the schema (sources, caches, journal rows) so
// each arm starts from an independent, identical copy of the pre-bump state.
func newPhaseFixture(t *testing.T) (*phaseFixture, func()) {
	t.Helper()
	db, cleanup := testDB(t)
	seedPhaseChunkFixture(t, db, fxFrom, fxTo)
	runFullMaintenance(t, db)
	f := &phaseFixture{db: db, tables: map[string]string{}}
	ctx := context.Background()
	rows, err := db.pool.Query(ctx, `
		SELECT c.table_name, string_agg(quote_ident(c.column_name), ',' ORDER BY c.ordinal_position)
		  FROM information_schema.columns c
		  JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		 WHERE c.table_schema = current_schema() AND c.table_name NOT LIKE '\_snap\_%'
		   AND c.is_generated = 'NEVER' AND (c.is_identity = 'NO' OR c.identity_generation = 'BY DEFAULT')
		 GROUP BY c.table_name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, cols string
		if err := rows.Scan(&name, &cols); err != nil {
			t.Fatal(err)
		}
		f.tables[name] = cols
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range f.tables {
		if _, err := db.pool.Exec(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %[1]s; CREATE TABLE %[1]s AS TABLE %[2]s`, pgx.Identifier{"_snap_" + name}.Sanitize(), pgx.Identifier{name}.Sanitize())); err != nil {
			t.Fatalf("snapshot %s: %v", name, err)
		}
	}
	f.baseOut = phaseOutputs(t, db)
	return f, cleanup
}

// restore returns every table to the snapshot (triggers off), then drops the
// phases document when the arm must start untrusted.
func (f *phaseFixture) restore(t *testing.T, trusted bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range f.tables {
		names = append(names, pgx.Identifier{name}.Sanitize())
	}
	if _, err := tx.Exec(ctx, `TRUNCATE `+strings.Join(names, ",")+` CASCADE`); err != nil {
		t.Fatal(err)
	}
	for name, cols := range f.tables {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (%s) SELECT %s FROM %s`, pgx.Identifier{name}.Sanitize(), cols, cols, pgx.Identifier{"_snap_" + name}.Sanitize())); err != nil {
			t.Fatalf("restore %s: %v", name, err)
		}
	}
	if !trusted {
		if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key=$1`, cacheMaintenancePhasesSettingKey); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The foreground-applied generations live in memory on the shared *DB: an arm
	// must not inherit the other arm's, or it could skip an aggregate rebuild.
	clearAppliedGenerations(f.db)
}

// sourceCorrection rewrites the corrected days' HRV readings and marks them dirty,
// as an import or a late sync does.
func (f *phaseFixture) sourceCorrection() {
	ctx := context.Background()
	if _, err := f.db.pool.Exec(ctx, `UPDATE metric_points SET qty = qty * 1.35 WHERE metric_name = 'heart_rate_variability' AND SUBSTRING(date,1,10) = ANY($1::text[])`, fxCorrection); err != nil {
		panic(err)
	}
	if err := f.db.MarkCacheDirty(ctx, fxCorrection); err != nil {
		panic(err)
	}
}

// run runs the maintenance and returns the phases whose units ran (the dirty-date
// repair is excluded). midRun, when set, is called once after the first unit
// committed, outside its transaction. The finish callback does what the ingest
// coordinator does for corrected dates: refresh their aggregates, repair the
// causal suffix, acknowledge.
func (f *phaseFixture) run(t *testing.T, midRun func()) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	seen := map[string]bool{}
	oldObs, oldAgg, oldNow := maintenanceUnitObserver, maintenanceAggregateBeforeLock, maintenanceNow
	defer func() {
		maintenanceUnitObserver, maintenanceAggregateBeforeLock, maintenanceNow = oldObs, oldAgg, oldNow
	}()
	repairing := false // the dirty-date repair runs every phase by design: not part of the selection
	f.units = map[string][][2]string{}
	var obsMu sync.Mutex // parallel lanes call the observer from several goroutines
	maintenanceUnitObserver = func(phase, from, to string) {
		obsMu.Lock()
		defer obsMu.Unlock()
		if !repairing {
			seen[phase] = true
			f.units[phase] = append(f.units[phase], [2]string{from, to})
		}
	}
	maintenanceAggregateBeforeLock = func(_, _ string) { seen["aggregates"] = true }
	fired := false
	maintenanceNow = func() time.Time {
		if !fired && midRun != nil {
			fired = true
			midRun()
		}
		return oldNow()
	}
	today := time.Date(2024, 8, 20, 12, 0, 0, 0, time.UTC)
	finish := func([]string) error {
		dirty, err := f.db.CaptureCacheDirty(ctx, nil)
		if err != nil || len(dirty) == 0 {
			return err
		}
		var dates []string
		for d := range dirty {
			dates = append(dates, d)
		}
		sort.Strings(dates)
		repairing = true
		defer func() { repairing = false }()
		if err := f.db.UpsertRecentCache(dates, true); err != nil {
			return err
		}
		if err := f.db.RepairHistoricalDependencies(ctx, dates, fxTZ, today); err != nil {
			return err
		}
		return f.db.CompleteCacheDirty(ctx, dirty)
	}
	if err := f.db.RunCacheMaintenance(ctx, fxTZ, finish); err != nil {
		t.Fatalf("RunCacheMaintenance: %v", err)
	}
	var out []string
	for _, p := range allCachePhases {
		if seen[p] {
			out = append(out, p)
		}
	}
	return out
}

func changedRows(before, after []string) int {
	b := map[string]bool{}
	for _, r := range before {
		b[r] = true
	}
	n := 0
	for _, r := range after {
		if !b[r] {
			n++
		}
	}
	return n
}

// TestSelectiveRunMatchesFullRecomputeForEverySingleVersionBump runs, for every
// one-version bump, two independent arms from identical copies of the pre-bump
// state (every table restored): a full recompute and the selective run. Both
// receive the same real source correction mid-run. The correction must change
// outputs against the pre-bump state, the arms must end equal, and only the
// intended phases may have run.
func TestSelectiveRunMatchesFullRecomputeForEverySingleVersionBump(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	for _, lanes := range []int{1, 3} {
		f.db.SetRepairParallelism(lanes)
		for _, tc := range singleVersionBumps {
			if tc.componentOnly {
				continue
			}
			t.Run(fmt.Sprintf("lanes%d/%s", lanes, tc.name), func(t *testing.T) {
				defer withVersionBump(t, tc.bump)()
				f.restore(t, false)
				if seen := f.run(t, f.sourceCorrection); !reflect.DeepEqual(seen, allCachePhases) {
					t.Fatalf("full arm ran %v", seen)
				}
				want := phaseOutputs(t, f.db)
				for _, tbl := range []string{"daily_scores", "target_snapshots", "energy_snapshots"} {
					if len(want[tbl]) == 0 {
						t.Fatalf("fixture too weak: %s is empty", tbl)
					}
				}
				if n := changedRows(f.baseOut["daily_scores"], want["daily_scores"]); n == 0 {
					t.Fatal("the source correction changed no daily_scores row: the oracle is vacuous")
				}
				f.restore(t, true)
				seen := f.run(t, f.sourceCorrection)
				if exp := orderedPhases(tc.want); !reflect.DeepEqual(seen, exp) {
					t.Fatalf("selective arm ran %v, want %v", seen, exp)
				}
				comparePhaseOutputs(t, tc.name, want, phaseOutputs(t, f.db))
				j, certified := oldBinaryReads(t, readJournalRaw(t, f.db))
				if !certified || len(j.Dirty) != 0 {
					t.Fatalf("not certified or dirty left: %#v", j)
				}
				if doc, _ := readPhasesDoc(t, f.db); doc.Selective != nil || doc.CompletedIdentity != CacheMaintenanceIdentity() {
					t.Fatalf("phases after the run: %#v", doc)
				}
			})
		}
	}
	f.db.SetRepairParallelism(1)
}

// The legacy-writer ordering the seal exists for. A score bump has rewritten
// some dates and the cursor moved past them; the old binary accepts a
// correction for an already-processed date (marks it dirty, repairs it with the
// old code, clears it) before its startup job changes the target; the new
// binary returns. It must restart the full run, and that date ends with new-code
// values.
func TestSelectiveRunRestartsAfterALegacyWriterRepairedAProcessedDate(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	ctx := context.Background()
	defer withVersionBump(t, scoreBump)()
	f.restore(t, true)
	const date = "2024-06-03"
	state, err := f.db.BeginCacheMaintenance(ctx, state0From(t, f), state0To(t, f))
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "derived" {
		t.Fatalf("not selective: %q", state.Phase)
	}
	// The new binary rewrote the first part; the cursor is past `date`.
	if state, err = f.db.AdvanceCacheMaintenance(ctx, "2024-06-20"); err != nil {
		t.Fatal(err)
	}
	// The old binary: marks the date dirty, repairs it with the old code (values
	// the new code would not write), clears the entry; the target is untouched.
	legacyWrite(t, ctx, f.db, func(j *legacyJournal) {
		j.Generation++
		j.Dirty = map[string]uint64{date: j.Generation}
		j.ForegroundDates = map[string]bool{date: true}
	})
	if _, err := f.db.pool.Exec(ctx, `UPDATE daily_scores SET readiness = 3, score_version = 2 WHERE date = $1`, date); err != nil {
		t.Fatal(err)
	}
	legacyWrite(t, ctx, f.db, func(j *legacyJournal) { j.Dirty = map[string]uint64{} })
	var base string
	if err := f.db.pool.QueryRow(ctx, `SELECT readiness::text || '/' || score_version::text FROM _snap_daily_scores WHERE date = $1`, date).Scan(&base); err != nil {
		t.Fatal(err)
	}
	// The new binary returns.
	seen := f.run(t, nil)
	if !reflect.DeepEqual(seen, allCachePhases) {
		t.Fatalf("returning binary ran %v, want a full restart", seen)
	}
	var got string
	if err := f.db.pool.QueryRow(ctx, `SELECT readiness::text || '/' || score_version::text FROM daily_scores WHERE date = $1`, date).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != base {
		t.Fatalf("%s holds %s, want the new-code value %s", date, got, base)
	}
}

func state0From(t *testing.T, f *phaseFixture) string {
	t.Helper()
	from, _, empty, err := f.db.CacheMaintenanceDateRange(context.Background())
	if err != nil || empty {
		t.Fatalf("date range: %v %v", err, empty)
	}
	return from
}

func state0To(t *testing.T, f *phaseFixture) string {
	t.Helper()
	_, to, _, err := f.db.CacheMaintenanceDateRange(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// A resumed selection whose sidecar lost a phase must not leave that phase
// stale: chronic is rewritten.
func TestSelectiveRunResumeWithATruncatedSidecarRewritesChronic(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	ctx := context.Background()
	defer withVersionBump(t, func(v *cacheMaintenanceVersions) { v.Recovery[0]++ })()
	f.restore(t, true)
	state, err := f.db.BeginCacheMaintenance(ctx, state0From(t, f), state0To(t, f))
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "recovery" {
		t.Fatalf("not selective: %q", state.Phase)
	}
	if state, err = f.db.AdvanceCacheMaintenance(ctx, ""); err != nil || state.Phase != "chronic" {
		t.Fatalf("cursor %q %v", state.Phase, err)
	}
	doc, _ := readPhasesDoc(t, f.db)
	doc.Selective.Phases = []string{"recovery"}
	raw, _ := json.Marshal(doc)
	if _, err := f.db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenancePhasesSettingKey, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.pool.Exec(ctx, `UPDATE target_snapshots SET formula_version = 777 WHERE sub_score = $1`, SubScoreChronicLoad); err != nil {
		t.Fatal(err)
	}
	var tampered int
	if err := f.db.pool.QueryRow(ctx, `SELECT count(*) FROM target_snapshots WHERE formula_version = 777`).Scan(&tampered); err != nil || tampered == 0 {
		t.Fatalf("nothing to tamper: %d %v", tampered, err)
	}
	seen := f.run(t, nil)
	if !reflect.DeepEqual(seen, allCachePhases) {
		t.Fatalf("ran %v, want a full restart", seen)
	}
	var left int
	if err := f.db.pool.QueryRow(ctx, `SELECT count(*) FROM target_snapshots WHERE formula_version = 777`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d chronic rows were not rewritten (%v)", left, err)
	}
}

// TestSelectiveRunWritesOnlyItsPhases tampers with the output of every phase,
// runs a selective recompute, and checks that exactly the selected phases'
// outputs were rewritten while the others were left alone.
func TestSelectiveRunWritesOnlyItsPhases(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	ctx := context.Background()
	tamper := func() {
		for _, q := range []string{
			`UPDATE daily_scores SET baseline_hr_overnight = 1234 WHERE baseline_hr_overnight IS NOT NULL`,
			`UPDATE daily_scores SET sustained_hr_load = 987 WHERE sustained_hr_load IS NOT NULL`,
			`UPDATE daily_scores SET readiness = 77, score_version = 77 WHERE readiness IS NOT NULL`,
			`UPDATE energy_snapshots SET bank = 12345 WHERE 'backfilled'=ANY(flags)`,
			`UPDATE target_snapshots SET formula_version = 777`,
			`UPDATE feature_snapshots SET feature_version = 777`,
		} {
			if _, err := f.db.pool.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	untouched := map[string]string{ // tampered value check per phase
		"baseline":  `SELECT count(*) FROM daily_scores WHERE baseline_hr_overnight = 1234`,
		"sustained": `SELECT count(*) FROM daily_scores WHERE sustained_hr_load = 987`,
		"derived":   `SELECT count(*) FROM daily_scores WHERE score_version = 77`,
		"energy":    `SELECT count(*) FROM energy_snapshots WHERE bank = 12345`,
		"targets":   `SELECT count(*) FROM target_snapshots WHERE formula_version = 777`,
		"features":  `SELECT count(*) FROM feature_snapshots WHERE feature_version = 777`,
	}
	count := func(q string) int {
		var n int
		if err := f.db.pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tc := range []struct {
		name string
		bump func(*cacheMaintenanceVersions)
		// which tampered groups must have been rewritten (count back to 0)
		rewritten []string
	}{
		{"score", func(v *cacheMaintenanceVersions) { v.Score++ }, []string{"derived", "energy"}},
		{"energy", func(v *cacheMaintenanceVersions) { v.Energy++ }, []string{"derived", "energy"}},
		{"passive", func(v *cacheMaintenanceVersions) { v.Passive[0]++ }, []string{"targets", "features"}},
		{"auxiliary", func(v *cacheMaintenanceVersions) { v.Auxiliary++ }, []string{"sustained", "derived", "energy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer withVersionBump(t, tc.bump)()
			f.restore(t, true)
			tamper()
			before := map[string]int{}
			for k, q := range untouched {
				before[k] = count(q)
				if before[k] == 0 {
					t.Fatalf("fixture too weak: nothing to tamper for %s", k)
				}
			}
			f.run(t, nil)
			rewritten := map[string]bool{}
			for _, k := range tc.rewritten {
				rewritten[k] = true
			}
			for k, q := range untouched {
				got := count(q)
				switch {
				case k == "targets" && rewritten[k]:
					// passive rewrites only its own rows; the other sub-scores keep theirs
					if got >= before[k] || got == 0 {
						t.Errorf("%s: %d tampered rows left of %d, want some (passive only) rewritten", k, got, before[k])
					}
				case k == "features" && rewritten[k]:
					if got >= before[k] || got == 0 {
						t.Errorf("%s: %d tampered rows left of %d, want some (passive only) rewritten", k, got, before[k])
					}
				case rewritten[k]:
					if got != 0 {
						t.Errorf("%s: %d tampered rows survived a phase that must rewrite them", k, got)
					}
				case got != before[k]:
					t.Errorf("%s: tampered rows %d -> %d, a skipped phase wrote", k, before[k], got)
				}
			}
		})
	}
}

var _ = errors.New

// legacyAckedPoint is what a rolled-back release does for a source day outside
// the interrupted run's range: it stores readings, marks the day dirty and
// acknowledges it, leaving no dirty entry for the new binary to notice.
func (f *phaseFixture) legacyAckedPoint(t *testing.T, date string) {
	t.Helper()
	ctx := context.Background()
	receipt := insertTestRawRecord(t, f.db, "legacy-"+date)
	if _, err := f.db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		SELECT $1, 'step_count', 'count', $2 || ' 0' || h || ':40:00 +0200', 100 + h, 'Apple Watch', 'ok' FROM generate_series(6, 9) h`, receipt, date); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.pool.Exec(ctx, `INSERT INTO daily_scores (date, steps) VALUES ($1, 1) ON CONFLICT (date) DO NOTHING`, date); err != nil {
		t.Fatal(err)
	}
	legacyWrite(t, ctx, f.db, func(j *legacyJournal) {
		j.Generation++
		j.Dirty = map[string]uint64{date: j.Generation}
		j.ForegroundDates = map[string]bool{date: true}
	})
	legacyWrite(t, ctx, f.db, func(j *legacyJournal) { j.Dirty = map[string]uint64{} })
}

// walked reports whether a unit of the phase in the last run covered the date.
func (f *phaseFixture) walked(phase, date string) bool {
	for _, r := range f.units[phase] {
		if r[0] <= date && date <= r[1] {
			return true
		}
	}
	return false
}

// A full restart must take the bounds a new begin takes. A correction the old
// binary accepted and acknowledged outside the interrupted run's range, after
// its EndDate or before its FromDate, would otherwise be certified without the
// restarted phases ever walking it. (The aggregate phase leaves a date the
// foreground path marked alone by design, so the later phases are the check.)
func TestSelectiveRunRestartTakesFreshBoundsForLegacyAckedCorrections(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	ctx := context.Background()
	defer withVersionBump(t, scoreBump)()
	from, to := state0From(t, f), state0To(t, f)
	after, _ := time.Parse(isoDate, to)
	before, _ := time.Parse(isoDate, from)
	for name, date := range map[string]string{
		"after EndDate":   after.AddDate(0, 0, 3).Format(isoDate),
		"before FromDate": before.AddDate(0, 0, -3).Format(isoDate),
	} {
		t.Run(name, func(t *testing.T) {
			f.restore(t, true)
			state, err := f.db.BeginCacheMaintenance(ctx, from, to)
			if err != nil || state.Phase != "derived" {
				t.Fatalf("not selective: %q %v", state.Phase, err)
			}
			if _, err := f.db.AdvanceCacheMaintenance(ctx, "2024-06-20"); err != nil {
				t.Fatal(err)
			}
			f.legacyAckedPoint(t, date)
			if seen := f.run(t, nil); !reflect.DeepEqual(seen, allCachePhases) {
				t.Fatalf("returning binary ran %v, want a full restart", seen)
			}
			for _, phase := range allCachePhases[1:] {
				if !f.walked(phase, date) {
					t.Fatalf("%s was never walked by %s (units %v)", date, phase, f.units[phase])
				}
			}
		})
	}
}

// An older binary that already knows the seal acknowledges a repair under its
// own calculation identity. It must not carry the newer target's seal forward:
// the newer binary restarts fully and the repaired date ends with its values.
func TestSelectiveRunRestartsAfterAnOlderSealAwareBinaryAckedARepair(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	ctx := context.Background()
	defer withVersionBump(t, scoreBump)()
	f.restore(t, true)
	const date = "2024-06-03"
	state, err := f.db.BeginCacheMaintenance(ctx, state0From(t, f), state0To(t, f))
	if err != nil || state.Phase != "derived" {
		t.Fatalf("not selective: %q %v", state.Phase, err)
	}
	if _, err = f.db.AdvanceCacheMaintenance(ctx, "2024-06-20"); err != nil {
		t.Fatal(err)
	}
	var base string
	if err := f.db.pool.QueryRow(ctx, `SELECT readiness::text || '/' || score_version::text FROM _snap_daily_scores WHERE date = $1`, date).Scan(&base); err != nil {
		t.Fatal(err)
	}
	// The older binary: no score bump, so its identity differs from the target.
	cacheMaintenanceVersionsHook = nil
	if err := f.db.MarkCacheDirty(ctx, []string{date}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.pool.Exec(ctx, `UPDATE daily_scores SET readiness = 3, score_version = 2 WHERE date = $1`, date); err != nil {
		t.Fatal(err)
	}
	dirty, err := f.db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.CompleteCacheDirty(ctx, dirty); err != nil {
		t.Fatal(err)
	}
	cacheMaintenanceVersionsHook = scoreBump // the newer binary returns
	if seen := f.run(t, nil); !reflect.DeepEqual(seen, allCachePhases) {
		t.Fatalf("returning binary ran %v, want a full restart", seen)
	}
	var got string
	if err := f.db.pool.QueryRow(ctx, `SELECT readiness::text || '/' || score_version::text FROM daily_scores WHERE date = $1`, date).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != base {
		t.Fatalf("%s holds %s, want the new-code value %s", date, got, base)
	}
}

// The seal also names its writer: a seal written for another identity is not
// honoured even when generation and dirty digest still match.
func TestJournalSealFromAnotherWriterIsNotHonoured(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	startSelectiveAtChronic(t, ctx, db)
	doc, _ := readPhasesDoc(t, db)
	if doc.Selective == nil || doc.Selective.WriterIdentity != doc.Selective.TargetIdentity {
		t.Fatalf("seal not bound to its writer: %#v", doc.Selective)
	}
	doc.Selective.WriterIdentity = "someone-else"
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenancePhasesSettingKey, string(raw)); err != nil {
		t.Fatal(err)
	}
	state, err := db.alignCacheMaintenanceSelection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "aggregates" {
		t.Fatalf("foreign-writer seal honoured: phase %q", state.Phase)
	}
}

// An older seal-aware binary's journal writes leave the seal stale (journal level).
func TestJournalOlderSealAwareBinaryDoesNotRefreshTheSeal(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	startSelectiveAtChronic(t, ctx, db)
	newer := cacheMaintenanceVersionsHook
	cacheMaintenanceVersionsHook = nil
	if err := db.MarkCacheDirty(ctx, []string{"2024-01-04"}); err != nil {
		t.Fatal(err)
	}
	dirty, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteCacheDirty(ctx, dirty); err != nil {
		t.Fatal(err)
	}
	cacheMaintenanceVersionsHook = newer
	state, err := db.alignCacheMaintenanceSelection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "aggregates" || state.NextDate != jFrom {
		t.Fatalf("older writer kept the seal: %q %q", state.Phase, state.NextDate)
	}
}
