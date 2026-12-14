package storage

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// failingEvidencePool fails the illness evidence macro and nothing else.
type failingEvidencePool struct{ storagePool }

func (p failingEvidencePool) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	if sql == illnessEvidenceSQL {
		return failedRow{errors.New("macro failed")}
	}
	return p.storagePool.QueryRow(ctx, sql, a...)
}

// A failed macro evaluation is an error all the way up, never a sentinel flag
// on a partial input that a later step has to recognise.
func TestIllnessEvidenceFailureIsAnError(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	orig := db.pool
	db.pool = failingEvidencePool{orig}
	defer func() { db.pool = orig }()
	in, err := db.buildIllnessEvidenceInput(context.Background(), "2026-02-05", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "macro failed") {
		t.Fatalf("error = %v, want the macro failure", err)
	}
	if len(in.StressFlags) != 0 {
		t.Fatalf("partial input carries flags %v", in.StressFlags)
	}
	if _, err := db.IllnessSuspicionForDate("2026-02-05", nil); err == nil {
		t.Fatal("classification of a failed evidence build succeeded")
	}
}

// Published sleep blocks classify through readiness_evidence_v1 exactly as the
// Go components did: the block owns the date, a missing awake value stays
// missing (no measured-zero inference) and quality is the deep share.
func TestShadowSleepEvidenceMatchesGoComponents(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const date = "2026-03-10"
	f := func(v float64) *float64 { return &v }
	for name, block := range map[string]*LocalShadowSleep{
		"complete":                   {Total: f(7.5), Deep: f(1.2), REM: f(1.6), Core: f(4.2), Awake: f(0.5)},
		"awake missing, stages full": {Total: f(7.5), Deep: f(1.2), REM: f(1.6), Core: f(4.2)},
		"explicit zero awake":        {Total: f(7.5), Deep: f(1.2), REM: f(1.6), Core: f(4.2), Awake: f(0)},
		"deep missing":               {Total: f(7.5), REM: f(1.6), Core: f(4.2), Awake: f(0.5)},
		"zero total":                 {Total: f(0), Deep: f(1), Awake: f(0.2)},
		"no total":                   {Deep: f(1), Awake: f(0.2)},
		"empty block":                {},
	} {
		got, err := db.shadowSleepEvidence(context.Background(), date, block)
		if err != nil {
			t.Fatal(name, err)
		}
		component := func(metric string, value *float64) health.ReadinessComponentEvidence {
			sourceDate := ""
			if value != nil {
				sourceDate = date
			}
			return readinessComponent(metric, date, sourceDate, value, 0, "")
		}
		duration := component("sleep_total", block.Total)
		want := map[string][2]health.ReadinessComponentEvidence{
			"duration": {duration, got.SleepDuration},
			"deep":     {component("sleep_deep", block.Deep), got.SleepDeep},
			"rem":      {component("sleep_rem", block.REM), got.SleepREM},
			"core":     {component("sleep_core", block.Core), got.SleepCore},
			"awake":    {component("sleep_awake", block.Awake), got.SleepAwake},
			"quality":  {sleepQualityEvidence(date, duration.SourceDate, block.Total, block.Deep, block.Awake), got.SleepQuality},
		}
		for field, pair := range want {
			if !sameComponent(pair[0], pair[1]) {
				t.Errorf("%s/%s:\n go  %+v\n sql %+v", name, field, pair[0], pair[1])
			}
		}
	}
}

