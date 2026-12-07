package health

import "testing"

// The verdict and its reason are computed by the energy_guidance_v1 macro;
// storage/energy_golden_test.go pins them. Only the cold-start bands live here.

func TestDefaultV2VerdictBands_Sane(t *testing.T) {
	b := DefaultV2VerdictBands()
	if !(b.Rest < b.Recovery && b.Recovery < b.PushHard) {
		t.Errorf("default bands must be monotonic; got rest=%d recovery=%d push=%d",
			b.Rest, b.Recovery, b.PushHard)
	}
	if b.Source != "default" {
		t.Errorf("default Source should be 'default', got %q", b.Source)
	}
}
