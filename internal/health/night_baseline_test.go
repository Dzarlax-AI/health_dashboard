package health

import (
	"fmt"
	"math"
	"testing"
	"time"
)

const nbDate = "2036-03-20"

func nbDay(offset int) string {
	d, _ := time.Parse("2006-01-02", nbDate)
	return d.AddDate(0, 0, -offset).Format("2006-01-02")
}

func nbObs(age int, v float64, cohort string) NightObservation {
	return NightObservation{Date: nbDay(age), Value: v, Source: cohort, Epoch: "e1", Method: "median"}
}

// nbSeries: today (age 0) plus baseline nights at the given ages, values alternating around base.
func nbSeries(today float64, ages []int, base, amp float64) []NightObservation {
	out := []NightObservation{nbObs(0, today, "W")}
	for i, a := range ages {
		v := base + amp
		if i%2 == 1 {
			v = base - amp
		}
		out = append(out, nbObs(a, v, "W"))
	}
	return out
}

func ageRange(from, to int) []int {
	var r []int
	for a := from; a <= to; a++ {
		r = append(r, a)
	}
	return r
}

func TestNightBaselineBoundsAndCohort(t *testing.T) {
	obs := nbSeries(60, ageRange(7, 29), 50, 3)
	// outside the window: D-6 and D-30 must not count, nor must another source or epoch
	obs = append(obs, nbObs(6, 99, "W"), nbObs(30, 99, "W"), nbObs(10, 99, "Other"))
	other := nbObs(11, 99, "W")
	other.Epoch = "e2"
	obs = append(obs, other)
	b := BuildNightBaseline(NightChannelHR, nbDate, obs)
	if b.Reason != "" || b.N != 23 {
		t.Fatalf("baseline n=%d reason=%q, want 23 nights D-29..D-7 of the cohort", b.N, b.Reason)
	}
	if b.Cohort != "W | e1 | median" {
		t.Fatalf("cohort %q", b.Cohort)
	}
	if b.Mean < 49 || b.Mean > 51 {
		t.Fatalf("a foreign value leaked into the mean: %v", b.Mean)
	}
}

func TestNightBaselineWarmingSixVersusSeven(t *testing.T) {
	six := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, ageRange(7, 12), 50, 3))
	if six.Reason != NightBaselineCohortWarming || six.N != 6 || six.ZToday(NightEstimatorMeanSD) != nil {
		t.Fatalf("6 nights must warm: %+v", six)
	}
	seven := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, ageRange(7, 13), 50, 3))
	if seven.Reason != "" || seven.N != 7 || seven.ZToday(NightEstimatorMeanSD) == nil {
		t.Fatalf("7 nights must be usable: %+v", seven)
	}
}

func TestNightBaselineAbsentObservation(t *testing.T) {
	obs := nbSeries(60, ageRange(7, 20), 50, 3)[1:] // no night of D
	b := BuildNightBaseline(NightChannelHRV, nbDate, obs)
	if b.Reason != NightBaselineNoObservation || b.ZToday(NightEstimatorMeanSD) != nil || b.ZToday(NightEstimatorMedianMAD) != nil {
		t.Fatalf("absent observation: %+v", b)
	}
}

func TestNightBaselineEstimators(t *testing.T) {
	// 14 nights: seven at 48, seven at 52 -> mean 50, population sd 2, median 50, MAD 2 * 1.4826.
	obs := nbSeries(56, ageRange(7, 20), 50, 2)
	b := BuildNightBaseline(NightChannelHR, nbDate, obs)
	if math.Abs(b.Mean-50) > 1e-9 || math.Abs(b.SD-2) > 1e-9 || math.Abs(b.Median-50) > 1e-9 || math.Abs(b.MAD-2*1.4826) > 1e-9 {
		t.Fatalf("stats %+v", b)
	}
	if z := b.ZToday(NightEstimatorMeanSD); z == nil || math.Abs(*z-3) > 1e-9 {
		t.Fatalf("mean_sd z %v", z)
	}
	if z := b.ZToday(NightEstimatorMedianMAD); z == nil || math.Abs(*z-6/(2*1.4826)) > 1e-9 {
		t.Fatalf("median_mad z %v", z)
	}
	if b.ZToday("nope") != nil {
		t.Fatal("unknown estimator must give nil")
	}
}

