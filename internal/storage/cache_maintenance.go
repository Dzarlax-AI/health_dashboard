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
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

const cacheMaintenanceSettingKey = "_cache_maintenance_v1"

// AuxiliaryCacheVersion covers historical cache calculations not included in
// AggregateContractChecksum or ScoreVersion. Bump it when their semantics
// change.
//
// v2: gated (stale/accruing) sustained_hr_load days store NULL, not 0.
// v3: the readiness source series (HRV/RHR averages and sleep sums in
// readinessSourceMaps) aggregate in a deterministic qty order. REAL sums are
// order dependent, so rounded sleep totals, and with them the readiness input
// hashes and receipts, can differ from what unordered aggregation stored.
// v4: the stress flags (rhr_shift, hrv_drop inputs) read the night series (science audit 4.A), so the
// stored stress_flags and sustained_hr_load recompute. The same release raises the hrv_drop flag threshold to
// 2.0 (stress formula 3); v4 is unreleased, so no further bump is needed.
// v5: stress formula 4 stores sustained_hr_load per scored hour on a 15-hour scale (science audit 5), and
// the illness evidence the readiness history embeds uses date baselines (illness_channels_v2) and a
// personal load threshold (illness_hr_load_v2): the stored loads, flags and history receipts recompute.
// v6: the hour heart-rate estimate is the median of 5-minute bucket medians instead of 5-minute minima
// (science audit 4.D, independent of the sampling rate), in the live series, the hr_awake baseline and both
// range writers: the stored sustained_hr_load, stress flags and the history receipts that embed them recompute.
const AuxiliaryCacheVersion = 6

const cacheMaintenanceJournalVersion = 1

const (
	CacheMaintenancePhaseAggregates = "aggregates"
	CacheMaintenancePhaseBaseline   = "baseline"
	CacheMaintenancePhaseSustained  = "sustained"
	CacheMaintenancePhaseRecovery   = "recovery"
	CacheMaintenancePhasePassive    = "passive"
	CacheMaintenancePhaseAcute      = "acute"
	CacheMaintenancePhaseChronic    = "chronic"
	CacheMaintenancePhaseDerived    = "derived"
	CacheMaintenancePhaseGrid       = "grid"
	CacheMaintenancePhaseComplete   = "complete"
)

