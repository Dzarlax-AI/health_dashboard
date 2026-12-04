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

func TestWeeklySleep_NightWithoutAwakeRowIsStructuralZero(t *testing.T) {
	// Last night: staged Watch night, no awake row (HAE awake=0 is dropped
	// by qty>0 upstream). The night before woke 1.5 h. The old compacted
	// Awake[0] was that earlier 1.5 h, giving last night 78.6% efficiency.
	d := readerMetrics("2026-03-10", []alignedFixtureDay{
		watchNight(0, 7, nil),
		watchNight(1, 7, fp(1.5)),
	})
	got := computeSleepAnalysis(d)
	if got == nil || got.Nights != 2 {
		t.Fatalf("weekly = %+v, want 2 nights", got)
	}
	if got.Efficiency != 100 {
		t.Fatalf("Efficiency = %v, want 100 (structural zero awake)", got.Efficiency)
	}
	if got.AwakeAvg != 0.75 {
		t.Fatalf("AwakeAvg = %v, want 0.75 over both nights", got.AwakeAvg)
	}
}

func TestWeeklySleep_EfficiencyIsAsleepOverTimeInBed(t *testing.T) {
	// sleep_total is asleep time, so 7 h asleep + 1 h awake = 87.5%,
	// not (7-1)/7 = 85.7%.
	d := readerMetrics("2026-03-10", []alignedFixtureDay{watchNight(0, 7, fp(1))})
	if got := computeSleepAnalysis(d); got == nil || got.Efficiency != 87.5 {
		t.Fatalf("weekly = %+v, want efficiency 87.5", got)
	}
}

func TestWeeklySleep_MissingAwakeWithUnmatchedStagesStaysUnknown(t *testing.T) {
	// Stages cover 4 of 7 h: a missing awake row is not a structural zero.
	d := readerMetrics("2026-03-10", []alignedFixtureDay{
		{Offset: 0, Sleep: fp(7), Deep: fp(1), Core: fp(3)},
		watchNight(1, 7, fp(1)),
	})
	got := computeSleepAnalysis(d)
	if got == nil || got.Efficiency != 0 || got.AwakeAvg != 1 {
		t.Fatalf("weekly = %+v, want no efficiency and awake avg 1 from the known night", got)
	}
}

func TestWeeklySleep_MixedSourcesAndGapsStayOnTheirDates(t *testing.T) {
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
	got := computeSleepAnalysis(d)
	if got == nil || got.Nights != 2 || got.TotalAvg != 7 {
		t.Fatalf("weekly = %+v, want 2 nights averaging 7 h", got)
	}
	if got.DeepAvg != 1 || got.AwakeAvg != 0.5 {
		t.Fatalf("weekly = %+v, want stage averages only from the staged night", got)
	}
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

// staleStressFixture has 30 days of steady history; the LastDate day and the
// two before it carry only steps. Three days ago RHR was +7 bpm and sleep
// 5.5 h with 1.2 h awake.
func staleStressFixture(recentOffset int) RawMetrics {
	var days []alignedFixtureDay
	for offset := 0; offset < 30; offset++ {
		switch {
		case offset < recentOffset:
			days = append(days, alignedFixtureDay{Offset: offset, Steps: fp(4000)})
		case offset == recentOffset:
			night := watchNight(offset, 5.5, fp(1.2))
			night.RHR, night.HRV, night.Steps = fp(62), fp(51), fp(4000)
			days = append(days, night)
		default:
			night := watchNight(offset, 7.5, fp(0.3))
			night.RHR, night.HRV, night.Steps = fp(55+float64(offset%2)), fp(50+float64(offset%3)), fp(8000)
			days = append(days, night)
		}
	}
	return readerMetrics("2026-03-30", days)
}

func TestHeadline_StressDoesNotFireOnStaleData(t *testing.T) {
	d := staleStressFixture(3)
	if stress, signals := detectStressSignals(d); stress || len(signals) != 0 {
		t.Fatalf("stale markers fired: %+v", signals)
	}
	if h := computeHeadline(d, GetStrings("en")); h != nil && (h.Key == "stress" || h.Key == "sleep_debt") {
		t.Fatalf("headline = %q on stale data", h.Key)
	}
	b := ComputeReadinessBriefing(d, "en")
	if b.ReadinessCapReason == "stress_headline" || b.ReadinessCapReason == "sleep_debt_headline" {
		t.Fatalf("readiness capped by a stale headline: %q", b.ReadinessCapReason)
	}
}

func TestHeadline_StressFiresOnTheLastDateNight(t *testing.T) {
	d := staleStressFixture(0)
	stress, signals := detectStressSignals(d)
	if !stress || len(signals) != 3 {
		t.Fatalf("stress=%v signals=%+v, want RHR, sleep and awake", stress, signals)
	}
	if h := computeHeadline(d, GetStrings("en")); h == nil || h.Key != "stress" {
		t.Fatalf("headline = %+v, want stress", h)
	}
}

func TestAlerts_RespiratoryWindowIsTheLastCalendarWeek(t *testing.T) {
	// Resp stopped 10 days ago; the last readings were elevated. The old
	// compacted series used them as the "recent 7 days".
	var days []alignedFixtureDay
	for offset := 10; offset < 30; offset++ {
		resp := 14.0 + float64(offset%2)*0.2
		if offset < 17 {
			resp = 19
		}
		days = append(days, alignedFixtureDay{Offset: offset, Resp: fp(resp)})
	}
	d := readerMetrics("2026-03-30", days)
	for _, alert := range computeAlerts(d, GetStrings("en")) {
		if alert.Metric == "respiratory_rate" {
			t.Fatalf("stale respiratory alert: %+v", alert)
		}
	}
	// The same pattern ending at LastDate still alerts.
	days = days[:0]
	for offset := 0; offset < 20; offset++ {
		resp := 14.0 + float64(offset%2)*0.2
		if offset < 7 {
			resp = 19
		}
		days = append(days, alignedFixtureDay{Offset: offset, Resp: fp(resp)})
	}
	found := false
	for _, alert := range computeAlerts(readerMetrics("2026-03-30", days), GetStrings("en")) {
		found = found || alert.Metric == "respiratory_rate"
	}
	if !found {
		t.Fatal("current respiratory anomaly did not alert")
	}
}
