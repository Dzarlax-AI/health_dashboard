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

	// ---- prod density ----
	// Heart rate: ~5 min awake (watch removal gaps), ~2 min overnight.
	hrAt := func(t time.Time, base float64, source string) {
		add("heart_rate", "count/min", t, base+r.NormFloat64()*3, 0, source)
	}
	for t := onset; t.Before(wake); t = t.Add(time.Duration(105+r.IntN(31)) * time.Second) {
		if r.Float64() < 0.07 {
			continue
		}
		depth := math.Sin(math.Pi * t.Sub(onset).Hours() / math.Max(wake.Sub(onset).Hours(), 1))
		hrAt(t, rhr+2-4*depth, sourceWatch)
	}
	for t := wake; t.Before(nextBed); t = t.Add(time.Duration(270+r.IntN(61)) * time.Second) {
		if r.Float64() < 0.1 {
			continue
		}
		hourF := float64(t.In(loc).Hour()) + float64(t.In(loc).Minute())/60
		bump := 14 + 10*math.Sin((hourF-8)/14*math.Pi)
		if r.Float64() < 0.08 { // short workout
			bump += 45 + r.Float64()*40
		}
		hrAt(t, rhr+bump, sourceWatch)
	}

	// HRV a few times per night, SpO2 and respiration spot rows.
	nh := 3 + r.IntN(3)
	for k := 0; k < nh; k++ {
		t := onset.Add(time.Duration(float64(wake.Sub(onset)) * (float64(k) + 0.5 + 0.3*r.Float64()) / float64(nh)))
		add("heart_rate_variability", "ms", t, hrv+r.NormFloat64()*6, 1, sourceWatch)
	}
	for k := 0; k < 4; k++ {
		t := onset.Add(time.Duration(float64(wake.Sub(onset)) * (float64(k) + r.Float64()) / 4))
		add("respiratory_rate", "br/min", t, 15.8+r.NormFloat64()*0.6, 1, sourceWatch)
		add("blood_oxygen_saturation", "%", t.Add(2*time.Minute), 97.2+r.NormFloat64()*0.8, 1, sourceWatch)
	}

	// Sleep stages: fragmented per-segment rows (date = segment start, qty = hours).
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
	for t.Before(wake) {
		seg("sleep_core", 20+r.Float64()*35)
		if r.Float64() < 0.35 {
			seg("sleep_awake", 1+r.Float64()*6)
			seg("sleep_core", 5+r.Float64()*15)
		}
		if cycle < 3 {
			seg("sleep_deep", 12+r.Float64()*20)
		}
		seg("sleep_core", 8+r.Float64()*15)
		seg("sleep_rem", 8+float64(cycle)*6+r.Float64()*15)
		if r.Float64() < 0.5 {
			seg("sleep_awake", 1+r.Float64()*5)
		}
		cycle++
	}

	// Second source: ring worn from ~30% into the history, ~65% of nights.
	ringNight := i > c.Days*3/10 && c.rng(i, 3).Float64() < 0.65
	if ringNight {
		rr := c.rng(i, 4)
		for tt := onset; tt.Before(wake); tt = tt.Add(time.Duration(285+rr.IntN(31)) * time.Second) {
			add("heart_rate", "count/min", tt, rhr+1-3*rr.Float64()+rr.NormFloat64()*2, 0, sourceRing)
		}
		nr := 3 + rr.IntN(4)
		for k := 0; k < nr; k++ {
			tt := onset.Add(time.Duration(float64(wake.Sub(onset)) * (float64(k) + 0.5) / float64(nr)))
			add("heart_rate_variability", "ms", tt, hrv*1.1+rr.NormFloat64()*7, 1, sourceRing)
		}
		add("sleep_total", "hr", dayStart, sleepH*0.97, 2, sourceRing)
		if rr.Float64() < 0.25 {
			add("sleep_unspecified", "hr", bed, sleepH*0.97, 2, sourceRing)
		}
	}

	// Hourly metrics over the real number of hours in the local day (23/25 on DST days).
	hours := int(dayEnd.Sub(dayStart) / time.Hour)
	for h := 0; h < hours; h++ {
		ht := dayStart.Add(time.Duration(h) * time.Hour)
		lh := ht.In(loc).Hour()
		add("basal_energy_burned", "kcal", ht, 65+r.NormFloat64()*2, 2, sourceWatch)
		if lh < 7 || lh > 22 {
			continue
		}
		w := math.Max(0.2, 1+0.8*math.Sin((float64(lh)-7)/15*math.Pi*2-1.2))
		hs := steps / 16 * w * (0.7 + 0.6*r.Float64())
		add("step_count", "count", ht, hs, 0, sourcePhone)
		if r.Float64() < 0.4 {
			add("step_count", "count", ht, hs*(0.85+0.2*r.Float64()), 0, sourceWatch)
		}
		add("active_energy", "kcal", ht, hs*0.04+r.Float64()*10, 2, sourceWatch)
		add("walking_running_distance", "km", ht, hs*0.00074, 3, sourcePhone)
		if hs > steps/16*1.1 {
			add("apple_exercise_time", "min", ht, 5+r.Float64()*30, 1, sourceWatch)
		}
		if lh >= 8 && lh <= 17 {
			add("time_in_daylight", "min", ht, r.Float64()*25, 1, sourceWatch)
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
