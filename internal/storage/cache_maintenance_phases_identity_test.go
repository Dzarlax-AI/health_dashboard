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
}{
	{"aggregates", func(v *cacheMaintenanceVersions) { v.Aggregates += "+" }, allCachePhases},
	{"score", func(v *cacheMaintenanceVersions) { v.Score++ }, []string{"derived"}},
	{"auxiliary", func(v *cacheMaintenanceVersions) { v.Auxiliary++ }, []string{"sustained", "derived"}},
	{"energy", func(v *cacheMaintenanceVersions) { v.Energy++ }, []string{"derived"}},
	{"recovery formula", func(v *cacheMaintenanceVersions) { v.Recovery[0]++ }, []string{"recovery", "chronic"}},
	{"recovery feature", func(v *cacheMaintenanceVersions) { v.Recovery[1]++ }, []string{"recovery", "chronic"}},
	{"passive formula", func(v *cacheMaintenanceVersions) { v.Passive[0]++ }, []string{"passive"}},
	{"passive feature", func(v *cacheMaintenanceVersions) { v.Passive[1]++ }, []string{"passive"}},
	{"acute formula", func(v *cacheMaintenanceVersions) { v.Acute[0]++ }, []string{"acute", "chronic"}},
	{"acute feature", func(v *cacheMaintenanceVersions) { v.Acute[1]++ }, []string{"acute", "chronic"}},
	{"chronic formula", func(v *cacheMaintenanceVersions) { v.Chronic[0]++ }, []string{"chronic"}},
	{"chronic feature", func(v *cacheMaintenanceVersions) { v.Chronic[1]++ }, []string{"chronic"}},
}

func TestCacheMaintenanceIdentityTextIsFrozen(t *testing.T) {
	// The identity of an unchanged tree must not move with this refactor, or
	// every tenant would recompute everything at the release.
	parts := fmt.Sprintf("aggregates=%s\nscore=%d\nauxiliary=%d\nenergy=%d\nrecovery_stability=%d:%d\npassive_efficiency=%d:%d\nacute_risk=%d:%d\nchronic_load=%d:%d",
		AggregateContractChecksum(), ScoreVersion, AuxiliaryCacheVersion, DefaultEnergyConfig().FormulaVersion,
		recoveryStabilityFormulaVersion, recoveryStabilityFeatureVersion,
		passiveEfficiencyFormulaVersion, passiveEfficiencyFeatureVersion,
		acuteRiskFormulaVersion, acuteRiskFeatureVersion,
		chronicLoadFormulaVersion, chronicLoadFeatureVersion)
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
		{[]string{"baseline"}, []string{"baseline", "sustained", "derived"}},
		{[]string{"sustained"}, []string{"sustained", "derived"}},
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
			if bumped.identity() == base.identity() {
				t.Fatal("identity did not change")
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
	if err := advanceCacheMaintenancePhasesState(&st, &doc, ""); err != nil {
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
	if selAfter, _ := readPhasesDoc(t, db); !reflect.DeepEqual(selBefore, selAfter) {
		t.Fatalf("sync changed the selection: %#v -> %#v", selBefore, selAfter)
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

const (
	fxFrom = "2024-05-01"
	fxTo   = "2024-08-20"
	fxTZ   = "Europe/Belgrade"
)

type phaseFixture struct {
	db        *DB
	baseRaw   string
	phasesRaw string
	baseOut   map[string][]string
}

// newPhaseFixture seeds a few months of inputs, runs the real maintenance
// once, and keeps the resulting journal rows and outputs as the common start.
func newPhaseFixture(t *testing.T) (*phaseFixture, func()) {
	t.Helper()
	db, cleanup := testDB(t)
	seedPhaseChunkFixture(t, db, fxFrom, fxTo)
	runFullMaintenance(t, db)
	f := &phaseFixture{db: db}
	f.baseRaw = readJournalRaw(t, db)
	if err := db.pool.QueryRow(context.Background(), `SELECT value FROM settings WHERE key=$1`, cacheMaintenancePhasesSettingKey).Scan(&f.phasesRaw); err != nil {
		t.Fatalf("the completed run wrote no phases document: %v", err)
	}
	f.baseOut = phaseOutputs(t, db)
	return f, cleanup
}

// reset puts the journal back to the completed base state (documents untouched
// when trusted=true, key removed otherwise) and the outputs to the base outputs
// by rerunning nothing: every arm leaves the outputs equal to the base ones
// unless a test tampered with them, and tamperers restore through a full run.
func (f *phaseFixture) reset(t *testing.T, trusted bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenanceSettingKey, f.baseRaw); err != nil {
		t.Fatal(err)
	}
	if trusted {
		if _, err := f.db.pool.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, cacheMaintenancePhasesSettingKey, f.phasesRaw); err != nil {
			t.Fatal(err)
		}
	} else if _, err := f.db.pool.Exec(ctx, `DELETE FROM settings WHERE key=$1`, cacheMaintenancePhasesSettingKey); err != nil {
		t.Fatal(err)
	}
}

// observePhases runs the maintenance and returns the phases whose units ran.
// midRun, when set, is called once after the first unit committed (outside its
// transaction, so the call may write the journal).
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
	maintenanceUnitObserver = func(phase, _, _ string) {
		if !repairing {
			seen[phase] = true
		}
	}
	maintenanceAggregateBeforeLock = func(_, _ string) { seen["aggregates"] = true }
	fired := false
	// Read right after the first unit commits, outside its transaction.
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

// TestSelectiveRunMatchesFullRecomputeForEverySingleVersionBump compares, for
// every one-version bump with a correction arriving between phases, the final
// cache contents of the selective run with those of a full recompute, and
// checks that only the intended phases ran.
func TestSelectiveRunMatchesFullRecomputeForEverySingleVersionBump(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	ctx := context.Background()
	for _, tc := range singleVersionBumps {
		t.Run(tc.name, func(t *testing.T) {
			defer withVersionBump(t, tc.bump)()
			correction := func() {
				if err := f.db.MarkCacheDirty(ctx, []string{"2024-07-03"}); err != nil {
					t.Error(err)
				}
			}
			f.reset(t, false)
			if seen := f.run(t, correction); !reflect.DeepEqual(seen, allCachePhases) {
				t.Fatalf("full arm ran %v", seen)
			}
			want := phaseOutputs(t, f.db)
			for _, tbl := range []string{"daily_scores", "target_snapshots", "energy_snapshots"} {
				if len(want[tbl]) == 0 {
					t.Fatalf("fixture too weak: %s is empty", tbl)
				}
			}
			f.reset(t, true)
			seen := f.run(t, correction)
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
			f.reset(t, true)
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
			// Leave the base outputs behind for the next case: a full run restores them.
			f.reset(t, false)
			f.run(t, nil)
		})
	}
}

var _ = errors.New
