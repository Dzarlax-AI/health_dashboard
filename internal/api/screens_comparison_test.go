package api

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestComparisonFixtureAndRules(t *testing.T) {
	raw, err := os.ReadFile("testdata/screens/v10_trends_ru.json")
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var view ScreenView
	if err := d.Decode(&view); err != nil {
		t.Fatal(err)
	}
	if err := view.ValidateCatalog(ScreenCatalogV10); err != nil {
		t.Fatal(err)
	}
	var block ScreenBlock
	for _, b := range view.Blocks {
		if b.Type == ScreenBlockComparison {
			block = b
		}
	}
	if block.Comparison == nil {
		t.Fatal("fixture has no comparison")
	}
	if block.ValidateCatalog(ScreenCatalogV9) == nil {
		t.Fatal("comparison accepted below catalog 10")
	}
	mutate := func(name string, f func(c *ScreenComparison)) {
		t.Helper()
		b, _ := json.Marshal(block)
		var copy ScreenBlock
		_ = json.Unmarshal(b, &copy)
		f(copy.Comparison)
		if copy.ValidateCatalog(ScreenCatalogV10) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	mutate("overlapping periods", func(c *ScreenComparison) { c.PreviousTo = c.From })
	mutate("no rows", func(c *ScreenComparison) { c.Rows = nil })
	mutate("unknown status", func(c *ScreenComparison) { c.Rows[0].Status = "great" })
	mutate("more days than the period", func(c *ScreenComparison) { c.Rows[0].DaysWithData = c.Rows[0].Days + 1 })
	mutate("compared row without change", func(c *ScreenComparison) { c.Rows[0].ChangeText = "" })
	mutate("duplicate id", func(c *ScreenComparison) { c.Rows[1].ID = c.Rows[0].ID })
	mutate("bad navigation", func(c *ScreenComparison) { c.Rows[0].Navigation.Screen = "nowhere" })

	chart := ScreenBlock{ID: "c", Type: ScreenBlockChartLine, ChartLine: &ScreenChartLine{Unit: "score", Series: []ScreenValueSeries{{ID: "a", Label: "A"}},
		Points: []ScreenValuePoint{{Date: "2026-12-01", Values: map[string]float64{"a": 1}, Text: "1"}}, CoverageText: "1 of 7 days"}}
	if chart.ValidateCatalog(ScreenCatalogV9) == nil || chart.ValidateCatalog(ScreenCatalogV10) != nil {
		t.Fatal("coverage_text must need catalog 10")
	}
}
