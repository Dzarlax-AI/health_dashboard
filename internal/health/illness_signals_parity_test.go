package health

import (
	"context"
	"encoding/json"
	"math"
	"math/rand"
	"testing"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/goldenfix"
	"health-receiver/internal/testdb"
)

// The illness signal stage lives in the dbt macros illness_*_v1. The golden
// file experiments/dbt_metrics/fixtures/golden/illness_signals.json.gz holds
// the signals, confidence and pattern the former Go reference gave for every
// fixture below, in the same order. Non-finite measurements (NaN, +Inf, -Inf)
// are absent, so their expected result is the one of the same input without
// them.

func macroIllness(t *testing.T, conn *pgx.Conn, in IllnessEvidenceInput) *IllnessSuspicion {
	t.Helper()
	doc, err := json.Marshal(in.SignalsDoc())
	if err != nil {
		t.Fatal(err)
	}
	var signalsJSON []byte
	var confidence, pattern string
	if err := conn.QueryRow(context.Background(), dbtmetrics.IllnessEvaluationSQL(), json.RawMessage(doc)).Scan(&signalsJSON, &confidence, &pattern); err != nil {
		t.Fatal(err)
	}
	var signals []IllnessEvidenceSignal
	if err := json.Unmarshal(signalsJSON, &signals); err != nil {
		t.Fatal(err)
	}
	return PresentIllnessSuspicion(in, signals, confidence, pattern)
}

// computeIllnessMacro evaluates one input through the illness_*_v1 macros.
func computeIllnessMacro(t *testing.T, in IllnessEvidenceInput) *IllnessSuspicion {
	t.Helper()
	return macroIllness(t, parityConn(t), cloneIllnessInput(in))
}

func parityConn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), testdb.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func around(v float64) []float64 { return []float64{math.Nextafter(v, -10), v, math.Nextafter(v, 10)} }

