package screens

import (
	"regexp"
	"strings"
	"testing"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
)

func f(v float64) *float64 { return &v }
func i(v int) *int         { return &v }
func s(v string) *string   { return &v }
func b(v bool) *bool       { return &v }

var now = time.Date(2026, 12, 11, 7, 42, 10, 0, time.UTC)

func night(date string) clientapi.SleepNight {
	return clientapi.SleepNight{Date: date, AsleepHours: f(6.97), AwakeHours: f(0.4), DeepHours: f(1.2), CoreHours: f(4.1), REMHours: f(1.67),
		Efficiency: f(91), Source: s("Apple Watch Ultra"), StagesMeasured: b(true)}
}

func comparison(duration, reference int) *health.SleepDurationComparison {
	delta := duration - reference
	return &health.SleepDurationComparison{WakeDate: "2026-12-11", Status: health.SleepComparisonAvailable,
		DurationMinutes: i(duration), ReferenceMinutes: i(reference), DeltaMinutes: &delta, Finalization: "final"}
}

func build(t *testing.T, in SleepInput) clientapi.ScreenView {
	t.Helper()
	if in.Lang == "" {
		in.Lang = "ru"
	}
	in.GeneratedAt = now
	view := BuildSleep(in)
	if err := view.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	assertNoPlaceholders(t, view)
	return view
}

func assertNoPlaceholders(t *testing.T, v clientapi.ScreenView) {
	t.Helper()
	if regexp.MustCompile(`\{[a-z_]+\}`).MatchString(mustJSON(t, v)) {
		t.Error("unfilled placeholder")
	}
	for _, bad := range []string{"нет данных", "no data"} {
		if strings.Contains(strings.ToLower(mustJSON(t, v)), bad) {
			t.Errorf("output contains %q", bad)
		}
	}
}

func ids(v clientapi.ScreenView) []string {
	var out []string
	for _, blk := range v.Blocks {
		out = append(out, blk.ID)
	}
	return out
}

func TestHeroCaptionsAndFraction(t *testing.T) {
	cases := []struct {
		delta    int
		caption  string
		fraction float64
	}{
		{-42, "на 42 мин меньше обычного", 0.91},
		{-9, "примерно как обычно", 0.98},
		{0, "примерно как обычно", 1},
		{9, "примерно как обычно", 1},
		{35, "на 35 мин больше обычного", 1},
	}
	for _, c := range cases {
		n := night("2026-12-11")
		v := build(t, SleepInput{Latest: &n, Comparison: comparison(460+c.delta, 460), Nights: []clientapi.SleepNight{n}})
		ring := v.Hero.Ring
		if ring.Caption != c.caption || ring.Fraction == nil || *ring.Fraction != c.fraction {
			t.Errorf("delta %d: %q %v", c.delta, ring.Caption, ring.Fraction)
		}
		if v.Hero.Action == nil || v.Hero.Action.Key != "sleep_duration" || v.Hero.Action.Label != "Почему так" {
			t.Errorf("delta %d: action %+v", c.delta, v.Hero.Action)
		}
		if v.Hero.State != "" {
			t.Errorf("final night must not be preliminary")
		}
	}
}

func TestHeroWithoutComparison(t *testing.T) {
	n := night("2026-12-11")
	v := build(t, SleepInput{Latest: &n, Nights: []clientapi.SleepNight{n}})
	if v.Hero.Ring.Fraction != nil || v.Hero.Action != nil || v.Hero.Ring.Caption != "Время сна" || v.Hero.Ring.ValueText != "6 ч 58 мин" {
		t.Fatalf("hero %+v action %+v", v.Hero.Ring, v.Hero.Action)
	}
	if got := ids(v); strings.Join(got, ",") != "sleep.cards,sleep.insight,sleep.structure,sleep.stages_chart,sleep.source" {
		t.Fatalf("blocks %v", got)
	}
}

func TestHeroWithUnusableComparisons(t *testing.T) {
	n := night("2026-12-11")
	for _, status := range []string{health.SleepComparisonInsufficient, health.SleepComparisonNoNight, health.SleepComparisonUnavailable} {
		c := &health.SleepDurationComparison{Status: status}
		v := build(t, SleepInput{Latest: &n, Comparison: c})
		if v.Hero == nil || v.Hero.Ring.Fraction != nil || v.Hero.Ring.Caption != "Время сна" {
			t.Errorf("%s: hero %+v", status, v.Hero)
		}
		if v.Hero.Action == nil {
			t.Errorf("%s: the explanation action stays with a comparison", status)
		}
	}
	// available but a zero reference is not an arc either
	v := build(t, SleepInput{Latest: &n, Comparison: comparison(400, 0)})
	if v.Hero.Ring.Fraction != nil {
		t.Fatal("zero reference drew an arc")
	}
}

