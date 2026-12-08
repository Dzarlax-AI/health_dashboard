package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

func seedExplanationHistory(t *testing.T, db *DB, last string, skipPrevious bool) {
	t.Helper()
	id := insertTestRawRecord(t, db, "readiness-explanation-fixture")
	skip := ""
	if skipPrevious {
		skip = subtractDays(last, 1)
	}
	if _, err := db.pool.Exec(t.Context(), `INSERT INTO metric_points(health_record_id,metric_name,units,date,qty,source,quality)
 SELECT $1,v.metric,v.units,to_char($2::date-n,'YYYY-MM-DD')||' 07:00:00 +0000',v.qty,'Synthetic Watch','ok'
 FROM generate_series(0,44) n CROSS JOIN LATERAL (VALUES
 ('heart_rate_variability','ms',(50+n%5)::float8),('resting_heart_rate','bpm',(60+n%4)::float8),('sleep_total','hr',(7+(n%3)*0.25)::float8)
 ) v(metric,units,qty) WHERE to_char($2::date-n,'YYYY-MM-DD')<>$3`, id, last, skip); err != nil {
		t.Fatal(err)
	}
}

func explanationInput(date string, mutate func(*readinessScoreInput)) readinessScoreInput {
	in := readinessScoreInput{Date: date, HRVPresent: true, RHRPresent: true, SleepPresent: true, Samples: 5}
	for n := 0; n < 30; n++ {
		in.HRV = append(in.HRV, float64(50+n%5))
		in.RHR = append(in.RHR, float64(60+n%4))
		in.Sleep = append(in.Sleep, 7+float64(n%3)*0.25)
	}
	if mutate != nil {
		mutate(&in)
	}
	return in
}

// Every explanation the builder returns verifies and reproduces the displayed
// readiness evaluated by the production reader for the same input.
func TestReadinessExplanationBuilder(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-31"
	seedExplanationHistory(t, db, date, false)
	cases := map[string]struct {
		mutate func(*readinessScoreInput)
		check  func(*testing.T, *health.ReadinessExplanation)
	}{
		"calculated with caps": {func(in *readinessScoreInput) {
			in.LowQuality, in.Illness = true, "high"
			in.Sleep[0] = 5.2
		}, func(t *testing.T, e *health.ReadinessExplanation) {
			if e.Status != "calculated" || len(e.Steps.Caps) != 2 || e.Steps.Caps[0].Stage != "sleep_quality" ||
				e.Steps.Caps[1].Stage != "ceiling" || *e.Steps.Caps[1].Limit != 45 || e.Displayed > 45 {
				t.Fatalf("unexpected explanation %+v", e.Steps)
			}
			if e.PreviousDay == nil || e.Baseline == nil || e.Baseline.N == 0 || len(e.MoversVsBaseline) == 0 {
				t.Fatalf("comparisons missing: %+v", e)
			}
		}},
		"neutral": {func(in *readinessScoreInput) {
			in.HRVPresent, in.RHRPresent, in.SleepPresent = false, false, false
		}, func(t *testing.T, e *health.ReadinessExplanation) {
			if e.Status != "no_components" || len(e.Components) != 0 || e.Steps.Denominator != 0 || e.Displayed != 0 || e.Band != "" {
				t.Fatalf("unexpected no-component explanation %+v", e)
			}
			var unavailable int
			for _, l := range e.Limitations {
				if l.Code == "component_unavailable" {
					unavailable++
				}
			}
			if unavailable != 3 || len(e.Steps.Caps) != 0 {
				t.Fatalf("limitations %+v caps %+v", e.Limitations, e.Steps.Caps)
			}
		}},
		"plain": {nil, func(t *testing.T, e *health.ReadinessExplanation) {
			if len(e.Components) != 3 || len(e.Steps.Caps) != 0 || e.Confidence != "final" {
				t.Fatalf("unexpected plain explanation %+v", e)
			}
			if len(e.TopMoversVsBaseline) == 0 || len(e.TopMoversVsBaseline) > 4 || len(e.Baselines) != 3 {
				t.Fatalf("top movers %+v baselines %+v", e.TopMoversVsBaseline, e.Baselines)
			}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			in := explanationInput(date, c.mutate)
			e, err := db.buildMorningReadinessExplanation(ctx, in, "", "", db.reportTZLocation())
			if err != nil {
				t.Fatal(err)
			}
			if err := health.VerifyReadinessExplanation(*e); err != nil {
				t.Fatal(err)
			}
			want, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{in})
			if err != nil {
				t.Fatal(err)
			}
			if e.Displayed != want[0].DisplayScore || e.RawScore != want[0].RawScore ||
				e.Confidence != want[0].Confidence || e.CapReason != want[0].CapReason {
				t.Fatalf("explanation %d/%d/%s/%s != reader %+v", e.RawScore, e.Displayed, e.Confidence, e.CapReason, want[0])
			}
			c.check(t, e)
		})
	}
}