func parityFixtures() []IllnessEvidenceInput {
	var out []IllnessEvidenceInput
	add := func(in IllnessEvidenceInput) { out = append(out, in) }
	z := func(v float64) *MetricEvidenceInput {
		return &MetricEvidenceInput{Metric: "m", Value: 10 + v, Baseline: 10, ZScore: v, Unit: "u", Method: "personal_baseline_mad", Status: "ok"}
	}
	load := func(v float64, ctx string) *MetricEvidenceInput {
		return &MetricEvidenceInput{Metric: "sustained_hr_load", Value: v, Unit: "z-hours", Method: "sustained_hr_load_z", Status: "ok", ActivityContext: ctx}
	}
	for bits := 0; bits < 256; bits++ {
		in := IllnessEvidenceInput{Date: "2026-11-18"}
		if bits&1 != 0 {
			in.RespiratoryRate = z(2)
		}
		if bits&2 != 0 {
			in.SpO2Average = z(-2)
		}
		if bits&4 != 0 {
			in.WristTempDeviation = z(1.5)
		}
		if bits&8 != 0 {
			in.SleepDisruption = z(-1.5)
		}
		if bits&16 != 0 {
			in.SubjectiveCheckin = &SubjectiveCheckinSummary{Answer: "sick"}
		}
		if bits&32 != 0 {
			in.ObjectivePatternDays = 2
		}
		if bits&64 != 0 {
			in.SustainedHRLoad = load(2, "high")
		}
		if bits&128 != 0 {
			in.StressFlags = []string{"recovery_debt", "illness_signature", "illness_signature"}
		}
		add(in)
	}
	// Every metric threshold on both sides, with and without a status, alone and
	// next to a primary respiratory signal.
	type slot struct {
		set       func(*IllnessEvidenceInput, *MetricEvidenceInput)
		mild, str float64
	}
	slots := []slot{
		{func(i *IllnessEvidenceInput, m *MetricEvidenceInput) { i.RespiratoryRate = m }, 1.5, 2.0},
		{func(i *IllnessEvidenceInput, m *MetricEvidenceInput) { i.RHR = m }, 1.0, 1.5},
		{func(i *IllnessEvidenceInput, m *MetricEvidenceInput) { i.HRV = m }, -1.0, -1.5},
		{func(i *IllnessEvidenceInput, m *MetricEvidenceInput) { i.WristTempDeviation = m }, 1.0, 1.5},
		{func(i *IllnessEvidenceInput, m *MetricEvidenceInput) { i.SleepDisruption = m }, -1.0, -1.5},
	}
	for _, s := range slots {
		for _, thr := range []float64{s.mild, s.str} {
			for _, v := range around(thr) {
				for _, status := range []string{"ok", "", "missing", "warmup", "stale"} {
					m := z(v)
					m.Status = status
					in := IllnessEvidenceInput{Date: "2026-11-18"}
					s.set(&in, m)
					add(in)
					in2 := IllnessEvidenceInput{Date: "2026-11-18", RespiratoryRate: z(2)}
					s.set(&in2, m)
					add(in2)
				}
			}
		}
		m := z(0)
		m.Metric = ""
		in := IllnessEvidenceInput{}
		s.set(&in, m)
		add(in)
	}
	// SpO2 average: z and drop boundaries.
	for _, zz := range append(around(-1.5), around(-2.0)...) {
		add(IllnessEvidenceInput{SpO2Average: &MetricEvidenceInput{Status: "ok", Value: 95, Baseline: 96, ZScore: zz, Unit: "%", Method: "x"}})
	}
	for _, d := range append(around(0.7), around(1.0)...) {
		for _, status := range []string{"ok", "", "warmup"} {
			add(IllnessEvidenceInput{SpO2Average: &MetricEvidenceInput{Metric: "blood_oxygen_saturation", Status: status, Value: 96 - d, Baseline: 96, ZScore: 0}})
		}
	}
	// SpO2 cluster.
	for _, status := range []string{"ok", "", "missing", "warmup"} {
		for b94 := 0; b94 < 4; b94++ {
			for b92 := 0; b92 < 4; b92++ {
				for _, sources := range [][]SpO2SourceEvidence{nil, {{Source: "watch", Count: 5, Below94Count: b94, Below92Count: b92, Min: 90.5, Avg: 95.25, Window: "sleep"}}} {
					add(IllnessEvidenceInput{SpO2LowCluster: &SpO2ClusterEvidence{Status: status, ValidReadings: 5, Below94Count: b94, Below92Count: b92, Min: 91.5, Avg: 95, Sources: sources}})
				}
			}
		}
	}
	// Sustained HR load.
	for _, thr := range []float64{1.5, 2.0} {
		for _, v := range around(thr) {
			for _, ctx := range []string{"normal", "high", "unknown", ""} {
				for _, status := range []string{"ok", "", "stale", "missing"} {
					m := load(v, ctx)
					m.Status = status
					add(IllnessEvidenceInput{SustainedHRLoad: m})
				}
			}
		}
	}
	// Autonomic prodrome: load, RHR z, pattern days, activity context.
	for _, lv := range around(2.0) {
		for _, rz := range append(append(around(0.8), around(1.0)...), around(1.5)...) {
			for days := 0; days <= 4; days++ {
				for _, ctx := range []string{"normal", "high", "unknown"} {
					for _, rhrStatus := range []string{"ok", "stale"} {
						r := z(rz)
						r.Status = rhrStatus
						add(IllnessEvidenceInput{RHR: r, SustainedHRLoad: load(lv, ctx), AutonomicPatternDays: days})
						add(IllnessEvidenceInput{RHR: r, HRV: z(-1.5), SpO2Average: z(-1.5), SustainedHRLoad: load(lv, ctx), AutonomicPatternDays: days})
					}
				}
			}
		}
	}
	// Persistence across days, with and without a primary signal.
	for days := 0; days <= 4; days++ {
		add(IllnessEvidenceInput{ObjectivePatternDays: days})
		add(IllnessEvidenceInput{ObjectivePatternDays: days, RespiratoryRate: z(1.5)})
		add(IllnessEvidenceInput{ObjectivePatternDays: days, RHR: z(1.0), SpO2LowCluster: &SpO2ClusterEvidence{Status: "ok", Below94Count: 2, Min: 92}})
	}
	// Flags and check-in.
	for _, flags := range [][]string{nil, {}, {""}, {"x"}, {"", "illness_signature"}, {"recovery_debt", "illness_signature", "data_accruing"}} {
		for _, answer := range []string{"", "sick", "fine"} {
			in := IllnessEvidenceInput{StressFlags: flags, RespiratoryRate: z(2), HRV: z(-1.5)}
			if answer != "" || len(flags) == 1 {
				in.SubjectiveCheckin = &SubjectiveCheckinSummary{Answer: answer}
			}
			add(in)
		}
	}
	// Non-finite measurements (NaN, +Inf, -Inf) are absent: they never compare
	// as a signal, in any field of any metric.
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		add(IllnessEvidenceInput{SpO2Average: &MetricEvidenceInput{Status: "ok", Value: v, Baseline: 96, ZScore: 0}})
		add(IllnessEvidenceInput{SpO2Average: &MetricEvidenceInput{Status: "ok", Value: 95, Baseline: v, ZScore: 0}})
		add(IllnessEvidenceInput{SpO2Average: &MetricEvidenceInput{Status: "ok", Value: 95, Baseline: 96, ZScore: v}})
		add(IllnessEvidenceInput{RespiratoryRate: z(2), RHR: &MetricEvidenceInput{Status: "ok", ZScore: v}, SustainedHRLoad: load(2, "normal"), AutonomicPatternDays: 3})
		add(IllnessEvidenceInput{RespiratoryRate: &MetricEvidenceInput{Status: "ok", Value: 20, Baseline: 15, ZScore: v}})
		add(IllnessEvidenceInput{RespiratoryRate: z(2), SustainedHRLoad: load(v, "high")})
		add(IllnessEvidenceInput{RespiratoryRate: z(2), HRV: &MetricEvidenceInput{Status: "ok", Value: v, Baseline: v, ZScore: -1.5}})
		add(IllnessEvidenceInput{SpO2LowCluster: &SpO2ClusterEvidence{Status: "ok", Below94Count: 2, Below92Count: 1, Min: v, Avg: v}})
	}
	// Random mixtures over all inputs.
	rng := rand.New(rand.NewSource(7))
	pick := func(vals ...float64) float64 { return vals[rng.Intn(len(vals))] }
	zvals := []float64{-3, -2, -1.5, -1, -0.5, 0, 0.5, 0.8, 1, 1.5, 2, 3}
	statuses := []string{"ok", "ok", "ok", "", "missing", "warmup", "stale"}
	for i := 0; i < 4000; i++ {
		rnd := func() *MetricEvidenceInput {
			if rng.Intn(4) == 0 {
				return nil
			}
			m := z(pick(zvals...))
			m.Status = statuses[rng.Intn(len(statuses))]
			m.Value = 90 + pick(-2, -1, -0.7, 0, 1)
			m.Baseline = 90 + pick(0, 0.5)
			return m
		}
		in := IllnessEvidenceInput{Date: "2026-11-18", RespiratoryRate: rnd(), SpO2Average: rnd(), RHR: rnd(), HRV: rnd(),
			WristTempDeviation: rnd(), SleepDisruption: rnd(), ObjectivePatternDays: rng.Intn(5), AutonomicPatternDays: rng.Intn(5)}
		if rng.Intn(2) == 0 {
			in.SustainedHRLoad = load(pick(0, 1, 1.5, 2, 3), []string{"normal", "high", "unknown", ""}[rng.Intn(4)])
			in.SustainedHRLoad.Status = statuses[rng.Intn(len(statuses))]
		}
		if rng.Intn(2) == 0 {
			in.SpO2LowCluster = &SpO2ClusterEvidence{Status: statuses[rng.Intn(len(statuses))], Below94Count: rng.Intn(4), Below92Count: rng.Intn(4), Min: 90 + rng.Float64()*5}
		}
		if rng.Intn(3) == 0 {
			in.StressFlags = []string{"illness_signature", "x"}[:1+rng.Intn(2)]
		}
		if rng.Intn(3) == 0 {
			in.SubjectiveCheckin = &SubjectiveCheckinSummary{Answer: []string{"sick", "fine", ""}[rng.Intn(3)]}
		}
		add(in)
	}
	return out
}