// CacheMaintenanceState is the durable, tenant-local checkpoint for bounded
// cache recovery. Dirty maps store the generation captured by each date;
// ForegroundDates prevents a later legacy background stage from overwriting a
// live foreground result during the current recovery generation.
type CacheMaintenanceState struct {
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

// CacheMaintenanceIdentity identifies the code contracts that determine
// historical aggregate and score cache contents.
func CacheMaintenanceIdentity() string {
	return currentCacheMaintenanceVersions().identity()
}

// cacheMaintenanceIdentityFor builds the identity for a given auxiliary version
// (tests compare it with the previous version's identity).
func cacheMaintenanceIdentityFor(auxiliary int) string {
	v := currentCacheMaintenanceVersions()
	v.Auxiliary = auxiliary
	return v.identity()
}

// cacheMaintenanceVersions is every code version the identity hashes. The
// per-phase component hashes (cache_maintenance_phases_identity.go) are built
// from the same fields, so the identity and the components cannot disagree
// about what a version is.
type cacheMaintenanceVersions struct {
	Aggregates string
	// SustainedZ is the Energy z-threshold the sustained load reads. It is not
	// part of the identity text (that stays byte-identical); only the sustained
	// component hashes it.
	SustainedZ float64
	Score      int
	Auxiliary  int
	Energy     int
	Recovery   [2]int // formula, feature
	Passive    [2]int
	Acute      [2]int
	Chronic    [2]int
	// Grid is the rule version of the unified time grid (grid_*.sql macros).
	Grid int
	// GridLayers are the rules of the single grid layers and DeviceNights those
	// of the device nights (grid_layers.go). They enter the identity only once
	// they differ from the set frozen at grid rule 16.
	GridLayers   gridLayerRuleSet
	DeviceNights string
	// WakeWindow is the rule of a date's wake and onset (wakeWindowRuleVersion).
	// Rule 1 adds no text to the identity.
	WakeWindow int
}

// wakeWindowChangeText is what a changed wake window rule adds to the
// identity and to the phases that read it: baseline and sustained. The grid
// follows sustained.
func wakeWindowChangeText(v cacheMaintenanceVersions) string {
	if v.WakeWindow <= 1 {
		return ""
	}
	return fmt.Sprintf("\nwake_window=%d", v.WakeWindow)
}

// cacheMaintenanceVersionsHook lets a test bump one version without editing a
// constant. It is nil in production.
var cacheMaintenanceVersionsHook func(*cacheMaintenanceVersions)

func currentCacheMaintenanceVersions() cacheMaintenanceVersions {
	v := cacheMaintenanceVersions{
		Aggregates: AggregateContractChecksum(),
		SustainedZ: DefaultEnergyConfig().ZThreshold,
		Score:      ScoreVersion,
		Auxiliary:  AuxiliaryCacheVersion,
		Energy:     DefaultEnergyConfig().FormulaVersion,
		Recovery:   [2]int{recoveryStabilityFormulaVersion, recoveryStabilityFeatureVersion},
		Passive:    [2]int{passiveEfficiencyFormulaVersion, passiveEfficiencyFeatureVersion},
		Acute:      [2]int{acuteRiskFormulaVersion, acuteRiskFeatureVersion},
		Chronic:    [2]int{chronicLoadFormulaVersion, chronicLoadFeatureVersion},
		Grid:       gridRuleVersion,

		GridLayers:   currentGridLayerRules(),
		DeviceNights: currentDeviceNightRules(),
		WakeWindow:   wakeWindowRuleVersion,
	}
	if cacheMaintenanceVersionsHook != nil {
		cacheMaintenanceVersionsHook(&v)
	}
	return v
}

// identity is the hash the journal stores. Its input text is frozen: changing
// it would force a full recompute on every tenant at the next release. The grid
// layer rules add text only once one of them changes.
func (v cacheMaintenanceVersions) identity() string {
	parts := fmt.Sprintf("aggregates=%s\nscore=%d\nauxiliary=%d\nenergy=%d\nrecovery_stability=%d:%d\npassive_efficiency=%d:%d\nacute_risk=%d:%d\nchronic_load=%d:%d\ngrid=%d",
		v.Aggregates, v.Score, v.Auxiliary, v.Energy,
		v.Recovery[0], v.Recovery[1],
		v.Passive[0], v.Passive[1],
		v.Acute[0], v.Acute[1],
		v.Chronic[0], v.Chronic[1], v.Grid)
	parts += deviceNightsChangeText(v) + gridLayersIdentityText(v) + wakeWindowChangeText(v)
	sum := sha256.Sum256([]byte(parts))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func emptyCacheMaintenanceState() CacheMaintenanceState {
	return CacheMaintenanceState{
		Version:         cacheMaintenanceJournalVersion,
		Dirty:           make(map[string]uint64),
		ForegroundDates: make(map[string]bool),
	}
}

func cloneCacheMaintenanceState(state CacheMaintenanceState) CacheMaintenanceState {
	out := state
	out.Dirty = make(map[string]uint64, len(state.Dirty))
	for date, generation := range state.Dirty {
		out.Dirty[date] = generation
	}
	out.ForegroundDates = make(map[string]bool, len(state.ForegroundDates))
	for date, foreground := range state.ForegroundDates {
		out.ForegroundDates[date] = foreground
	}
	return out
}

func validateCacheDate(date string) error {
	parsed, err := time.Parse("2006-01-02", date)
	if err != nil || parsed.Format("2006-01-02") != date {
		return fmt.Errorf("invalid cache maintenance date %q", date)
	}
	return nil
}

func normalizeCacheMaintenanceState(state *CacheMaintenanceState) error {
	if state.Version != cacheMaintenanceJournalVersion {
		return fmt.Errorf("unsupported cache maintenance journal version %d", state.Version)
	}
	if state.Dirty == nil {
		state.Dirty = make(map[string]uint64)
	}
	if state.ForegroundDates == nil {
		state.ForegroundDates = make(map[string]bool)
	}
	if state.TargetIdentity == "" {
		if state.Phase != "" || state.FromDate != "" || state.NextDate != "" || state.EndDate != "" {
			return errors.New("cache maintenance cursor exists without a target identity")
		}
	} else {
		switch state.Phase {
		case CacheMaintenancePhaseAggregates, CacheMaintenancePhaseBaseline, CacheMaintenancePhaseSustained, CacheMaintenancePhaseRecovery, CacheMaintenancePhasePassive, CacheMaintenancePhaseAcute, CacheMaintenancePhaseChronic, CacheMaintenancePhaseDerived, CacheMaintenancePhaseGrid, CacheMaintenancePhaseComplete:
		default:
			return fmt.Errorf("invalid cache maintenance phase %q", state.Phase)
		}
		if err := validateCacheDate(state.FromDate); err != nil {
			return fmt.Errorf("invalid cache maintenance from date: %w", err)
		}
		if err := validateCacheDate(state.EndDate); err != nil {
			return fmt.Errorf("invalid cache maintenance end date: %w", err)
		}
		if state.FromDate > state.EndDate {
			return errors.New("cache maintenance from date is after end date")
		}
		if state.Phase == CacheMaintenancePhaseComplete {
			if state.NextDate != "" {
				return errors.New("complete cache maintenance phase has a cursor")
			}
		} else if state.NextDate != "" {
			if err := validateCacheDate(state.NextDate); err != nil {
				return fmt.Errorf("invalid cache maintenance next date: %w", err)
			}
			if state.NextDate > state.EndDate {
				return errors.New("cache maintenance next date is after end date")
			}
		}
	}
	for date, generation := range state.Dirty {
		if err := validateCacheDate(date); err != nil {
			return err
		}
		if generation == 0 || generation > state.Generation {
			return fmt.Errorf("invalid dirty generation %d for %s", generation, date)
		}
	}
	for date, foreground := range state.ForegroundDates {
		if err := validateCacheDate(date); err != nil {
			return err
		}
		if !foreground {
			return fmt.Errorf("false foreground marker for %s", date)
		}
	}
	return nil
}

func decodeCacheMaintenanceState(raw string) (CacheMaintenanceState, error) {
	var state CacheMaintenanceState
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("decode cache maintenance journal: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		if err == nil {
			return CacheMaintenanceState{}, errors.New("cache maintenance journal contains multiple JSON values")
		}
		return CacheMaintenanceState{}, fmt.Errorf("decode cache maintenance journal trailing data: %w", err)
	}
	if err := normalizeCacheMaintenanceState(&state); err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("invalid cache maintenance journal: %w", err)
	}
	return state, nil
}

