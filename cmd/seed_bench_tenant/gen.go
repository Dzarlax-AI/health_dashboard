package main

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"math"
	"math/rand/v2"
	"strconv"
	"time"
)

// Row is one synthetic metric_points row. Date is the repo's TEXT timestamp
// format "YYYY-MM-DD HH:MM:SS ±HHMM" in the tenant timezone.
type Row struct {
	Metric     string
	Units      string
	Date       string
	Qty        float64
	Source     string
	ReceivedAt time.Time
	Late       bool
}

const (
	tsLayout    = "2006-01-02 15:04:05 -0700"
	sourceWatch = "BenchSeed Apple Watch"
	sourcePhone = "BenchSeed iPhone"
	sourceRing  = "BenchSeed RingConn"

	maxLateDays = 9
)

// Density selects how many samples are generated per day.
type Density string

const (
	DensityReview Density = "review" // a handful of rows per day (review-tenant like)
	DensityProd   Density = "prod"   // production-like sample density
)

// GenConfig fully determines the corpus: identical configs yield identical rows.
type GenConfig struct {
	Seed     uint64
	Days     int
	Anchor   time.Time // local midnight of the last day (inclusive)
	Loc      *time.Location
	Density  Density
	LateFrac float64 // fraction of points whose received_at is days after the measured date
}

// From returns the local midnight of the first generated day.
func (c GenConfig) From() time.Time { return c.Anchor.AddDate(0, 0, -(c.Days - 1)) }

func (c GenConfig) rng(day int, salt uint64) *rand.Rand {
	return rand.New(rand.NewPCG(c.Seed^(salt*0x9E3779B97F4A7C15), uint64(day)*0xD1B54A32D192ED03+salt))
}

func midnight(base time.Time, loc *time.Location, dayOffset int) time.Time {
	y, m, d := base.In(loc).Date()
	return time.Date(y, m, d+dayOffset, 0, 0, 0, 0, loc)
}

func fmtTS(t time.Time, loc *time.Location) string { return t.In(loc).Format(tsLayout) }

func round(v float64, places int) float64 {
	p := math.Pow10(places)
	return math.Round(v*p) / p
}

// bedtime returns the start of the night attributed to local day i.
func (c GenConfig) bedtime(i int) time.Time {
	r := c.rng(i, 11)
	mid := midnight(c.From(), c.Loc, i)
	return mid.Add(-60*time.Minute + time.Duration(r.IntN(61)-30)*time.Minute)
}

