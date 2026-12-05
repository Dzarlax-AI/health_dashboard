package handler

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

func TestEpochDropsLogOneSummaryWithoutClientText(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(log.Writer())

	body := []byte(`{"data":{"metrics":[{"name":"active_energy","units":"kcal","data":[
		{"date":"1970-01-01 00:00:00 +0000","qty":1,"source":"SECRET-SOURCE"},
		{"date":"1970-01-01 00:01:00 +0000","qty":2,"source":"SECRET-SOURCE"},
		{"date":"2026-01-01 00:00:00 +0000","qty":3,"source":"Watch"}]}]}}`)
	parsed, err := parseMetricPayload(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 1 {
		t.Fatalf("kept %d points, want 1", len(parsed.Points))
	}
	out := buf.String()
	if got := strings.Count(out, "[QUALITY]"); got != 1 {
		t.Fatalf("want one summary line, got %d:\n%s", got, out)
	}
	if !strings.Contains(out, "2 points (active_energy=2)") {
		t.Fatalf("summary lacks metric counts:\n%s", out)
	}
	if strings.Contains(out, "SECRET-SOURCE") || strings.Contains(out, "1970-01-01 00") {
		t.Fatalf("log leaks client text:\n%s", out)
	}
}
