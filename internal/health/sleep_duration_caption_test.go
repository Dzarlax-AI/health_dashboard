package health

import "testing"

func TestSleepDurationCaption(t *testing.T) {
	for delta, want := range map[int]string{-42: "less", -10: "less", -9: "usual", 0: "usual", 9: "usual", 10: "more", 35: "more"} {
		if got := SleepDurationCaption(delta); got != want {
			t.Errorf("delta %d: %q, want %q", delta, got, want)
		}
	}
}
