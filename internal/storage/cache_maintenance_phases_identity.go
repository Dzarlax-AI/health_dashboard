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

	"github.com/jackc/pgx/v5"
)

// Per-phase cache-maintenance identity.
//
// The v1 journal row (_cache_maintenance_v1) keeps its exact schema: the
// released Go binaries decode it with DisallowUnknownFields and the dbt worker
// reads version and generation. The per-phase component hashes live in a
// separate settings key, written only inside the transaction that holds the v1
// row lock and performs the v1 transition it describes:
//
//	{version:1, completed_identity, components:{<phase>:<hash>},
//	 selective:{target_identity, phases:[...]}|null}
//
// Trust. The components describe the caches as they were when v1 last
// completed. They are trusted only when completed_identity equals the v1
// CompletedIdentity (a binary that does not know this key moves v1 on, which
// orphans the key) and, when a run starts, when no interrupted run is pending
// (a foreign target means some phases were partly rewritten by other code).
// Generation is never consulted: it grows on every sync. Corrupt, unknown or
// missing content is "untrusted" and never an error: the run is the full run.

const (
	cacheMaintenancePhasesSettingKey = "_cache_maintenance_phases_v1"
	cacheMaintenancePhasesVersion    = 1
)

// cacheMaintenancePhaseOrder is the runner's phase order (advanceCacheMaintenanceState).
var cacheMaintenancePhaseOrder = []string{
	CacheMaintenancePhaseAggregates, CacheMaintenancePhaseBaseline, CacheMaintenancePhaseSustained,
	CacheMaintenancePhaseRecovery, CacheMaintenancePhasePassive, CacheMaintenancePhaseAcute,
	CacheMaintenancePhaseChronic, CacheMaintenancePhaseDerived, CacheMaintenancePhaseGrid,
}

// cacheMaintenancePhaseConsumers is the producer -> direct consumer graph of
// the phases, derived from what each phase reads from tables another phase
// writes. A changed phase invalidates itself and the transitive closure of its
// consumers. Every edge, with the read that creates it:
//
//	aggregates -> baseline    baseline UPDATEs the daily_scores row the aggregate
//	                          phase creates and reads the sleep block it writes
//	                          (aggregates.go:248-257, baseline_hr_overnight.go:119).
//	aggregates -> sustained   sustained reads the sleep block for the awake window
//	                          and the hourly caches (aggregates.go:260-263).
//	aggregates -> recovery    reads daily_scores sleep_* where a date has no sleep day
//	                          (LoadSleepRows).
//	baseline -> recovery      baseline writes grid_sleep_days, the sleep Recovery reads
//	                          (LoadSleepRows).
//	aggregates -> acute       reads daily_scores hrv_avg, rhr_avg (acute_risk_writer.go:53-55).
//	aggregates -> derived     Energy reads daily_scores sleep_* and calories
//	                          (energy_compute.go:162-165, energy_bank_sql.go:20-26);
//	                          readiness reads the metric_points the aggregate
//	                          contract describes (briefing.go:1011-1034, sleep
//	                          cross-validation constants live in the contract checksum).
//	aggregates -> passive     passive reads metric_points directly
//	                          (passive_efficiency_writer.go:56). Kept conservative:
//	                          the aggregate contract covers the metric/units/source
//	                          policy it reads through.
//	aggregates -> chronic     chronic reads sleep architecture from the same source
//	                          rows (chronic_load_writer.go:246); conservative, and it
//	                          is also reached through recovery and acute.
//	baseline -> sustained     the hr_overnight channel baseline reads
//	                          daily_scores.baseline_hr_overnight
//	                          (personal_baseline.go:485-488, multi_channel_stress.go:16,
//	                          aggregates.go:260-263).
//	sustained -> derived      Energy reads sustained_hr_load and stress_flags
//	                          (energy_compute.go:164, energy_bank_sql.go:25).
//	aggregates -> grid        the measured layer reads hourly_metrics, the step and
//	                          heart-rate points and the night series that the
//	                          aggregate contract describes (grid_writer.go). The
//	                          grid reads no baseline or derived output.
//	sustained -> grid         the hourly energy (phase 2) runs the day bank on
//	                          daily_scores.sustained_hr_load and cuts the same HR
//	                          series (grid_energy.go).
//	recovery -> chronic       reads Recovery rolling_3d targets from target_snapshots
//	                          (chronic_load_writer.go:120-130, 238).
//	acute -> chronic          reads Acute event labels from target_snapshots
//	                          (chronic_load_writer.go:155-167, 242).
//
// passive has no consumer (nothing reads its snapshots), and no phase reads
// derived output. If a new phase read is added, add its edge here and to the
// graph table test.
var cacheMaintenancePhaseConsumers = map[string][]string{
	CacheMaintenancePhaseAggregates: {
		CacheMaintenancePhaseBaseline, CacheMaintenancePhaseSustained, CacheMaintenancePhaseRecovery,
		CacheMaintenancePhasePassive, CacheMaintenancePhaseAcute, CacheMaintenancePhaseChronic,
		CacheMaintenancePhaseDerived, CacheMaintenancePhaseGrid,
	},
	CacheMaintenancePhaseBaseline:  {CacheMaintenancePhaseSustained, CacheMaintenancePhaseRecovery},
	CacheMaintenancePhaseSustained: {CacheMaintenancePhaseDerived, CacheMaintenancePhaseGrid},
	CacheMaintenancePhaseRecovery:  {CacheMaintenancePhaseChronic},
	CacheMaintenancePhaseAcute:     {CacheMaintenancePhaseChronic},
}

