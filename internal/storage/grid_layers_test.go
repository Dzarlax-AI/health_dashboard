package storage

import (
	"reflect"
	"strings"
	"testing"
)

func bumpGridLayer(l gridLayer) func(*cacheMaintenanceVersions) {
	return func(v *cacheMaintenanceVersions) { v.GridLayers[l] += " test=2" }
}

func gridLayersOf(layers ...gridLayer) gridLayerSet {
	var s gridLayerSet
	for _, l := range layers {
		s = s.with(l)
	}
	return s
}

// gridLayerClosures pins what a change of each layer rebuilds.
var gridLayerClosures = map[gridLayer]gridLayerSet{
	gridLayerMeasured:    gridLayersOf(gridLayerMeasured, gridLayerLoads, gridLayerEnergy, gridLayerVerdict, gridLayerConclusions),
	gridLayerLoads:       gridLayersOf(gridLayerLoads, gridLayerVerdict, gridLayerConclusions),
	gridLayerEnergy:      gridLayersOf(gridLayerEnergy, gridLayerVerdict, gridLayerConclusions),
	gridLayerStress:      gridLayersOf(gridLayerStress, gridLayerVerdict),
	gridLayerSleep:       gridLayersOf(gridLayerSleep, gridLayerReadiness, gridLayerVerdict, gridLayerConclusions),
	gridLayerReadiness:   gridLayersOf(gridLayerReadiness, gridLayerVerdict, gridLayerConclusions),
	gridLayerVerdict:     gridLayersOf(gridLayerVerdict),
	gridLayerConclusions: gridLayersOf(gridLayerConclusions),
}

func TestGridLayerGraph(t *testing.T) {
	for l, consumers := range gridLayerConsumers {
		for _, c := range consumers {
			if c <= l {
				t.Errorf("%s -> %s: a consumer must be written after its producer", l, c)
			}
		}
	}
	for l := gridLayer(0); l < gridLayerCount; l++ {
		if got := gridLayerClosure(gridLayersOf(l)); got != gridLayerClosures[l] {
			t.Errorf("%s rebuilds %s, want %s", l, got, gridLayerClosures[l])
		}
	}
}

// The introduction of the layer versions must not move the identity or the grid
// component, and each later rule change must move both and nothing else.
func TestGridLayerRulesEnterTheIdentityOnlyWhenChanged(t *testing.T) {
	base := currentCacheMaintenanceVersions()
	frozen := base
	frozen.GridLayers, frozen.DeviceNights = frozenGridLayerRules, frozenDeviceNightRules
	if text := gridLayersIdentityText(frozen) + deviceNightsChangeText(frozen); text != "" {
		t.Fatalf("the frozen rules add %q to the identity", text)
	}
	seen := map[string]bool{base.identity(): true}
	for l := gridLayer(0); l < gridLayerCount; l++ {
		v := base
		bumpGridLayer(l)(&v)
		if seen[v.identity()] {
			t.Errorf("%s: a changed rule keeps a known identity", l)
		}
		seen[v.identity()] = true
		if got := selectCachePhases(base.components(), v.components()); !reflect.DeepEqual(got, []string{CacheMaintenancePhaseGrid}) {
			t.Errorf("%s: selected phases %v, want the grid only", l, got)
		}
		var changed gridLayerSet
		was, now := base.gridLayerComponents(), v.gridLayerComponents()
		for m := gridLayer(0); m < gridLayerCount; m++ {
			if was[m.String()] != now[m.String()] {
				changed = changed.with(m)
			}
		}
		if changed != gridLayersOf(l) {
			t.Errorf("%s: changed layer hashes %s", l, changed)
		}
	}
	v := base
	v.DeviceNights += " test=2"
	if v.identity() == base.identity() {
		t.Error("a changed device-night rule keeps the identity")
	}
	if got := selectCachePhases(base.components(), v.components()); !reflect.DeepEqual(got, orderedPhases([]string{"baseline", "sustained", "recovery", "chronic", "derived", "grid"})) {
		t.Errorf("device nights selected %v", got)
	}
	v = base
	v.Grid++
	was, now := base.gridLayerComponents(), v.gridLayerComponents()
	for name := range was {
		if was[name] == now[name] {
			t.Errorf("a grid rule bump keeps the %s hash", name)
		}
	}
}

