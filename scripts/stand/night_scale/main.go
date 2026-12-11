// Command night_scale is the 4.E stand: linear SDNN versus ln(SDNN) for the night HRV z, plus how often the
// baseline spread floors bind. It reads the shared night series of one tenant schema and prints aggregates
// only (no values, no dates; cohorts are shown as indexes).
package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"sort"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

type base struct {
	mean, sd, med, mad float64
}

// window returns the values of the baseline nights D-29..D-7 of the cohort of obs[idx]; obs is sorted by date.
func window(obs []health.NightObservation, idx int, dates []time.Time) []float64 {
	var v []float64
	co := obs[idx].Cohort()
	for j := idx - 1; j >= 0; j-- {
		age := int(dates[idx].Sub(dates[j]).Hours()/24 + 0.5)
		if age > 29 {
			break
		}
		if age < 7 || obs[j].Cohort() != co {
			continue
		}
		v = append(v, obs[j].Value)
	}
	return v
}

func med(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// mk is the unfloored baseline (population SD, MAD scaled by 1.4826), as health.BuildNightBaseline without floors.
func mk(v []float64) base {
	var b base
	for _, x := range v {
		b.mean += x
	}
	b.mean /= float64(len(v))
	ss := 0.0
	for _, x := range v {
		ss += (x - b.mean) * (x - b.mean)
	}
	b.sd = math.Sqrt(ss / float64(len(v)))
	b.med = med(v)
	d := make([]float64, len(v))
	for i, x := range v {
		d[i] = math.Abs(x - b.med)
	}
	b.mad = med(d) * 1.4826
	return b
}

func pct(v []float64, p float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[int(math.Round(p*float64(len(s)-1)))]
}

func skew(z []float64) float64 {
	n := float64(len(z))
	m := 0.0
	for _, x := range z {
		m += x
	}
	m /= n
	var m2, m3 float64
	for _, x := range z {
		m2 += (x - m) * (x - m)
		m3 += (x - m) * (x - m) * (x - m)
	}
	m2 /= n
	m3 /= n
	return m3 / math.Pow(m2, 1.5)
}

type res struct {
	skew, hi, lo, e float64
	n               int
}

func eval(z []float64) res {
	r := res{n: len(z), skew: skew(z)}
	for _, x := range z {
		if x > 2 {
			r.hi++
		}
		if x < -2 {
			r.lo++
		}
	}
	r.hi /= float64(len(z))
	r.lo /= float64(len(z))
	r.e = math.Abs(r.hi-0.0228) + math.Abs(r.lo-0.0228)
	return r
}

func main() {
	dsn := flag.String("dsn", "", "postgres DSN (a role that can read the schema)")
	schema := flag.String("schema", "health", "tenant schema")
	from := flag.String("from", "2015-01-01", "first wake date")
	to := flag.String("to", time.Now().Format("2006-01-02"), "last wake date")
	flag.Parse()
	if *dsn == "" {
		fmt.Fprintln(os.Stderr, "--dsn is required")
		os.Exit(2)
	}
	ctx := context.Background()
	db, err := storage.NewWithSchema(ctx, *dsn, *schema)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer db.Close()
	t0, _ := time.Parse("2006-01-02", *from)
	t1, _ := time.Parse("2006-01-02", *to)
	// The baseline of the first requested day needs the 29 preceding days: load them, report only from..to.
	ns, err := db.NightSeriesContext(ctx, t0.AddDate(0, 0, -29).Format("2006-01-02"), *to)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cohortIdx := map[string]int{}
	for _, ch := range []string{health.NightChannelHR, health.NightChannelHRV} {
		var obs []health.NightObservation
		var dates []time.Time
		prov := 0
		for d := t0.AddDate(0, 0, -29); !d.After(t1); d = d.AddDate(0, 0, 1) {
			o := ns.Observation(d.Format("2006-01-02"), ch)
			if o == nil {
				continue
			}
			if o.Provisional {
				prov++
			}
			obs = append(obs, *o)
			dates = append(dates, d)
		}
		fmt.Printf("== channel %s: nights=%d provisional=%d\n", ch, len(obs), prov)
		perCohort := map[string][2]int{} // nights, usable
		warming, mismatch := 0, 0
		var usable []int
		var rel [2][]float64 // unfloored SD, MAD relative to the floor
		var bind [2]int
		for i := range obs {
			if dates[i].Before(t0) {
				continue // warm-up night: baseline input only
			}
			c := obs[i].Cohort()
			if _, ok := cohortIdx[c]; !ok {
				cohortIdx[c] = len(cohortIdx) + 1
			}
			pc := perCohort[c]
			pc[0]++
			w := window(obs, i, dates)
			ref := health.BuildNightBaseline(ch, obs[i].Date, obs)
			if ref.Reason == health.NightBaselineCohortWarming {
				warming++
			}
			if ref.Reason == "" && len(w) != ref.N {
				mismatch++
			}
			if ref.Reason != "" || len(w) != ref.N {
				perCohort[c] = pc
				continue
			}
			pc[1]++
			perCohort[c] = pc
			usable = append(usable, i)
			floor := health.NightSpreadFloorHRBpm
			if ch == health.NightChannelHRV {
				// Production measures the HRV spread on the ln scale with the floor ln(1+fraction).
				lw := make([]float64, len(w))
				for j, x := range w {
					lw[j] = math.Log(x)
				}
				w = lw
				floor = math.Log1p(health.NightSpreadFloorHRVFraction)
			}
			b := mk(w)
			if b.sd < floor {
				bind[0]++
			}
			if b.mad < floor {
				bind[1]++
			}
			rel[0] = append(rel[0], b.sd/floor)
			rel[1] = append(rel[1], b.mad/floor)
		}
		fmt.Printf("usable dates=%d cohort_warming=%d cohorts=%d window-mismatch-vs-BuildNightBaseline=%d\n", len(usable), warming, len(perCohort), mismatch)
		keys := make([]string, 0, len(perCohort))
		for k := range perCohort {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(a, b int) bool { return cohortIdx[keys[a]] < cohortIdx[keys[b]] })
		for _, k := range keys {
			fmt.Printf("  cohort c%d: nights=%d usable_dates=%d\n", cohortIdx[k], perCohort[k][0], perCohort[k][1])
		}
		if len(usable) == 0 {
			continue
		}
		u := float64(len(usable))
		fmt.Printf("floor binds: SD %.1f%%  MAD %.1f%%;  unfloored/floor SD p50=%.2f p90=%.2f  MAD p50=%.2f p90=%.2f\n",
			100*float64(bind[0])/u, 100*float64(bind[1])/u, pct(rel[0], .5), pct(rel[0], .9), pct(rel[1], .5), pct(rel[1], .9))
		if ch != health.NightChannelHRV {
			continue
		}
		cut := len(usable) * 2 / 3
		fmt.Printf("split: train=%d held-out=%d\n", cut, len(usable)-cut)
		for _, floors := range []bool{false, true} {
			fmt.Printf("-- HRV scale comparison, floors %v (ln floor = ln(1+%.2f), linear floor = %.2f x median)\n", map[bool]string{false: "OFF", true: "ON"}[floors], health.NightSpreadFloorHRVFraction, health.NightSpreadFloorHRVFraction)
			fmt.Println("scale est        set   n      skew   P(z>2)  P(z<-2)   E")
			results := map[string]res{}
			for _, ln := range []bool{false, true} {
				for _, est := range []string{"mean_sd", "median_mad"} {
					var tr, ho []float64
					skipped := 0
					for k, i := range usable {
						w := window(obs, i, dates)
						today := obs[i].Value
						if ln {
							lw := make([]float64, len(w))
							for j, x := range w {
								lw[j] = math.Log(x)
							}
							w, today = lw, math.Log(today)
						}
						b := mk(w)
						floor := 0.0
						if floors {
							floor = health.NightSpreadFloorHRVFraction * b.med
							if ln {
								floor = math.Log1p(health.NightSpreadFloorHRVFraction)
							}
						}
						var z float64
						if est == "mean_sd" {
							sd := math.Max(b.sd, floor)
							if sd == 0 {
								skipped++
								continue
							}
							z = (today - b.mean) / sd
						} else {
							mad := math.Max(b.mad, floor)
							if mad == 0 {
								skipped++
								continue
							}
							z = (today - b.med) / mad
						}
						if k < cut {
							tr = append(tr, z)
						} else {
							ho = append(ho, z)
						}
					}
					name := map[bool]string{false: "lin", true: "ln"}[ln]
					for _, set := range []struct {
						n string
						z []float64
					}{{"train", tr}, {"held", ho}} {
						r := eval(set.z)
						fmt.Printf("%-5s %-10s %-5s %-5d %6.3f  %6.2f%%  %6.2f%%  %.4f", name, est, set.n, r.n, r.skew, 100*r.hi, 100*r.lo, r.e)
						if set.n == "held" {
							results[name+est] = r
							fmt.Printf("  (zero-spread skipped=%d)", skipped)
						}
						fmt.Println()
					}
				}
			}
			l, n := results["linmean_sd"], results["lnmean_sd"]
			c1 := n.e < 0.8*l.e
			c2 := math.Abs(n.skew) < math.Abs(l.skew)-0.2
			v := "LINEAR"
			if c1 && c2 {
				v = "LN"
			}
			fmt.Printf("verdict (mean_sd, held-out): E_ln<0.8*E_lin %v (%.4f vs %.4f); |skew_ln|<|skew_lin|-0.2 %v (%.3f vs %.3f) => %s\n",
				c1, n.e, 0.8*l.e, c2, math.Abs(n.skew), math.Abs(l.skew)-0.2, v)
		}
	}
}
