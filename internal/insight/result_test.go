package insight

import "testing"

func TestParseResultAcceptsReadableFormulaVersions(t *testing.T) {
	for _, v := range []int{1, 2, 3} {
		r, err := ParseResult([]byte(`{"schema":"` + SchemaFor(v) + `","policy_rev":"p"}`))
		if err != nil || r.Version != v {
			t.Fatalf("version %d: %+v %v", v, r, err)
		}
	}
	for _, schema := range []string{"insight_day/0", "insight_day/4", "insight_day", "readiness/1", ""} {
		if _, err := ParseResult([]byte(`{"schema":"` + schema + `"}`)); err == nil {
			t.Fatalf("schema %q must be rejected", schema)
		}
	}
	if WriteFormulaVersion != 3 {
		t.Fatalf("V30b writes insight_day/3, got %d", WriteFormulaVersion)
	}
}
