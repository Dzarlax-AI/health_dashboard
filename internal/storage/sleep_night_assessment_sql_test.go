package storage

import (
	"context"
	"math"
	"testing"

	"health-receiver/internal/health"
)

// webComposition is the oracle: a line-by-line port of sleepComposition and
// buildSleepDays in apps/web/src/features/sleep/model.ts (missing values are 0).
func webComposition(r health.SleepRow) (coverage string, inBed float64, pct [4]float64, ok bool) {
	v := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}
	deepRaw, remRaw, coreRaw, unspRaw := v(r.Deep), v(r.REM), v(r.Core), v(r.Unspecified)
	rawTotal := v(r.Total)
	if rawTotal <= 0 {
		rawTotal = deepRaw + remRaw + coreRaw + unspRaw
	}
	if !(rawTotal > 0 || deepRaw+remRaw+coreRaw+unspRaw > 0) {
		return "", 0, pct, false
	}
	const tol = 0.08
	total, awake := math.Max(rawTotal, 0), math.Max(v(r.Awake), 0)
	deep, rem, core, unspecified := math.Max(deepRaw, 0), math.Max(remRaw, 0), math.Max(coreRaw, 0), math.Max(unspRaw, 0)
	var asleep float64
	var shares [4]float64
	if deep <= tol && rem <= tol && core > 0 && unspecified <= tol {
		asleep = core
		if total > 0 {
			asleep = total
		}
		coverage, inBed, shares = "coarse", asleep+awake, [4]float64{0, 0, 0, asleep}
	} else {
		known := deep + rem + core + unspecified
		target := known
		if total > 0 {
			target = total
		}
		gap := math.Max(target-known, 0)
		resolved := unspecified + gap
		asleep = deep + rem + core + resolved
		coverage = "complete"
		if gap > tol || math.Abs(asleep-target) > tol {
			coverage = "partial"
		}
		inBed = math.Max(target, asleep) + awake
		shares = [4]float64{deep, rem, core, resolved}
	}
	for i := range shares {
		pct[i] = shares[i] / asleep * 100
	}
	return coverage, inBed, pct, true
}

func TestSleepNightAssessmentMatchesGoOracles(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	p := func(v float64) *float64 { return &v }
	rows := []health.SleepRow{
		{Date: "2031-01-01"}, // empty history
		{Date: "2031-01-02", Awake: p(0.5)},
		{Date: "2031-01-03", Total: p(7.5), Deep: p(1.5), REM: p(1.5), Core: p(4.5), Awake: p(0.5)}, // complete
		{Date: "2031-01-04", Total: p(7), Deep: p(1.5), REM: p(1.5), Core: p(4)},                    // structural zero
		{Date: "2031-01-05", Total: p(7)},                                                           // total only: partial, all unspecified
		{Date: "2031-01-06", Total: p(6.5), Core: p(6.5), Awake: p(0.3)},                            // core-only: coarse
		{Date: "2031-01-07", Core: p(5)},                                                            // core-only, no total
		{Date: "2031-01-08", Total: p(7), Deep: p(0.08), Core: p(6.9)},                              // coarse tolerance edge (inside)
		{Date: "2031-01-09", Total: p(7), Deep: p(0.0801), Core: p(6.9)},                            // coarse tolerance edge (outside)
		{Date: "2031-01-10", Total: p(7), Deep: p(2), REM: p(1.5), Core: p(3.5)},                    // exact sum
		{Date: "2031-01-11", Total: p(7), Deep: p(2), REM: p(1.5), Core: p(3.42)},                   // gap 0.08000000000000007 (outside)
		{Date: "2031-01-12", Total: p(7), Deep: p(2), REM: p(1.5), Core: p(3.43)},                   // gap 0.07 (inside)
		{Date: "2031-01-13", Total: p(6), Deep: p(2), REM: p(1.5), Core: p(3.5)},                    // stages exceed total
		{Date: "2031-01-14", Total: p(6.9), Deep: p(2), REM: p(1.5), Core: p(3.5)},                  // stages exceed total within tolerance
		{Date: "2031-01-15", Total: p(0), Deep: p(2), REM: p(1.5), Core: p(3), Unspecified: p(0.5)}, // zero total falls back to staged sum
		{Date: "2031-01-16", Total: p(7), Unspecified: p(7)},                                        // unspecified only
		{Date: "2031-01-17", Total: p(7), Deep: p(-1), REM: p(2), Core: p(5), Awake: p(-0.2)},       // negatives clamp
		{Date: "2031-01-18", Total: p(3.949), Core: p(3.949), Awake: p(0.1)},                        // efficiency threshold
		{Date: "2031-01-19", Total: p(14.001), Core: p(14), Deep: p(0.5)},                           // over range
	}
	got, err := db.AssessSleepNights(context.Background(), rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		a, ok := got[r.Date]
		if !ok {
			t.Fatalf("%s missing", r.Date)
		}
		wantEff := health.ComputeSleepEfficiency(r)
		if a.Efficiency.Eligible != wantEff.Eligible || a.Efficiency.EligibilityReason != wantEff.EligibilityReason || !sameOptionalFloat(a.Efficiency.Efficiency, wantEff.Efficiency) {
			t.Errorf("%s efficiency=%#v oracle=%#v", r.Date, a.Efficiency, wantEff)
		}
		cov, inBed, pct, has := webComposition(r)
		if !has {
			if a.Coverage != "" || a.InBedHours != nil || a.StagePct != nil {
				t.Errorf("%s expected no composition, got %#v", r.Date, a)
			}
			continue
		}
		if a.Coverage != cov {
			t.Errorf("%s coverage=%q oracle=%q", r.Date, a.Coverage, cov)
		}
		if a.InBedHours == nil || math.Abs(*a.InBedHours-inBed) > 1e-9 {
			t.Errorf("%s in_bed=%v oracle=%v", r.Date, a.InBedHours, inBed)
		}
		if a.StagePct == nil {
			t.Errorf("%s stage_pct missing", r.Date)
			continue
		}
		gotPct := [4]float64{a.StagePct.Deep, a.StagePct.REM, a.StagePct.Core, a.StagePct.Unspecified}
		for i := range gotPct {
			if math.Abs(gotPct[i]-pct[i]) > 1e-9 {
				t.Errorf("%s stage_pct=%v oracle=%v", r.Date, gotPct, pct)
				break
			}
		}
	}
	// Spot-check the rule itself so the oracle cannot drift silently.
	for date, want := range map[string]string{
		"2031-01-03": "complete", "2031-01-05": "partial", "2031-01-06": "coarse", "2031-01-07": "coarse",
		"2031-01-08": "coarse", "2031-01-09": "complete", "2031-01-11": "partial", "2031-01-12": "complete",
	} {
		if got[date].Coverage != want {
			t.Errorf("%s coverage=%q want %q", date, got[date].Coverage, want)
		}
	}
}