func TestDeltaFallsBackToDifference(t *testing.T) {
	n := night("2026-12-11")
	c := comparison(400, 460)
	c.DeltaMinutes = nil
	v := build(t, SleepInput{Latest: &n, Comparison: c})
	if v.Hero.Ring.Caption != "на 1 ч меньше обычного" {
		t.Fatalf("caption %q", v.Hero.Ring.Caption)
	}
}

func TestProvisionalNight(t *testing.T) {
	n := night("2026-12-11")
	c := comparison(418, 460)
	c.Finalization = health.NightFinalProvisional
	v := build(t, SleepInput{Latest: &n, Comparison: c, Nights: []clientapi.SleepNight{n}})
	if v.Labels == nil || v.Labels.Preliminary != "предварительно" || v.Hero.State != "preliminary" {
		t.Fatalf("labels/hero %+v %q", v.Labels, v.Hero.State)
	}
	for _, blk := range v.Blocks {
		want := blk.ID == "sleep.cards" || blk.ID == "sleep.structure"
		if (blk.State == "preliminary") != want {
			t.Errorf("%s state %q", blk.ID, blk.State)
		}
	}
}

func TestLatestOlderThanRange(t *testing.T) {
	n := night("2026-12-08")
	other := night("2026-12-10")
	other.Source = nil
	v := build(t, SleepInput{Latest: &n, Comparison: comparison(418, 460), Nights: []clientapi.SleepNight{other}})
	if v.Date != "2026-12-08" || v.Hero == nil || v.Hero.AsOf != "2026-12-08" {
		t.Fatalf("date %q hero %+v", v.Date, v.Hero)
	}
	for _, blk := range v.Blocks {
		if blk.ID == "sleep.stages_chart" {
			for _, p := range blk.ChartStacked.Points {
				if p.Date == "2026-12-08" {
					t.Fatal("older night leaked into the chart")
				}
			}
		}
	}
}

func TestStagesNotMeasured(t *testing.T) {
	n := clientapi.SleepNight{Date: "2026-12-11", AsleepHours: f(7), StagesMeasured: b(false), Source: s("RingConn")}
	v := build(t, SleepInput{Latest: &n})
	var structure *clientapi.ScreenBlock
	for k := range v.Blocks {
		if v.Blocks[k].ID == "sleep.structure" {
			structure = &v.Blocks[k]
		}
	}
	if structure == nil || len(structure.Breakdown.Segments) != 0 || structure.Breakdown.Note == "" {
		t.Fatalf("structure %+v", structure)
	}
	if got := ids(v); strings.Join(got, ",") != "sleep.insight,sleep.structure,sleep.source" {
		t.Fatalf("blocks %v", got)
	}
	if v.Blocks[2].List.Rows[0].Icon != "ring" {
		t.Fatalf("icon %q", v.Blocks[2].List.Rows[0].Icon)
	}
}

func TestNoData(t *testing.T) {
	v := build(t, SleepInput{})
	if !v.Enabled || v.Hero != nil || v.Blocks == nil || len(v.Blocks) != 0 || v.Date != "" || v.Title != "Сон" || v.Lang != "ru" || v.Labels != nil {
		t.Fatalf("view %+v", v)
	}
	// A night without any value produces no insight slot either.
	v = build(t, SleepInput{Latest: &clientapi.SleepNight{Date: "2026-12-11"}})
	if v.Hero != nil || len(v.Blocks) != 0 {
		t.Fatalf("empty night: %+v", v)
	}
}

func TestMissingValuesAreNotZero(t *testing.T) {
	n := clientapi.SleepNight{Date: "2026-12-11", AsleepHours: f(7)}
	v := build(t, SleepInput{Latest: &n, Nights: []clientapi.SleepNight{n}})
	if got := ids(v); strings.Join(got, ",") != "sleep.insight" {
		t.Fatalf("blocks %v", got)
	}
}

func TestChartRules(t *testing.T) {
	var nights []clientapi.SleepNight
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for k := 0; k < 100; k++ {
		n := night(start.AddDate(0, 0, k).Format(time.DateOnly))
		nights = append(nights, n)
	}
	nights = append(nights, nights[5]) // duplicate date
	nights = append(nights, clientapi.SleepNight{Date: "2026-12-30", AsleepHours: f(6)})
	latest := night("2026-12-11")
	v := build(t, SleepInput{Latest: &latest, Nights: nights})
	chart := v.Blocks[len(v.Blocks)-2].ChartStacked
	if len(chart.Points) != 90 || chart.Points[0].Date >= chart.Points[89].Date {
		t.Fatalf("points %d", len(chart.Points))
	}
	for _, series := range chart.Series {
		if series.Stage == "unspecified" {
			t.Fatal("unspecified series without values")
		}
	}
	if chart.AccessibilityLabel != "Ночь 8 ноября: 6 ч 58 мин" {
		t.Fatalf("label %q", chart.AccessibilityLabel)
	}
}

