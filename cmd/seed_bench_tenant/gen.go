package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"math"
	"math/rand/v2"
	"strconv"
	"time"
)

// Record is one synthetic Apple Health export <Record>. The loader never writes
// metric_points itself: records are rendered to export.xml and imported through
// storage.ImportSession, so grain, origin, quality filtering and sleep-stage
// expansion all come from the real ingest code.
type Record struct {
	Type   string // HK type identifier
	Source string
	Unit   string // empty for category records
	Value  string
	Start  time.Time
	End    time.Time
}

const (
	tsLayout    = "2006-01-02 15:04:05 -0700"
	sourceWatch = "BenchSeed Apple Watch"
	sourcePhone = "BenchSeed iPhone"
	sourceRing  = "BenchSeed RingConn"

	hkq = "HKQuantityTypeIdentifier"
	hkc = "HKCategoryTypeIdentifier"

	sleepCore        = "HKCategoryValueSleepAnalysisAsleepCore"
	sleepDeep        = "HKCategoryValueSleepAnalysisAsleepDeep"
	sleepREM         = "HKCategoryValueSleepAnalysisAsleepREM"
	sleepAwake       = "HKCategoryValueSleepAnalysisAwake"
	sleepUnspecified = "HKCategoryValueSleepAnalysisAsleepUnspecified"

	// generatorVersion is bumped whenever the generated corpus changes.
	generatorVersion = 2
)

// Density selects how many samples are generated per day.
type Density string

const (
	DensityReview Density = "review" // a handful of records per day
	DensityProd   Density = "prod"   // production-like sample density
)

// GenConfig fully determines the corpus: identical configs yield identical records.
type GenConfig struct {
	Seed   uint64
	Days   int
	Anchor time.Time // local midnight of the last day (inclusive)
	Loc    *time.Location
	// Density of samples per day.
	Density Density
	// ImpossibleFrac is the share of selected samples replaced with a value the
	// ingest quality gate rejects (exercises the filter); 0 disables.
	ImpossibleFrac float64
}

// From returns the local midnight of the first generated day.
func (c GenConfig) From() time.Time { return c.Anchor.AddDate(0, 0, -(c.Days - 1)) }

// SnapshotAt is the synthetic export time: noon after the last generated day.
func (c GenConfig) SnapshotAt() time.Time { return midnight(c.Anchor, c.Loc, 1).Add(12 * time.Hour) }

func (c GenConfig) rng(day int, salt uint64) *rand.Rand {
	return rand.New(rand.NewPCG(c.Seed^(salt*0x9E3779B97F4A7C15), uint64(day)*0xD1B54A32D192ED03+salt))
}

func midnight(base time.Time, loc *time.Location, dayOffset int) time.Time {
	y, m, d := base.In(loc).Date()
	return time.Date(y, m, d+dayOffset, 0, 0, 0, 0, loc)
}

func round(v float64, places int) float64 {
	p := math.Pow10(places)
	return math.Round(v*p) / p
}

func clamp(v, lo, hi float64) float64 { return math.Min(math.Max(v, lo), hi) }

// bedtime returns the start of the night attributed to local day i.
func (c GenConfig) bedtime(i int) time.Time {
	r := c.rng(i, 11)
	mid := midnight(c.From(), c.Loc, i)
	return mid.Add(-60*time.Minute + time.Duration(r.IntN(61)-30)*time.Minute)
}

type stageSeg struct {
	value      string
	start, end time.Time
}

