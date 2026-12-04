package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/applehealth"
	"health-receiver/internal/storage"
)

func testGen(t testing.TB, days int, anchor string, d Density, seed uint64) GenConfig {
	t.Helper()
	g, err := buildGen(config{days: days, anchor: anchor, tz: defaultTZ, density: string(d), seed: seed})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// parsePoints renders the corpus to XML and parses it with the production
// parser (the exact import front end), streaming points to fn.
func parsePoints(t testing.TB, g GenConfig, fn func(storage.MetricPoint)) {
	t.Helper()
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(g.WriteXML(pw)) }()
	err := applehealth.ParseXMLWithOptions(pr, applehealth.EmitOptions{Points: func(p []storage.MetricPoint) {
		for _, x := range p {
			fn(x)
		}
	}})
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
}

func hashOf(g GenConfig) (string, int) {
	h := NewHasher(g.Loc)
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, h.Add)
	}
	return h.Sum(), h.Rows
}

func TestDeterminism(t *testing.T) {
	g := testGen(t, 60, "2026-12-01", DensityProd, 7)
	a, n := hashOf(g)
	b, _ := hashOf(g)
	if a != b || n == 0 {
		t.Fatalf("same config produced different hashes: %s vs %s", a, b)
	}
	g.Seed = 8
	if c, _ := hashOf(g); c == a {
		t.Fatal("different seed produced identical corpus")
	}
}

// projection renders the canonical stored form of a parsed point: REAL (float32)
// precision, as PostgreSQL keeps it.
func projection(p storage.MetricPoint) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s", p.MetricName, p.Units, p.Date, floatText(p.Qty), p.Source)
}

func floatText(q float64) string { return fmt.Sprintf("%g", float32(q)) }

// TestGolden pins a small corpus (versioned): bump generatorVersion and
// regenerate with UPDATE_GOLDEN=1 whenever the corpus is meant to change.
func TestGolden(t *testing.T) {
	g := testGen(t, 30, "2026-03-31", DensityProd, 42) // spans the 29 Mar spring transition
	h := sha256.New()
	counts := map[string]int{}
	n := 0
	parsePoints(t, g, func(p storage.MetricPoint) {
		fmt.Fprintln(h, projection(p))
		counts[p.MetricName+"|"+p.Source]++
		n++
	})
	var keys []string
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "generator_version %d\npoints %d\nsha256 %s\n", generatorVersion, n, hex.EncodeToString(h.Sum(nil)))
	for _, k := range keys {
		fmt.Fprintf(&b, "%s %d\n", k, counts[k])
	}
	path := "testdata/golden_v2.txt"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != b.String() {
		t.Fatalf("golden mismatch (run UPDATE_GOLDEN=1 if the corpus change is intended)\n--- want\n%s\n--- got\n%s", want, b.String())
	}
}

func TestOffsetsDSTAndQuality(t *testing.T) {
	// 2026 transitions in Europe/Belgrade: 29 Mar (23h) and 25 Oct (25h).
	g := testGen(t, 260, "2026-12-01", DensityProd, 3)
	offsets := map[string]bool{}
	var sawFallBothOffsets [2]bool
	var points int
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, func(r Record) {
			if r.Type == hkq+"BasalEnergyBurned" && r.Source == sourceWatch {
				ds := r.Start.In(g.Loc).Format(tsLayout)
				if ds[:10] == "2026-10-25" && ds[11:13] == "02" {
					if strings.HasSuffix(ds, "+0200") {
						sawFallBothOffsets[0] = true
					} else if strings.HasSuffix(ds, "+0100") {
						sawFallBothOffsets[1] = true
					}
				}
				if ds[:10] == "2026-03-29" && ds[11:13] == "02" {
					t.Fatalf("local 02:xx exists inside the spring-forward gap: %s", ds)
				}
			}
		})
	}
	parsePoints(t, g, func(p storage.MetricPoint) {
		points++
		ts, err := time.Parse(tsLayout, p.Date)
		if err != nil {
			t.Fatalf("bad timestamp %q: %v", p.Date, err)
		}
		_, want := ts.In(g.Loc).Zone()
		_, got := ts.Zone()
		if want != got {
			t.Fatalf("offset mismatch in %q", p.Date)
		}
		offsets[p.Date[len(p.Date)-5:]] = true
		if p.Qty < 0 {
			t.Fatalf("negative quantity: %s", projection(p))
		}
		if p.MetricName == "wrist_temperature" && (p.Qty < 33 || p.Qty > 37) {
			t.Fatalf("wrist temperature outside 33-37 degC: %v", p.Qty)
		}
	})
	if !offsets["+0100"] || !offsets["+0200"] || len(offsets) != 2 {
		t.Fatalf("expected exactly +0100 and +0200, got %v", offsets)
	}
	if !sawFallBothOffsets[0] || !sawFallBothOffsets[1] {
		t.Fatalf("expected 02:xx in both offsets on the fall-back day: %v", sawFallBothOffsets)
	}
	if points == 0 {
		t.Fatal("no points parsed")
	}
}