func TestIllnessSignalMacrosMatchGolden(t *testing.T) {
	conn := parityConn(t)
	var golden []*IllnessSuspicion
	goldenfix.Read(t, "illness_signals.json.gz", &golden)
	cases := parityFixtures()
	if len(cases) != len(golden) {
		t.Fatalf("%d fixtures but %d golden results", len(cases), len(golden))
	}
	confidences, patterns := map[string]bool{}, map[string]bool{}
	for i, in := range cases {
		got := macroIllness(t, conn, cloneIllnessInput(in))
		if d := goldenfix.Diff(got, golden[i]); d != "" {
			gj, _ := json.MarshalIndent(got, "", " ")
			wj, _ := json.MarshalIndent(golden[i], "", " ")
			t.Fatalf("case %d differs at %s\ninput %+v\nmacro %s\ngolden %s", i, d, in, gj, wj)
		}
		confidences[got.Confidence] = true
		patterns[got.Pattern] = true
	}
	if len(confidences) != 4 || len(patterns) != 5 {
		t.Fatalf("fixtures must reach every confidence and pattern: %v %v", confidences, patterns)
	}
	t.Logf("%d fixtures matched", len(cases))
}

func cloneIllnessInput(in IllnessEvidenceInput) IllnessEvidenceInput {
	cp := func(m *MetricEvidenceInput) *MetricEvidenceInput {
		if m == nil {
			return nil
		}
		c := *m
		return &c
	}
	out := in
	out.RespiratoryRate, out.SpO2Average, out.RHR, out.HRV = cp(in.RespiratoryRate), cp(in.SpO2Average), cp(in.RHR), cp(in.HRV)
	out.WristTempDeviation, out.SleepDisruption, out.SustainedHRLoad = cp(in.WristTempDeviation), cp(in.SleepDisruption), cp(in.SustainedHRLoad)
	if in.SpO2LowCluster != nil {
		c := *in.SpO2LowCluster
		out.SpO2LowCluster = &c
	}
	return out
}