func TestReadinessExplanationMissingPreviousDay(t *testing.T) {
	db, done := testDB(t)
	defer done()
	const date = "2026-03-31"
	seedExplanationHistory(t, db, date, true)
	e, err := db.buildMorningReadinessExplanation(t.Context(), explanationInput(date, nil), "", "", db.reportTZLocation())
	if err != nil {
		t.Fatal(err)
	}
	if e.PreviousDay != nil || len(e.MoversVsPreviousDay) != 0 || e.Limitations[0].Code != "previous_day_unavailable" {
		t.Fatalf("previous day should be absent: %+v", e.Limitations)
	}
	if e.Baseline == nil {
		t.Fatal("baseline must stay independent of the missing previous day")
	}
	if err := health.VerifyReadinessExplanation(*e); err != nil {
		t.Fatal(err)
	}

	// No history at all: baseline absent as well.
	empty, err := db.buildMorningReadinessExplanation(t.Context(), explanationInput("2024-01-15", nil), "", "", db.reportTZLocation())
	if err != nil {
		t.Fatal(err)
	}
	if empty.Baseline != nil || empty.PreviousDay != nil || len(empty.Limitations) < 2 || empty.Limitations[1].Code != "baseline_unavailable" {
		t.Fatalf("expected no comparisons: %+v", empty.Limitations)
	}
}

