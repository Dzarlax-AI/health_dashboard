package api

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func screenFixtures(t *testing.T, prefix string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "screens", prefix+"*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no %s fixtures (%v)", prefix, err)
	}
	return files
}

// Every response the server may send validates and is stored canonically, so
// the iOS copy and the Go contract cannot drift silently.
func TestServerScreenFixturesValidate(t *testing.T) {
	for _, file := range screenFixtures(t, "sleep_") {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			var view ScreenView
			if err := decoder.Decode(&view); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if err := view.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			var canonical bytes.Buffer
			encoder := json.NewEncoder(&canonical)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(view); err != nil {
				t.Fatal(err)
			}
			if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
				if err := os.WriteFile(file, canonical.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			if canonical.String() != string(raw) {
				t.Fatalf("not canonical; rerun with UPDATE_SCREEN_FIXTURES=1 after review")
			}
		})
	}
}

// Client fixtures are adversarial: the server must never be able to send them.
func TestClientScreenFixturesAreRejectedByTheServer(t *testing.T) {
	for _, file := range screenFixtures(t, "client_") {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var view ScreenView
			if err := json.Unmarshal(raw, &view); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if view.Key != ScreenKeySleep || len(view.Blocks) == 0 {
				t.Fatalf("fixture must be a sleep screen with blocks")
			}
			if err := view.Validate(); err == nil {
				t.Fatal("validate accepted a client-only fixture")
			}
		})
	}
}

func TestScreenValidateRules(t *testing.T) {
	half := 0.5
	ring := ScreenBlock{ID: "h", Type: ScreenBlockRing, Ring: &ScreenRing{ValueText: "7 h", Caption: "Sleep", Fraction: &half}}
	slot := ScreenBlock{ID: "i", Type: ScreenBlockInsightSlot, InsightSlot: &ScreenInsightSlot{Slot: "sleep"}}
	note := ScreenBlock{ID: "s", Type: ScreenBlockBreakdown, Breakdown: &ScreenBreakdown{Note: "Stages not measured."}}
	over := 1.5
	cases := []struct {
		name string
		view ScreenView
		want string
	}{
		{"disabled with blocks", ScreenView{Key: "sleep", Blocks: []ScreenBlock{note}}, "disabled"},
		{"missing blocks", ScreenView{Key: "sleep", Enabled: true}, "blocks must be present"},
		{"insight alone", ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{slot}}, "data block"},
		{"hero not ring", ScreenView{Key: "sleep", Enabled: true, Hero: &note, Blocks: []ScreenBlock{}}, "want ring"},
		{"duplicate id", ScreenView{Key: "sleep", Enabled: true, Hero: &ring, Blocks: []ScreenBlock{{ID: "h", Type: ScreenBlockBreakdown, Breakdown: note.Breakdown}}}, "duplicate"},
		{"fraction over one", ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{{ID: "r", Type: ScreenBlockRing, Ring: &ScreenRing{ValueText: "x", Caption: "y", Fraction: &over}}}}, "fraction"},
		{"two payloads", ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{{ID: "r", Type: ScreenBlockRing, Ring: ring.Ring, InsightSlot: slot.InsightSlot}}}, "exactly one payload"},
		{"foreign action", ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{{ID: "r", Type: ScreenBlockRing, Ring: ring.Ring, Action: &ScreenAction{Kind: "open_url", Key: "k", Date: "d", Label: "l"}}}}, "open_explanation"},
	}
	for _, c := range cases {
		err := c.view.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
	}
	inf := math.Inf(1)
	dated := func(v ScreenView) ScreenView { v.Date = "2026-12-11"; return v }
	chart := func(points ...ScreenStackedPoint) ScreenView {
		return dated(ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{{ID: "c", Type: ScreenBlockChartStacked, ChartStacked: &ScreenChartStacked{
			Unit: ScreenUnitHours, Series: []ScreenChartSeries{{Stage: "deep", Label: "Deep"}}, Points: points}}}})
	}
	pre := ring
	pre.State = ScreenStatePreliminary
	more := []struct {
		name string
		view ScreenView
		want string
	}{
		{"no date", ScreenView{Key: "sleep", Enabled: true, Hero: &ring, Blocks: []ScreenBlock{}}, "observation date"},
		{"bad date", ScreenView{Key: "sleep", Enabled: true, Date: "2026-13-01", Hero: &ring, Blocks: []ScreenBlock{}}, "observation date"},
		{"preliminary without label", dated(ScreenView{Key: "sleep", Enabled: true, Hero: &pre, Blocks: []ScreenBlock{}}), "labels.preliminary"},
		{"unknown slot", dated(ScreenView{Key: "sleep", Enabled: true, Hero: &ring, Blocks: []ScreenBlock{{ID: "i", Type: ScreenBlockInsightSlot, InsightSlot: &ScreenInsightSlot{Slot: "mood"}}}}), "v1 slot"},
		{"unknown explanation", dated(ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{{ID: "r", Type: ScreenBlockRing, Ring: ring.Ring, Action: &ScreenAction{Kind: ScreenActionOpenExplanation, Key: "nope", Date: "2026-12-11", Label: "Why"}}}}), "known key"},
		{"bad action date", dated(ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{{ID: "r", Type: ScreenBlockRing, Ring: ring.Ring, Action: &ScreenAction{Kind: ScreenActionOpenExplanation, Key: "sleep_duration", Date: "11.12.2026", Label: "Why"}}}}), "YYYY-MM-DD"},
		{"duplicate chart date", chart(ScreenStackedPoint{Date: "2026-12-10", Values: map[string]float64{"deep": 1}}, ScreenStackedPoint{Date: "2026-12-10", Values: map[string]float64{"deep": 1}}), "repeats"},
		{"bad chart date", chart(ScreenStackedPoint{Date: "2026-02-30", Values: map[string]float64{"deep": 1}}), "YYYY-MM-DD"},
		{"negative chart value", chart(ScreenStackedPoint{Date: "2026-12-10", Values: map[string]float64{"deep": -1}}), "non-negative"},
		{"infinite chart value", chart(ScreenStackedPoint{Date: "2026-12-10", Values: map[string]float64{"deep": inf}}), "finite"},
		{"infinite segment", dated(ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{{ID: "s", Type: ScreenBlockBreakdown, Breakdown: &ScreenBreakdown{Segments: []ScreenSegment{{Stage: "deep", Label: "Deep", Value: inf, ValueText: "x"}}}}}}), "non-negative"},
	}
	for _, c := range more {
		err := c.view.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
	}
	if err := chart([]ScreenStackedPoint{}...).Validate(); err != nil {
		t.Errorf("empty chart period rejected: %v", err)
	}
	ok := dated(ScreenView{Key: "sleep", Enabled: true, Hero: &ring, Blocks: []ScreenBlock{slot, note}})
	if err := ok.Validate(); err != nil {
		t.Errorf("valid view rejected: %v", err)
	}
	empty := ScreenView{Key: "sleep", Enabled: true, Blocks: []ScreenBlock{}}
	if err := empty.Validate(); err != nil {
		t.Errorf("empty view rejected: %v", err)
	}
}

