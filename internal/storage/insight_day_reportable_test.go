package storage

import (
	"testing"

	"health-receiver/internal/insight"
)

func TestInsightDayRevisionReportable(t *testing.T) {
	res := &insight.Result{}
	for _, c := range []struct {
		source string
		want   bool
	}{{insight.SourceExact, true}, {insight.SourceDelivered, true}, {insight.SourcePublished, false}, {insight.SourceFallback, false}} {
		rev := &InsightDayRevision{Source: c.source, Result: res, InputHash: "h"}
		if got := rev.Reportable(); got != c.want {
			t.Fatalf("%s: Reportable = %v, want %v", c.source, got, c.want)
		}
		if got := rev.Delivery() != nil; got != c.want {
			t.Fatalf("%s: Delivery present = %v, want %v", c.source, got, c.want)
		}
	}
	var nilRev *InsightDayRevision
	if nilRev.Reportable() {
		t.Fatal("nil revision must not be reportable")
	}
}