// stageTimeline builds one source's staged sleep timeline over [onset, wake].
// coreMin/coreMax bound the length (minutes) of each core piece.
func stageTimeline(r *rand.Rand, onset, wake time.Time, coreMin, coreSpan float64) []stageSeg {
	var out []stageSeg
	t := onset
	seg := func(v string, minutes float64) {
		if !t.Before(wake) {
			return
		}
		end := t.Add(time.Duration(minutes * float64(time.Minute))).Truncate(time.Second)
		if end.After(wake) {
			end = wake
		}
		if end.Sub(t) >= 30*time.Second {
			out = append(out, stageSeg{v, t, end})
		}
		t = end
	}
	core := func(minutes float64) {
		for minutes > 0 && t.Before(wake) {
			d := math.Min(minutes, coreMin+r.Float64()*coreSpan)
			seg(sleepCore, d)
			minutes -= d
		}
	}
	for cycle := 0; t.Before(wake); cycle++ {
		core(20 + r.Float64()*35)
		if r.Float64() < 0.35 {
			seg(sleepAwake, 1+r.Float64()*6)
			core(5 + r.Float64()*15)
		}
		if cycle < 3 {
			seg(sleepDeep, 12+r.Float64()*20)
		}
		core(8 + r.Float64()*15)
		seg(sleepREM, 8+float64(cycle)*6+r.Float64()*15)
		if r.Float64() < 0.5 {
			seg(sleepAwake, 1+r.Float64()*5)
		}
	}
	return out
}

