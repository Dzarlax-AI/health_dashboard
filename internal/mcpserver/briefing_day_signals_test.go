package mcpserver

import (
	"encoding/json"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"health-receiver/internal/health"
)

// get_health_briefing returns the BriefingResponse as is: the grid day travels
// as day_signals, with the same load and day stress as energy_bank.
func TestHealthBriefingToolCarriesDaySignals(t *testing.T) {
	load, stress, hour, rest := 61.6, 37.5, 13, 8
	b := &health.BriefingResponse{
		Date:       "2026-12-17",
		EnergyBank: &health.EnergyBank{Strain: 62, Stress: 38},
		DaySignals: &health.DaySignals{Date: "2026-12-17", AsOfHour: &hour, Partial: true, LoadPct: &load,
			DayStress: &stress, RestHours: &rest, StressState: "index"},
	}
	res, err := jsonResult(b)
	if err != nil || res.IsError {
		t.Fatal(err, res)
	}
	var out struct {
		DaySignals *health.DaySignals `json:"day_signals"`
		EnergyBank struct {
			Strain int `json:"strain"`
			Stress int `json:"stress"`
		} `json:"energy_bank"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.DaySignals == nil || out.DaySignals.StressState != "index" || *out.DaySignals.AsOfHour != 13 || *out.DaySignals.RestHours != 8 ||
		out.EnergyBank.Strain != 62 || out.EnergyBank.Stress != 38 {
		t.Fatalf("%+v", out)
	}
	// Without a grid day the field is absent, not null or zero.
	b.DaySignals = nil
	res, _ = jsonResult(b)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["day_signals"]; ok {
		t.Fatal("day_signals present without a grid day")
	}
}