func TestLanguages(t *testing.T) {
	n := night("2026-12-11")
	for lang, want := range map[string]string{"en": "6 h 58 min", "ru": "6 ч 58 мин", "sr": "6 h 58 min", "de": "6 h 58 min"} {
		v := build(t, SleepInput{Lang: lang, Latest: &n})
		if v.Hero.Ring.ValueText != want {
			t.Errorf("%s: %q", lang, v.Hero.Ring.ValueText)
		}
	}
	for lang, want := range map[string]string{"en": "December 11", "ru": "11 декабря", "sr": "11. decembar"} {
		if got := formatDayMonth("2026-12-11", lang); got != want {
			t.Errorf("%s: %q", lang, got)
		}
	}
	for minutes, want := range map[int]string{42: "42 мин", 420: "7 ч", 418: "6 ч 58 мин"} {
		if got := formatDuration(minutes, "ru"); got != want {
			t.Errorf("%d: %q", minutes, got)
		}
	}
}

func TestHeroWithoutReferenceShowsCanonicalDuration(t *testing.T) {
	n := night("2026-12-11")
	c := &health.SleepDurationComparison{Status: health.SleepComparisonInsufficient, DurationMinutes: i(402), Source: "Apple Watch Ultra"}
	v := build(t, SleepInput{Latest: &n, Comparison: c})
	if v.Hero.Ring.ValueText != "6 ч 42 мин" || v.Hero.Ring.Fraction != nil || v.Hero.Action == nil {
		t.Fatalf("hero: %+v %+v", v.Hero, v.Hero.Ring)
	}
}

func TestOneDevicePerNight(t *testing.T) {
	n := night("2026-12-11")
	n.Source = s("RingConn")
	c := comparison(450, 480)
	c.Source = "Apple Watch Ultra"
	v := build(t, SleepInput{Latest: &n, Comparison: c, Nights: []clientapi.SleepNight{n}})
	older := night("2026-12-10")
	v = build(t, SleepInput{Latest: &n, Comparison: c, Nights: []clientapi.SleepNight{older, n}})
	got := strings.Join(ids(v), ",")
	if pts := v.Blocks[1].ChartStacked.Points; len(pts) != 1 || pts[0].Date != "2026-12-10" {
		t.Fatalf("the mismatched night stays out of the chart: %+v", pts)
	}
	if got != "sleep.insight,sleep.stages_chart" || v.Hero == nil || v.Hero.Ring.ValueText != "7 ч 30 мин" {
		t.Fatalf("mismatched device: blocks %s hero %+v", got, v.Hero.Ring)
	}
	c.Source = "RingConn"
	v = build(t, SleepInput{Latest: &n, Comparison: c, Nights: []clientapi.SleepNight{n}})
	if got := strings.Join(ids(v), ","); got != "sleep.cards,sleep.insight,sleep.structure,sleep.stages_chart,sleep.source" {
		t.Fatalf("same device: %s", got)
	}
}

func nightBriefing(date string) *health.BriefingResponse {
	return &health.BriefingResponse{Date: date, Today: date, ReadinessToday: 72, ReadinessExplanationKey: "readiness",
		ReadinessServing: &health.ReadinessServingState{Status: health.ReadinessServingFresh},
		LatestNightHRV:   &health.LatestNightValue{Value: 45, NightDate: date},
		LatestNightHR:    &health.LatestNightValue{Value: 52, NightDate: date},
		ReadinessExplanation: &health.ReadinessExplanation{Date: date, Status: health.ExplanationStatusCalculated,
			Components: []health.ExplanationComponent{{Key: "hrv", Points: 5}, {Key: "rhr", Points: -3}, {Key: "sleep", Points: 1}}},
	}
}

func sleepNightBlock(v clientapi.ScreenView) *clientapi.ScreenBlock {
	for k := range v.Blocks {
		if v.Blocks[k].ID == "sleep.night" {
			return &v.Blocks[k]
		}
	}
	return nil
}

