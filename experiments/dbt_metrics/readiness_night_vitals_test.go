package dbtmetrics

import (
	"regexp"
	"strings"
	"testing"
)

func TestReadinessNightVitalsSQLResolvesEveryPlaceholder(t *testing.T) {
	sql := ReadinessNightVitalsSQL("n_rel", "e_rel", "p_rel", "h_rel", "x_rel")
	if strings.Contains(sql, "{{") || strings.Contains(sql, "{%") {
		t.Fatalf("unresolved template text in macro body")
	}
	for _, rel := range []string{"n_rel", "e_rel", "p_rel", "h_rel", "x_rel"} {
		if !strings.Contains(sql, rel) {
			t.Fatalf("relation %s not substituted", rel)
		}
	}
}

func TestBriefingNightVitalsSQLSharesReceiptDecoding(t *testing.T) {
	sql := BriefingNightVitalsSQL("v.wake_date")
	if strings.Contains(sql, "{{") || strings.Contains(sql, "{%") {
		t.Fatal("unresolved template text in the briefing query")
	}
	if count := strings.Count(sql, "from health_records h"); count != 1 {
		t.Fatalf("receipt table reads in the shared briefing query = %d, want 1", count)
	}
}

func TestReadinessReceiptCandidateKeys(t *testing.T) {
	sql := ReadinessHRVObservationSQL("$1::text", "$2::text")
	match := regexp.MustCompile(`h\.payload collate "C" ~ '([^']+)'`).FindStringSubmatch(sql)
	if len(match) != 2 {
		t.Fatal("missing receipt candidate predicate")
	}
	candidate := regexp.MustCompile(match[1])
	for _, tc := range []struct {
		sample string
		want   bool
	}{
		{`{"qty":42,"date":"2030-06-01","source":"Watch"}`, false},
		{`{"method":null}`, true},
		{`{"identifier":"HKQuantityTypeIdentifierHeartRateVariabilitySDNN"}`, true},
		{`{"start_at":"invalid"}`, true},
		{`{"end_at":null}`, true},
		{`{"\u006dethod":"rmssd"}`, true},
	} {
		if got := candidate.MatchString(tc.sample); got != tc.want {
			t.Errorf("receipt candidate for %s = %t, want %t", tc.sample, got, tc.want)
		}
	}
}