// The screen contract is part of the protected baseline: dropping a required
// field or widening a type (an array made nullable) is a breaking change,
// while a new optional field stays compatible.
func TestScreenContractIsFrozenInCompatBaseline(t *testing.T) {
	mutate := func(t *testing.T, change func(screen map[string]any)) error {
		t.Helper()
		root := repositoryRoot(t)
		baseline, err := os.ReadFile(filepath.Join(root, "contracts", "openapi.compat.json"))
		if err != nil {
			t.Fatal(err)
		}
		current, err := os.ReadFile(filepath.Join(root, "contracts", "openapi.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(current, &doc); err != nil {
			t.Fatal(err)
		}
		change(doc["components"].(map[string]any)["schemas"].(map[string]any)["ScreenView"].(map[string]any))
		changed, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return CompatibleResponseContract(baseline, changed)
	}
	props := func(schema map[string]any) map[string]any { return schema["properties"].(map[string]any) }
	if err := mutate(t, func(screen map[string]any) {
		props(screen)["blocks"].(map[string]any)["type"] = []any{"array", "null"}
	}); err == nil {
		t.Error("nullable blocks passed the compatibility check")
	}
	if err := mutate(t, func(screen map[string]any) {
		block := props(screen)["blocks"].(map[string]any)["items"].(map[string]any)
		chart := props(block)["chart_stacked"].(map[string]any)
		props(chart)["points"].(map[string]any)["type"] = []any{"array", "null"}
	}); err == nil {
		t.Error("nullable chart points passed the compatibility check")
	}
	if err := mutate(t, func(screen map[string]any) {
		props(screen)["future_optional"] = map[string]any{"type": "string"}
	}); err != nil {
		t.Errorf("a new optional field was rejected: %v", err)
	}
	if err := mutate(t, func(map[string]any) {}); err != nil {
		t.Errorf("the unchanged contract was rejected: %v", err)
	}
}

func TestScreenContractRequiredFieldIsFrozen(t *testing.T) {
	root := repositoryRoot(t)
	baseline, err := os.ReadFile(filepath.Join(root, "contracts", "openapi.compat.json"))
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(filepath.Join(root, "contracts", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(current, &doc); err != nil {
		t.Fatal(err)
	}
	screen := doc["components"].(map[string]any)["schemas"].(map[string]any)["ScreenView"].(map[string]any)
	if _, ok := screen["properties"].(map[string]any)["blocks"]; !ok {
		t.Fatal("ScreenView has no blocks property")
	}
	delete(screen["properties"].(map[string]any), "enabled")
	var required []any
	for _, name := range screen["required"].([]any) {
		if name != "enabled" {
			required = append(required, name)
		}
	}
	screen["required"] = required
	broken, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompatibleResponseContract(baseline, broken); err == nil {
		t.Fatal("removing ScreenView.enabled passed the compatibility check")
	}
}
