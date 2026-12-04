package dbtmetrics

import (
	"os"
	"strings"
	"testing"
)

// The semantic HRV workout window model must not carry a hardcoded profile
// clock. Its calendar join resolves the zone from the explicit override, the
// tenant settings.timezone row, and finally UTC.
func TestSemanticHRVWorkoutWindowsResolvesTenantZone(t *testing.T) {
	body, err := os.ReadFile("models/semantic_hrv_workout_windows_v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(body)
	if strings.Contains(sql, "Europe/Belgrade") {
		t.Fatal("semantic_hrv_workout_windows_v1 hardcodes a profile timezone")
	}
	for _, want := range []string{
		"report_zone as (",
		"where s.key='timezone'",
		"join pg_timezone_names t on t.name=s.value",
		"'UTC') as name",
		"at time zone (select name from report_zone)",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("missing tenant zone resolution fragment %q", want)
		}
	}
}
