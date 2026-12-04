package main

import (
	"strings"
	"testing"
	"time"
)

func testGen(t *testing.T, days int, anchor string, d Density, seed uint64, late float64) GenConfig {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	a, err := time.ParseInLocation(isoDate, anchor, loc)
	if err != nil {
		t.Fatal(err)
	}
	return GenConfig{Seed: seed, Days: days, Anchor: a, Loc: loc, Density: d, LateFrac: late}
}

func hashOf(g GenConfig) (string, int) {
	h := NewHasher()
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, h.Add)
	}
	return h.Sum(), h.Rows
}

func TestDeterminism(t *testing.T) {
	g := testGen(t, 60, "2026-12-01", DensityProd, 7, 0.05)
	a, n := hashOf(g)
	b, _ := hashOf(g)
	if a != b || n == 0 {
		t.Fatalf("same config produced different hashes: %s vs %s", a, b)
	}
	g2 := g
	g2.Seed = 8
	if c, _ := hashOf(g2); c == a {
		t.Fatal("different seed produced identical corpus")
	}
}

func TestOffsetsAndDST(t *testing.T) {
	// 2026 transitions in Europe/Belgrade: 29 Mar (23h) and 25 Oct (25h).
	g := testGen(t, 260, "2026-12-01", DensityProd, 3, 0)
	seen := map[string]bool{}
	offsets := map[string]bool{}
	basal := map[string]int{}
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, func(r Row) {
			ts, err := time.Parse(tsLayout, r.Date)
			if err != nil {
				t.Fatalf("bad timestamp %q: %v", r.Date, err)
			}
			_, want := ts.In(g.Loc).Zone()
			_, got := ts.Zone()
			if want != got {
				t.Fatalf("offset mismatch in %q: tz says %d", r.Date, want)
			}
			offsets[r.Date[len(r.Date)-5:]] = true
			k := r.Metric + "|" + r.Date + "|" + r.Source
			if seen[k] {
				t.Fatalf("duplicate unique key %s", k)
			}
			seen[k] = true
			if r.Metric == "basal_energy_burned" {
				basal[r.Date[:10]]++
			}
		})
	}
	if !offsets["+0100"] || !offsets["+0200"] || len(offsets) != 2 {
		t.Fatalf("expected exactly +0100 and +0200, got %v", offsets)
	}
	// Hourly basal rows: one per real hour; no duplicated or missing local hours
	// beyond the DST gap/overlap.
	if basal["2026-03-29"] != 23 || basal["2026-10-25"] != 25 || basal["2026-06-01"] != 24 {
		t.Fatalf("basal hours: spring=%d fall=%d normal=%d", basal["2026-03-29"], basal["2026-10-25"], basal["2026-06-01"])
	}
}

func TestFallBackOverlapKeepsBothOffsets(t *testing.T) {
	g := testGen(t, 40, "2026-10-31", DensityProd, 5, 0)
	i := 0
	for d := g.From(); d.Format(isoDate) != "2026-10-25"; d = d.AddDate(0, 0, 1) {
		i++
	}
	var a, b bool
	g.GenerateDay(i, func(r Row) {
		if r.Metric == "basal_energy_burned" && strings.HasPrefix(r.Date, "2026-10-25 02:00:00") {
			if strings.HasSuffix(r.Date, "+0200") {
				a = true
			}
			if strings.HasSuffix(r.Date, "+0100") {
				b = true
			}
		}
	})
	if !a || !b {
		t.Fatalf("expected 02:00 in both +0200 and +0100 on fall-back day (a=%v b=%v)", a, b)
	}
}

func TestDensityPerDay(t *testing.T) {
	g := testGen(t, 100, "2026-12-01", DensityProd, 11, 0)
	counts := map[string]int{}
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, func(r Row) { counts[r.Metric+"|"+r.Source]++ })
	}
	per := func(k string) float64 { return float64(counts[k]) / float64(g.Days) }
	within := func(name string, v, lo, hi float64) {
		if v < lo || v > hi {
			t.Errorf("%s per day = %.1f, want [%.0f, %.0f]", name, v, lo, hi)
		}
	}
	within("watch heart_rate", per("heart_rate|"+sourceWatch), 330, 480)
	within("watch hrv", per("heart_rate_variability|"+sourceWatch), 3, 5)
	within("rhr", per("resting_heart_rate|"+sourceWatch), 1, 1)
	within("phone steps", per("step_count|"+sourcePhone), 14, 16)
	stages := per("sleep_core|"+sourceWatch) + per("sleep_deep|"+sourceWatch) + per("sleep_rem|"+sourceWatch) + per("sleep_awake|"+sourceWatch)
	within("sleep stage rows", stages, 20, 70)
	ringHR := per("heart_rate|" + sourceRing)
	if ringHR <= 0 || ringHR > 100 {
		t.Errorf("ring heart_rate per day = %.1f", ringHR)
	}
	if counts["sleep_unspecified|"+sourceRing] == 0 {
		t.Error("no sleep_unspecified rows from second source")
	}
	var total int
	for _, n := range counts {
		total += n
	}
	within("total", float64(total)/float64(g.Days), 450, 800)
}

func TestLateFraction(t *testing.T) {
	g := testGen(t, 200, "2026-12-01", DensityProd, 9, 0.05)
	var n, late int
	for i := 0; i < g.Days; i++ {
		start := midnight(g.From(), g.Loc, i)
		g.GenerateDay(i, func(r Row) {
			n++
			lag := r.ReceivedAt.Sub(start)
			if r.Late {
				late++
				if lag < 2*24*time.Hour-time.Hour || lag > time.Duration(maxLateDays+1)*24*time.Hour+time.Hour {
					t.Fatalf("late lag out of range: %v", lag)
				}
			} else if lag > 2*24*time.Hour {
				t.Fatalf("on-time row received %v after day start", lag)
			}
		})
	}
	f := float64(late) / float64(n)
	if f < 0.04 || f > 0.06 {
		t.Fatalf("late fraction = %.4f, want ~0.05", f)
	}
}

func TestReviewDensityIsSparse(t *testing.T) {
	g := testGen(t, 30, "2026-12-01", DensityReview, 1, 0)
	if _, n := hashOf(g); n > 30*20 {
		t.Fatalf("review density produced %d rows", n)
	}
}

func TestDaysValidation(t *testing.T) {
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
	c.lateFrac = 1
	if _, err := buildGen(c); err == nil {
		t.Error("late-fraction=1 accepted")
	}
}