// GenerateDay emits every row of local day i (0-based from From()).
// Rows are emitted in a deterministic order.
func (c GenConfig) GenerateDay(i int, emit func(Row)) {
	loc := c.Loc
	prod := c.Density == DensityProd
	r := c.rng(i, 1)
	late := c.rng(i, 2)
	dayStart := midnight(c.From(), loc, i)
	dayEnd := midnight(c.From(), loc, i+1)
	date := dayStart.In(loc)
	weekend := date.Weekday() == time.Saturday || date.Weekday() == time.Sunday

	phase := float64(i) / 7.0
	longPhase := float64(i) / 29.0
	sleepH := 7.3 + 0.35*math.Sin(phase*2*math.Pi) + 0.25*math.Sin(longPhase*2*math.Pi) + r.NormFloat64()*0.3
	if weekend {
		sleepH += 0.4
	}
	sleepH = math.Min(math.Max(sleepH, 4.5), 9.2)
	rhr := 58 - 3*math.Sin(longPhase*2*math.Pi+1.2) + r.NormFloat64()*1.2
	hrv := 54 + 7*math.Sin(longPhase*2*math.Pi+1.2) + r.NormFloat64()*4
	steps := 7900 + 1800*math.Sin(phase*2*math.Pi+0.8) + 900*math.Sin(longPhase*2*math.Pi)
	if weekend {
		steps += 1100
	}
	steps = math.Max(steps+r.NormFloat64()*900, 1500)

	bed := c.bedtime(i)
	// Sleep onset latency, then wake after sleepH of in-bed time.
	onset := bed.Add(time.Duration(5+r.IntN(20)) * time.Minute)
	wake := onset.Add(time.Duration(sleepH*60) * time.Minute)
	if wake.After(dayStart.Add(11 * time.Hour)) {
		wake = dayStart.Add(11 * time.Hour)
	}
	nextBed := c.bedtime(i + 1)

	recvNormal := func(inst time.Time) time.Time {
		base := inst
		if wake.After(base) {
			base = wake
		}
		return base.Add(time.Duration(5+late.IntN(116)) * time.Minute)
	}
	add := func(metric, units string, inst time.Time, qty float64, places int, source string) {
		row := Row{Metric: metric, Units: units, Date: fmtTS(inst, loc), Qty: round(qty, places), Source: source}
		if c.LateFrac > 0 && late.Float64() < c.LateFrac {
			row.Late = true
			lag := 2 + late.IntN(maxLateDays-1)
			row.ReceivedAt = dayStart.AddDate(0, 0, lag).Add(time.Duration(late.IntN(24*60)) * time.Minute)
		} else {
			row.ReceivedAt = recvNormal(inst)
		}
		emit(row)
	}

	// Daily aggregate rows at local midnight (review-tenant shape).
	add("sleep_total", "hr", dayStart, sleepH*0.93, 2, sourceWatch)
	add("night_sleep_total", "hr", dayStart, sleepH*0.93, 2, sourceWatch)
	add("resting_heart_rate", "count/min", dayStart.Add(12*time.Hour), rhr, 1, sourceWatch)
	add("walking_heart_rate_average", "count/min", dayStart.Add(12*time.Hour+30*time.Minute), rhr+28+r.NormFloat64()*2, 1, sourceWatch)
	add("wrist_temperature", "degC", wake.Add(30*time.Minute), 0.08*math.Sin(phase*2*math.Pi)+r.NormFloat64()*0.1, 2, sourceWatch)
	if i%7 == 0 {
		add("vo2_max", "ml/kg/min", dayStart.Add(13*time.Hour), 42+1.5*math.Sin(longPhase*2*math.Pi)+r.NormFloat64()*0.3, 1, sourceWatch)
	}

	if !prod {
		// review density: a few spot rows per day, mirrors cmd/seed_review_tenant.
		add("step_count", "count", dayStart.Add(12*time.Hour), steps, 0, sourcePhone)
		add("heart_rate_variability", "ms", wake, hrv, 1, sourceWatch)
		for k, off := range []time.Duration{wake.Sub(dayStart), 12 * time.Hour, 19 * time.Hour} {
			add("heart_rate", "count/min", dayStart.Add(off), rhr+[]float64{7, 18, 10}[k], 0, sourceWatch)
		}
		return
	}

	// ---- prod density (calibrated to production per-metric/source rates) ----
	// sample emits ~n rows (varying +-10%) spread over [from, to) with a
	// per-sample random phase, so times never collide within one call.
	sample := func(metric, units, source string, n float64, from, to time.Time, mean, sd float64, places int) {
		if !to.After(from) {
			return
		}
		cnt := int(math.Round(n * (0.9 + 0.2*r.Float64())))
		if cnt < 1 {
			return
		}
		step := to.Sub(from) / time.Duration(cnt)
		for k := 0; k < cnt; k++ {
			t := from.Add(time.Duration(k)*step + time.Duration(0.8*r.Float64()*float64(step))).Truncate(time.Second)
			if t.Equal(dayStart) { // reserved for the local-midnight aggregate rows
				continue
			}
			add(metric, units, t, mean+r.NormFloat64()*sd, places, source)
		}
	}
	present := func(salt uint64, p float64) bool { return c.rng(i, 100+salt).Float64() < p }

	// Heart rate: dense overnight, sparser while awake (Watch ~594/day).
	sample("heart_rate", "count/min", sourceWatch, 270, onset, wake, rhr-1, 3, 0)
	sample("heart_rate", "count/min", sourceWatch, 324, wake, nextBed, rhr+20, 9, 0)
	sample("heart_rate_variability", "ms", sourceWatch, 15.3, onset, wake, hrv, 7, 1)

	watchSpecs := []struct {
		metric, units string
		n, p          float64
		win           int // 0 all day, 1 awake, 2 night
		mean, sd      float64
		places        int
	}{
		{"physical_effort", "kcal/hr·kg", 333.1, 1, 1, 3.5, 1.5, 2},
		{"active_energy", "kcal", 215.4, 1, 1, 2.5, 1.5, 2},
		{"basal_energy_burned", "kcal", 176.5, 1, 0, 1.1, 0.1, 2},
		{"walking_running_distance", "km", 99.5, 1, 1, 0.03, 0.01, 3},
		{"respiratory_rate", "br/min", 60.3, 0.99, 0, 15.8, 0.8, 1},
		{"step_count", "count", 57.7, 1, 1, steps / 57.7, steps / 120, 0},
		{"apple_stand_time", "min", 43.6, 1, 1, 1, 0.3, 1},
		{"apple_stand_hour", "count", 34.1, 0.58, 1, 1, 0, 0},
		{"environmental_audio", "dBASPL", 67.3, 0.58, 1, 55, 8, 1},
		{"environmental_audio_exposure", "dBASPL", 46.3, 0.8, 1, 58, 8, 1},
		{"blood_oxygen_saturation", "%", 30.2, 1, 0, 97.2, 0.8, 1},
		{"sleep_total", "hr", 17.7, 0.99, 2, 0.4, 0.15, 2},
		{"apple_exercise_time", "min", 17.6, 1, 1, 3, 1.5, 1},
	}
	phoneSpecs := []struct {
		metric, units string
		n, p          float64
		mean, sd      float64
		places        int
	}{
		{"walking_running_distance", "km", 25.1, 0.67, 0.08, 0.03, 3},
		{"step_count", "count", 25.1, 0.67, 150, 60, 0},
		{"walking_step_length", "cm", 34.3, 0.99, 70, 5, 1},
		{"walking_speed", "km/hr", 34.3, 0.99, 4.8, 0.6, 2},
		{"walking_double_support_percentage", "%", 25.5, 0.79, 30, 3, 1},
		{"walking_double_support", "%", 34.3, 0.58, 30, 3, 1},
		{"headphone_audio_exposure", "dBASPL", 30.9, 0.77, 70, 8, 1},
		{"headphone_audio", "dBASPL", 35.2, 0.57, 70, 8, 1},
	}
	win := func(w int) (time.Time, time.Time) {
		switch w {
		case 1:
			return wake, nextBed
		case 2:
			return onset, wake
		}
		return dayStart, dayEnd
	}
	for k, sp := range watchSpecs {
		if present(uint64(k), sp.p) {
			f, t := win(sp.win)
			sample(sp.metric, sp.units, sourceWatch, sp.n, f, t, sp.mean, sp.sd, sp.places)
		}
	}
	for k, sp := range phoneSpecs {
		if present(uint64(50+k), sp.p) {
			sample(sp.metric, sp.units, sourcePhone, sp.n, wake, nextBed, sp.mean, sp.sd, sp.places)
		}
	}

	// Sleep stages: fragmented per-segment rows (date = segment start, qty = hours).
	// sleep_core is split into short pieces (~18 rows/night in production).
	t := onset
	cycle := 0
	seg := func(metric string, minutes float64) {
		if !t.Before(wake) {
			return
		}
		end := t.Add(time.Duration(minutes * float64(time.Minute)))
		if end.After(wake) {
			minutes = wake.Sub(t).Minutes()
			end = wake
		}
		if minutes >= 0.5 {
			add(metric, "hr", t, minutes/60, 4, sourceWatch)
		}
		t = end
	}
	core := func(minutes float64) {
		for minutes > 0 {
			d := math.Min(minutes, 12+r.Float64()*14)
			seg("sleep_core", d)
			minutes -= d
		}
	}
	for t.Before(wake) {
		core(20 + r.Float64()*35)
		if r.Float64() < 0.35 {
			seg("sleep_awake", 1+r.Float64()*6)
			core(5 + r.Float64()*15)
		}
		if cycle < 3 {
			seg("sleep_deep", 12+r.Float64()*20)
		}
		core(8 + r.Float64()*15)
		seg("sleep_rem", 8+float64(cycle)*6+r.Float64()*15)
		if r.Float64() < 0.5 {
			seg("sleep_awake", 1+r.Float64()*5)
		}
		cycle++
	}

	// Second source (ring): worn in the latter ~60% of the history on ~55% of days.
	if i > c.Days*2/5 && c.rng(i, 3).Float64() < 0.55 {
		rr := c.rng(i, 4)
		sample("heart_rate", "count/min", sourceRing, 195, onset, wake, rhr+1, 4, 0)
		sample("blood_oxygen_saturation", "%", sourceRing, 59.7, onset, wake, 96.8, 1, 1)
		sample("heart_rate_variability", "ms", sourceRing, 4.5, onset, wake, hrv*1.1, 7, 1)
		sample("sleep_total", "hr", sourceRing, 32.9, onset, wake, 0.25, 0.1, 2)
		sample("active_energy", "kcal", sourceRing, 57.6, wake, nextBed, 5, 3, 2)
		sample("basal_energy_burned", "kcal", sourceRing, 66.9, dayStart, dayEnd, 4.5, 0.3, 2)
		sample("step_count", "count", sourceRing, 33.5, wake, nextBed, steps/33.5, steps/90, 0)
		add("sleep_total", "hr", dayStart, sleepH*0.97, 2, sourceRing)
		if rr.Float64() < 0.25 {
			add("sleep_unspecified", "hr", bed, sleepH*0.97, 2, sourceRing)
		}
	}
}

// Hasher folds rows into a SHA-256 over a canonical text form.
type Hasher struct {
	h    hash.Hash
	Rows int
	buf  []byte
}

func NewHasher() *Hasher { return &Hasher{h: sha256.New()} }

func (x *Hasher) Add(r Row) {
	x.Rows++
	b := x.buf[:0]
	b = append(b, r.Metric...)
	b = append(b, '|')
	b = append(b, r.Units...)
	b = append(b, '|')
	b = append(b, r.Date...)
	b = append(b, '|')
	b = strconv.AppendFloat(b, r.Qty, 'f', -1, 64)
	b = append(b, '|')
	b = append(b, r.Source...)
	b = append(b, '|')
	b = append(b, r.ReceivedAt.UTC().Format(time.RFC3339)...)
	b = append(b, '\n')
	x.buf = b
	x.h.Write(b)
}

func (x *Hasher) Sum() string { return hex.EncodeToString(x.h.Sum(nil)) }