// The briefing serves the headline_v1 and today_guidance_v1 verdicts. The
// headline is compared with the result pinned from the former Go evaluator
// (headline_cases.json.gz, "live"); the guidance resolver is the oracle. Both
// a complete today and a today without its night (the last values stand in)
// are compared on the final response.
func TestLiveBriefingServesMacroHeadlineAndGuidance(t *testing.T) {
	for _, tc := range []struct {
		name  string
		today string // SQL values of the newest daily_scores row
	}{
		{"stress day", "6.0,0.9,60,76,1.1,1.0,0.8"},
		{"sleep debt only", "5.8,0.4,45,57,1,1.3,0.5"},
		{"normal day", "7.6,0.2,45,57,1.1,1.6,0.3"},
		{"today has no night", "null,null,null,null,null,null,null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			// The golden headline is headline_v1 on day averages; headline_v2 on night series is
			// covered by headline_v2_test.go and readiness_v5_night_integration_test.go.
			defer withLegacyReadinessInputs()()
			ctx := context.Background()
			const day = "2026-08-12"
			if _, err := db.pool.Exec(ctx, `insert into daily_scores(date,hrv_avg,rhr_avg,sleep_total,sleep_deep,sleep_rem,sleep_awake,sleep_core,steps,calories)
				select ($1::date-n)::text,45+n%4,57+n%2,7.4+(n%3)*0.1,1.1,1.6,0.3,4.4,7000+n*10,500+n from generate_series(1,29) n`, day); err != nil {
				t.Fatal(err)
			}
			if _, err := db.pool.Exec(ctx, `insert into daily_scores(date,sleep_total,sleep_awake,hrv_avg,rhr_avg,sleep_deep,sleep_rem,sleep_core,steps,calories)
				select $1,`+tc.today+`,8000,520`, day); err != nil {
				t.Fatal(err)
			}
			if _, err := db.pool.Exec(ctx, `insert into hourly_metrics(metric_name,hour,source) values('step_count',$1,'fixture')`, day+" 07:00:00"); err != nil {
				t.Fatal(err)
			}
			got, err := db.getHealthBriefing("en", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			var golden headlineGoldenFile
			goldenfix.Read(t, "headline_cases.json.gz", &golden)
			wantHeadline, ok := golden.Live[tc.name]
			if !ok {
				t.Fatalf("no golden headline for %q", tc.name)
			}
			ls := health.GetStrings("en")
			if diff := sameHeadline(got.Headline, wantHeadline); diff != "" {
				t.Fatalf("headline differs from golden: %s\n got  %+v\n want %+v", diff, got.Headline, wantHeadline)
			}
			want := oracleResolveDashboardTodayGuidance(got.EnergyBank, got.ReadinessServing, got.IllnessSuspicion, got.SleepQuality, ls)
			if tc.name == "today has no night" {
				if got.EnergyBank != nil {
					t.Fatal("fabricated Energy without a measured night")
				}
				want = health.PresentDashboardTodayGuidance(health.InsufficientData, "low", health.GuidanceReasonEnergy, "", ls["energy_reason_insufficient_data"], ls)
			}
			if want != nil {
				if got.TodayGuidance == nil {
					t.Fatal("missing guidance")
				}
				want.UpdatedAt = got.TodayGuidance.UpdatedAt
			}
			if !reflect.DeepEqual(got.TodayGuidance, want) {
				t.Fatalf("guidance\n got  %+v\n want %+v", got.TodayGuidance, want)
			}
			t.Logf("headline=%v guidance=%v", got.Headline != nil, got.TodayGuidance != nil)
		})
	}
}

// A published sleep block with no awake value whose deep+rem+core add up to the
// total within 2% has a recorded zero awake time (hourly rollups drop zero
// rows), so its quality gets a continuity part. A block whose stages do not add
// up keeps awake missing.
func TestShadowSleepEvidenceStructuralZeroAwake(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const date = "2026-03-10"
	f := func(v float64) *float64 { return &v }
	sums, err := db.shadowSleepEvidence(context.Background(), date, &LocalShadowSleep{Total: f(7), Deep: f(1.2), REM: f(1.6), Core: f(4.2)})
	if err != nil {
		t.Fatal(err)
	}
	if !sums.SleepAwake.Present || sums.SleepAwake.Value == nil || *sums.SleepAwake.Value != 0 {
		t.Fatalf("stages sum to the total: awake %+v, want a present 0", sums.SleepAwake)
	}
	off, err := db.shadowSleepEvidence(context.Background(), date, &LocalShadowSleep{Total: f(7.5), Deep: f(1.2), REM: f(1.6), Core: f(4.2)})
	if err != nil {
		t.Fatal(err)
	}
	if off.SleepAwake.Present || off.SleepAwake.Value != nil {
		t.Fatalf("stages 6.7%% short of the total: awake %+v, want missing", off.SleepAwake)
	}
}
