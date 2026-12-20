package explain

import (
	"testing"

	"health-receiver/internal/health"
)

func TestScreenEnergySplit(t *testing.T) {
	for _, lang := range []string{"ru", "en", "sr"} {
		c := map[string]float64{"drain": 10.5, "drain_activity": 10.25, "drain_heart": .25, "drain_heart_enabled": 1}
		bank := &health.EnergyBank{DrainSoFar: 11, SnapshotComponents: c}
		split := func() *ExplanationBlock {
			e := health.NewEnergyExplanation("2026-03-01", bank, bank.RestoreDelta, bank.SnapshotComponents)
			v := PresentScreenEnergy(e, bank, DefaultCatalog, lang)
			for _, b := range v.Blocks {
				if b.ID == "energy.drain" {
					return &b
				}
			}
			return nil
		}
		if s := split(); s == nil || *s.Items[1].Value != -.25 || *s.Items[0].Value != -10.25 {
			t.Fatal(s)
		}
		bank.DrainSoFar = 10
		if split() != nil {
			t.Fatal("mismatched total")
		}
		delete(c, "drain_heart")
		if split() != nil {
			t.Fatal("unexplained difference")
		}
		c["drain"] = 10.25
		pending := split().Items[1]
		c["drain_heart_enabled"] = 0
		off := split().Items[1]
		if pending.Value != nil || off.Value != nil || off.Text == pending.Text {
			t.Fatal(off, pending)
		}
		c["drain_heart_enabled"] = 1
		c["drain_heart"] = 0
		if h := split().Items[1]; h.Value == nil || *h.Value != 0 {
			t.Fatal(h)
		}
		bank.Flags = []string{"activity_pending"}
		if split().Type != BlockText {
			t.Fatal("pending activity")
		}
		bank.Flags = nil
		bank.SnapshotComponents = nil
		if split() != nil {
			t.Fatal("legacy snapshot")
		}
	}
}