// With the setting off the briefing is byte-identical to the same briefing
// without the feature; with it on only readiness_explanation is added and it
// reproduces the displayed readiness.
func TestBriefingReadinessExplanationSetting(t *testing.T) {
	db, done := testDB(t)
	defer done()
	const date = "2026-03-31"
	seedExplanationHistory(t, db, date, false)
	if _, err := db.pool.Exec(t.Context(), `INSERT INTO daily_scores(date,hrv_avg,rhr_avg,sleep_total)
 SELECT to_char($1::date-n,'YYYY-MM-DD'),(50+n%5)::float8,(60+n%4)::float8,(7+(n%3)*0.25)::float8 FROM generate_series(0,44) n`, date); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(t.Context(), `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val) VALUES('step_count',$1,'synthetic',10,1,10,10)`, date+" 08"); err != nil {
		t.Fatal(err)
	}
	off, err := db.getHealthBriefing("en", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if off.ReadinessExplanation != nil {
		t.Fatal("explanation present with the setting off")
	}
	offJSON, _ := json.Marshal(off)
	if _, err := db.pool.Exec(t.Context(), `INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, readinessExplanationSetting); err != nil {
		t.Fatal(err)
	}
	on, err := db.getHealthBriefing("en", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if on.ReadinessExplanation == nil {
		t.Fatalf("explanation missing (raw %d display %d cap %q)", on.ReadinessRawScore, on.ReadinessDisplayScore, on.ReadinessCapReason)
	}
	if err := health.VerifyReadinessExplanation(*on.ReadinessExplanation); err != nil {
		t.Fatal(err)
	}
	if on.ReadinessExplanation.Displayed != on.ReadinessDisplayScore {
		t.Fatalf("displayed %d != briefing %d", on.ReadinessExplanation.Displayed, on.ReadinessDisplayScore)
	}
	stripped := *on
	stripped.ReadinessExplanation, stripped.ReadinessExplanationKey = nil, ""
	strippedJSON, _ := json.Marshal(&stripped)
	var a, b map[string]any
	_ = json.Unmarshal(offJSON, &a)
	_ = json.Unmarshal(strippedJSON, &b)
	delete(a, "generated_at")
	delete(b, "generated_at")
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	if string(ra) != string(rb) {
		t.Fatalf("response changed beyond the explanation field:\noff: %s\non:  %s", ra, rb)
	}
}

// The briefing applies a headline cap and the final illness cap after the
// evidence-only solver; the explanation replays the macro with that final
// context so it reproduces the displayed score and carries the ceiling stage.
func TestReadinessExplanationFinalContext(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-31"
	seedExplanationHistory(t, db, date, false)
	high := func(in *readinessScoreInput) { in.HRV[0] = 80 }
	cases := []struct {
		name, headline, illness, reason string
		displayed, limit                int
	}{
		{"sleep debt headline caps above 65", "sleep_debt", "", "sleep_debt_headline", 65, 65},
		{"final illness high", "", "high", "illness_suspicion_high", 45, 45},
		{"final illness moderate", "", "moderate", "illness_suspicion_moderate", 65, 65},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := explanationInput(date, high)
			plain, err := db.buildMorningReadinessExplanation(ctx, in, "", "", db.reportTZLocation())
			if err != nil {
				t.Fatal(err)
			}
			if plain.RawScore < 80 || plain.Displayed != plain.RawScore || len(plain.Steps.Caps) != 0 {
				t.Fatalf("fixture must score above the cap without context: %+v", plain.Steps)
			}
			if c.headline == "sleep_debt" {
				// Formula 4 derives the headline from the receipt's headline inputs.
				for n := 0; n < 30; n++ {
					v := 7 + float64(n%3)*0.25
					if n == 0 {
						v = 6.0
					}
					in.HeadlineSleep = append(in.HeadlineSleep, &v)
				}
			}
			e, err := db.buildMorningReadinessExplanation(ctx, in, c.headline, c.illness, db.reportTZLocation())
			if err != nil {
				t.Fatal(err)
			}
			if err := health.VerifyReadinessExplanation(*e); err != nil {
				t.Fatal(err)
			}
			last := e.Steps.Caps[len(e.Steps.Caps)-1]
			if e.Displayed != c.displayed || e.CapReason != c.reason || last.Stage != "ceiling" ||
				last.Reason != c.reason || last.Limit == nil || *last.Limit != c.limit || last.Before != e.RawScore {
				t.Fatalf("displayed %d reason %q caps %+v", e.Displayed, e.CapReason, e.Steps.Caps)
			}
			// A headline case adds the headline inputs to the receipt, so its hash differs by design.
			if c.headline == "" && e.InputHash != plain.InputHash {
				t.Fatal("input hash must stay the hash of the effective receipt input")
			}
		})
	}
}

// readiness_score_v1 is kept for formula-3 receipts: the macro of main and the
// current v1 macro agree on every existing column.
func TestReadinessMacroExistingOutputsUnchanged(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	raw, err := os.ReadFile("testdata/readiness_score_v1_main.sql")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.TrimSpace(string(raw))
	_, body, _ = strings.Cut(body, "\n")
	body = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "{% endmacro %}"))
	body = strings.NewReplacer("{{ captures }}", "captures", "{{ materialization }}", "materialized").Replace(body)
	cut := strings.LastIndex(readinessScoresSQL, "scores as (")
	oldSQL := readinessScoresSQL[:cut] + "scores as (" + body + ")\n"
	// readiness_score_v1 stays the formula-3 evaluator, unchanged, for receipts captured under 3.
	v3SQL := readinessScoresSQL[:cut] + "scores as (" + dbtmetrics.ReadinessScoreSQL("captures") + ")\n"
	const cols = `case_id,profile,target_date,reader,status,hrv_contribution,rhr_contribution,sleep_contribution,hrv_skip_reason,rhr_skip_reason,sleep_skip_reason,weighted_sum,available_weight,raw_score,display_score,band,confidence,cap_reason`
	query := func(sql string) string {
		return sql + ` select coalesce(jsonb_agg(to_jsonb(r) order by target_date),'[]'::jsonb)::text from (select ` + cols + ` from scores) r`
	}

	var inputs []readinessScoreInput
	sleepLevels := []float64{4.6, 5.2, 5.8, 7, 9.6, 10.4}
	for i, level := range sleepLevels {
		for j, spread := range []float64{0, 0.2, 2} {
			in := explanationInput(fmt.Sprintf("2026-01-%02d", 1+i*3+j), func(in *readinessScoreInput) {
				for n := range in.Sleep {
					in.Sleep[n] = level + spread*float64(n%3-1)
				}
				in.LowQuality, in.Provisional = j == 1, i%2 == 0
				in.Illness = []string{"", "moderate", "high"}[(i+j)%3]
				in.RHRPresent = i != 2
			})
			inputs = append(inputs, in)
		}
	}
	short := explanationInput("2026-02-20", func(in *readinessScoreInput) { in.Sleep, in.RHR = in.Sleep[:5], in.RHR[:8] })
	flat := explanationInput("2026-02-21", func(in *readinessScoreInput) {
		for n := range in.Sleep {
			in.Sleep[n], in.HRV[n] = 7, 50
		}
	})
	none := explanationInput("2026-02-22", func(in *readinessScoreInput) { in.HRVPresent, in.RHRPresent, in.SleepPresent = false, false, false })
	inputs = append(inputs, short, flat, none)
	payload, _ := json.Marshal(inputs)
	for _, reader := range []string{"morning", "history"} {
		var before, after string
		if err := db.pool.QueryRow(ctx, query(oldSQL), json.RawMessage(payload), reader).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if err := db.pool.QueryRow(ctx, query(v3SQL), json.RawMessage(payload), reader).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if before != after || len(before) < 100 {
			t.Fatalf("%s outputs changed:\nbefore %s\nafter  %s", reader, before, after)
		}
	}
}
