package mcpserver

import (
	"encoding/json"
	"testing"

	"health-receiver/internal/storage"
)

func f(v float64) *float64 { return &v }

func vals(value float64, n int) storage.MCPPeriodValues {
	return storage.MCPPeriodValues{Value: f(value), Min: f(value), Max: f(value), AvgPerDay: f(value / float64(n)), DataPoints: n, DaysWithData: n}
}

func roundTrip(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func period(t *testing.T, m map[string]any, k string) map[string]any {
	t.Helper()
	return m[k].(map[string]any)
}

func TestPeriodCompareNoData(t *testing.T) {
	empty := storage.MCPPeriodValues{}
	cases := []struct {
		name       string
		a, b       storage.MCPPeriodValues
		aNo, bNo   bool
		wantReason string
		pct        *float64
	}{
		{"empty A", empty, vals(10, 2), true, false, "no data in period A", nil},
		{"empty B", vals(10, 2), empty, false, true, "no data in period B", nil},
		{"both empty", empty, empty, true, true, "no data in both periods", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := roundTrip(t, buildPeriodCompare("m", "SUM", "2026-03-01", "2026-03-07", "2026-03-08", "2026-03-14", tc.a, tc.b, tc.pct))
			if out["change_pct"] != nil || out["change_reason"] != tc.wantReason {
				t.Fatalf("change: %v / %v", out["change_pct"], out["change_reason"])
			}
			for k, no := range map[string]bool{"period_a": tc.aNo, "period_b": tc.bNo} {
				p := period(t, out, k)
				if no {
					if p["status"] != "no_data" || p["value"] != nil || p["min"] != nil || p["max"] != nil || p["avg_per_day_with_data"] != nil || p["days_with_data"].(float64) != 0 {
						t.Fatalf("%s must be no_data/null: %v", k, p)
					}
				} else if p["status"] != "ok" || p["value"] == nil {
					t.Fatalf("%s must be ok: %v", k, p)
				}
			}
		})
	}
}

func TestPeriodCompareMeasuredZeroStaysZero(t *testing.T) {
	zero := storage.MCPPeriodValues{Value: f(0), Min: f(0), Max: f(0), AvgPerDay: f(0), DataPoints: 3, DaysWithData: 3}
	out := roundTrip(t, buildPeriodCompare("step_count", "SUM", "2026-03-01", "2026-03-07", "2026-03-08", "2026-03-14", vals(70, 7), zero, f(-100)))
	b := period(t, out, "period_b")
	if b["status"] != "ok" || b["value"] == nil || b["value"].(float64) != 0 {
		t.Fatalf("measured zero lost: %v", b)
	}
	if out["change_pct"].(float64) != -100 {
		t.Fatalf("change_pct %v", out["change_pct"])
	}
	// Period A measured zero: change is undefined, with its own reason.
	out = roundTrip(t, buildPeriodCompare("m", "SUM", "2026-03-01", "2026-03-07", "2026-03-08", "2026-03-14", zero, vals(5, 1), nil))
	if out["change_pct"] != nil || out["change_reason"] != "period A value is 0, percent change is undefined" {
		t.Fatalf("zero A: %v", out)
	}
	if period(t, out, "period_a")["status"] != "ok" {
		t.Fatal("zero A must be ok")
	}
}

func TestPeriodCompareCoverage(t *testing.T) {
	// 3 days with data out of 7 calendar days; total 30 -> 10 per day with data.
	a := storage.MCPPeriodValues{Value: f(30), Min: f(5), Max: f(15), AvgPerDay: f(10), DataPoints: 3, DaysWithData: 3}
	out := roundTrip(t, buildPeriodCompare("step_count", "SUM", "2026-03-01", "2026-03-07", "2026-03-08", "2026-03-14", a, vals(70, 7), f(133.3)))
	pa := period(t, out, "period_a")
	if pa["days_with_data"].(float64) != 3 || pa["days_in_period"].(float64) != 7 {
		t.Fatalf("days: %v", pa)
	}
	if c := pa["coverage"].(float64); c < 0.428 || c > 0.429 {
		t.Fatalf("coverage %v", c)
	}
	if pa["avg_per_day_with_data"].(float64) != 10 {
		t.Fatalf("avg %v", pa["avg_per_day_with_data"])
	}
	if pb := period(t, out, "period_b"); pb["coverage"].(float64) != 1 {
		t.Fatalf("b coverage %v", pb["coverage"])
	}
}

func TestTemperatureChangeIsAbsolute(t *testing.T) {
	out := buildPeriodCompare("wrist_temperature", "AVG", "2026-01-01", "2026-01-01", "2026-01-02", "2026-01-02", vals(30, 1), vals(31, 1), f(3.3))
	if out["change_pct"] != nil || out["change_absolute"] != 1.0 {
		t.Fatal(out)
	}
}
