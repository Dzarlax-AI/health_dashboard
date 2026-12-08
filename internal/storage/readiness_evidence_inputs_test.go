package storage

import (
	"encoding/json"
	"testing"
)

func TestReadinessEvidenceInputsResolveStructuralZeroAwake(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	awakeOf := func(t *testing.T, raw []byte) any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		v, ok := m["awake"]
		if !ok {
			t.Fatal("awake key missing")
		}
		return v
	}
	cases := []struct {
		name                   string
		total, deep, rem, core *float64
		awake                  *float64
		want                   any
	}{
		{"stages sum to total: recorded zero", f(7), f(1), f(1.5), f(4.5), nil, 0.0},
		{"stages do not sum: unknown", f(7), f(1), f(1.5), f(3), nil, nil},
		{"recorded awake kept", f(7), f(1), f(1.5), f(4), f(0.5), 0.5},
		{"no night: unknown", nil, nil, nil, nil, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			latest := dailyScoreRow{date: "2026-12-08", slp: c.total, deep: c.deep, rem: c.rem, core: c.core, awake: c.awake}
			fresh := &dayRow{slp: c.total, deep: c.deep, rem: c.rem, core: c.core, awake: c.awake}
			l, fr, err := readinessEvidenceInputs(latest, fresh)
			if err != nil {
				t.Fatal(err)
			}
			if got := awakeOf(t, l); got != c.want {
				t.Fatalf("latest awake = %v, want %v", got, c.want)
			}
			if got := awakeOf(t, fr); got != c.want {
				t.Fatalf("fresh awake = %v, want %v", got, c.want)
			}
		})
	}
}
