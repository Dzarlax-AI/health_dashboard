package health

import (
	"testing"
	"time"
)

// alignedFixtureDay is one synthetic daily_scores row; Offset is days before
// LastDate.
type alignedFixtureDay struct {
	Offset                                int
	Sleep, Deep, REM, Core, Unspec, Awake *float64
	HRV, RHR, Resp, Steps                 *float64
}

// readerMetrics builds RawMetrics the way the storage reader does: dated
// rows in Daily plus the legacy per-metric slices compacted with
// appendIfPositive (each one drops its own missing days).
func readerMetrics(lastDate string, days []alignedFixtureDay) RawMetrics {
	last, _ := time.Parse(time.DateOnly, lastDate)
	d := RawMetrics{LastDate: lastDate}
	appendIfPositive := func(dst *[]float64, p *float64) {
		if p != nil && *p > 0 {
			*dst = append(*dst, *p)
		}
	}
	for _, day := range days { // newest first
		d.Daily = append(d.Daily, DailyHealthMetrics{
			Date: last.AddDate(0, 0, -day.Offset).Format(time.DateOnly), Sleep: day.Sleep, Deep: day.Deep, REM: day.REM,
			Core: day.Core, Unspecified: day.Unspec, Awake: day.Awake, HRV: day.HRV, RHR: day.RHR, Resp: day.Resp, Steps: day.Steps,
		})
		appendIfPositive(&d.Sleep, day.Sleep)
		appendIfPositive(&d.Deep, day.Deep)
		appendIfPositive(&d.REM, day.REM)
		appendIfPositive(&d.Awake, day.Awake)
		appendIfPositive(&d.HRV, day.HRV)
		appendIfPositive(&d.RHR, day.RHR)
		appendIfPositive(&d.Resp, day.Resp)
		appendIfPositive(&d.Steps, day.Steps)
	}
	return d
}

// watchNight is a fully staged night: deep+rem+core = total.
func watchNight(offset int, total float64, awake *float64) alignedFixtureDay {
	return alignedFixtureDay{Offset: offset, Sleep: fp(total), Deep: fp(1), REM: fp(1.5), Core: fp(total - 2.5), Awake: awake}
}

func TestWeeklySleepInputs_MixedSourcesAndGapsStayOnTheirDates(t *testing.T) {
	// Night 0: staged Watch. Night 1: coarse RingConn (no stages, no awake).
	// Nights 9-10: older Watch nights outside the 7-day window. The old
	// compacted series averaged all four nights and paired night 0 deep with
	// night 9 deep.
	d := readerMetrics("2026-03-10", []alignedFixtureDay{
		watchNight(0, 8, fp(0.5)),
		{Offset: 1, Sleep: fp(6), Unspec: fp(6)},
		watchNight(9, 5, fp(2)),
		watchNight(10, 5, fp(2)),
	})
	// The weekly averages of this input are pinned in weekly_sleep_cases.json.
	sleep, deep, _, awake := WeeklySleepInputs(d)
	if len(sleep) != 7 || sleep[1] == nil || *sleep[1] != 6 || deep[1] != nil || awake[1] != nil || sleep[2] != nil {
		t.Fatalf("aligned inputs sleep=%v deep=%v awake=%v", sleep, deep, awake)
	}
}

func TestScoreSleep_SparseStagesAreNotBorrowedFromAnotherNight(t *testing.T) {
	// Last night has no stages; the two nights before do. Old code showed
	// last night's deep share as an earlier night's deep / last night's total.
	d := readerMetrics("2026-03-10", []alignedFixtureDay{
		{Offset: 0, Sleep: fp(6), Unspec: fp(6)},
		watchNight(1, 7, fp(0.2)),
		watchNight(2, 7, fp(0.2)),
		watchNight(3, 7, fp(0.2)),
	})
	sec := scoreSleep(d, GetStrings("en"))
	if sec == nil {
		t.Fatal("scoreSleep returned nil")
	}
	for _, detail := range sec.Details {
		if detail.Label == GetStrings("en")["lbl_deep_sleep"] {
			t.Fatalf("deep detail %+v shown for a night without stages", detail)
		}
	}
}

func TestScoreSleep_LatestStagedNightShowsDeepDespiteCoarseNeighbour(t *testing.T) {
	// The displayed deep share uses only the latest night. A coarse night
	// inside the 3-night scoring window must not hide it.
	d := readerMetrics("2026-03-10", []alignedFixtureDay{
		watchNight(0, 7, fp(0.2)),
		{Offset: 1, Sleep: fp(6), Unspec: fp(6)},
		watchNight(2, 7, fp(0.2)),
		watchNight(3, 7, fp(0.2)),
	})
	sec := scoreSleep(d, GetStrings("en"))
	if sec == nil {
		t.Fatal("scoreSleep returned nil")
	}
	var deep, rem bool
	for _, detail := range sec.Details {
		switch detail.Label {
		case GetStrings("en")["lbl_deep_sleep"]:
			deep = true
		case GetStrings("en")["lbl_rem"]:
			rem = true
		}
	}
	if !deep || !rem {
		t.Fatalf("latest staged night details deep=%v rem=%v, want both shown: %+v", deep, rem, sec.Details)
	}
}

// A missing awake row is a recorded zero only when deep+rem+core add up to the
// total within 2% (the hourly cache drops zero-quantity awake rows). Otherwise
// awake stays unknown, never a zero or an average.
func TestStructuralZeroAwake(t *testing.T) {
	cases := []struct {
		name                       string
		total, deep, rem, core, aw *float64
		want                       *float64
	}{
		{"stages equal total", fp(8), fp(1.4), fp(1.8), fp(4.8), nil, fp(0)},
		{"1.25 percent off", fp(8), fp(1.4), fp(1.8), fp(4.7), nil, fp(0)},
		{"6 percent off", fp(8), fp(1.4), fp(1.8), fp(4.3), nil, nil},
		{"coarse only", fp(8), nil, nil, nil, nil, nil},
		{"no total", nil, fp(1.4), fp(1.8), fp(4.8), nil, nil},
		{"recorded awake wins", fp(8), fp(1.4), fp(1.8), fp(4.8), fp(0.4), fp(0.4)},
		{"recorded zero stays zero", fp(8), fp(1.4), fp(1.8), fp(4.3), fp(0), fp(0)},
		{"negative awake is not a value", fp(8), fp(1.4), fp(1.8), fp(4.3), fp(-1), nil},
	}
	for _, c := range cases {
		got := StructuralZeroAwake(c.total, c.deep, c.rem, c.core, c.aw)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestAlignedSleepSeries_StructuralZeroAwakeIsRecorded(t *testing.T) {
	d := readerMetrics("2026-03-10", []alignedFixtureDay{
		watchNight(0, 8, nil),
		{Offset: 1, Sleep: fp(8), Deep: fp(1), REM: fp(1.5), Core: fp(3)},
	})
	nights := alignedSleepSeries(d, 2)
	if nights[0].Awake == nil || *nights[0].Awake != 0 {
		t.Fatalf("stages equal total: awake=%v, want a recorded 0", nights[0].Awake)
	}
	if nights[1].Awake != nil {
		t.Fatalf("stages do not add up: awake=%v, want unknown", *nights[1].Awake)
	}
}
