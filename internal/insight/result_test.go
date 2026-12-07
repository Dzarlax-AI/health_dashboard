package insight

import "testing"

func TestParseResultAcceptsReadableFormulaVersions(t *testing.T) {
	for _, v := range []int{1, 2} {
		r, err := ParseResult([]byte(`{"schema":"` + SchemaFor(v) + `","policy_rev":"p"}`))
		if err != nil || r.Version != v {
			t.Fatalf("version %d: %+v %v", v, r, err)
		}
	}
	for _, schema := range []string{"insight_day/0", "insight_day/3", "insight_day", "readiness/1", ""} {
		if _, err := ParseResult([]byte(`{"schema":"` + schema + `"}`)); err == nil {
			t.Fatalf("schema %q must be rejected", schema)
		}
	}
	if WriteFormulaVersion != 1 {
		t.Fatalf("V30-1 keeps writing insight_day/1, got %d", WriteFormulaVersion)
	}
}