func TestSleepNightCardMatchesToday(t *testing.T) {
	const day = "2026-12-11"
	n, c := night(day), comparison(418, 460)
	brief := nightBriefing(day)
	v := BuildSleep(SleepInput{Lang: "ru", GeneratedAt: now, Latest: &n, Comparison: c, Briefing: brief, ClientCatalog: 9})
	v.Catalog = 9 // set by the route
	if err := v.ValidateCatalog(9); err != nil {
		t.Fatal(err)
	}
	if v.Blocks[0].ID != "sleep.night" || v.Blocks[0].Title != "Ночь" || v.Blocks[0].State != "" {
		t.Fatalf("the night card follows the duration card: %+v", v.Blocks[0])
	}
	onToday := *brief
	onToday.SleepDurationComparison = c
	today := todayNightRows(t, BuildToday(TodayInput{Catalog: 9, Lang: "ru", GeneratedAt: now, Briefing: onToday}))
	if len(today) != 4 || today[1].Title != "Сон" {
		t.Fatalf("today rows %+v", today)
	}
	want := append(today[:1:1], today[2:]...)
	if got := v.Blocks[0].List.Rows; mustJSON(t, got) != mustJSON(t, want) {
		t.Fatalf("got %s\nwant %s", mustJSON(t, got), mustJSON(t, want))
	}

	// Catalog 1 knows the block but not its links.
	old := build(t, SleepInput{Latest: &n, Comparison: c, Briefing: brief, ClientCatalog: 1})
	if rows := sleepNightBlock(old).List.Rows; len(rows) != 3 || rows[0].ValueText != "72 из 100" {
		t.Fatalf("catalog 1 rows %+v", rows)
	}
}

func TestSleepNightCardShowsThisNightOnly(t *testing.T) {
	n := night("2026-12-11")
	brief := nightBriefing("2026-12-11")
	brief.LatestNightHRV.NightDate = "2026-12-10"
	rows := sleepNightBlock(build(t, SleepInput{Latest: &n, Briefing: brief})).List.Rows
	if len(rows) != 2 || rows[0].Title != "Восстановление" || rows[1].Title != "Пульс во сне" {
		t.Fatalf("rows %+v", rows)
	}
	// After midnight the screen still shows yesterday's night.
	brief = &health.BriefingResponse{Date: "2026-12-12", Today: "2026-12-12",
		ReadinessServing: &health.ReadinessServingState{Status: health.ReadinessServingMissing},
		ReadinessLatest:  &health.DatedValue{Value: 70, Date: "2026-12-11"},
		LatestNightHR:    &health.LatestNightValue{Value: 52, NightDate: "2026-12-11"}}
	if rows := sleepNightBlock(build(t, SleepInput{Latest: &n, Briefing: brief})).List.Rows; len(rows) != 2 || rows[0].ValueText != "70 из 100" {
		t.Fatalf("yesterday rows %+v", rows)
	}
	// Nothing is captured for the new day yet: yesterday's provisional recovery
	// keeps its label.
	brief = nightBriefing("2026-12-11")
	brief.Today, brief.ReadinessConfidence = "2026-12-12", health.ReadinessConfidenceProvisional
	if blk := sleepNightBlock(build(t, SleepInput{Latest: &n, Briefing: brief})); blk.State != "preliminary" {
		t.Fatalf("yesterday's provisional recovery lost its label: %+v", blk)
	}
	for _, none := range []*health.BriefingResponse{nil, nightBriefing("2026-12-12")} {
		if blk := sleepNightBlock(build(t, SleepInput{Latest: &n, Briefing: none})); blk != nil {
			t.Fatalf("no values of this night, no card: %+v", blk)
		}
	}
}

func TestCompleteNightIsNotPreliminary(t *testing.T) {
	const day = "2026-12-11"
	n := night(day)
	for _, tc := range []struct {
		capture, assessment string
		want                bool
	}{
		{health.NightCaptureComplete, health.NightDurationPlausible, false},
		{health.NightCapturePartial, health.NightDurationPlausible, true},
		{health.NightCaptureComplete, health.NightDurationOutlier, true},
		{"", "", true},
	} {
		c := comparison(418, 460)
		c.Finalization, c.Capture, c.Assessment = health.NightFinalProvisional, tc.capture, tc.assessment
		v := build(t, SleepInput{Latest: &n, Comparison: c, Briefing: nightBriefing(day)})
		if (v.Hero.State == "preliminary") != tc.want || (sleepNightBlock(v).State == "preliminary") != tc.want {
			t.Errorf("%+v: hero %q, night %q", tc, v.Hero.State, sleepNightBlock(v).State)
		}
		brief := *nightBriefing(day)
		brief.SleepDurationComparison = c
		for _, blk := range BuildToday(TodayInput{Lang: "ru", GeneratedAt: now, Briefing: brief}).Blocks {
			if blk.ID == "today.night" && (blk.State == "preliminary") != tc.want {
				t.Errorf("%+v: today %q", tc, blk.State)
			}
		}
	}
	// The recovery score has its own reason, whatever the capture.
	brief := nightBriefing(day)
	brief.ReadinessConfidence = health.ReadinessConfidenceProvisional
	v := build(t, SleepInput{Latest: &n, Comparison: comparison(418, 460), Briefing: brief})
	if v.Hero.State != "" || sleepNightBlock(v).State != "preliminary" {
		t.Fatalf("hero %q, night %q", v.Hero.State, sleepNightBlock(v).State)
	}
}