func TestSelectGridLayersFallsBackToEveryLayer(t *testing.T) {
	base := currentCacheMaintenanceVersions()
	bumped := base
	bumpGridLayer(gridLayerStress)(&bumped)
	// start is an idle certified journal that begins a run to versions.
	start := func(versions cacheMaintenanceVersions) (CacheMaintenanceState, cachePhasesDoc, gridLayersDoc) {
		st := emptyCacheMaintenanceState()
		st.CompletedIdentity = base.identity()
		phases := emptyCachePhasesDoc()
		phases.CompletedIdentity, phases.Components = st.CompletedIdentity, base.components()
		doc := gridLayersDoc{Version: 1, CompletedIdentity: st.CompletedIdentity, Layers: base.gridLayerComponents()}
		if err := beginCacheMaintenancePhasesState(&st, &phases, versions, "2024-01-01", "2024-03-01"); err != nil {
			t.Fatal(err)
		}
		return st, phases, doc
	}
	st, phases, doc := start(bumped)
	if got := selectGridLayers(st, phases, doc, bumped); got != gridLayerClosures[gridLayerStress] {
		t.Fatalf("a trusted run selects %s", got)
	}
	st.NextDate = "2024-02-01" // interrupted in the middle, resumed on the same code
	if got := selectGridLayers(st, phases, doc, bumped); got != gridLayerClosures[gridLayerStress] {
		t.Fatalf("a resumed run selects %s", got)
	}
	for name, change := range map[string]func(*CacheMaintenanceState, *cachePhasesDoc, *gridLayersDoc){
		"no layer document":      func(_ *CacheMaintenanceState, _ *cachePhasesDoc, d *gridLayersDoc) { *d = gridLayersDoc{} },
		"document of another id": func(_ *CacheMaintenanceState, _ *cachePhasesDoc, d *gridLayersDoc) { d.CompletedIdentity = "sha256:x" },
		"no selection":           func(_ *CacheMaintenanceState, p *cachePhasesDoc, _ *gridLayersDoc) { p.Selective = nil },
		"broken seal":            func(s *CacheMaintenanceState, _ *cachePhasesDoc, _ *gridLayersDoc) { s.Generation++ },
		"no changed layer": func(_ *CacheMaintenanceState, _ *cachePhasesDoc, d *gridLayersDoc) {
			d.Layers = bumped.gridLayerComponents()
		},
		"no active run": func(s *CacheMaintenanceState, _ *cachePhasesDoc, _ *gridLayersDoc) { s.TargetIdentity = "" },
	} {
		st, phases, doc := start(bumped)
		change(&st, &phases, &doc)
		if got := selectGridLayers(st, phases, doc, bumped); got != allGridLayers {
			t.Errorf("%s: selected %s, want all", name, got)
		}
	}
	// A phase the grid reads runs in front of it.
	for name, bump := range map[string]func(*cacheMaintenanceVersions){
		"sustained":     func(v *cacheMaintenanceVersions) { v.Auxiliary++ },
		"aggregates":    func(v *cacheMaintenanceVersions) { v.Aggregates += "+" },
		"device nights": func(v *cacheMaintenanceVersions) { v.DeviceNights += " test=2" },
	} {
		v := bumped
		bump(&v)
		st, phases, doc := start(v)
		if got := selectGridLayers(st, phases, doc, v); got != allGridLayers {
			t.Errorf("%s: selected %s, want all", name, got)
		}
	}
	// The energy formula runs derived first, which the grid does not read.
	v := base
	v.Energy++
	st, phases, doc = start(v)
	if got := selectGridLayers(st, phases, doc, v); got != gridLayerClosures[gridLayerEnergy] {
		t.Errorf("energy formula: selected %s", got)
	}
}

func TestGridLayersDocIsStrict(t *testing.T) {
	for _, raw := range []string{"", "{", `{"version":2}`, `{"version":1,"completed_identity":"x","layers":{}}`,
		`{"version":1,"completed_identity":"x","layers":{},"more":1}`} {
		if d, ok := decodeGridLayersDoc(raw); ok || d.CompletedIdentity != "" {
			t.Errorf("accepted %s", raw)
		}
	}
	if !strings.HasPrefix(cacheMaintenanceGridLayersSettingKey, "_") {
		t.Error("internal settings keys start with an underscore")
	}
}
