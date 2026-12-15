package ui

import "testing"

func TestJournalQueryBoundary(t *testing.T) {
	for _, raw := range []string{"schema=owner", "slot=overall&slot=energy", "id=bad", "from=2026-02-30", "from=2026-12-12&to=2026-12-01", "outcome=invalid", "slot=all", "cursor=broken", "id=00000000-0000-0000-0000-000000000000", "slot=%zz"} {
		if _, ok := parseJournalQuery(raw); ok {
			t.Errorf("unexpectedly valid %q", raw)
		}
	}
	q, ok := parseJournalQuery("from=2026-02-01&to=2026-02-28&slot=workout&outcome=rejected")
	if !ok || q.Slot != "workout" || q.Outcome != "rejected" || q.From != "2026-02-01" || q.To != "2026-02-28" {
		t.Fatal(q)
	}
}