func TestNightBaselineSpreadFloors(t *testing.T) {
	// A constant heart rate series: SD and MAD would be 0; both floor to 1 bpm.
	hr := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(53, ageRange(7, 20), 50, 0))
	if hr.SD != NightSpreadFloorHRBpm || hr.MAD != NightSpreadFloorHRBpm {
		t.Fatalf("hr floors: sd=%v mad=%v", hr.SD, hr.MAD)
	}
	if z := hr.ZToday(NightEstimatorMeanSD); z == nil || math.Abs(*z-3) > 1e-9 {
		t.Fatalf("hr floored z %v", z)
	}
	// A constant HRV series at 40 ms on the ln scale: floor is ln(1.05); today 46 ms.
	hrv := BuildNightBaseline(NightChannelHRV, nbDate, nbSeries(46, ageRange(7, 20), 40, 0))
	want := math.Log1p(NightSpreadFloorHRVFraction)
	if hrv.Scale != NightScaleLn || math.Abs(hrv.SD-want) > 1e-9 || math.Abs(hrv.MAD-want) > 1e-9 {
		t.Fatalf("hrv floors: scale=%s sd=%v mad=%v want %v", hrv.Scale, hrv.SD, hrv.MAD, want)
	}
	if z := hrv.ZToday(NightEstimatorMedianMAD); z == nil || math.Abs(*z-math.Log(46.0/40)/want) > 1e-9 {
		t.Fatalf("hrv floored z %v", z)
	}
	// A spread above the floor is untouched.
	wide := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, ageRange(7, 20), 50, 4))
	if math.Abs(wide.SD-4) > 1e-9 {
		t.Fatalf("spread above the floor changed: %v", wide.SD)
	}
}

func TestNightBaselineNoObservationOnEmpty(t *testing.T) {
	if b := BuildNightBaseline(NightChannelHR, nbDate, nil); b.Reason != NightBaselineNoObservation {
		t.Fatal(fmt.Sprint(b))
	}
}

// Freshness (stage 5): at least NightBaselineFreshMinNights baseline nights dated D-20..D-7, otherwise Usability
// is "stale"; Reason and ZToday keep the stage 4 meaning for the consumers not yet on Usability.
func TestNightBaselineFreshness(t *testing.T) {
	old := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, ageRange(21, 29), 50, 3))
	if old.N != 9 || old.Fresh != 0 || old.Reason != "" || old.Usability() != NightBaselineStale || old.ZToday(NightEstimatorMeanSD) == nil {
		t.Fatalf("old-only baseline: %+v usability %q", old, old.Usability())
	}
	two := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, append(ageRange(21, 29), 20, 7), 50, 3))
	if two.Fresh != 2 || two.Usability() != NightBaselineStale {
		t.Fatalf("two fresh nights: %+v", two)
	}
	three := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, append(ageRange(21, 29), 20, 14, 7), 50, 3))
	if three.Fresh != 3 || three.Usability() != "" {
		t.Fatalf("three fresh nights: %+v", three)
	}
	// D-21 is not fresh, D-20 is.
	edge := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, append(ageRange(22, 29), 21, 20), 50, 3))
	if edge.Fresh != 1 {
		t.Fatalf("fresh window edge: %+v", edge)
	}
	// Warming wins over stale.
	warm := BuildNightBaseline(NightChannelHR, nbDate, nbSeries(60, ageRange(25, 29), 50, 3))
	if warm.Usability() != NightBaselineCohortWarming {
		t.Fatalf("warming: %q", warm.Usability())
	}
}

// The unit is the date: a repeated date counts once; a value <= 0 is no night on either channel.
func TestNightBaselineCountsDatesAndSkipsNonPositive(t *testing.T) {
	obs := nbSeries(60, ageRange(7, 12), 50, 3)
	obs = append(obs, nbObs(7, 80, "W"), nbObs(8, 80, "W")) // repeated dates
	if b := BuildNightBaseline(NightChannelHR, nbDate, obs); b.N != 6 || b.Reason != NightBaselineCohortWarming {
		t.Fatalf("repeated dates must not reach the minimum: %+v", b)
	}
	obs = append(nbSeries(60, ageRange(7, 13), 50, 3), nbObs(14, 0, "W"), nbObs(15, -1, "W"))
	if b := BuildNightBaseline(NightChannelHR, nbDate, obs); b.N != 7 {
		t.Fatalf("non-positive heart-rate nights counted: %+v", b)
	}
	zero := nbSeries(0, ageRange(7, 20), 50, 3)
	if b := BuildNightBaseline(NightChannelHR, nbDate, zero); b.Reason != NightBaselineNoObservation {
		t.Fatalf("a 0 night of D is no observation: %+v", b)
	}
}