// No record may be silently dropped by the production parser's quality gate
// when the corpus contains no intentionally impossible values.
func TestAllRecordsAccepted(t *testing.T) {
	g := testGen(t, 40, "2026-12-01", DensityProd, 5)
	var records, asleep int
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, func(r Record) {
			records++
			if r.Type == hkc+"SleepAnalysis" && r.Value != sleepAwake {
				asleep++ // expands to stage row + sleep_total row
			}
		})
	}
	var points int
	parsePoints(t, g, func(storage.MetricPoint) { points++ })
	if points != records+asleep {
		t.Fatalf("parsed %d points from %d records (+%d asleep expansions): records were dropped", points, records, asleep)
	}
	g.ImpossibleFrac = 0.02
	var bad int
	parsePoints(t, g, func(storage.MetricPoint) { bad++ })
	if bad >= points {
		t.Fatalf("impossible-fraction removed nothing: %d >= %d", bad, points)
	}
}

// Nightly sleep per source is derived from one timeline and stays plausible.
func TestSleepNights(t *testing.T) {
	g := testGen(t, 120, "2026-12-01", DensityProd, 9)
	type key struct{ source, night string }
	totals := map[key]float64{}
	unspec := map[key]float64{}
	stages := map[key]float64{}
	parsePoints(t, g, func(p storage.MetricPoint) {
		if !strings.HasPrefix(p.MetricName, "sleep_") {
			return
		}
		ts, _ := time.Parse(tsLayout, p.Date)
		k := key{p.Source, ts.Add(-12 * time.Hour).In(g.Loc).Format(isoDate)}
		switch p.MetricName {
		case "sleep_total":
			totals[k] += p.Qty
		case "sleep_unspecified":
			unspec[k] += p.Qty
		case "sleep_core", "sleep_deep", "sleep_rem":
			stages[k] += p.Qty
		}
	})
	if len(totals) < 150 {
		t.Fatalf("only %d source-nights", len(totals))
	}
	var coarse int
	for k, v := range totals {
		if v < 4.5 || v > 9.5 {
			t.Fatalf("%v: nightly sleep_total %.2f h outside 4.5-9.5 h", k, v)
		}
		if u, ok := unspec[k]; ok {
			coarse++
			if k.source != sourceRing || u != v || stages[k] != 0 {
				t.Fatalf("%v: coarse night inconsistent (unspecified %.2f total %.2f stages %.2f)", k, u, v, stages[k])
			}
		} else if d := v - stages[k]; d > 0.001 || d < -0.001 {
			t.Fatalf("%v: total %.3f != stage sum %.3f", k, v, stages[k])
		}
	}
	if coarse == 0 {
		t.Fatal("no coarse ring nights")
	}
}

func TestFullCorpusUniquenessStreaming(t *testing.T) {
	g := testGen(t, 3500, "2026-12-01", DensityProd, 1)
	// Keys only collide within a night window; keep the last 3 start-days.
	window := map[string]map[string]struct{}{}
	var order []string
	var n int
	parsePoints(t, g, func(p storage.MetricPoint) {
		n++
		day := p.Date[:10]
		set, ok := window[day]
		if !ok {
			set = map[string]struct{}{}
			window[day] = set
			order = append(order, day)
			if len(order) > 3 {
				delete(window, order[0])
				order = order[1:]
			}
		}
		k := p.MetricName + "|" + p.Date + "|" + p.Source
		if _, dup := set[k]; dup {
			t.Fatalf("duplicate unique key %s", k)
		}
		set[k] = struct{}{}
	})
	if n < 6_630_000 || n > 8_970_000 {
		t.Fatalf("3500-day point total = %d, want 7.8M +-15%%", n)
	}
}

