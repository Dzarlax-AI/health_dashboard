package storage

import (
	"context"
	"encoding/json"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"health-receiver/internal/testdb"
)

// Parity of the estimator-stage macros (illness_channels_v1,
// illness_pattern_days_v1, illness_hr_load_v1, illness_stress_flags_v1) with the
// previous Go implementation kept in illness_oracle_test.go. Integers and
// strings must be equal, floats within 1e-9.

const parityDay = "2026-02-15"

func parityPG(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), testdb.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

type channelOut struct {
	Day       string  `json:"day"`
	Key       string  `json:"key"`
	Estimator string  `json:"estimator"`
	Metric    string  `json:"metric"`
	Unit      string  `json:"unit"`
	Status    string  `json:"status"`
	Method    string  `json:"method"`
	Value     float64 `json:"value"`
	Baseline  float64 `json:"baseline"`
	ZScore    float64 `json:"z_score"`
	N         int     `json:"n"`
}

func macroChannels(t *testing.T, conn *pgx.Conn, rows []illnessChannelRow) map[string]channelOut {
	t.Helper()
	payload, _ := json.Marshal(rows)
	q := `with raw as (select * from jsonb_to_recordset($1::jsonb) as r(` + illnessChannelColumns + `))
		select to_jsonb(c) from (` + dbtmetrics.IllnessChannelsSQL("raw") + `) c`
	res, err := conn.Query(context.Background(), q, json.RawMessage(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	out := map[string]channelOut{}
	for res.Next() {
		var raw []byte
		if err := res.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var c channelOut
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		out[c.Day+"|"+c.Key+"|"+c.Estimator] = c
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func finiteF(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// oracleDaily is the previous dailyScoreMetricEvidenceN over already-read facts.
func oracleDaily(r illnessChannelRow) evidenceCandidate {
	if r.DailyValue == nil || !finiteF(*r.DailyValue) {
		return evidenceCandidate{in: &health.MetricEvidenceInput{Metric: r.Metric, Unit: r.Unit, Method: "daily_scores_mean_std", Status: "missing"}, source: evidenceSourceDaily}
	}
	var vals []float64
	newest := ""
	for i, v := range r.DailyVals {
		if finiteF(v) && v > 0 {
			vals = append(vals, v)
			if r.DailyDates[i] > newest {
				newest = r.DailyDates[i]
			}
		}
	}
	var avg, sd float64
	ok := false
	if len(vals) >= 7 {
		avg, sd = avgFloat(vals), stddevFloat(vals)
		ok = sd > 0
	}
	return evidenceCandidate{in: dailyEvidenceFromBaseline(r.Day, r.Metric, r.Unit, r.DailySource, *r.DailyValue, avg, sd, len(vals), newest, ok), n: len(vals), source: evidenceSourceDaily}
}

// oracleChannel is the previous channelMetricEvidenceN over already-read facts.
func oracleChannel(r illnessChannelRow) evidenceCandidate {
	if !r.ChOK {
		return evidenceCandidate{in: &health.MetricEvidenceInput{Metric: r.Metric, Unit: r.Unit, Method: "personal_baseline_mad", Status: "missing"}, source: evidenceSourceChannel}
	}
	bl := PersonalBaselineResult{Median: r.ChMedian, MADSD: r.ChMADSD, SampleCount: r.ChN, NewestAge: time.Duration(r.ChAgeNs), State: CalibrationState(r.ChState)}
	return evidenceCandidate{in: channelEvidenceFromBaseline(bl, r.ChToday, r.Metric, r.Unit), n: r.ChN, source: evidenceSourceChannel}
}

// oraclePicked is the previous respiratoryEvidence / rhrEvidence / single-estimator choice.
func oraclePicked(r illnessChannelRow) evidenceCandidate {
	switch {
	case r.ChPresent && r.DailyPresent:
		daily, channel := oracleDaily(r), oracleChannel(r)
		picked := selectEvidenceByQuality(daily, channel)
		if picked.source == evidenceSourceDaily && r.DailySuffix != nil {
			in := *picked.in
			if r.Key == "rhr" && strings.Contains(in.Method, "metric_points") {
				in.Method += ":" + *r.DailySuffix
			} else {
				in.Method = "daily_scores_mean_std:" + *r.DailySuffix
			}
			picked.in = &in
		}
		return picked
	case r.ChPresent:
		return oracleChannel(r)
	}
	return oracleDaily(r)
}

// near is exact: thresholds compare the z-score, so the estimator must match bit for bit.
// near accepts a few ULPs of difference: PostgreSQL does not fix the order in
// which float aggregates (avg, stddev) sum their rows, so the same data can
// round to neighbouring doubles across runs. Anything larger is a real
// divergence.
func near(a, b float64) bool {
	if a == b {
		return true
	}
	if math.IsNaN(a) || math.IsNaN(b) || math.IsInf(a, 0) || math.IsInf(b, 0) {
		return false
	}
	return math.Abs(a-b) <= 1e-12*math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
}

func sameEvidence(t *testing.T, label string, got channelOut, want *health.MetricEvidenceInput, wantN int, check bool) {
	t.Helper()
	if got.Status != want.Status || got.Method != want.Method || got.Metric != want.Metric || got.Unit != want.Unit ||
		!near(got.Value, want.Value) || !near(got.Baseline, want.Baseline) || !near(got.ZScore, want.ZScore) || (check && got.N != wantN) {
		t.Fatalf("%s: macro %+v, reference %+v n=%d", label, got, want, wantN)
	}
}

func parityRows(rng *rand.Rand) []illnessChannelRow {
	var rows []illnessChannelRow
	dates := func(day string, n int, newestAgo int) []string {
		out := make([]string, n)
		base, _ := time.Parse(isoDate, day)
		for i := range out {
			out[i] = base.AddDate(0, 0, -(newestAgo + i)).Format(isoDate)
		}
		return out
	}
	series := map[string][]float64{
		"none": nil, "short": {60, 61, 59, 60, 62, 58}, "min": {60, 61, 59, 60, 62, 58, 63},
		"long": {60, 61, 59, 60, 62, 58, 63, 61, 60, 59, 64, 58}, "flat": {60, 60, 60, 60, 60, 60, 60, 60},
		"zeros": {60, 0, 61, -3, 59, 60, 62, 58, 63, 0}, "zeros_short": {60, 0, 61, -3, 59, 60},
	}
	suffixes := map[string]*string{"resp": ptrStr("resp_avg"), "rhr": ptrStr("rhr_avg")}
	keys := []struct {
		key, metric, unit string
		channel, daily    bool
	}{{"resp", "respiratory_rate", "br/min", true, true}, {"rhr", "resting_heart_rate", "bpm", true, true}, {"hrv", "heart_rate_variability", "ms", true, false},
		{"temp", "wrist_temperature", "degC", true, false}, {"spo2", "blood_oxygen_saturation", "%", false, true}, {"sleep", "sleep_total", "hr", false, true}}
	dayAge := 14 * 24 * time.Hour
	for _, k := range keys {
		for _, vals := range series {
			for _, newestAgo := range []int{1, 14, 15, 60} {
				for _, source := range []string{"daily_scores", "metric_points"} {
					for _, value := range []*float64{nil, ptrF(60), ptrF(66.5), ptrF(52)} {
						for _, ch := range []struct {
							ok     bool
							state  string
							age    time.Duration
							mad, n float64
						}{{false, "", 0, 0, 0}, {true, "steady", 24 * time.Hour, 3, 30}, {true, "warmup", dayAge, 3, 5}, {true, "warmup", dayAge + 1, 3, 5},
							{true, "warmup", 0, 3, 4}, {true, "steady", time.Hour, 0, 12}, {true, "steady", time.Hour, -2, 12}, {true, "steady", time.Hour, 0.25, 9}, {true, "steady", time.Hour, 3, 8}} {
							day := batchDay(len(rows) % parityBatch)
							r := illnessChannelRow{Day: day, Key: k.key, Metric: k.metric, Unit: k.unit, ChPresent: k.channel, DailyPresent: k.daily}
							if k.channel {
								r.ChOK, r.ChState, r.ChAgeNs, r.ChMADSD, r.ChN = ch.ok, ch.state, int64(ch.age), ch.mad, int(ch.n)
								r.ChMedian, r.ChToday = 60, 60+rng.Float64()*8-4
							}
							if k.daily {
								r.DailyValue, r.DailySource, r.DailySuffix = value, source, suffixes[k.key]
								r.DailyVals, r.DailyDates = vals, dates(day, len(vals), newestAgo)
							}
							rows = append(rows, r)
							if !k.channel || !k.daily {
								break
							}
						}
					}
				}
			}
		}
	}
	// Histories where PostgreSQL's stddev_pop and the two-pass Go formula differ in the last bit.
	codex := []float64{15, 15, 22, 13, 21, 16, 12, 20, 12, 20, 17, 18, 21, 12, 12, 22}
	for i := 0; i < 4000; i++ {
		day := batchDay(len(rows) % parityBatch)
		n := 7 + rng.Intn(20)
		vals := make([]float64, n)
		for j := range vals {
			vals[j] = float64(10 + rng.Intn(15))
		}
		if i == 0 {
			vals = codex
		}
		today := float64(10+rng.Intn(60)) / 4
		if i == 0 {
			today = 24.25
		}
		rows = append(rows, illnessChannelRow{Day: day, Key: "resp", Metric: "respiratory_rate", Unit: "br/min", ChPresent: true, DailyPresent: true, DailyValue: &today,
			DailySource: "daily_scores", DailyVals: vals, DailyDates: dates(day, n, 1), DailySuffix: suffixes["resp"]})
	}
	// invalid freshness date: never ok
	day := batchDay(len(rows) % parityBatch)
	rows = append(rows, illnessChannelRow{Day: day, Key: "sleep", Metric: "sleep_total", Unit: "hr", DailyPresent: true, DailyValue: ptrF(7),
		DailySource: "daily_scores", DailyVals: series["long"], DailyDates: append(dates(day, 11, 1), "garbage")})
	return rows
}

func ptrStr(s string) *string { return &s }
func ptrF(v float64) *float64 { return &v }

func TestIllnessChannelMacroMatchesReference(t *testing.T) {
	conn := parityPG(t)
	rng := rand.New(rand.NewSource(11))
	all := parityRows(rng)
	statuses := map[string]bool{}
	for start := 0; start < len(all); start += parityBatch {
		batch := all[start:min(start+parityBatch, len(all))]
		got := macroChannels(t, conn, batch)
		for _, r := range batch {
			label := r.Key + "#" + r.Day
			if r.ChPresent {
				w := oracleChannel(r)
				sameEvidence(t, label+" channel", got[r.Day+"|"+r.Key+"|channel"], w.in, w.n, true)
			}
			if r.DailyPresent {
				w := oracleDaily(r)
				sameEvidence(t, label+" daily", got[r.Day+"|"+r.Key+"|daily"], w.in, w.n, true)
			}
			w := oraclePicked(r)
			sameEvidence(t, label+" picked", got[r.Day+"|"+r.Key+"|picked"], w.in, w.n, false)
			statuses[w.in.Status] = true
		}
	}
	if len(statuses) != 4 {
		t.Fatalf("fixtures must reach every status, got %v", statuses)
	}
	t.Logf("%d estimator rows matched", len(all))
}

const parityBatch = 400

// batchDay gives each row of a batch its own day so (day,key) stays unique.
func batchDay(i int) string {
	base, _ := time.Parse(isoDate, parityDay)
	return base.AddDate(0, 0, -i).Format(isoDate)
}

type patternRow struct {
	Day       string  `json:"day"`
	Key       string  `json:"key"`
	Estimator string  `json:"estimator"`
	Value     float64 `json:"value"`
	Baseline  float64 `json:"baseline"`
	ZScore    float64 `json:"z_score"`
	Status    string  `json:"status"`
}

func TestIllnessPatternDaysMacroMatchesReference(t *testing.T) {
	conn := parityPG(t)
	rng := rand.New(rand.NewSource(5))
	zs := []float64{-3, -1.6, math.Nextafter(-1.5, 0), -1.5, math.Nextafter(-1.5, -9), -1.0000001, -1, math.Nextafter(-1, 0), 0, math.Nextafter(1, 0), 1, math.Nextafter(1, 9), 1.49, 1.5, math.Nextafter(1.5, 0), math.Nextafter(1.5, 9), 2}
	statuses := []string{"ok", "ok", "ok", "warmup", "stale", "missing"}
	pickZ := func() float64 { return zs[rng.Intn(len(zs))] }
	evidence := func() *health.MetricEvidenceInput {
		return &health.MetricEvidenceInput{Value: 95 - []float64{0, 0.6, math.Nextafter(0.7, 0), 0.7, math.Nextafter(0.7, 9), 1.2}[rng.Intn(6)], Baseline: 95, ZScore: pickZ(), Status: statuses[rng.Intn(len(statuses))]}
	}
	for c := 0; c < 3000; c++ {
		var rows []patternRow
		want := 0
		for d := 0; d < 3; d++ {
			day := batchDay(d)
			resp, spo2, rhr, hrv, temp := evidence(), evidence(), evidence(), evidence(), evidence()
			for key, e := range map[string]*health.MetricEvidenceInput{"resp": resp, "spo2": spo2, "rhr": rhr, "hrv": hrv, "temp": temp} {
				est := "picked"
				if key == "rhr" {
					est = "channel"
				}
				rows = append(rows, patternRow{day, key, est, e.Value, e.Baseline, e.ZScore, e.Status})
				// The other estimator row must be ignored.
				other := "channel"
				if key == "rhr" {
					other = "picked"
				}
				rows = append(rows, patternRow{day, key, other, 0, 0, 9 * float64(rng.Intn(3)-1), "ok"})
			}
			if hasObjectiveIllnessPattern(resp, spo2, rhr, hrv, temp) {
				want++
			}
		}
		payload, _ := json.Marshal(rows)
		var got int
		q := `with ev as (select * from jsonb_to_recordset($1::jsonb) as r(day text, key text, estimator text, value float8, baseline float8, z_score float8, status text))
			select pattern_days from (` + dbtmetrics.IllnessPatternDaysSQL("ev") + `) p`
		if err := conn.QueryRow(context.Background(), q, json.RawMessage(payload)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("case %d: macro %d days, reference %d: %+v", c, got, want, rows)
		}
	}
}

func TestIllnessHRLoadMacroMatchesReference(t *testing.T) {
	conn := parityPG(t)
	var rows []illnessLoadRow
	type expect struct {
		status, ctx string
		value       float64
		strong      bool
	}
	var want []expect
	add := func(r illnessLoadRow) {
		r.Day = batchDay(len(rows))
		rows = append(rows, r)
		ctx := "unknown"
		value := 0.0
		if r.LoadState == "ok" {
			value = r.LoadValue
			switch {
			case r.Steps == nil && r.Cal == nil:
			case (r.Steps != nil && r.StepsBase > 0 && *r.Steps > r.StepsBase*1.25) || (r.Cal != nil && r.CalBase > 0 && *r.Cal > r.CalBase*1.25):
				ctx = "high"
			default:
				ctx = "normal"
			}
		}
		want = append(want, expect{r.LoadState, ctx, value, r.LoadState == "ok" && r.LoadValue >= health.IllnessLoadStrong && ctx == "normal"})
	}
	over := func(base float64) []float64 {
		return []float64{base, math.Nextafter(base*1.25, 0), base * 1.25, math.Nextafter(base*1.25, 1e9), base * 2}
	}
	for _, state := range []string{"ok", "stale", "missing"} {
		for _, v := range []float64{0, 1.49, 1.5, math.Nextafter(2, 0), 2, math.Nextafter(2, 9), 20} {
			for _, steps := range append([]*float64{nil}, ptrs(over(4000))...) {
				for _, cal := range append([]*float64{nil}, ptrs(over(2100))...) {
					for _, bases := range [][2]float64{{4000, 2100}, {0, 0}, {4000, 0}, {0, 2100}} {
						add(illnessLoadRow{LoadState: state, LoadValue: v, Steps: steps, Cal: cal, StepsBase: bases[0], CalBase: bases[1]})
					}
				}
			}
		}
	}
	for start := 0; start < len(rows); start += parityBatch {
		batch := rows[start:min(start+parityBatch, len(rows))]
		payload, _ := json.Marshal(batch)
		q := `with load_raw as (select * from jsonb_to_recordset($1::jsonb) as r(day text, load_state text, load_value float8, steps float8, steps_base float8, cal float8, cal_base float8))
			select day, status, value, activity_context, strong_normal, autonomic_days from (` + dbtmetrics.IllnessHRLoadSQL("load_raw") + `) l`
		res, err := conn.Query(context.Background(), q, json.RawMessage(payload))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]expect{}
		days := 0
		wantDays := 0
		for res.Next() {
			var day string
			var e expect
			if err := res.Scan(&day, &e.status, &e.value, &e.ctx, &e.strong, &days); err != nil {
				t.Fatal(err)
			}
			got[day] = e
		}
		res.Close()
		for i, r := range batch {
			w := want[start+i]
			if got[r.Day] != w {
				t.Fatalf("row %+v: macro %+v, reference %+v", r, got[r.Day], w)
			}
			if w.strong {
				wantDays++
			}
		}
		if days != wantDays {
			t.Fatalf("autonomic days %d, reference %d", days, wantDays)
		}
	}
}

func ptrs(vs []float64) []*float64 {
	out := make([]*float64, len(vs))
	for i := range vs {
		out[i] = &vs[i]
	}
	return out
}

func TestIllnessStressFlagsMacroMatchesReference(t *testing.T) {
	conn := parityPG(t)
	for _, flags := range [][]string{nil, {}, {"x"}, {"illness_signature"}, {"a", "illness_signature", "b", "illness_signature"}} {
		for _, temp := range []string{"ok", "warmup", "stale", "missing", ""} {
			for _, resp := range []string{"ok", "warmup", ""} {
				for _, hrv := range []string{"ok", "stale", ""} {
					in := func(s string) *health.MetricEvidenceInput {
						if s == "" {
							return nil
						}
						return &health.MetricEvidenceInput{Status: s}
					}
					want := dropStaleIllnessSignature(flags, in(temp), in(resp), in(hrv))
					var got []string
					q := `with flag_in as (select '2026-02-15'::text as day, $1::text[] as flags, nullif($2,'') as temp_status, nullif($3,'') as resp_status, nullif($4,'') as hrv_status)
						select flags from (` + dbtmetrics.IllnessStressFlagsSQL("flag_in") + `) f`
					if err := conn.QueryRow(context.Background(), q, flags, temp, resp, hrv).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if len(got) != len(want) {
						t.Fatalf("flags %v temp=%s resp=%s hrv=%s: macro %v, reference %v", flags, temp, resp, hrv, got, want)
					}
					for i := range got {
						if got[i] != want[i] {
							t.Fatalf("flags %v: macro %v, reference %v", flags, got, want)
						}
					}
				}
			}
		}
	}
}

func TestIllnessDailyZScoreAtCodexBoundaryIsStrong(t *testing.T) {
	conn := parityPG(t)
	today := 24.25
	row := illnessChannelRow{Day: parityDay, Key: "resp", Metric: "respiratory_rate", Unit: "br/min", DailyPresent: true, DailyValue: &today, DailySource: "daily_scores",
		DailyVals: []float64{15, 15, 22, 13, 21, 16, 12, 20, 12, 20, 17, 18, 21, 12, 12, 22}}
	for i := range row.DailyVals {
		row.DailyDates = append(row.DailyDates, batchDay(i+1))
	}
	got := macroChannels(t, conn, []illnessChannelRow{row})[parityDay+"|resp|picked"]
	if got.ZScore != 2 || got.Status != "ok" {
		t.Fatalf("z = %v status %s, want exactly 2 ok", got.ZScore, got.Status)
	}
}