func encodeCacheMaintenanceState(state CacheMaintenanceState) (string, error) {
	if err := normalizeCacheMaintenanceState(&state); err != nil {
		return "", err
	}
	b, err := json.Marshal(state)
	if err != nil {
		return "", fmt.Errorf("encode cache maintenance journal: %w", err)
	}
	return string(b), nil
}

// lockCacheMaintenanceRow inserts the empty journal if needed, then locks and
// strictly decodes it in the caller's transaction. All journal mutations use
// this row lock so concurrent ingestion and recovery updates cannot lose a
// generation.
func lockCacheMaintenanceRow(ctx context.Context, tx pgx.Tx) (CacheMaintenanceState, error) {
	initial, err := json.Marshal(emptyCacheMaintenanceState())
	if err != nil {
		return CacheMaintenanceState{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO settings (key, value, updated_at)
		VALUES ($1, $2, NOW()::TEXT)
		ON CONFLICT (key) DO NOTHING`, cacheMaintenanceSettingKey, string(initial)); err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("initialize cache maintenance journal: %w", err)
	}
	var raw string
	if err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1 FOR UPDATE`, cacheMaintenanceSettingKey).Scan(&raw); err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("lock cache maintenance journal: %w", err)
	}
	state, err := decodeCacheMaintenanceState(raw)
	if err != nil {
		return CacheMaintenanceState{}, err
	}
	if settleImplausibleCacheState(&state) {
		if err := saveCacheMaintenanceRow(ctx, tx, state); err != nil {
			return CacheMaintenanceState{}, err
		}
	}
	return state, nil
}

