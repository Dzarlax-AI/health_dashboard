package storage

import (
	"strings"
	"testing"
)

func TestSleepBalanceOutputWindows(t *testing.T) {
	for _, c := range []struct {
		changed []string
		through string
		want    string
	}{
		{[]string{"2026-01-01"}, "2026-02-01", "2026-01-01..2026-01-14"},
		{[]string{"2026-01-01"}, "2026-01-05", "2026-01-01..2026-01-05"},
		{[]string{"2026-01-01", "2026-01-10"}, "2026-02-01", "2026-01-01..2026-01-23"},
		{[]string{"1970-01-01", "junk"}, "2026-02-01", ""},
		{[]string{"2026-01-01"}, "", ""},
	} {
		got := SleepBalanceOutputWindows(c.changed, c.through)
		summary := ""
		if len(got) != 0 {
			summary = got[0] + ".." + got[len(got)-1]
			for i := 1; i < len(got); i++ {
				if got[i] <= got[i-1] {
					t.Fatalf("%v: unsorted or duplicate %v", c.changed, got)
				}
			}
		}
		if summary != c.want {
			t.Fatalf("%v through %s = %s (%s)", c.changed, c.through, summary, strings.Join(got, ","))
		}
	}
	if got := SleepBalanceOutputWindows([]string{"2026-01-01", "2026-01-10"}, "2026-02-01"); len(got) != 23 {
		t.Fatalf("union has %d dates, want 23", len(got))
	}
}
