package storage

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// Unified grid phase 3 (grid rule 3): day stress. The fixture has no recorded
// sleep, so every awake window is the imputed 07:00..22:00 (UTC): it ends
// before midnight and hour 23 is the whole day.

const (
	gsDays = 50
	gsLast = "2026-11-30"
)

type gsWorkout struct{ start, end time.Time }

type gsSeed struct {
	first, last string
	dates       []string
	steps       map[string]float64 // "date hh" -> steps (only hours with a row)
	workouts    []gsWorkout
}

// seedGridStress seeds gsDays days ending gsLast: heart rate every 5 minutes
// 07:00..21:55 (a stress afternoon every 9th day), 300 steps an hour (1500 at
// 18:00; a busy day every 11th day with movement 08..19), a workout
// 10:00..10:45 every 6th day.
func seedGridStress(t *testing.T, db *DB) gsSeed {
	t.Helper()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	last, _ := time.Parse(isoDate, gsLast)
	first := last.AddDate(0, 0, -(gsDays - 1))
	seed := gsSeed{first: first.Format(isoDate), last: gsLast, steps: map[string]float64{}}
	var points []MetricPoint
	for i := 0; i < gsDays; i++ {
		d := first.AddDate(0, 0, i)
		date := d.Format(isoDate)
		seed.dates = append(seed.dates, date)
		for h := 7; h <= 21; h++ {
			for m := 0; m < 60; m += 5 {
				hr := 60 + float64((h*7+i*3+m)%13)
				if i%9 == 4 && h >= 13 && h <= 16 {
					hr += 18
				}
				points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: "Apple Watch",
					Date: fmt.Sprintf("%s %02d:%02d:00 +0000", date, h, m), Qty: hr})
			}
			steps := 300.0
			if h == 18 || (i%11 == 5 && h >= 8 && h <= 19) {
				steps = 1500
			}
			seed.steps[fmt.Sprintf("%s %02d", date, h)] = steps
			points = append(points, MetricPoint{MetricName: "step_count", Units: "count", Source: "Apple Watch",
				Date: fmt.Sprintf("%s %02d:10:00 +0000", date, h), Qty: steps})
		}
	}
	insertHRVRepairPoints(t, db, points)
	if err := db.UpsertRecentCache(seed.dates, false); err != nil {
		t.Fatal(err)
	}
	for i := 3; i < gsDays; i += 6 {
		d := first.AddDate(0, 0, i)
		w := gsWorkout{start: d.Add(10 * time.Hour), end: d.Add(10*time.Hour + 45*time.Minute)}
		seed.workouts = append(seed.workouts, w)
		if err := db.UpsertWorkout(0, Workout{ExternalID: fmt.Sprintf("gs-%d", i), Name: "Running",
			StartTime: w.start, EndTime: w.end, DurationSec: 2700}); err != nil {
			t.Fatal(err)
		}
	}
	return seed
}

// ---- reference (the U0 measurement code, independent of the SQL) ----

func gsPct(x []float64, q float64) float64 {
	y := append([]float64(nil), x...)
	sort.Float64s(y)
	i := q * float64(len(y)-1)
	lo, hi := int(math.Floor(i)), int(math.Ceil(i))
	return y[lo] + (y[hi]-y[lo])*(i-float64(lo))
}

type gsRefHour struct {
	start time.Time
	est   float64
	rest  bool
	z     *float64
}

type gsRefDay struct {
	hours          []gsRefHour
	rest           []float64
	kind           string
	center, spread float64
	idx            *float64
	over2          int
	p90            *float64
	p90Days        int
	elevated       bool
}

func gsBaseline(restBy map[string][]float64, d string, from, to int) (center, spread float64, days int) {
	var meds []float64
	type obs struct{ x, w float64 }
	var pool []obs
	for k := from; k <= to; k++ {
		r := restBy[subtractDays(d, k)]
		if len(r) < 3 {
			continue
		}
		meds = append(meds, gsPct(r, 0.5))
		for _, x := range r {
			pool = append(pool, obs{x, 1 / float64(len(r))})
		}
	}
	if len(meds) == 0 {
		return 0, 0, 0
	}
	center = gsPct(meds, 0.5)
	devs := make([]obs, len(pool))
	for i, o := range pool {
		devs[i] = obs{math.Abs(o.x - center), o.w}
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].x < devs[j].x })
	sw := 0.0
	for _, o := range devs {
		sw += o.w
	}
	acc, wm := 0.0, 0.0
	for _, o := range devs {
		acc += o.w
		if acc >= sw/2 {
			wm = o.x
			break
		}
	}
	return center, math.Max(3, 1.4826*wm), len(meds)
}

