package api

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"health-receiver/internal/storage"
)

func decodeScreenFixture(t *testing.T, file string, strict bool) (ScreenView, []byte) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if strict {
		decoder.DisallowUnknownFields()
	}
	var view ScreenView
	if err := decoder.Decode(&view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return view, raw
}

// Server catalog v2 fixtures validate for catalog 2, are stored canonically
// and never pass for a client that did not ask for catalog 2.
func TestServerV2ScreenFixturesValidate(t *testing.T) {
	for _, file := range screenFixtures(t, "v2_") {
		t.Run(filepath.Base(file), func(t *testing.T) {
			view, raw := decodeScreenFixture(t, file, true)
			if err := view.ValidateCatalog(2); err != nil {
				t.Fatalf("validate catalog 2: %v", err)
			}
			if err := view.Validate(); err == nil {
				t.Fatal("a v2 fixture passed the catalog v1 validation")
			}
			if err := view.ValidateCatalog(1); err == nil {
				t.Fatal("a v2 fixture passed ValidateCatalog(1)")
			}
			latest := view
			latest.Catalog = ScreenCatalogMax
			if err := latest.ValidateCatalog(ScreenCatalogMax); err != nil {
				t.Fatalf("v2 content at the maximum catalog: %v", err)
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

func TestClientV2ScreenFixturesAreRejectedByTheServer(t *testing.T) {
	for _, file := range screenFixtures(t, "client_v2_") {
		t.Run(filepath.Base(file), func(t *testing.T) {
			view, _ := decodeScreenFixture(t, file, false)
			if err := view.ValidateCatalog(2); err == nil {
				t.Fatal("catalog 2 validation accepted a client-only fixture")
			}
			if err := view.Validate(); err == nil {
				t.Fatal("catalog 1 validation accepted a client-only fixture")
			}
		})
	}
}

// The valid v2 fixtures expose each rule one by one: breaking one field of an
// otherwise valid block must be the only reason for the rejection.
func TestScreenV2ValidateRules(t *testing.T) {
	load := func(name string) ScreenView {
		view, _ := decodeScreenFixture(t, filepath.Join("testdata", "screens", name), true)
		return view
	}
	block := func(v ScreenView, id string) *ScreenBlock {
		for i := range v.Blocks {
			if v.Blocks[i].ID == id {
				return &v.Blocks[i]
			}
		}
		t.Fatalf("no block %s", id)
		return nil
	}
	cases := []struct {
		name   string
		file   string
		change func(v *ScreenView)
		want   string
	}{
		{"unknown navigation kind", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.callout").Callout.Navigation.Kind = "open_url" }, "unknown"},
		{"navigation without label", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.stat").Navigation.Label = "" }, "label"},
		{"open_screen without screen", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.callout").Callout.Navigation.Screen = "" }, "screen"},
		{"open_metric without metric", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.stat").Navigation.Metric = "" }, "metric"},
		{"monitor without key", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.tiles").TileGrid.Tiles[1].Navigation.Monitor.Key = ""
		}, "not a monitor series key"},
		{"unknown navigation screen", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.callout").Callout.Navigation.Screen = "recovery"
			block(*v, "all.callout").Callout.Navigation.Params = nil
		}, "unknown"},
		{"unknown navigation param", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.callout").Callout.Navigation.Params["flavor"] = "x"
		}, "no param"},
		{"navigation value out of set", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.callout").Callout.Navigation.Params["section"] = "mind"
		}, "not allowed"},
		{"section without section param", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.callout").Callout.Navigation.Params = nil }, "needs param"},
		{"sleep with params", "v2_catalog_all.json", func(v *ScreenView) { v.Hero.RingRow.Items[1].Navigation.Params = map[string]string{"days": "7"} }, "no param"},
		{"monitor wrong metric", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.tiles").TileGrid.Tiles[0].Navigation.Metric = "resting_hr"
		}, "opens metric"},
		{"wrist_temp with band", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.tiles").TileGrid.Tiles[1].Navigation.Monitor.Band = &ScreenBand{Low: 1, High: 2}
		}, "no band"},
		{"range param not days", "v2_catalog_all.json", func(v *ScreenView) { v.Range.Param = "weeks" }, `"days"`},
		{"range without params.days", "v2_catalog_all.json", func(v *ScreenView) { v.Params = nil }, "params.days"},
		{"range params.days differs", "v2_catalog_all.json", func(v *ScreenView) { v.Params["days"] = "7" }, "params.days"},
		{"monitor band reversed", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.tiles").TileGrid.Tiles[0].Navigation.Monitor.Band.Low = 99
		}, "band"},
		{"empty paragraph", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.text").Text.Paragraphs = []string{"ok", ""} }, "paragraphs"},
		{"no paragraphs", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.text").Text.Paragraphs = nil }, "paragraphs"},
		{"chart band reversed", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.line").ChartLine.Band.High = 1 }, "band"},
		{"chart axis reversed", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.line").ChartLine.Axis.Max = new(float64) }, "axis"},
		{"chart value for unknown series", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.bar").ChartBar.Points[0].Values["nope"] = 1
		}, "unknown series"},
		{"chart duplicate series", "v2_catalog_all.json", func(v *ScreenView) {
			c := block(*v, "all.bar").ChartBar
			c.Series[1].ID = c.Series[0].ID
		}, "repeats"},
		{"tile duplicate id", "v2_catalog_all.json", func(v *ScreenView) {
			g := block(*v, "all.tiles").TileGrid
			g.Tiles[1].ID = g.Tiles[0].ID
		}, "repeats"},
		{"tile without title", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.tiles").TileGrid.Tiles[0].Title = "" }, "title"},
		{"tile range reversed", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.tiles").TileGrid.Tiles[0].Range.Low = 100 }, "range"},
		{"ring item duplicate id", "v2_catalog_all.json", func(v *ScreenView) { v.Hero.RingRow.Items[1].ID = v.Hero.RingRow.Items[0].ID }, "repeats"},
		{"ring row four items", "v2_catalog_all.json", func(v *ScreenView) {
			items := v.Hero.RingRow.Items
			v.Hero.RingRow.Items = append(items, ScreenRingItem{ID: "x", Title: "X", ValueText: "1"})
		}, "one to three"},
		{"ring fraction over one", "v2_catalog_all.json", func(v *ScreenView) { f := 1.2; v.Hero.RingRow.Items[0].Fraction = &f }, "fraction"},
		{"duplicate block id", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.stat").ID = "all.callout" }, "duplicate"},
		{"stat without label", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.stat").Stat.Label = "" }, "stat"},
		{"callout without title", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.callout").Callout.Title = "" }, "title"},
		{"list row foreign action", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.list").List.Rows[0].Action.Key = "nope" }, "known key"},
		{"card navigation unknown kind", "v2_catalog_all.json", func(v *ScreenView) {
			block(*v, "all.cards").ValueCards.Items[0].Navigation.Kind = "swipe"
		}, "unknown"},
		{"range selected missing", "v2_catalog_all.json", func(v *ScreenView) { v.Range.Selected = 14 }, "range"},
		{"catalog not echoed", "v2_catalog_all.json", func(v *ScreenView) { v.Catalog = 0 }, "catalog"},
		{"unknown slot", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.slot").InsightSlot.Slot = "mood" }, "slot"},
		{"two payloads", "v2_catalog_all.json", func(v *ScreenView) { block(*v, "all.stat").Text = block(*v, "all.text").Text }, "exactly one"},
		{"hero not ring or ring_row", "v2_catalog_all.json", func(v *ScreenView) { v.Hero = block(*v, "all.stat"); v.Hero.ID = "h" }, "ring_row"},
	}
	for _, c := range cases {
		v := load(c.file)
		c.change(&v)
		err := v.ValidateCatalog(2)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
	}
	for _, name := range []string{"v2_catalog_all.json", "v2_today_ring_row_hero.json"} {
		v := load(name)
		if err := v.ValidateCatalog(2); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A catalog v1 response carries none of the v2 fields or types.
func TestScreenV1RejectsV2Content(t *testing.T) {
	base := func() ScreenView {
		return ScreenView{Key: "sleep", Enabled: true, Date: "2026-12-11", Blocks: []ScreenBlock{
			{ID: "r", Type: ScreenBlockRing, Ring: &ScreenRing{ValueText: "7 h", Caption: "Sleep"}}}}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	nav := &ScreenNavigation{Kind: ScreenNavigationOpenScreen, Label: "Open", Screen: "sleep"}
	cases := map[string]func(v *ScreenView){
		"catalog":          func(v *ScreenView) { v.Catalog = 2 },
		"params":           func(v *ScreenView) { v.Params = map[string]string{"days": "7"} },
		"range":            func(v *ScreenView) { v.Range = &ScreenRange{Param: "days", Options: []int{7}, Selected: 7} },
		"refresh":          func(v *ScreenView) { v.RefreshAfterSeconds = 60 },
		"block navigation": func(v *ScreenView) { v.Blocks[0].Navigation = nav },
		"today slot": func(v *ScreenView) {
			v.Blocks = append(v.Blocks, ScreenBlock{ID: "i", Type: ScreenBlockInsightSlot, InsightSlot: &ScreenInsightSlot{Slot: "today"}})
		},
		"list tone": func(v *ScreenView) {
			v.Blocks = append(v.Blocks, ScreenBlock{ID: "l", Type: ScreenBlockList, List: &ScreenList{Rows: []ScreenListRow{{Title: "x", Tone: "positive"}}}})
		},
		"card trend": func(v *ScreenView) {
			v.Blocks = append(v.Blocks, ScreenBlock{ID: "c", Type: ScreenBlockValueCards, ValueCards: &ScreenValueCards{Items: []ScreenValueCard{{Title: "x", ValueText: "1", Trend: "up"}}}})
		},
		"ring_row hero": func(v *ScreenView) {
			v.Hero = &ScreenBlock{ID: "h", Type: ScreenBlockRingRow, RingRow: &ScreenRingRow{Items: []ScreenRingItem{{ID: "a", Title: "A", ValueText: "1"}}}}
		},
		"stat block": func(v *ScreenView) {
			v.Blocks = append(v.Blocks, ScreenBlock{ID: "s", Type: ScreenBlockStat, Stat: &ScreenStat{ValueText: "1", Label: "A"}})
		},
	}
	for name, change := range cases {
		v := base()
		change(&v)
		if err := v.Validate(); err == nil {
			t.Errorf("%s passed catalog v1 validation", name)
		}
	}
	// The same v1 view is valid for a v2 client once it echoes the catalog.
	v := base()
	v.Catalog = 2
	if err := v.ValidateCatalog(2); err != nil {
		t.Errorf("v1 blocks for a v2 client: %v", err)
	}
}

func TestNavigationContractTables(t *testing.T) {
	for key := range ScreenMonitorMetrics {
		if !storage.IsMonitorSeriesKey(key) {
			t.Errorf("%s is not a storage monitor series key", key)
		}
	}
	for _, key := range []string{"resting_hr", "hrv", "respiratory_rate", "wrist_temp", "spo2"} {
		if ScreenMonitorMetrics[key] == "" {
			t.Errorf("no metric for monitor key %s", key)
		}
	}
	if err := validateNavigationTarget("section", map[string]string{"section": "recovery", "days": "90"}); err != nil {
		t.Error(err)
	}
	if err := validateNavigationTarget("energy", map[string]string{"days": "14"}); err != nil {
		t.Error(err)
	}
	if err := validateNavigationTarget("trends", map[string]string{"days": "14"}); err == nil {
		t.Error("trends days=14 accepted")
	}
}

func TestCollapsedListRequiresV3AndTitle(t *testing.T) {
	block := ScreenBlock{ID: "details", Type: ScreenBlockList, Title: "Details", List: &ScreenList{Collapsed: true, Rows: []ScreenListRow{{Title: "Day"}}}}
	if err := block.ValidateCatalog(2); err == nil {
		t.Fatal("catalog 2 accepted a collapsed list")
	}
	for _, title := range []string{"", " "} {
		block.Title = title
		if err := block.ValidateCatalog(3); err == nil {
			t.Fatal("catalog 3 accepted a collapsed list without a label")
		}
	}
}