// GenerateDay emits every record of local day i (0-based from From()) in a
// deterministic order. All values stay inside the ingest quality ranges unless
// ImpossibleFrac selects them.
func (c GenConfig) GenerateDay(i int, emit func(Record)) {
	loc := c.Loc
	prod := c.Density == DensityProd
	r := c.rng(i, 1)
	bad := c.rng(i, 2)
	dayStart := midnight(c.From(), loc, i)
	dayEnd := midnight(c.From(), loc, i+1)
	weekend := dayStart.In(loc).Weekday() == time.Saturday || dayStart.In(loc).Weekday() == time.Sunday

	phase := float64(i) / 7.0
	longPhase := float64(i) / 29.0
	sleepH := 7.3 + 0.35*math.Sin(phase*2*math.Pi) + 0.25*math.Sin(longPhase*2*math.Pi) + r.NormFloat64()*0.3
	if weekend {
		sleepH += 0.4
	}
	sleepH = clamp(sleepH, 5.6, 9.2)
	rhr := clamp(58-3*math.Sin(longPhase*2*math.Pi+1.2)+r.NormFloat64()*1.2, 42, 80)
	hrv := clamp(54+7*math.Sin(longPhase*2*math.Pi+1.2)+r.NormFloat64()*4, 20, 90)
	steps := 7900 + 1800*math.Sin(phase*2*math.Pi+0.8) + 900*math.Sin(longPhase*2*math.Pi)
	if weekend {
		steps += 1100
	}
	steps = math.Max(steps+r.NormFloat64()*900, 1500)

	bed := c.bedtime(i)
	onset := bed.Add(time.Duration(5+r.IntN(20)) * time.Minute)
	wake := onset.Add(time.Duration(sleepH*60) * time.Minute)
	if wake.After(dayStart.Add(11 * time.Hour)) {
		wake = dayStart.Add(11 * time.Hour)
	}
	nextBed := c.bedtime(i + 1)

	fv := func(v float64, places int) string { return strconv.FormatFloat(round(v, places), 'f', -1, 64) }
	quant := func(id, unit, source string, start, end time.Time, v float64, places int) {
		emit(Record{Type: hkq + id, Source: source, Unit: unit, Value: fv(v, places), Start: start, End: end})
	}
	// maybeBad swaps a value for an impossible one for a small configurable share.
	maybeBad := func(v, impossible float64) float64 {
		if c.ImpossibleFrac > 0 && bad.Float64() < c.ImpossibleFrac {
			return impossible
		}
		return v
	}

	// Daily point observations.
	quant("RestingHeartRate", "count/min", sourceWatch, dayStart.Add(12*time.Hour), dayStart.Add(12*time.Hour), rhr, 1)
	quant("WalkingHeartRateAverage", "count/min", sourceWatch, dayStart.Add(12*time.Hour+30*time.Minute), dayStart.Add(12*time.Hour+30*time.Minute), rhr+28+r.NormFloat64()*2, 1)
	wt := wake.Add(30 * time.Minute)
	quant("AppleSleepingWristTemperature", "degC", sourceWatch, wt, wt, clamp(35.4+0.15*math.Sin(phase*2*math.Pi)+r.NormFloat64()*0.3, 33.5, 36.9), 2)
	if i%7 == 0 {
		t := dayStart.Add(13 * time.Hour)
		quant("VO2Max", "mL/kg·min", sourceWatch, t, t, clamp(42+1.5*math.Sin(longPhase*2*math.Pi)+r.NormFloat64()*0.3, 35, 50), 1)
	}

	if !prod {
		// review density: a few spot records per day.
		t := dayStart.Add(12 * time.Hour)
		quant("StepCount", "count", sourcePhone, dayStart.Add(11*time.Hour), t, steps, 0)
		quant("HeartRateVariabilitySDNN", "ms", sourceWatch, wake, wake, hrv, 1)
		for k, off := range []time.Duration{wake.Sub(dayStart), 12 * time.Hour, 19 * time.Hour} {
			tt := dayStart.Add(off)
			quant("HeartRate", "count/min", sourceWatch, tt, tt, rhr+[]float64{7, 18, 10}[k], 0)
		}
		// One staged night for the Watch.
		for _, sg := range stageTimeline(r, onset, wake, 12, 14) {
			emit(Record{Type: hkc + "SleepAnalysis", Source: sourceWatch, Value: sg.value, Start: sg.start, End: sg.end})
		}
		return
	}

	// ---- prod density (calibrated to production per-metric/source rates) ----
	// sample emits ~n records (varying +-10%) spread over [from, to) with a
	// per-sample random phase so times never collide within one call. dur is the
	// record length (cumulative quantities such as steps cover a short window).
	sample := func(id, unit, source string, n float64, from, to time.Time, dur time.Duration, mean, sd, lo, hi float64, places int, impossible float64) {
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
			v := clamp(mean+r.NormFloat64()*sd, lo, hi)
			if impossible != 0 {
				v = maybeBad(v, impossible)
			}
			quant(id, unit, source, t, t.Add(dur), v, places)
		}
	}
	present := func(salt uint64, p float64) bool { return c.rng(i, 100+salt).Float64() < p }

	// Heart rate: dense overnight, sparser while awake (Watch ~594/day).
	sample("HeartRate", "count/min", sourceWatch, 270, onset, wake, 0, rhr-1, 3, 38, 110, 0, 300)
	sample("HeartRate", "count/min", sourceWatch, 324, wake, nextBed, 0, rhr+20, 9, 45, 190, 0, 300)
	sample("HeartRateVariabilitySDNN", "ms", sourceWatch, 15.3, onset, wake, 0, hrv, 7, 8, 200, 1, 500)

	watch := []struct {
		id, unit string
		n, p     float64
		win      int // 0 all day, 1 awake, 2 night
		dur      time.Duration
		mean, sd float64
		lo, hi   float64
		places   int
	}{
		{"PhysicalEffort", "kcal/hr·kg", 333.1, 1, 1, 5 * time.Minute, 3.5, 1.5, 0.5, 12, 2},
		{"ActiveEnergyBurned", "kcal", 215.4, 1, 1, 5 * time.Minute, 2.5, 1.5, 0, 40, 2},
		{"BasalEnergyBurned", "kcal", 176.5, 1, 0, 5 * time.Minute, 1.1, 0.1, 0.5, 2, 2},
		{"DistanceWalkingRunning", "km", 99.5, 1, 1, 5 * time.Minute, 0.03, 0.01, 0, 0.5, 3},
		{"RespiratoryRate", "count/min", 60.3, 0.99, 0, 0, 15.8, 0.8, 9, 28, 1},
		{"StepCount", "count", 57.7, 1, 1, 5 * time.Minute, steps / 57.7, steps / 120, 0, 3000, 0},
		{"AppleStandTime", "min", 43.6, 1, 1, 5 * time.Minute, 1, 0.3, 0, 5, 1},
		{"EnvironmentalAudioExposure", "dBASPL", 76.3, 0.95, 1, 5 * time.Minute, 58, 8, 25, 100, 1},
		{"OxygenSaturation", "%", 30.2, 1, 0, 0, 0.972, 0.008, 0.9, 1, 3},
		{"AppleExerciseTime", "min", 17.6, 1, 1, 5 * time.Minute, 3, 1.5, 0, 15, 1},
	}
	phone := []struct {
		id, unit string
		n, p     float64
		mean, sd float64
		lo, hi   float64
		places   int
	}{
		{"DistanceWalkingRunning", "km", 25.1, 0.67, 0.08, 0.03, 0, 1, 3},
		{"StepCount", "count", 25.1, 0.67, 150, 60, 0, 3000, 0},
		{"WalkingStepLength", "cm", 34.3, 0.99, 70, 5, 40, 110, 1},
		{"WalkingSpeed", "km/hr", 34.3, 0.99, 4.8, 0.6, 2, 8, 2},
		{"WalkingDoubleSupportPercentage", "%", 42, 0.95, 0.30, 0.03, 0.2, 0.5, 3},
		{"HeadphoneAudioExposure", "dBASPL", 46, 0.95, 70, 8, 40, 100, 1},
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
	for k, sp := range watch {
		if present(uint64(k), sp.p) {
			f, t := win(sp.win)
			sample(sp.id, sp.unit, sourceWatch, sp.n, f, t, sp.dur, sp.mean, sp.sd, sp.lo, sp.hi, sp.places, 0)
		}
	}
	for k, sp := range phone {
		if present(uint64(50+k), sp.p) {
			sample(sp.id, sp.unit, sourcePhone, sp.n, wake, nextBed, 5*time.Minute, sp.mean, sp.sd, sp.lo, sp.hi, sp.places, 0)
		}
	}
	if present(40, 0.58) { // stand hours: one category record per hour (Watch all day, iPhone daytime)
		for h := 0; h < int(dayEnd.Sub(dayStart)/time.Hour); h++ {
			t := dayStart.Add(time.Duration(h) * time.Hour)
			v := "HKCategoryValueAppleStandHourStood"
			if r.Float64() < 0.1 {
				v = "HKCategoryValueAppleStandHourIdle"
			}
			emit(Record{Type: hkc + "AppleStandHour", Source: sourceWatch, Value: v, Start: t, End: t.Add(time.Hour)})
			if lh := t.In(loc).Hour(); lh >= 9 && lh < 19 {
				emit(Record{Type: hkc + "AppleStandHour", Source: sourcePhone, Value: v, Start: t, End: t.Add(time.Hour)})
			}
		}
	}

	// Sleep: ONE staged timeline per source for the night. The importer expands
	// every asleep stage to a sleep_total row and the coarse AsleepUnspecified
	// record to sleep_total + sleep_unspecified.
	for _, sg := range stageTimeline(r, onset, wake, 12, 14) {
		emit(Record{Type: hkc + "SleepAnalysis", Source: sourceWatch, Value: sg.value, Start: sg.start, End: sg.end})
	}

	// Second source (ring): worn in the latter ~60% of the history on ~55% of days.
	// Worn in contiguous 4-day blocks, so ring nights mostly sit next to ring nights.
	if i > c.Days*2/5 && c.rng(i/4, 3).Float64() < 0.55 {
		rr := c.rng(i, 4)
		ringOnset := onset.Add(time.Duration(rr.IntN(21)-5) * time.Minute)
		ringWake := wake.Add(time.Duration(rr.IntN(21)-10) * time.Minute)
		if rr.Float64() < 0.25 {
			// coarse-only night: one unspecified-asleep span, no stages
			emit(Record{Type: hkc + "SleepAnalysis", Source: sourceRing, Value: sleepUnspecified, Start: ringOnset.Truncate(time.Second), End: ringWake.Truncate(time.Second)})
		} else {
			for _, sg := range stageTimeline(rr, ringOnset, ringWake, 5, 6) {
				emit(Record{Type: hkc + "SleepAnalysis", Source: sourceRing, Value: sg.value, Start: sg.start, End: sg.end})
			}
		}
		sample("HeartRate", "count/min", sourceRing, 195, dayStart, dayEnd, 0, rhr+12, 12, 38, 170, 0, 0)
		sample("OxygenSaturation", "%", sourceRing, 59.7, dayStart, dayEnd, 0, 0.968, 0.01, 0.9, 1, 3, 0)
		sample("HeartRateVariabilitySDNN", "ms", sourceRing, 4.5, ringOnset, ringWake, 0, hrv*1.1, 7, 8, 200, 1, 0)
		sample("ActiveEnergyBurned", "kcal", sourceRing, 57.6, wake, nextBed, 5*time.Minute, 5, 3, 0, 40, 2, 0)
		sample("BasalEnergyBurned", "kcal", sourceRing, 66.9, dayStart, dayEnd, 5*time.Minute, 4.5, 0.3, 0.5, 20, 2, 0)
		sample("StepCount", "count", sourceRing, 33.5, wake, nextBed, 5*time.Minute, steps/33.5, steps/90, 0, 3000, 0, 0)
	}
}

