package dbtmetrics

import (
	"os"
	"strings"
	"testing"
)

// The tile calls low readings "repeated" by the same counts as the illness
// evidence. A threshold changed in one macro only fails here.
func TestOxygenDayUsesTheIllnessThresholds(t *testing.T) {
	illness, err := os.ReadFile("macros/illness_pattern_signals_v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"below92 >= 3", "below94 >= 2"} {
		if !strings.Contains(string(illness), rule) || !strings.Contains(OxygenLowLevelSQL("$1"), "t."+rule) || !strings.Contains(OxygenDaySQL, rule) {
			t.Errorf("rule %q must stand in every oxygen macro", rule)
		}
	}
	for _, level := range []string{"qty < 94", "qty < 92"} {
		if !strings.Contains(OxygenClusterRowsSQL, level) || !strings.Contains(OxygenDaySQL, level) {
			t.Errorf("level %q must stand in both macros", level)
		}
	}
}
