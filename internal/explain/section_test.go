package explain

import (
	"testing"

	"health-receiver/internal/health"
)

func TestPresentSectionSleepAndRecovery(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	sleep := &health.BriefingSection{Status: "good", Steps: []health.SectionStep{
		{Key: "duration", Value: f(7.2), Points: 3, Max: 3},
		{Key: "deep", Value: f(18), Points: 2, Max: 2},
		{Key: "awake", Value: f(0.3), Points: 1, Max: 1},
		{Key: "regularity", Value: f(80), Points: 1, Max: 1},
		{Key: "total", Points: 7, Max: 7},
	}}
	rec := &health.BriefingSection{Status: "fair", Steps: []health.SectionStep{
		{Key: "hrv", Value: f(52), Aux: f(48), Points: 2, Max: 2},
		{Key: "rhr", Value: f(58), Points: 1, Max: 2},
	}}
	for _, lang := range []string{"en", "ru", "sr"} {
		for key, sec := range map[string]*health.BriefingSection{KeySectionSleep: sleep, KeySectionRecovery: rec} {
			v := PresentSection(key, "2026-12-05", sec, nil, lang)
			if v.Status != "calculated" || len(v.Blocks) == 0 || v.Title == "" || v.Key != key {
				t.Fatalf("%s/%s: unexpected view %+v", key, lang, v)
			}
			none := PresentSection(key, "2026-12-05", nil, nil, lang)
			if none.Status != "no_data" {
				t.Fatalf("%s/%s: nil section must be no_data, got %q", key, lang, none.Status)
			}
		}
	}
}