// cacheMaintenancePhaseInvalidation returns the changed phases plus the
// transitive closure of their consumers, in runner order.
func cacheMaintenancePhaseInvalidation(changed map[string]bool) []string {
	set := map[string]bool{}
	var visit func(string)
	visit = func(p string) {
		if set[p] {
			return
		}
		set[p] = true
		for _, c := range cacheMaintenancePhaseConsumers[p] {
			visit(c)
		}
	}
	for p := range changed {
		visit(p)
	}
	var out []string
	for _, p := range cacheMaintenancePhaseOrder {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

func componentHash(parts string) string {
	sum := sha256.Sum256([]byte(parts))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// components hashes, per phase, only the versions that phase's own computation
// uses (the downstream closure is applied separately).
func (v cacheMaintenanceVersions) components() map[string]string {
	return map[string]string{
		CacheMaintenancePhaseAggregates: componentHash("aggregates=" + v.Aggregates),
		// No separate baseline version exists: it follows the aggregate contract.
		CacheMaintenancePhaseBaseline: componentHash("baseline\naggregates=" + v.Aggregates + baselineDeviceNightsIdentityText(v) + deviceNightsChangeText(v) + wakeWindowChangeText(v)),
		// Auxiliary v2 (gated sustained days store NULL) is the sustained version.
		// The Energy z-threshold feeds the sustained load (sustained_hr_load.go:278).
		CacheMaintenancePhaseSustained: componentHash(fmt.Sprintf("sustained\nauxiliary=%d\nz_threshold=%g", v.Auxiliary, v.SustainedZ) + wakeWindowChangeText(v)),
		CacheMaintenancePhaseRecovery:  componentHash(fmt.Sprintf("recovery\n%d:%d", v.Recovery[0], v.Recovery[1])),
		CacheMaintenancePhasePassive:   componentHash(fmt.Sprintf("passive\n%d:%d", v.Passive[0], v.Passive[1])),
		CacheMaintenancePhaseAcute:     componentHash(fmt.Sprintf("acute\n%d:%d", v.Acute[0], v.Acute[1])),
		CacheMaintenancePhaseChronic:   componentHash(fmt.Sprintf("chronic\n%d:%d", v.Chronic[0], v.Chronic[1])),
		// Auxiliary v3 is the readiness input order, so derived carries it too.
		CacheMaintenancePhaseDerived: componentHash(fmt.Sprintf("derived\nscore=%d\nenergy=%d\nauxiliary=%d", v.Score, v.Energy, v.Auxiliary)),
		// Phase 2 (rule 2) adds the hourly energy: it carries the energy formula and the
		// default coefficients it runs with (gridEnergyConfigText) and reads the
		// sustained load (edge sustained -> grid).
		CacheMaintenancePhaseGrid: componentHash(fmt.Sprintf("grid\nrule=%d", v.Grid) + gridEnergyIdentityText(v) + gridStressIdentityText(v) + gridReadinessIdentityText(v) + gridVerdictIdentityText(v) + gridSleepIdentityText(v) + gridGuidanceIdentityText(v) + gridInputsIdentityText(v) + gridNightsIdentityText(v) + gridConclusionIdentityText(v) + deviceNightsIdentityText(v) + deviceNightsChangeText(v) + gridLayersIdentityText(v)),
	}
}

// cachePhasesSelective is the persisted selection of one interrupted or running
// selective run. It is honoured only for the v1 target it names.
//
// The seal (SealedGeneration, SealedDirty) fingerprints the v1 row's writers:
// every journal write of this binary refreshes it in its own transaction, so a
// mismatch on resume means another binary (a rolled-back release) wrote to v1
// and may have rewritten dates the cursor already passed. A dirty entry
// acknowledged by such a binary leaves Generation alone, hence the digest of
// the dirty map next to it.
type cachePhasesSelective struct {
	TargetIdentity   string   `json:"target_identity"`
	Phases           []string `json:"phases"`
	SealedGeneration uint64   `json:"sealed_generation"`
	SealedDirty      string   `json:"sealed_dirty"`
	// WriterIdentity is the calculation identity of the binary that last
	// sealed the row. A seal is honoured only when it equals the target: an
	// older seal-aware binary must never carry a newer target's seal forward.
	WriterIdentity string `json:"writer_identity"`
}

func cacheDirtyDigest(st CacheMaintenanceState) string {
	dates := make([]string, 0, len(st.Dirty))
	for d := range st.Dirty {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	h := sha256.New()
	for _, d := range dates {
		fmt.Fprintf(h, "%s=%d\n", d, st.Dirty[d])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (sel *cachePhasesSelective) sealedAt(st CacheMaintenanceState) bool {
	return sel.SealedGeneration == st.Generation && sel.SealedDirty == cacheDirtyDigest(st)
}

func (sel *cachePhasesSelective) seal(st CacheMaintenanceState, writerIdentity string) {
	sel.SealedGeneration, sel.SealedDirty, sel.WriterIdentity = st.Generation, cacheDirtyDigest(st), writerIdentity
}

// mayReseal reports whether the running binary may move the seal along with
// its own write: only a binary that calculates the run's target does.
func mayReseal(st CacheMaintenanceState) bool {
	return st.TargetIdentity != "" && currentCacheMaintenanceVersions().identity() == st.TargetIdentity
}

// cachePhasesDoc is the value of _cache_maintenance_phases_v1.
type cachePhasesDoc struct {
	Version           int                   `json:"version"`
	CompletedIdentity string                `json:"completed_identity"`
	Components        map[string]string     `json:"components"`
	Selective         *cachePhasesSelective `json:"selective"`
}

func emptyCachePhasesDoc() cachePhasesDoc {
	return cachePhasesDoc{Version: cacheMaintenancePhasesVersion, Components: map[string]string{}}
}

func validCachePhase(p string) bool {
	for _, q := range cacheMaintenancePhaseOrder {
		if p == q {
			return true
		}
	}
	return false
}

func (d *cachePhasesDoc) validate() error {
	if d.Version != cacheMaintenancePhasesVersion {
		return fmt.Errorf("unsupported phases version %d", d.Version)
	}
	if d.Components == nil {
		d.Components = map[string]string{}
	}
	if n := len(d.Components); n != 0 {
		if n != len(cacheMaintenancePhaseOrder) {
			return errors.New("phases components are incomplete")
		}
		for _, p := range cacheMaintenancePhaseOrder {
			if d.Components[p] == "" {
				return fmt.Errorf("phases component %q missing", p)
			}
		}
	}
	if sel := d.Selective; sel != nil {
		if sel.TargetIdentity == "" || len(sel.Phases) == 0 {
			return errors.New("invalid selective run")
		}
		last := -1
		for _, p := range sel.Phases {
			idx := -1
			for i, q := range cacheMaintenancePhaseOrder {
				if p == q {
					idx = i
				}
			}
			if idx <= last {
				return fmt.Errorf("selective phase %q is unknown, repeated or out of order", p)
			}
			last = idx
		}
	}
	return nil
}

// decodeCachePhasesDoc is strict. Any failure yields ok=false: the caller
// treats the document as absent.
func decodeCachePhasesDoc(raw string) (cachePhasesDoc, bool) {
	var d cachePhasesDoc
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return emptyCachePhasesDoc(), false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return emptyCachePhasesDoc(), false
	}
	if err := d.validate(); err != nil {
		return emptyCachePhasesDoc(), false
	}
	return d, true
}

func encodeCachePhasesDoc(d cachePhasesDoc) (string, error) {
	if err := d.validate(); err != nil {
		return "", err
	}
	b, err := json.Marshal(d)
	return string(b), err
}

// trusted reports whether the components describe the caches v1 certified.
func (d cachePhasesDoc) trusted(v1 CacheMaintenanceState) bool {
	return len(d.Components) == len(cacheMaintenancePhaseOrder) &&
		d.CompletedIdentity != "" && d.CompletedIdentity == v1.CompletedIdentity
}

// selectionHonoured reports whether the persisted selection applies to the
// state's current target; otherwise every phase runs.
func (d cachePhasesDoc) selectionHonoured(v1 CacheMaintenanceState) bool {
	return d.Selective != nil && v1.TargetIdentity != "" && d.Selective.TargetIdentity == v1.TargetIdentity
}

func (d cachePhasesDoc) phaseSelected(v1 CacheMaintenanceState, phase string) bool {
	if !d.selectionHonoured(v1) {
		return true
	}
	for _, p := range d.Selective.Phases {
		if p == phase {
			return true
		}
	}
	return false
}

// selectCachePhases returns the phases a bump from the stored components to
// the current ones must recompute (changed plus downstream), nil when the
// stored components are unusable or nothing differs.
func selectCachePhases(stored, current map[string]string) []string {
	if len(stored) != len(cacheMaintenancePhaseOrder) {
		return nil
	}
	changed := map[string]bool{}
	for _, p := range cacheMaintenancePhaseOrder {
		if stored[p] != current[p] {
			changed[p] = true
		}
	}
	return cacheMaintenancePhaseInvalidation(changed)
}

// beginCacheMaintenancePhasesState is beginCacheMaintenanceState with the
// per-phase selection: v1 gets the same target and full date range as a full
// run; only its first phase may differ.
func beginCacheMaintenancePhasesState(state *CacheMaintenanceState, phases *cachePhasesDoc, versions cacheMaintenanceVersions, fromDate, toDate string) error {
	identity := versions.identity()
	if state.TargetIdentity == identity {
		_, err := reconcileCacheSelection(state, phases, versions, func() (string, string, error) { return fromDate, toDate, nil })
		return err
	}
	if state.TargetIdentity == "" && state.CompletedIdentity == identity {
		return nil
	}
	var selected []string
	if state.TargetIdentity == "" && phases.trusted(*state) {
		selected = selectCachePhases(phases.Components, versions.components())
	}
	if err := beginCacheMaintenanceState(state, identity, fromDate, toDate); err != nil {
		return err
	}
	phases.Selective = nil
	if len(selected) > 0 && len(selected) < len(cacheMaintenancePhaseOrder) {
		state.Phase = selected[0]
		phases.Selective = &cachePhasesSelective{TargetIdentity: identity, Phases: selected}
		phases.Selective.seal(*state, identity)
	}
	return nil
}

// selectionUsable reports whether the saved selection may still be trusted for
// the state's cursor. All of these must hold, otherwise phases it skipped could
// be certified without having been recomputed:
//
//	(a) the components are still those of the identity v1 certifies (the base
//	    the selection was computed from);
//	(b) the selection equals the closure of the base-vs-current component diff,
//	    recomputed now;
//	(c) the cursor phase is selected or complete;
//	(d) the seal matches and was written by a binary calculating the target:
//	    no other binary wrote the v1 row since.
func selectionUsable(st CacheMaintenanceState, d cachePhasesDoc, versions cacheMaintenanceVersions) bool {
	sel := d.Selective
	if sel == nil || sel.TargetIdentity != st.TargetIdentity || !d.trusted(st) {
		return false
	}
	if !reflect.DeepEqual(sel.Phases, selectCachePhases(d.Components, versions.components())) {
		return false
	}
	if st.Phase != CacheMaintenancePhaseComplete && !d.phaseSelected(st, st.Phase) {
		return false
	}
	return sel.WriterIdentity == st.TargetIdentity && sel.sealedAt(st)
}

// reconcileCacheSelection validates a saved selection against the journal.
// A selection naming another target is stale and ignored (the cursor then
// belongs to a full run). A selection that fails selectionUsable restarts a
// full run from aggregates over fresh maintenance bounds (bounds returns the
// range a new begin would take: an acknowledged correction outside the
// interrupted range must be walked too). Otherwise the cursor moves past
// unselected phases. It reports whether it restarted.
func reconcileCacheSelection(state *CacheMaintenanceState, phases *cachePhasesDoc, versions cacheMaintenanceVersions, bounds func() (from, to string, err error)) (bool, error) {
	if state.TargetIdentity == "" || phases.Selective == nil {
		return false, nil
	}
	if phases.Selective.TargetIdentity != state.TargetIdentity {
		phases.Selective = nil
		return false, nil
	}
	if !selectionUsable(*state, *phases, versions) {
		from, to, err := bounds()
		if err != nil {
			return false, err
		}
		phases.Selective = nil
		state.Phase = CacheMaintenancePhaseAggregates
		if from != "" && to != "" {
			state.FromDate, state.EndDate = from, to
		}
		state.NextDate = state.FromDate
		if state.ForegroundDates == nil {
			state.ForegroundDates = make(map[string]bool)
		}
		for date := range state.Dirty {
			state.ForegroundDates[date] = true
		}
		return true, nil
	}
	return false, skipUnselectedCachePhases(state, phases)
}

// skipUnselectedCachePhases moves the cursor past phases the persisted
// selection leaves out. It is a no-op for full runs.
func skipUnselectedCachePhases(state *CacheMaintenanceState, phases *cachePhasesDoc) error {
	for state.TargetIdentity != "" && state.Phase != CacheMaintenancePhaseComplete && !phases.phaseSelected(*state, state.Phase) {
		if state.NextDate == "" {
			return errors.New("active cache maintenance phase has no cursor")
		}
		if err := advanceCacheMaintenanceState(state, ""); err != nil {
			return err
		}
	}
	return nil
}

// advanceCacheMaintenancePhasesState advances the cursor. A selection that is
// no longer usable restarts the full run instead (the cursor does not advance).
func advanceCacheMaintenancePhasesState(state *CacheMaintenanceState, phases *cachePhasesDoc, versions cacheMaintenanceVersions, nextDate string, bounds func() (string, string, error)) error {
	restarted, err := reconcileCacheSelection(state, phases, versions, bounds)
	if err != nil || restarted {
		return err
	}
	if err := advanceCacheMaintenanceState(state, nextDate); err != nil {
		return err
	}
	return skipUnselectedCachePhases(state, phases)
}

var errCacheSelectionInvalidated = errors.New("cache maintenance selection was invalidated by another writer; the next run restarts every phase")

// finishCacheMaintenancePhasesState completes v1 and, in the same transaction,
// records the components of the identity just certified. A selective run whose
// selection is no longer usable is not certified.
func finishCacheMaintenancePhasesState(state *CacheMaintenanceState, phases *cachePhasesDoc, versions cacheMaintenanceVersions) error {
	if phases.Selective != nil && phases.Selective.TargetIdentity == state.TargetIdentity && !selectionUsable(*state, *phases, versions) {
		return errCacheSelectionInvalidated
	}
	target := state.TargetIdentity
	if err := finishCacheMaintenanceState(state); err != nil {
		return err
	}
	phases.CompletedIdentity = state.CompletedIdentity
	phases.Selective = nil
	if target == versions.identity() {
		phases.Components = versions.components()
	} else {
		phases.Components = map[string]string{} // not the running code: certify nothing per phase
	}
	return nil
}

// recordIdleCachePhases writes the components when v1 already certifies the
// running identity but no trusted components exist (a journal completed by a
// binary that does not know this key). The identity hashes exactly the
// versions the components are built from, so they are correct for it.
func recordIdleCachePhases(state CacheMaintenanceState, phases *cachePhasesDoc, versions cacheMaintenanceVersions) {
	if state.TargetIdentity != "" || state.CompletedIdentity == "" || state.CompletedIdentity != versions.identity() || phases.trusted(state) {
		return
	}
	phases.CompletedIdentity = state.CompletedIdentity
	phases.Components = versions.components()
	phases.Selective = nil
}

type cachePhasesUpdate func(tx pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error

// withCacheMaintenancePhasesTx is withCacheMaintenanceTx for the journal
// transitions that also move the per-phase document. Both rows change in one
// transaction under the v1 row lock.
func (s *DB) withCacheMaintenancePhasesTx(ctx context.Context, update cachePhasesUpdate) (CacheMaintenanceState, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("begin cache maintenance transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	state, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return CacheMaintenanceState{}, err
	}
	phases, stored, err := loadCachePhasesDoc(ctx, tx)
	if err != nil {
		return CacheMaintenanceState{}, err
	}
	beforeState, err := encodeCacheMaintenanceState(state)
	if err != nil {
		return CacheMaintenanceState{}, err
	}
	beforePhases := cloneCachePhasesDoc(phases)
	consistent := phases.Selective != nil && phases.Selective.sealedAt(state)
	if err := update(tx, &state, &phases); err != nil {
		return CacheMaintenanceState{}, err
	}
	if consistent && phases.Selective != nil && phases.Selective.TargetIdentity == beforePhases.Selective.TargetIdentity && mayReseal(state) {
		phases.Selective.seal(state, currentCacheMaintenanceVersions().identity()) // own transition keeps the seal
	}
	afterState, err := encodeCacheMaintenanceState(state)
	if err != nil {
		return CacheMaintenanceState{}, err
	}
	if afterState != beforeState {
		if err := saveCacheMaintenanceRow(ctx, tx, state); err != nil {
			return CacheMaintenanceState{}, err
		}
	}
	if !reflect.DeepEqual(beforePhases, phases) || (!stored && !reflect.DeepEqual(phases, emptyCachePhasesDoc())) {
		if err := saveCachePhasesDoc(ctx, tx, phases); err != nil {
			return CacheMaintenanceState{}, err
		}
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("commit cache maintenance transaction: %w", err)
	}
	return cloneCacheMaintenanceState(state), nil
}

func saveCachePhasesDoc(ctx context.Context, tx pgx.Tx, doc cachePhasesDoc) error {
	raw, err := encodeCachePhasesDoc(doc)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, NOW()::TEXT)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
		cacheMaintenancePhasesSettingKey, raw); err != nil {
		return fmt.Errorf("save cache maintenance phases: %w", err)
	}
	return nil
}

// refreshSelectionSeal is called by saveCacheMaintenanceRow, the only writer of
// the v1 row, before it overwrites it. If a selective run is active and the
// stored row is still the one the seal describes, the write is this binary's
// own (a sync's dirty mark, an acknowledgement, a foreground marker) and the
// seal moves to the new row in the same transaction. A row that no longer
// matches the seal was written by someone else: the seal stays stale.
func refreshSelectionSeal(ctx context.Context, tx pgx.Tx, next CacheMaintenanceState) error {
	var oldRaw string
	var phasesRaw *string
	err := tx.QueryRow(ctx, `SELECT v.value, p.value FROM settings v LEFT JOIN settings p ON p.key = $2 WHERE v.key = $1`,
		cacheMaintenanceSettingKey, cacheMaintenancePhasesSettingKey).Scan(&oldRaw, &phasesRaw)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && phasesRaw == nil) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read cache maintenance seal: %w", err)
	}
	doc, ok := decodeCachePhasesDoc(*phasesRaw)
	if !ok || doc.Selective == nil {
		return nil
	}
	old, err := decodeCacheMaintenanceState(oldRaw)
	// Only a binary calculating the run's target may carry the seal forward;
	// any other writer leaves it stale so the next resume restarts fully.
	if err != nil || !doc.Selective.sealedAt(old) || doc.Selective.sealedAt(next) || !mayReseal(old) {
		return nil
	}
	doc.Selective.seal(next, currentCacheMaintenanceVersions().identity())
	return saveCachePhasesDoc(ctx, tx, doc)
}

func cloneCachePhasesDoc(d cachePhasesDoc) cachePhasesDoc {
	out := d
	out.Components = make(map[string]string, len(d.Components))
	for k, v := range d.Components {
		out.Components[k] = v
	}
	if d.Selective != nil {
		sel := *d.Selective
		sel.Phases = append([]string(nil), d.Selective.Phases...)
		out.Selective = &sel
	}
	return out
}

// loadCachePhasesDoc reads the phases document inside a transaction that holds
// the v1 row lock. A missing, corrupt or unknown document is the empty one
// (stored=false only when the row is absent); only SQL failures are errors.
func loadCachePhasesDoc(ctx context.Context, tx pgx.Tx) (doc cachePhasesDoc, stored bool, err error) {
	var raw string
	err = tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, cacheMaintenancePhasesSettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return emptyCachePhasesDoc(), false, nil
	}
	if err != nil {
		return cachePhasesDoc{}, false, fmt.Errorf("read cache maintenance phases: %w", err)
	}
	d, _ := decodeCachePhasesDoc(raw) // corrupt: the empty document, silently untrusted
	return d, true, nil
}

// recordIdleCacheMaintenancePhases backfills the components of an already
// certified identity (see recordIdleCachePhases). It writes nothing when they
// are already there.
func (s *DB) recordIdleCacheMaintenancePhases(ctx context.Context) error {
	versions := currentCacheMaintenanceVersions()
	_, err := s.withCacheMaintenancePhasesTx(ctx, func(tx pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error {
		recordIdleCachePhases(*state, phases, versions)
		return recordGridLayers(ctx, tx, *state, *phases, versions)
	})
	return err
}

// alignCacheMaintenanceSelection validates a resumed selection (restarting the full
// run when it is no longer usable) and moves the cursor past unselected phases.
func (s *DB) alignCacheMaintenanceSelection(ctx context.Context) (CacheMaintenanceState, error) {
	versions := currentCacheMaintenanceVersions()
	return s.withCacheMaintenancePhasesTx(ctx, func(tx pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error {
		_, err := reconcileCacheSelection(state, phases, versions, txCacheBounds(ctx, tx))
		return err
	})
}

// txCacheBounds returns the bounds a new begin would take, read inside the
// journal transaction. An empty source keeps the stored range (from is "").
func txCacheBounds(ctx context.Context, tx pgx.Tx) func() (string, string, error) {
	return func() (string, string, error) {
		from, to, empty, err := cacheMaintenanceDateRange(ctx, tx)
		if err != nil || empty {
			return "", "", err
		}
		return from, to, nil
	}
}
