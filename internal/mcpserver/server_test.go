package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"health-receiver/internal/health"
)

func TestBuildServerDoesNotExposeArbitrarySQL(t *testing.T) {
	s := buildServer(nil)

	response := s.HandleMessage(context.Background(), []byte(`{
		"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}
	}`))
	payload, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal tools/list response: %v", err)
	}
	listed := string(payload)

	if strings.Contains(listed, `"name":"sql_query"`) {
		t.Fatalf("tools/list exposes removed arbitrary SQL tool: %s", listed)
	}
	for _, name := range []string{"get_health_briefing", "get_metric_data", "get_workout"} {
		if !strings.Contains(listed, `"name":"`+name+`"`) {
			t.Errorf("tools/list no longer exposes typed tool %q: %s", name, listed)
		}
	}

	response = s.HandleMessage(context.Background(), []byte(`{
		"jsonrpc":"2.0","id":2,"method":"tools/call",
		"params":{"name":"sql_query","arguments":{"query":"SELECT 1"}}
	}`))
	errorResponse, ok := response.(mcp.JSONRPCError)
	if !ok {
		payload, _ = json.Marshal(response)
		t.Fatalf("removed sql_query returned %T instead of JSON-RPC error: %s", response, payload)
	}
	if errorResponse.Error.Code != mcp.INVALID_PARAMS {
		t.Fatalf("removed sql_query error code = %d, want %d", errorResponse.Error.Code, mcp.INVALID_PARAMS)
	}

	// Exercise a typed handler that validates its request before accessing storage.
	// This proves legitimate tools are not merely listed; their handlers remain callable.
	response = s.HandleMessage(context.Background(), []byte(`{
		"jsonrpc":"2.0","id":3,"method":"tools/call",
		"params":{"name":"get_workout","arguments":{}}
	}`))
	payload, err = json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal typed tool response: %v", err)
	}
	if !strings.Contains(string(payload), "external_id is required") {
		t.Fatalf("typed tool handler was not usable: %s", payload)
	}
}

// writeTools lists registered tools that modify data. It is empty today: every
// Health MCP tool only reads. A new writing tool must be added here
// deliberately; every other tool must advertise read-only annotations.
var writeTools = map[string]bool{}

func TestBuildServerMarksEveryReadToolReadOnly(t *testing.T) {
	s := buildServer(nil)
	response := s.HandleMessage(context.Background(), []byte(`{
		"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}
	}`))
	payload, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal tools/list response: %v", err)
	}
	var envelope struct {
		Result struct {
			Tools []mcp.Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		t.Fatalf("decode tools/list response: %v\n%s", err, payload)
	}
	if len(envelope.Result.Tools) == 0 {
		t.Fatal("tools/list returned no tools")
	}
	listed := map[string]bool{}
	for _, tool := range envelope.Result.Tools {
		listed[tool.Name] = true
		if writeTools[tool.Name] {
			continue
		}
		a := tool.Annotations
		if a.ReadOnlyHint == nil || !*a.ReadOnlyHint {
			t.Errorf("tool %q must advertise readOnlyHint=true", tool.Name)
		}
		if a.DestructiveHint == nil || *a.DestructiveHint {
			t.Errorf("tool %q must advertise destructiveHint=false", tool.Name)
		}
		if a.IdempotentHint == nil || !*a.IdempotentHint {
			t.Errorf("tool %q must advertise idempotentHint=true", tool.Name)
		}
		if a.OpenWorldHint == nil || *a.OpenWorldHint {
			t.Errorf("tool %q must advertise openWorldHint=false", tool.Name)
		}
	}
	for name := range writeTools {
		if !listed[name] {
			t.Errorf("writeTools lists %q, which is not registered", name)
		}
	}
}

func TestHealthBriefingDelayedMCPValues(t *testing.T) {
	b := health.BriefingResponse{Date: "2026-12-07", ReadinessServing: &health.ReadinessServingState{Status: "stale"},
		ReadinessLatest: &health.DatedValue{Date: "2026-12-06", Value: 0},
		EnergyBank:      &health.EnergyBank{ValueDate: "2026-12-05", Current: 44, ActionVerdict: health.InsufficientData},
		EnergyLatest:    &health.DatedValue{Date: "2026-12-05", Value: 44},
		TodayGuidance:   &health.DashboardTodayGuidance{Action: "rest", Reason: "Current restriction"}}
	result, err := jsonResult(b)
	if err != nil || result.IsError || len(result.Content) != 1 {
		t.Fatal("briefing serialization")
	}
	var decoded health.BriefingResponse
	if err := json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ReadinessLatest == nil || *decoded.ReadinessLatest != *b.ReadinessLatest ||
		decoded.EnergyLatest == nil || *decoded.EnergyLatest != *b.EnergyLatest ||
		decoded.EnergyBank == nil || decoded.EnergyBank.ValueDate != b.EnergyLatest.Date ||
		decoded.EnergyBank.ActionVerdict != health.InsufficientData ||
		decoded.TodayGuidance == nil || decoded.TodayGuidance.Action != "rest" || decoded.TodayGuidance.Reason != "Current restriction" {
		t.Fatal("lost dates, zero or expired advice")
	}
}