func TestDensityPerDay(t *testing.T) {
	g := testGen(t, 800, "2026-12-01", DensityProd, 11)
	recentFrom := g.Anchor.AddDate(0, 0, -364).Format(isoDate)
	counts := map[string]int{}
	days := map[string]map[string]bool{}
	var recent int
	parsePoints(t, g, func(p storage.MetricPoint) {
		day := p.Date[:10] // calendar date, as the production aggregates count it
		if day < recentFrom {
			return
		}
		k := p.MetricName + "|" + p.Source
		counts[k]++
		if days[k] == nil {
			days[k] = map[string]bool{}
		}
		days[k][day] = true
		recent++
	})
	W, P, R := sourceWatch, sourcePhone, sourceRing
	want := []struct {
		metric, source string
		perDay, pres   float64
	}{
		{"heart_rate", W, 593.6, 1}, {"heart_rate", R, 195, 0.55},
		{"physical_effort", W, 333.1, 1}, {"active_energy", W, 215.4, 1}, {"active_energy", R, 57.6, 0.55},
		{"basal_energy_burned", W, 176.5, 1}, {"basal_energy_burned", R, 66.9, 0.55},
		{"walking_running_distance", W, 99.5, 1}, {"walking_running_distance", P, 25.1, 0.67},
		{"respiratory_rate", W, 60.3, 0.99}, {"step_count", W, 57.7, 1}, {"step_count", R, 33.5, 0.55},
		{"step_count", P, 25.1, 0.67}, {"apple_stand_time", W, 43.6, 1}, {"apple_stand_hour", W, 24, 0.58}, {"apple_stand_hour", P, 10, 0.58},
		{"environmental_audio_exposure", W, 76.3, 0.95},
		{"walking_step_length", P, 34.3, 0.99}, {"walking_speed", P, 34.3, 0.99},
		{"walking_double_support_percentage", P, 42, 0.95},
		{"blood_oxygen_saturation", R, 59.7, 0.55}, {"blood_oxygen_saturation", W, 30.2, 1},
		{"headphone_audio_exposure", P, 46, 0.95},
		{"sleep_core", W, 18.0, 0.99}, {"apple_exercise_time", W, 17.6, 1}, {"heart_rate_variability", W, 15.3, 1},
	}
	for _, w := range want {
		k := w.metric + "|" + w.source
		nd := len(days[k])
		if nd == 0 {
			t.Errorf("%s: no rows", k)
			continue
		}
		got := float64(counts[k]) / float64(nd)
		if got < w.perDay*0.9 || got > w.perDay*1.1 {
			t.Errorf("%s: %.1f rows/day present, want %.1f +-10%%", k, got, w.perDay)
		}
		if pr := float64(nd) / 365; pr < w.pres-0.08 || pr > w.pres+0.08 {
			t.Errorf("%s: present on %.2f of days, want ~%.2f", k, pr, w.pres)
		}
	}
	if avg := float64(recent) / 365; avg < 2000 || avg > 2450 {
		t.Errorf("recent total %.0f points/day, want ~2250", avg)
	}
}

func TestReviewDensityIsSparse(t *testing.T) {
	g := testGen(t, 30, "2026-12-01", DensityReview, 1)
	if _, n := hashOf(g); n > 30*60 {
		t.Fatalf("review density produced %d records", n)
	}
}

func TestDaysAndFlagValidation(t *testing.T) {
	base := config{days: 3500, anchor: defaultAnchor, tz: defaultTZ, density: "prod"}
	for _, days := range []int{29, 4001, 0, -5} {
		c := base
		c.days = days
		if _, err := buildGen(c); err == nil {
			t.Errorf("days=%d accepted", days)
		}
	}
	for _, days := range []int{30, 365, 3500, 4000} {
		c := base
		c.days = days
		if _, err := buildGen(c); err != nil {
			t.Errorf("days=%d rejected: %v", days, err)
		}
	}
	c := base
	c.density = "bogus"
	if _, err := buildGen(c); err == nil {
		t.Error("bad density accepted")
	}
	c = base
	c.badFrac = 1
	if _, err := buildGen(c); err == nil {
		t.Error("impossible-fraction=1 accepted")
	}
}

func TestBenchDatabaseNameRules(t *testing.T) {
	for dsn, ok := range map[string]bool{
		"postgres://u@h/health_bench":       true,
		"postgres://u@h/health_bench_ab12":  true,
		"postgres://u@h/health":             false,
		"postgres://u@h/postgres":           false,
		"postgres://u@h/health_bench_Prod":  false,
		"postgres://u@h/health_bench-x":     false,
		"postgres://u@h/prod_health_bench":  false,
		"postgres://u@h/health_bench_ab_cd": false,
		"":                                  false,
	} {
		_, err := dbNameFromDSN(dsn)
		if (err == nil) != ok {
			t.Errorf("dsn %q: err=%v, want ok=%v", dsn, err, ok)
		}
	}
}

// parsePointsBatches counts the parser's Points callbacks (including the final
// partial flush after EOF).
func parsePointsBatches(t testing.TB, g GenConfig, each func()) {
	t.Helper()
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(g.WriteXML(pw)) }()
	err := applehealth.ParseXMLWithOptions(pr, applehealth.EmitOptions{Points: func([]storage.MetricPoint) { each() }})
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
}
