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
			if r.Metric == "basal_energy_burned" && r.Source == sourceWatch {
				basal[r.Date[:10]]++
				if r.Date[:10] == "2026-03-29" && strings.HasPrefix(r.Date[11:13], "02") {
					t.Fatalf("local 02:xx exists in the spring-forward gap: %s", r.Date)
				}
			}
		})
	}
	if !offsets["+0100"] || !offsets["+0200"] || len(offsets) != 2 {
		t.Fatalf("expected exactly +0100 and +0200, got %v", offsets)
	}
	// Basal samples span the real day length, so the 23h day must not be denser
	// than the 25h day by more than the +-10% sampling jitter allows.
	for _, d := range []string{"2026-03-29", "2026-10-25", "2026-06-01"} {
		if n := basal[d]; n < 150 || n > 200 {
			t.Fatalf("basal rows on %s = %d, want ~176", d, n)
		}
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
		if r.Metric == "basal_energy_burned" && r.Source == sourceWatch && r.Date[11:13] == "02" {
			if strings.HasSuffix(r.Date, "+0200") {
				a = true
			}
			if strings.HasSuffix(r.Date, "+0100") {
				b = true
			}
		}
	})
	if !a || !b {
		t.Fatalf("expected 02:xx in both +0200 and +0100 on fall-back day (a=%v b=%v)", a, b)
	}
}

// prodRates are production rows/day per metric|source over days present
// (heart_rate and friends calibrated from the largest tenant, last 12 months).
func TestDensityPerDay(t *testing.T) {
	g := testGen(t, 800, "2026-12-01", DensityProd, 11, 0)
	recentFrom := g.Days - 365
	counts := map[string]int{}
	days := map[string]map[int]bool{}
	var recentRows int
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, func(r Row) {
			if i < recentFrom {
				return
			}
			k := r.Metric + "|" + r.Source
			counts[k]++
			if days[k] == nil {
				days[k] = map[int]bool{}
			}
			days[k][i] = true
			recentRows++
		})
	}
	W, P, R := sourceWatch, sourcePhone, sourceRing
	want := []struct {
		metric, source string
		perDay         float64
		presence       float64 // fraction of recent days present, 0 = don't check
	}{
		{"heart_rate", W, 593.6, 1}, {"heart_rate", R, 195, 0.55},
		{"physical_effort", W, 333.1, 1}, {"active_energy", W, 215.4, 1}, {"active_energy", R, 57.6, 0.55},
		{"basal_energy_burned", W, 176.5, 1}, {"basal_energy_burned", R, 66.9, 0.55},
		{"walking_running_distance", W, 99.5, 1}, {"walking_running_distance", P, 25.1, 0.67},
		{"respiratory_rate", W, 60.3, 0.99}, {"step_count", W, 57.7, 1}, {"step_count", R, 33.5, 0.55},
		{"step_count", P, 25.1, 0.67}, {"apple_stand_time", W, 43.6, 1}, {"apple_stand_hour", W, 34.1, 0.58},
		{"environmental_audio", W, 67.3, 0.58}, {"environmental_audio_exposure", W, 46.3, 0.8},
		{"walking_step_length", P, 34.3, 0.99}, {"walking_speed", P, 34.3, 0.99},
		{"walking_double_support_percentage", P, 25.5, 0.79}, {"walking_double_support", P, 34.3, 0.58},
		{"blood_oxygen_saturation", R, 59.7, 0.55}, {"blood_oxygen_saturation", W, 30.2, 1},
		{"headphone_audio_exposure", P, 30.9, 0.77}, {"headphone_audio", P, 35.2, 0.57},
		{"sleep_total", W, 18.7, 0.99}, {"sleep_core", W, 18.0, 0.99},
		{"apple_exercise_time", W, 17.6, 1}, {"heart_rate_variability", W, 15.3, 1},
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
		if w.presence > 0 {
			if pr := float64(nd) / 365; pr < w.presence-0.08 || pr > w.presence+0.08 {
				t.Errorf("%s: present on %.2f of days, want ~%.2f", k, pr, w.presence)
			}
		}
	}
	if counts["sleep_unspecified|"+R] == 0 {
		t.Error("no sleep_unspecified rows from second source")
	}
	if avg := float64(recentRows) / 365; avg < 2000 || avg > 2450 {
		t.Errorf("recent total %.0f rows/day, want ~2250", avg)
	}
}

func TestFullCorpusTotal(t *testing.T) {
	g := testGen(t, 3500, "2026-12-01", DensityProd, 1, 0.03)
	seen := map[string]struct{}{}
	h := NewHasher()
	for i := 0; i < g.Days; i++ {
		g.GenerateDay(i, func(r Row) {
			k := r.Metric + "|" + r.Date + "|" + r.Source
			if _, dup := seen[k]; dup {
				t.Fatalf("duplicate unique key %s", k)
			}
			seen[k] = struct{}{}
			h.Add(r)
		})
	}
	n := h.Rows
	if n < 6_630_000 || n > 8_970_000 {
		t.Fatalf("3500-day total = %d, want 7.8M +-15%%", n)
	}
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