func gsReference(t *testing.T, db *DB, seed gsSeed) map[string]*gsRefDay {
	t.Helper()
	ctx := context.Background()
	out := map[string]*gsRefDay{}
	restBy := map[string][]float64{}
	for _, d := range seed.dates {
		series, ok, err := db.HourlyHRSeriesForAwakeWindowContext(ctx, d, time.UTC)
		if err != nil || !ok {
			t.Fatalf("%s: go series %v %v", d, ok, err)
		}
		day := &gsRefDay{}
		for _, st := range series {
			h := gsRefHour{start: st.Hour, est: st.Median5minMinHR}
			steps := seed.steps[st.Hour.UTC().Format("2006-01-02 15")]
			workout := false
			for _, w := range seed.workouts {
				if w.start.Before(st.Hour.Add(time.Hour)) && w.end.Add(30*time.Minute).After(st.Hour) {
					workout = true
				}
			}
			h.rest = st.CoverageOK && st.Median5minMinHR > 0 && !workout && steps < 1000
			if h.rest {
				day.rest = append(day.rest, h.est)
			}
			day.hours = append(day.hours, h)
		}
		restBy[d] = day.rest
		out[d] = day
	}
	for i, d := range seed.dates {
		day := out[d]
		if c, s, n := gsBaseline(restBy, d, 7, 29); n >= 7 {
			day.kind, day.center, day.spread = "full", c, s
		} else if c, s, n := gsBaseline(restBy, d, 1, 29); n >= 3 {
			day.kind, day.center, day.spread = "preliminary", c, s
		}
		if day.kind == "" {
			continue
		}
		over1 := 0
		for k := range day.hours {
			if !day.hours[k].rest {
				continue
			}
			z := (day.hours[k].est - day.center) / day.spread
			day.hours[k].z = &z
			if z > 1 {
				over1++
			}
			if z > 2 {
				day.over2++
			}
		}
		if len(day.rest) >= 4 {
			a := 100 * float64(over1) / float64(len(day.rest))
			day.idx = &a
		}
		var hist []float64
		for k := 1; k <= 60 && i-k >= 0; k++ {
			if p := out[seed.dates[i-k]]; p.kind == "full" && p.idx != nil {
				hist = append(hist, *p.idx)
			}
		}
		day.p90Days = len(hist)
		if len(hist) > 0 {
			p := gsPct(hist, 0.9)
			day.p90 = &p
		}
		day.elevated = day.kind == "full" && day.idx != nil &&
			(day.over2 >= 2 || (day.p90Days >= 20 && *day.idx > 0 && *day.idx > *day.p90))
	}
	return out
}

// ---- readers ----

type gsHourRow struct {
	hour    int
	version *int
	rest    *bool
	z       *float64
	soFar   *float64
	flags   []string
	hourUTC time.Time
}

