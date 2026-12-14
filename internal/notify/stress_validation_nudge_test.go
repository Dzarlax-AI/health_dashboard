package notify

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

type stressMonthFixture struct {
	values      map[string]string
	verdict     string
	end         string
	days, calls int
	fail        bool
}

func (f *stressMonthFixture) GetSettingStrictContext(_ context.Context, key string) (string, error) {
	return f.values[key], nil
}
func (f *stressMonthFixture) ComputeStressValidationReport(_ context.Context, tz, end string, days int) (health.ValidationReport, error) {
	f.calls++
	f.end, f.days = end, days
	return health.ValidationReport{Verdict: f.verdict}, nil
}
func (f *stressMonthFixture) SaveSettings(v map[string]string) error {
	if f.fail {
		return errors.New("test write failure")
	}
	f.values = v
	return nil
}

func TestStressValidationChecksCompletedMonthOnce(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2028, 3, 1, 8, 0, 0, 0, loc)
	f := &stressMonthFixture{verdict: "weak"}
	if ok, _ := checkStressMonth(t.Context(), f, now); ok || f.end != "2028-03-01" || f.days != 29 {
		t.Fatal("incorrect February window")
	}
	f.verdict = "validated"
	if ok, _ := checkStressMonth(t.Context(), f, now.AddDate(0, 0, 30)); ok || f.calls != 1 {
		t.Fatal("repeated check after weak result")
	}
	if ok, _ := checkStressMonth(t.Context(), f, now.AddDate(0, 1, 0)); !ok || f.end != "2028-04-01" || f.days != 31 {
		t.Fatal("missing March transition across DST")
	}
	if ok, _ := checkStressMonth(t.Context(), f, now.AddDate(0, 2, 0)); ok || f.days != 30 {
		t.Fatal("repeated positive notification")
	}
	f = &stressMonthFixture{verdict: "validated", fail: true}
	if ok, _ := checkStressMonth(t.Context(), f, now); ok {
		t.Fatal("sent despite failed persistence")
	}
}

func TestStressValidationMessageIsObservational(t *testing.T) {
	for _, lang := range []string{"ru", "en", "sr"} {
		msg, err := stressValidationNudgeRender(t.Context(), nil, Config{Lang: lang}, "https://example.org")
		if err != nil || strings.Contains(msg, "stress_drain_enabled") || strings.Contains(msg, "{") || !strings.Contains(msg, "/admin") {
			t.Fatalf("bad message for %s", lang)
		}
	}
}
