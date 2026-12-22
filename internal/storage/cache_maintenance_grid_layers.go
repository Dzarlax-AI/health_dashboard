package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
)

// Which grid layers a maintenance run has to rebuild.
//
// The rule hashes of the layers live in their own settings key, apart from the
// phases document: released binaries decode that one strictly and would lose
// their selective runs after a rollback. The document describes the grid as it
// was when v1 last completed and is trusted only while its completed_identity
// equals the v1 one, so a binary that does not know the key orphans it by
// completing another identity.
//
// The selection itself is not stored. It is a function of the journal, the
// phases document, this document and the running code, so an interrupted run
// that resumes on the same code selects the same layers. Whatever is missing,
// malformed or stale selects every layer.
const (
	cacheMaintenanceGridLayersSettingKey = "_cache_maintenance_grid_layers_v1"
	cacheMaintenanceGridLayersVersion    = 1
)

type gridLayersDoc struct {
	Version           int               `json:"version"`
	CompletedIdentity string            `json:"completed_identity"`
	Layers            map[string]string `json:"layers"`
}

// gridLayerComponents hashes, per layer, every version its rows depend on
// directly. Together the layers cover the whole grid component of components():
// what is not one layer's own is part of each hash.
func (v cacheMaintenanceVersions) gridLayerComponents() map[string]string {
	shared := fmt.Sprintf("grid=%d", v.Grid) + deviceNightsIdentityText(v) + deviceNightsChangeText(v)
	own := [gridLayerCount]string{
		gridLayerEnergy: gridEnergyIdentityText(v),
		gridLayerStress: gridStressIdentityText(v),
		gridLayerSleep:  gridSleepIdentityText(v),
		gridLayerReadiness: fmt.Sprintf("\nscore=%d", v.Score) + gridReadinessIdentityText(v) + gridGuidanceIdentityText(v) +
			gridInputsIdentityText(v) + gridNightsIdentityText(v),
		gridLayerVerdict:     gridVerdictIdentityText(v),
		gridLayerConclusions: gridConclusionIdentityText(v),
	}
	out := make(map[string]string, gridLayerCount)
	for l := gridLayer(0); l < gridLayerCount; l++ {
		out[l.String()] = componentHash("grid layer " + l.String() + "\n" + shared + "\n" + v.GridLayers[l] + own[l])
	}
	return out
}

func decodeGridLayersDoc(raw string) (gridLayersDoc, bool) {
	var d gridLayersDoc
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || !errors.Is(dec.Decode(new(any)), io.EOF) {
		return gridLayersDoc{}, false
	}
	if d.Version != cacheMaintenanceGridLayersVersion || d.CompletedIdentity == "" || len(d.Layers) != int(gridLayerCount) {
		return gridLayersDoc{}, false
	}
	for _, name := range gridLayerNames {
		if d.Layers[name] == "" {
			return gridLayersDoc{}, false
		}
	}
	return d, true
}

// loadGridLayersDoc reads the document; a missing or malformed one is the zero
// document, which selects every layer.
func loadGridLayersDoc(ctx context.Context, tx pgx.Tx) (gridLayersDoc, error) {
	var raw string
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, cacheMaintenanceGridLayersSettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return gridLayersDoc{}, nil
	}
	if err != nil {
		return gridLayersDoc{}, fmt.Errorf("read grid layer versions: %w", err)
	}
	d, _ := decodeGridLayersDoc(raw)
	return d, nil
}

// gridLayerFeedingPhases are the phases whose output the grid reads: after any
// of them every layer runs. Recovery, passive, acute, chronic and derived write
// nothing the grid reads.
var gridLayerFeedingPhases = []string{CacheMaintenancePhaseAggregates, CacheMaintenancePhaseBaseline, CacheMaintenancePhaseSustained}

// selectGridLayers returns the layers the active run rebuilds. Every condition
// that fails selects all of them.
func selectGridLayers(st CacheMaintenanceState, phases cachePhasesDoc, doc gridLayersDoc, versions cacheMaintenanceVersions) gridLayerSet {
	if st.TargetIdentity == "" || st.TargetIdentity != versions.identity() || !selectionUsable(st, phases, versions) {
		return allGridLayers
	}
	for _, p := range gridLayerFeedingPhases {
		if phases.phaseSelected(st, p) {
			return allGridLayers
		}
	}
	if doc.CompletedIdentity == "" || doc.CompletedIdentity != st.CompletedIdentity {
		return allGridLayers
	}
	var changed gridLayerSet
	current := versions.gridLayerComponents()
	for l := gridLayer(0); l < gridLayerCount; l++ {
		if doc.Layers[l.String()] != current[l.String()] {
			changed = changed.with(l)
		}
	}
	if changed == 0 {
		// The grid phase was selected for a reason the layers do not show.
		return allGridLayers
	}
	return gridLayerClosure(changed)
}

// maintenanceGridLayers is selectGridLayers on the stored documents.
func (s *DB) maintenanceGridLayers(ctx context.Context, st CacheMaintenanceState) (gridLayerSet, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin grid layer read: %w", err)
	}
	defer tx.Rollback(ctx)
	phases, _, err := loadCachePhasesDoc(ctx, tx)
	if err != nil {
		return 0, err
	}
	doc, err := loadGridLayersDoc(ctx, tx)
	if err != nil {
		return 0, err
	}
	return selectGridLayers(st, phases, doc, currentCacheMaintenanceVersions()), nil
}

// recordGridLayers stores the layer hashes of the identity v1 certifies, in the
// journal transaction that certified it (or on an idle start whose document is
// missing). It writes only when the grid component on record is the running
// one, so the hashes never claim a grid another code built.
func recordGridLayers(ctx context.Context, tx pgx.Tx, st CacheMaintenanceState, phases cachePhasesDoc, versions cacheMaintenanceVersions) error {
	if st.TargetIdentity != "" || st.CompletedIdentity == "" || st.CompletedIdentity != versions.identity() ||
		!phases.trusted(st) || phases.Components[CacheMaintenancePhaseGrid] != versions.components()[CacheMaintenancePhaseGrid] {
		return nil
	}
	doc, err := loadGridLayersDoc(ctx, tx)
	if err != nil {
		return err
	}
	layers := versions.gridLayerComponents()
	if doc.CompletedIdentity == st.CompletedIdentity && sameStringMap(doc.Layers, layers) {
		return nil
	}
	raw, err := json.Marshal(gridLayersDoc{Version: cacheMaintenanceGridLayersVersion, CompletedIdentity: st.CompletedIdentity, Layers: layers})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, NOW()::TEXT)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
		cacheMaintenanceGridLayersSettingKey, string(raw)); err != nil {
		return fmt.Errorf("save grid layer versions: %w", err)
	}
	return nil
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