func gsReadHours(t *testing.T, db *DB, date string) []gsHourRow {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `select local_hour, stress_version, rest_hour, stress_z::text::float8,
		day_stress_so_far::text::float8, flags, hour_utc from grid_hourly_composites where date=$1 order by local_hour`, date)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []gsHourRow
	for rows.Next() {
		var r gsHourRow
		if err := rows.Scan(&r.hour, &r.version, &r.rest, &r.z, &r.soFar, &r.flags, &r.hourUTC); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

type gsDayRow struct {
	stress  *float64
	rest    *int
	version *int
	flags   []string
	center  *float64
	spread  *float64
	kind    *string
	days    *int
	p90     *float64
	p90Days *int
}

func gsReadDay(t *testing.T, db *DB, date string) gsDayRow {
	t.Helper()
	var r gsDayRow
	if err := db.pool.QueryRow(context.Background(), `select c.day_stress::text::float8, c.rest_hours, c.stress_version, c.flags,
		b.rest_hr_center, b.rest_hr_spread, b.rest_base_kind, b.rest_base_days, b.stress_p90::text::float8, b.stress_p90_days
		from grid_daily_composites c left join grid_daily_baselines b using (date) where c.date=$1`, date).
		Scan(&r.stress, &r.rest, &r.version, &r.flags, &r.center, &r.spread, &r.kind, &r.days, &r.p90, &r.p90Days); err != nil {
		t.Fatalf("%s: %v", date, err)
	}
	return r
}

func gsHas(flags []string, f string) bool { return slices.Contains(flags, f) }

func gsClose(a *float64, b float64, tol float64) bool { return a != nil && math.Abs(*a-b) <= tol }

// TestGridStressMatchesReference checks every stored number against the
// measurement reference: hour estimates from Go HourlyHRSeriesForAwakeWindow,
// rest hours, the full and preliminary baselines, z, the index, the badge;
// and that hour 23 equals the day.
func TestGridStressMatchesReference(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seed := seedGridStress(t, db)
	if err := db.rebuildGridRange(ctx, seed.first, seed.last); err != nil {
		t.Fatal(err)
	}
	ref := gsReference(t, db, seed)

	var full, prelim, cold, nulls, elevated, workoutHours int
	for _, d := range seed.dates {
		want := ref[d]
		day := gsReadDay(t, db, d)
		if day.version == nil || *day.version != 1 {
			t.Fatalf("%s: stress_version %v", d, day.version)
		}
		if day.rest == nil || *day.rest != len(want.rest) {
			t.Errorf("%s: rest_hours %v, want %d", d, day.rest, len(want.rest))
		}
		switch want.kind {
		case "":
			cold++
			if day.kind != nil || day.stress != nil || !gsHas(day.flags, "stress_cold_baseline") {
				t.Errorf("%s: cold day kind=%v stress=%v flags=%v", d, day.kind, day.stress, day.flags)
			}
			continue
		case "full":
			full++
		case "preliminary":
			prelim++
			if !gsHas(day.flags, "stress_preliminary_baseline") || gsHas(day.flags, "stress_elevated") {
				t.Errorf("%s: preliminary day flags %v", d, day.flags)
			}
		}
		if day.kind == nil || *day.kind != want.kind || !gsClose(day.center, want.center, 1e-9) || !gsClose(day.spread, want.spread, 1e-9) {
			t.Errorf("%s: baseline %v %v %v, want %s %g %g", d, day.kind, day.center, day.spread, want.kind, want.center, want.spread)
		}
		if want.idx == nil {
			nulls++
			if day.stress != nil || !gsHas(day.flags, "stress_insufficient_rest_hours") {
				t.Errorf("%s: few rest hours: day_stress %v flags %v, want NULL with stress_insufficient_rest_hours", d, day.stress, day.flags)
			}
		} else if !gsClose(day.stress, *want.idx, 1e-4) {
			t.Errorf("%s: day_stress %v, want %g", d, day.stress, *want.idx)
		}
		if gsHas(day.flags, "stress_elevated") != want.elevated {
			t.Errorf("%s: elevated %v, want %v (over2 %d idx %v p90 %v/%d)", d, !want.elevated, want.elevated, want.over2, want.idx, want.p90, want.p90Days)
		}
		if want.elevated {
			elevated++
		}
		if want.kind == "full" && (day.p90Days == nil || *day.p90Days != want.p90Days || (want.p90 != nil && !gsClose(day.p90, *want.p90, 1e-3))) {
			t.Errorf("%s: p90 %v/%v, want %v/%d", d, day.p90, day.p90Days, want.p90, want.p90Days)
		}

		hours := gsReadHours(t, db, d)
		byHour := map[int]gsHourRow{}
		for _, h := range hours {
			byHour[h.hour] = h
		}
		for _, wh := range want.hours {
			h, ok := byHour[wh.start.Hour()]
			if !ok || h.rest == nil || *h.rest != wh.rest {
				t.Fatalf("%s %02d: rest %v, want %v", d, wh.start.Hour(), h.rest, wh.rest)
			}
			if (wh.z == nil) != (h.z == nil) || (wh.z != nil && math.Abs(*wh.z-*h.z) > 1e-4) {
				t.Errorf("%s %02d: z %v, want %v", d, wh.start.Hour(), h.z, wh.z)
			}
			if gsHas(h.flags, "stress_workout") {
				workoutHours++
			}
		}
		for _, hr := range []int{3, 22} {
			if !gsHas(byHour[hr].flags, "stress_outside_awake") || byHour[hr].z != nil {
				t.Errorf("%s %02d: outside the window: flags %v z %v", d, hr, byHour[hr].flags, byHour[hr].z)
			}
		}
		// Hour 23 is the day (the window ends before midnight).
		h23 := byHour[23]
		if (h23.soFar == nil) != (day.stress == nil) || (day.stress != nil && math.Abs(*h23.soFar-*day.stress) > 1e-4) {
			t.Errorf("%s: hour 23 so far %v, day %v", d, h23.soFar, day.stress)
		}
		for _, f := range h23.flags {
			if strings.HasPrefix(f, "stress_") && f != "stress_outside_awake" && !gsHas(day.flags, f) {
				t.Errorf("%s: hour 23 flag %s not on the day %v", d, f, day.flags)
			}
		}
	}
	if full < 20 || prelim < 3 || cold < 3 || nulls < 2 || elevated < 1 || workoutHours < 8 {
		t.Fatalf("fixture coverage: full %d prelim %d cold %d null %d elevated %d workout hours %d",
			full, prelim, cold, nulls, elevated, workoutHours)
	}
}

// A workout and its 30-minute tail are not rest hours and never reach the
// baseline: the baseline of a later date equals the one built without them
// only if the workout hours are excluded (checked by removing the workouts).
func TestGridStressWorkoutTailExcluded(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seed := seedGridStress(t, db)
	if err := db.rebuildGridRange(ctx, seed.first, seed.last); err != nil {
		t.Fatal(err)
	}
	wd := seed.workouts[2].start.Format(isoDate) // 10:00..10:45, tail to 11:15
	hours := gsReadHours(t, db, wd)
	for _, h := range hours {
		inWorkout := h.hour == 10 || h.hour == 11
		if gsHas(h.flags, "stress_workout") != inWorkout {
			t.Errorf("%s %02d: flags %v", wd, h.hour, h.flags)
		}
		if inWorkout && (h.rest == nil || *h.rest || h.z != nil) {
			t.Errorf("%s %02d: workout hour rest=%v z=%v", wd, h.hour, h.rest, h.z)
		}
	}
	// Hour 12 is past the tail: a rest hour.
	for _, h := range hours {
		if h.hour == 12 && (h.rest == nil || !*h.rest) {
			t.Errorf("%s 12: rest=%v, want a rest hour after the tail", wd, h.rest)
		}
	}
	// The workout hours carry heart rate 18 bpm higher in a modified copy: the
	// baseline of a later date must not move.
	later := subtractDays(wd, -10)
	before := gsReadDay(t, db, later)
	if _, err := db.pool.Exec(ctx, `update metric_points set qty = qty + 40 where metric_name='heart_rate'
		and date >= $1 and date < $2`, wd+" 10:00", wd+" 12:00"); err != nil {
		t.Fatal(err)
	}
	if err := db.rebuildGridRange(ctx, later, later); err != nil {
		t.Fatal(err)
	}
	after := gsReadDay(t, db, later)
	if before.center == nil || after.center == nil || *before.center != *after.center || *before.spread != *after.spread {
		t.Fatalf("baseline of %s moved with workout heart rate: %v/%v -> %v/%v", later, before.center, before.spread, after.center, after.spread)
	}
}

// Today: only completed hours, the day value NULL with stress_data_accruing,
// and the index so far on the last completed hour.
func TestGridStressTodayCompletedHoursOnly(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seed := seedGridStress(t, db)
	const today = "2026-11-29" // the day before is a busy day; this one has rest hours
	now := time.Date(2026, 11, 29, 14, 30, 0, 0, time.UTC)
	defer func(f func() time.Time) { gridStressNow = f }(gridStressNow)
	gridStressNow = func() time.Time { return now }
	if err := db.rebuildGridRange(ctx, seed.first, seed.last); err != nil {
		t.Fatal(err)
	}
	day := gsReadDay(t, db, today)
	if day.stress != nil || !gsHas(day.flags, "stress_data_accruing") {
		t.Fatalf("today: day_stress %v flags %v, want NULL with stress_data_accruing", day.stress, day.flags)
	}
	// The rest hours so far are the reference's rest hours that ended by now.
	wantRest := 0
	for _, h := range gsReference(t, db, seed)[today].hours {
		if h.rest && h.start.Hour() < 14 {
			wantRest++
		}
	}
	if day.rest == nil || *day.rest != wantRest {
		t.Fatalf("today: rest_hours %v, want %d", day.rest, wantRest)
	}
	var last gsHourRow
	for _, h := range gsReadHours(t, db, today) {
		if h.hour >= 14 {
			if h.version != nil || h.rest != nil || h.z != nil || h.soFar != nil {
				t.Fatalf("today %02d not completed but has stress: %+v", h.hour, h)
			}
			continue
		}
		if h.version == nil {
			t.Fatalf("today %02d completed but has no stress row", h.hour)
		}
		last = h
	}
	if wantRest < 4 {
		t.Fatalf("fixture: %d rest hours by 14:00", wantRest)
	}
	if last.hour != 13 || last.soFar == nil {
		t.Fatalf("today: last completed hour %d so far %v (rest hours %d)", last.hour, last.soFar, wantRest)
	}
	// The same hour on the complete rebuild (now = later) is unchanged: only
	// completed hours ever entered it.
	gridStressNow = func() time.Time { return now.Add(48 * time.Hour) }
	if err := db.rebuildGridRange(ctx, today, today); err != nil {
		t.Fatal(err)
	}
	for _, h := range gsReadHours(t, db, today) {
		if h.hour == 13 && !reflect.DeepEqual(h.soFar, last.soFar) {
			t.Fatalf("hour 13 so far %v after the day ended, was %v", h.soFar, last.soFar)
		}
	}
	if d := gsReadDay(t, db, today); d.stress == nil || gsHas(d.flags, "stress_data_accruing") {
		t.Fatalf("complete day: %v %v", d.stress, d.flags)
	}
}

// The spine is the real local hours of the day: 23 on the spring-forward day,
// the repeated hour of the fall-back day folded into one row with a flag.
func TestGridStressDSTSpine(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "Europe/Belgrade"}); err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("Europe/Belgrade")
	var points []MetricPoint
	for _, date := range []string{"2026-03-29", "2026-10-25"} {
		d, _ := time.ParseInLocation(isoDate, date, loc)
		for at := d; at.Before(d.AddDate(0, 0, 1)); at = at.Add(5 * time.Minute) {
			points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: "Apple Watch",
				Date: at.Format("2006-01-02 15:04:05 -0700"), Qty: 65})
		}
	}
	insertHRVRepairPoints(t, db, points)
	for _, tc := range []struct {
		date  string
		hours int
	}{{"2026-03-29", 23}, {"2026-10-25", 24}} {
		if err := db.rebuildGridRange(ctx, tc.date, tc.date); err != nil {
			t.Fatal(err)
		}
		var n, repeated int
		var hasTwo bool
		for _, h := range gsReadHours(t, db, tc.date) {
			if h.version == nil {
				continue
			}
			n++
			if gsHas(h.flags, "stress_dst_repeated_hour") {
				repeated++
				if h.hour != 2 || !h.hourUTC.Equal(time.Date(2026, 10, 25, 1, 0, 0, 0, time.UTC)) {
					t.Errorf("repeated hour %d at %s, want 02 at its later instant", h.hour, h.hourUTC)
				}
			}
			hasTwo = hasTwo || h.hour == 2
		}
		if n != tc.hours {
			t.Errorf("%s: %d stress hours, want %d", tc.date, n, tc.hours)
		}
		if tc.date == "2026-03-29" && (hasTwo || repeated != 0) {
			t.Errorf("%s: missing hour 02 got a stress row (repeated %d)", tc.date, repeated)
		}
		if tc.date == "2026-10-25" && repeated != 1 {
			t.Errorf("%s: %d repeated hours, want 1", tc.date, repeated)
		}
	}
}

