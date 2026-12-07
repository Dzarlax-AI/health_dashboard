package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/energy_display_v1.sql
var energyDisplayMacro string

// EnergyDisplaySQL evaluates the energy display macro on a caller-owned
// relation with columns bank, drain_delta and stale.
func EnergyDisplaySQL(input string) string {
	return strings.ReplaceAll(macroBody(energyDisplayMacro), "{{ input }}", input)
}