func saveCacheMaintenanceRow(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState) error {
	raw, err := encodeCacheMaintenanceState(state)
	if err != nil {
		return err
	}
	// Every write of this binary keeps an active selective run's seal current.
	if err := refreshSelectionSeal(ctx, tx, state); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE settings SET value = $2, updated_at = NOW()::TEXT WHERE key = $1`, cacheMaintenanceSettingKey, raw); err != nil {
		return fmt.Errorf("save cache maintenance journal: %w", err)
	}
	return nil
}

func (s *DB) withCacheMaintenanceTx(ctx context.Context, update func(pgx.Tx, *CacheMaintenanceState) error) (CacheMaintenanceState, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("begin cache maintenance transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	state, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return CacheMaintenanceState{}, err
	}
	if update != nil {
		before, err := encodeCacheMaintenanceState(state)
		if err != nil {
			return CacheMaintenanceState{}, err
		}
		if err := update(tx, &state); err != nil {
			return CacheMaintenanceState{}, err
		}
		// An update that changed nothing writes nothing, so idle runs leave the
		// journal row (and its updated_at) untouched.
		after, err := encodeCacheMaintenanceState(state)
		if err != nil {
			return CacheMaintenanceState{}, err
		}
		if after != before {
			if err := saveCacheMaintenanceRow(ctx, tx, state); err != nil {
				return CacheMaintenanceState{}, err
			}
		}
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		return CacheMaintenanceState{}, fmt.Errorf("commit cache maintenance transaction: %w", err)
	}
	return cloneCacheMaintenanceState(state), nil
}

// LoadCacheMaintenance returns a normalized state and initializes the journal
// row on first use. Corrupt or incompatible stored JSON is an error.
func (s *DB) LoadCacheMaintenance(ctx context.Context) (CacheMaintenanceState, error) {
	return s.withCacheMaintenanceTx(ctx, nil)
}

// BeginCacheMaintenance resumes a same-identity cursor, avoids work when that
// identity is already complete, and starts a full inclusive range otherwise.
// Existing dirty-only work does not trigger a historical range.
func (s *DB) BeginCacheMaintenance(ctx context.Context, fromDate, toDate string) (CacheMaintenanceState, error) {
	if err := validateCacheDate(fromDate); err != nil {
		return CacheMaintenanceState{}, err
	}
	if err := validateCacheDate(toDate); err != nil {
		return CacheMaintenanceState{}, err
	}
	if fromDate > toDate {
		return CacheMaintenanceState{}, errors.New("cache maintenance range starts after it ends")
	}
	versions := currentCacheMaintenanceVersions()
	return s.withCacheMaintenancePhasesTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error {
		return beginCacheMaintenancePhasesState(state, phases, versions, fromDate, toDate)
	})
}

func beginCacheMaintenanceState(state *CacheMaintenanceState, identity, fromDate, toDate string) error {
	if state.TargetIdentity == identity || (state.TargetIdentity == "" && state.CompletedIdentity == identity) {
		return nil
	}
	state.TargetIdentity = identity
	state.Phase = CacheMaintenancePhaseAggregates
	state.FromDate = fromDate
	state.NextDate = fromDate
	state.EndDate = toDate
	state.ForegroundDates = make(map[string]bool, len(state.Dirty))
	for date := range state.Dirty {
		state.ForegroundDates[date] = true
	}
	return nil
}

func normalizeDirtyDates(dates []string) ([]string, error) {
	uniq := make(map[string]struct{}, len(dates))
	for _, date := range dates {
		if err := validateCacheDate(date); err != nil {
			return nil, err
		}
		uniq[date] = struct{}{}
	}
	out := make([]string, 0, len(uniq))
	for date := range uniq {
		out = append(out, date)
	}
	sort.Strings(out)
	return out, nil
}

// plausibleCacheDates drops dates before EarliestPlausibleHealthDate so an
// epoch-zero correction never becomes a dirty obligation.
func plausibleCacheDates(dates []string) []string {
	out := dates[:0:0]
	for _, date := range dates {
		if !IsBeforeEarliestPlausibleHealthDate(date) {
			out = append(out, date)
		}
	}
	return out
}

// settleImplausibleCacheState removes obligations dated before
// EarliestPlausibleHealthDate and clamps a saved range or cursor up to it, so a
// journal written before the guard cannot restart repair phases from 1970. The
// phase and any outstanding work at or after the cutoff are kept. It reports
// whether the state changed.
func settleImplausibleCacheState(state *CacheMaintenanceState) bool {
	changed := false
	for date := range state.Dirty {
		if IsBeforeEarliestPlausibleHealthDate(date) {
			delete(state.Dirty, date)
			changed = true
		}
	}
	for date := range state.ForegroundDates {
		if IsBeforeEarliestPlausibleHealthDate(date) {
			delete(state.ForegroundDates, date)
			changed = true
		}
	}
	if state.TargetIdentity == "" {
		return changed
	}
	clamp := func(date *string) {
		if *date != "" && IsBeforeEarliestPlausibleHealthDate(*date) {
			*date = EarliestPlausibleHealthDate
			changed = true
		}
	}
	clamp(&state.FromDate)
	clamp(&state.EndDate)
	if state.Phase != CacheMaintenancePhaseComplete {
		clamp(&state.NextDate)
	}
	return changed
}

func markCacheDirtyState(state *CacheMaintenanceState, dates []string) error {
	dates = plausibleCacheDates(dates)
	if len(dates) == 0 {
		return nil
	}
	if state.Generation == ^uint64(0) {
		return errors.New("cache maintenance generation overflow")
	}
	state.Generation++
	for _, date := range dates {
		state.Dirty[date] = state.Generation
		if state.TargetIdentity != "" {
			state.ForegroundDates[date] = true
		}
	}
	return nil
}

// MarkCacheDirty records foreground dates before their cache writes begin.
func (s *DB) MarkCacheDirty(ctx context.Context, dates []string) error {
	dates, err := normalizeDirtyDates(dates)
	if err != nil {
		return err
	}
	_, err = s.withCacheMaintenanceTx(ctx, func(tx pgx.Tx, state *CacheMaintenanceState) error {
		return markAggregateDatesDirty(ctx, tx, state, dates)
	})
	return err
}

// MarkCacheDirtyTx records dates in a caller-owned transaction, allowing an
// import's source mutation and its recovery marker to commit atomically.
func (s *DB) MarkCacheDirtyTx(ctx context.Context, tx pgx.Tx, dates []string) error {
	return s.markCacheDirtyWithHRVRepairsTx(ctx, tx, dates, nil)
}

// CaptureCacheDirty snapshots generations for selected dates. An empty date
// slice captures every currently dirty date.
func (s *DB) CaptureCacheDirty(ctx context.Context, dates []string) (map[string]uint64, error) {
	selected, err := normalizeDirtyDates(dates)
	if err != nil {
		return nil, err
	}
	state, err := s.LoadCacheMaintenance(ctx)
	if err != nil {
		return nil, err
	}
	captured := make(map[string]uint64)
	if len(selected) == 0 {
		for date, generation := range state.Dirty {
			captured[date] = generation
		}
		return captured, nil
	}
	for _, date := range selected {
		if generation, ok := state.Dirty[date]; ok {
			captured[date] = generation
		}
	}
	return captured, nil
}

// CompleteCacheDirty clears only captured generations that have not been
// superseded by a newer foreground mutation.
func (s *DB) CompleteCacheDirty(ctx context.Context, captured map[string]uint64) error {
	for date, generation := range captured {
		if err := validateCacheDate(date); err != nil {
			return err
		}
		if generation == 0 {
			return fmt.Errorf("invalid captured generation for %s", date)
		}
	}
	_, err := s.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState) error {
		for date, generation := range captured {
			if state.Dirty[date] == generation {
				delete(state.Dirty, date)
			}
		}
		return nil
	})
	return err
}

// AdvanceCacheMaintenance advances the inclusive range cursor. An empty next
// date or a date after EndDate moves the journal to the next durable phase.
func (s *DB) AdvanceCacheMaintenance(ctx context.Context, nextDate string) (CacheMaintenanceState, error) {
	versions := currentCacheMaintenanceVersions()
	if nextDate != "" {
		if err := validateCacheDate(nextDate); err != nil {
			return CacheMaintenanceState{}, err
		}
	}
	return s.withCacheMaintenancePhasesTx(ctx, func(tx pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error {
		return advanceCacheMaintenancePhasesState(state, phases, versions, nextDate, txCacheBounds(ctx, tx))
	})
}

func advanceCacheMaintenanceState(state *CacheMaintenanceState, nextDate string) error {
	if state.TargetIdentity == "" {
		return errors.New("cache maintenance has no active target")
	}
	if state.Phase == CacheMaintenancePhaseComplete {
		if nextDate == "" {
			return nil
		}
		return errors.New("cache maintenance phases are already complete")
	}
	if state.NextDate == "" {
		return errors.New("active cache maintenance phase has no cursor")
	}
	if nextDate != "" && nextDate <= state.NextDate {
		return errors.New("cache maintenance cursor must advance")
	}
	if nextDate == "" || nextDate > state.EndDate {
		switch state.Phase {
		case CacheMaintenancePhaseAggregates:
			state.Phase = CacheMaintenancePhaseBaseline
			state.NextDate = state.FromDate
		case CacheMaintenancePhaseBaseline:
			state.Phase = CacheMaintenancePhaseSustained
			state.NextDate = state.FromDate
		case CacheMaintenancePhaseSustained:
			state.Phase = CacheMaintenancePhaseRecovery
			state.NextDate = state.FromDate
		case CacheMaintenancePhaseRecovery:
			state.Phase = CacheMaintenancePhasePassive
			state.NextDate = state.FromDate
		case CacheMaintenancePhasePassive:
			state.Phase = CacheMaintenancePhaseAcute
			state.NextDate = state.FromDate
		case CacheMaintenancePhaseAcute:
			state.Phase = CacheMaintenancePhaseChronic
			state.NextDate = state.FromDate
		case CacheMaintenancePhaseChronic:
			state.Phase = CacheMaintenancePhaseDerived
			state.NextDate = state.FromDate
		case CacheMaintenancePhaseDerived:
			state.Phase = CacheMaintenancePhaseGrid
			state.NextDate = state.FromDate
		case CacheMaintenancePhaseGrid:
			state.Phase = CacheMaintenancePhaseComplete
			state.NextDate = ""
		default:
			return fmt.Errorf("invalid cache maintenance phase %q", state.Phase)
		}
	} else {
		state.NextDate = nextDate
	}
	return nil
}

// FinishCacheMaintenance publishes the target identity only after the range
// and every dirty date have completed. Foreground protection remains durable
// until this point.
func (s *DB) FinishCacheMaintenance(ctx context.Context) (CacheMaintenanceState, error) {
	versions := currentCacheMaintenanceVersions()
	return s.withCacheMaintenancePhasesTx(ctx, func(tx pgx.Tx, state *CacheMaintenanceState, phases *cachePhasesDoc) error {
		if err := finishCacheMaintenancePhasesState(state, phases, versions); err != nil {
			return err
		}
		return recordGridLayers(ctx, tx, *state, *phases, versions)
	})
}

func finishCacheMaintenanceState(state *CacheMaintenanceState) error {
	if state.TargetIdentity == "" {
		return errors.New("cache maintenance has no active target")
	}
	if state.NextDate != "" {
		return errors.New("cache maintenance phases are incomplete")
	}
	if state.Phase != CacheMaintenancePhaseComplete {
		return errors.New("cache maintenance dependency phases are incomplete")
	}
	if len(state.Dirty) != 0 {
		return fmt.Errorf("cache maintenance has %d dirty dates", len(state.Dirty))
	}
	state.CompletedIdentity = state.TargetIdentity
	state.TargetIdentity = ""
	state.Phase = ""
	state.FromDate = ""
	state.NextDate = ""
	state.EndDate = ""
	state.ForegroundDates = make(map[string]bool)
	return nil
}