// Formula 4, energy and load are unchanged by the day-stress layer: the grid
// built with and without it differs only in the stress columns and stress_*
// flags, and daily_scores is untouched.
func TestGridStressLeavesOtherLayersUnchanged(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gridEnergyConfigure(t, db, 6)
	seed := seedGridEnergy(t, db)
	snapshot := func() []string {
		rows, err := db.pool.Query(ctx, `select 'h', date, local_hour::text, row(steps_so_far, kcal_so_far, load_pct, load_f4, usual_pace_pct,
				load_version, energy_bank, energy_drain, energy_restore, energy_version, hr_load_z,
				array(select f from unnest(flags) f where f not like 'stress\_%'))::text
			  from grid_hourly_composites
			union all select 'd', date, '', row(load_pct, load_f4, night_hrv, night_rhr, night_hrv_z, night_rhr_z, energy_eod, energy_version,
				array(select f from unnest(flags) f where f not like 'stress\_%'))::text from grid_daily_composites
			union all select 's', date, '', row(sustained_hr_load, stress_flags, calories, readiness)::text from daily_scores
			order by 1, 2, 3`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var a, b, c, d string
			if err := rows.Scan(&a, &b, &c, &d); err != nil {
				t.Fatal(err)
			}
			out = append(out, a+b+c+d)
		}
		return out
	}
	gridStressWriteEnabled = false
	err := db.rebuildGridRange(ctx, seed.from, seed.to)
	gridStressWriteEnabled = true
	if err != nil {
		t.Fatal(err)
	}
	without := snapshot()
	if err := db.rebuildGridRange(ctx, seed.from, seed.to); err != nil {
		t.Fatal(err)
	}
	with := snapshot()
	if !reflect.DeepEqual(without, with) {
		for i := range without {
			if i < len(with) && without[i] != with[i] {
				t.Fatalf("first difference:\n without %s\n with    %s", without[i], with[i])
			}
		}
		t.Fatalf("rows %d vs %d", len(without), len(with))
	}
	var stressRows, dupFlags int
	if err := db.pool.QueryRow(ctx, `select count(*) filter (where stress_version = 1),
		count(*) filter (where cardinality(flags) <> (select count(distinct f) from unnest(flags) f))
		from grid_hourly_composites`).Scan(&stressRows, &dupFlags); err != nil || stressRows == 0 {
		t.Fatalf("stress rows %d, %v", stressRows, err)
	}
	_ = dupFlags // phase 2 may repeat its own flags; stress adds none twice (checked below)
	var stressDups int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_hourly_composites c
		where (select count(*) from unnest(c.flags) f where f like 'stress\_%') <>
		      (select count(distinct f) from unnest(c.flags) f where f like 'stress\_%')`).Scan(&stressDups); err != nil || stressDups != 0 {
		t.Fatalf("rows with a repeated stress flag: %d, %v", stressDups, err)
	}
}

// ---- dirty dates ----

func gsDirtyAfter(t *testing.T, db *DB, before uint64) []string {
	t.Helper()
	state, err := db.LoadCacheMaintenance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for d, g := range state.Dirty {
		if g > before {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

func gsGeneration(t *testing.T, db *DB) uint64 {
	t.Helper()
	state, err := db.LoadCacheMaintenance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return state.Generation
}

func TestWorkoutMarksGridStressDatesDirty(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	upsert := func(id, start, end string) []string {
		t.Helper()
		g := gsGeneration(t, db)
		if err := db.UpsertWorkout(0, Workout{ExternalID: id, Name: "Running", StartTime: at(start), EndTime: at(end), DurationSec: 600}); err != nil {
			t.Fatal(err)
		}
		return gsDirtyAfter(t, db, g)
	}
	for _, tc := range []struct {
		name, id, start, end string
		want                 []string
	}{
		{"daytime", "w1", "2026-11-20 10:00", "2026-11-20 10:45", []string{"2026-11-20"}},
		// The 30-minute tail crosses midnight.
		{"tail into next day", "w2", "2026-11-20 23:40", "2026-11-20 23:50", []string{"2026-11-20", "2026-11-21"}},
		// No recorded night: the window of the day before is unknown, a start
		// before 06:00 may belong to it.
		{"early start", "w3", "2026-11-22 01:00", "2026-11-22 01:30", []string{"2026-11-21", "2026-11-22"}},
		{"morning start", "w4", "2026-11-23 06:30", "2026-11-23 07:00", []string{"2026-11-23"}},
		// A resend with the same times marks nothing.
		{"resend", "w1", "2026-11-20 10:00", "2026-11-20 10:45", nil},
		// A moved workout marks the old and the new range.
		{"moved", "w1", "2026-11-25 10:00", "2026-11-25 10:45", []string{"2026-11-20", "2026-11-25"}},
	} {
		if got := upsert(tc.id, tc.start, tc.end); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: dirty %v, want %v", tc.name, got, tc.want)
		}
	}
	// A recorded night ending at 07:00: the awake window of 11-26 runs to the
	// onset at 01:00 on 11-27, so a workout at 00:30 belongs to 11-26 and one
	// at 02:00 does not.
	var points []MetricPoint
	for _, n := range []struct {
		date string
		h    int
		qty  float64
	}{{"2026-11-25", 23, 8.0}, {"2026-11-27", 1, 6.0}, {"2026-11-28", 1, 6.0}} {
		points = append(points, MetricPoint{MetricName: "sleep_core", Units: "hr", Source: "Apple Watch",
			Date: fmt.Sprintf("%s %02d:00:00 +0000", n.date, n.h), Qty: n.qty})
	}
	insertHRVRepairPoints(t, db, points)
	if err := db.refreshDeviceNights(t.Context(), "2026-11-26", "2026-11-28"); err != nil {
		t.Fatal(err)
	}
	if got := upsert("w5", "2026-11-27 00:30", "2026-11-27 00:40"); !reflect.DeepEqual(got, []string{"2026-11-26", "2026-11-27"}) {
		t.Errorf("inside the window of the day before: dirty %v", got)
	}
	if got := upsert("w6", "2026-11-27 02:00", "2026-11-27 02:10"); !reflect.DeepEqual(got, []string{"2026-11-27"}) {
		t.Errorf("after the window of the day before: dirty %v", got)
	}
}

// Steps early on D+1 inside D's awake window mark D too.
func TestStepsInsidePreviousAwakeWindowMarkThatDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	g := gsGeneration(t, db)
	insertHRVRepairPoints(t, db, []MetricPoint{{MetricName: "step_count", Units: "count", Source: "Apple Watch",
		Date: "2026-11-21 01:10:00 +0000", Qty: 50}})
	if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{"2026-11-20", "2026-11-21"}) {
		t.Fatalf("early steps: dirty %v", got)
	}
	g = gsGeneration(t, db)
	insertHRVRepairPoints(t, db, []MetricPoint{{MetricName: "step_count", Units: "count", Source: "Apple Watch",
		Date: "2026-11-21 09:10:00 +0000", Qty: 50}})
	if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{"2026-11-21"}) {
		t.Fatalf("morning steps: dirty %v", got)
	}
}

// In a fractional-offset zone a UTC hour slot straddles two wall hours. A row
// shows the slot that completes in its hour, so a completed hour inside the
// awake window is never stress_outside_awake for a slot its cut has not seen.
func TestGridStressFractionalOffsetRowsShowCompletedSlots(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "Asia/Kolkata"}); err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("Asia/Kolkata")
	const date = "2026-11-29"
	d, _ := time.ParseInLocation(isoDate, date, loc)
	var points []MetricPoint
	for at := d.Add(7 * time.Hour); at.Before(d.Add(22 * time.Hour)); at = at.Add(5 * time.Minute) {
		points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: "Apple Watch",
			Date: at.Format("2006-01-02 15:04:05 -0700"), Qty: 65})
	}
	insertHRVRepairPoints(t, db, points)
	defer func(f func() time.Time) { gridStressNow = f }(gridStressNow)
	gridStressNow = func() time.Time { return d.Add(12 * time.Hour) }
	if err := db.rebuildGridRange(ctx, date, date); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, h := range gsReadHours(t, db, date) {
		if h.version == nil {
			continue
		}
		if h.hour >= 12 {
			t.Fatalf("hour %02d not completed at 12:00 but has stress", h.hour)
		}
		if h.hour >= 7 {
			seen++
			if gsHas(h.flags, "stress_outside_awake") {
				t.Errorf("hour %02d inside the awake window is stress_outside_awake: %v", h.hour, h.flags)
			}
		}
	}
	if seen != 5 {
		t.Fatalf("%d stress rows for hours 07..11, want 5", seen)
	}
}

// The early-hour rule in a fractional-offset zone reaches to the end of the
// last UTC slot (06:00 IST ends its slot at 06:30 IST).
func TestEarlySamplesMarkPreviousDayUpToSlotEnd(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	loc, _ := time.LoadLocation("Asia/Kolkata")
	ctx := context.Background()
	for _, tc := range []struct {
		at   time.Time
		want []string
	}{
		{time.Date(2026, 11, 21, 6, 10, 0, 0, loc), []string{"2026-11-20"}},
		{time.Date(2026, 11, 21, 6, 40, 0, 0, loc), []string{}},
	} {
		got := db.gridPreviousAwakeDates(ctx, []time.Time{tc.at}, loc)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: previous awake dates %v, want %v", tc.at, got, tc.want)
		}
	}
}