// WriteXML streams the corpus as an Apple Health export (header, records, footer).
func (c GenConfig) WriteXML(w io.Writer) error {
	bw := bufio.NewWriterSize(w, 1<<20)
	if _, err := fmt.Fprintf(bw, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<HealthData locale=\"en_US\" exportDate=%q>\n", c.SnapshotAt().In(c.Loc).Format(tsLayout)); err != nil {
		return err
	}
	var buf []byte
	var werr error
	for i := 0; i < c.Days && werr == nil; i++ {
		c.GenerateDay(i, func(r Record) {
			if werr != nil {
				return
			}
			buf = r.appendXML(buf[:0], c.Loc)
			_, werr = bw.Write(buf)
		})
	}
	if werr != nil {
		return werr
	}
	if _, err := bw.WriteString("</HealthData>\n"); err != nil {
		return err
	}
	return bw.Flush()
}

func (r Record) appendXML(b []byte, loc *time.Location) []byte {
	b = append(b, `<Record type="`...)
	b = append(b, r.Type...)
	b = append(b, `" sourceName="`...)
	b = append(b, r.Source...)
	if r.Unit != "" {
		b = append(b, `" unit="`...)
		b = append(b, r.Unit...)
	}
	b = append(b, `" creationDate="`...)
	b = r.End.In(loc).AppendFormat(b, tsLayout)
	b = append(b, `" startDate="`...)
	b = r.Start.In(loc).AppendFormat(b, tsLayout)
	b = append(b, `" endDate="`...)
	b = r.End.In(loc).AppendFormat(b, tsLayout)
	b = append(b, `" value="`...)
	b = append(b, r.Value...)
	b = append(b, "\"/>\n"...)
	return b
}

// Hasher folds records into a SHA-256 over their canonical XML form.
type Hasher struct {
	h    hash.Hash
	loc  *time.Location
	Rows int
	buf  []byte
}

func NewHasher(loc *time.Location) *Hasher { return &Hasher{h: sha256.New(), loc: loc} }

func (x *Hasher) Add(r Record) {
	x.Rows++
	x.buf = r.appendXML(x.buf[:0], x.loc)
	x.h.Write(x.buf)
}

func (x *Hasher) Sum() string { return hex.EncodeToString(x.h.Sum(nil)) }
