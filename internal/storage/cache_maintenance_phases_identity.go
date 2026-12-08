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
	CacheMaintenancePhaseChronic, CacheMaintenancePhaseDerived,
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
//	aggregates -> recovery    reads daily_scores sleep_* (recovery_stability_writer.go:77-81).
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
		CacheMaintenancePhaseDerived,
	},
	CacheMaintenancePhaseBaseline:  {CacheMaintenancePhaseSustained},
	CacheMaintenancePhaseSustained: {CacheMaintenancePhaseDerived},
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
		CacheMaintenancePhaseBaseline: componentHash("baseline\naggregates=" + v.Aggregates),
		// Auxiliary v2 (gated sustained days store NULL) is the sustained version.
		CacheMaintenancePhaseSustained: componentHash(fmt.Sprintf("sustained\nauxiliary=%d", v.Auxiliary)),
		CacheMaintenancePhaseRecovery:  componentHash(fmt.Sprintf("recovery\n%d:%d", v.Recovery[0], v.Recovery[1])),
		CacheMaintenancePhasePassive:   componentHash(fmt.Sprintf("passive\n%d:%d", v.Passive[0], v.Passive[1])),
		CacheMaintenancePhaseAcute:     componentHash(fmt.Sprintf("acute\n%d:%d", v.Acute[0], v.Acute[1])),
		CacheMaintenancePhaseChronic:   componentHash(fmt.Sprintf("chronic\n%d:%d", v.Chronic[0], v.Chronic[1])),
		// Auxiliary v3 is the readiness input order, so derived carries it too.
		CacheMaintenancePhaseDerived: componentHash(fmt.Sprintf("derived\nscore=%d\nenergy=%d\nauxiliary=%d", v.Score, v.Energy, v.Auxiliary)),
	}
}

// cachePhasesSelective is the persisted selection of one interrupted or running
// selective run. It is honoured only for the v1 target it names.
type cachePhasesSelective struct {
	TargetIdentity string   `json:"target_identity"`
	Phases         []string `json:"phases"`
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
		return nil // resume: the stored selection (if any) stays as it is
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
	}
	return nil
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

func advanceCacheMaintenancePhasesState(state *CacheMaintenanceState, phases *cachePhasesDoc, nextDate string) error {
	if err := advanceCacheMaintenanceState(state, nextDate); err != nil {
		return err
	}
	return skipUnselectedCachePhases(state, phases)
}

// finishCacheMaintenancePhasesState completes v1 and, in the same transaction,
// records the components of the identity just certified.
func finishCacheMaintenancePhasesState(state *CacheMaintenanceState, phases *cachePhasesDoc, versions cacheMaintenanceVersions) error {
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
	if err := update(tx, &state, &phases); err != nil {
		return CacheMaintenanceState{}, err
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
		raw, err := encodeCachePhasesDoc(phases)
		if err != nil {
			return CacheMaintenanceState{}, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, NOW()::TEXT)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
			cacheMaintenancePhasesSettingKey, raw); err != nil {
			return CacheMaintenanceState{}, fmt.Errorf("save cache maintenance phases: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("commit cache maintenance transaction: %w", err)
	}
	return cloneCacheMaintenanceState(state), nil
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
	_, err := s.withCacheMaintenancePhasesTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error {
		recordIdleCachePhases(*state, phases, versions)
		return nil
	})
	return err
}

// alignCacheMaintenanceSelection moves a resumed cursor past unselected phases.
func (s *DB) alignCacheMaintenanceSelection(ctx context.Context) (CacheMaintenanceState, error) {
	return s.withCacheMaintenancePhasesTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error {
		return skipUnselectedCachePhases(state, phases)
	})
}
