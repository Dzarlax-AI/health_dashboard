package storage

import (
	"context"
	"encoding/json"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestPatternQueue(t *testing.T) {
	db := new(DB)
	start := time.Now().UTC()
	db.dailyInsightNowFn = func() time.Time { return start }
	seed := PatternSeed{Date: start.Format(time.DateOnly), Zone: "UTC", Hour: patternHour(start)}
	snap := &health.DailyInsightSnapshot{PatternSeed: seed}
	in := health.AIInsightInput{Date: seed.Date, Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "readiness_current", Fresh: true}}}
	measure := func(name string) {
		times := make([]int, 1000)
		for i := range times {
			start := time.Now()
			db.WithPatterns(snap, in)
			times[i] = int(time.Since(start))
		}
		sort.Ints(times)
		t.Log(name, "p50/p95 ns", times[500], times[950])
	}
	measure("off")
	hits := make(chan string, 4)
	release := make(chan struct{})
	stop := db.StartPatterns(context.Background(), func(ctx context.Context, k PatternSeed) ([]Pattern, error) {
		hits <- k.Version
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []Pattern{{Kind: "recovery", N: 10, Current: 71, Median: 60, Direction: "above"}}, nil
	})
	defer stop()
	db.QueuePatterns(seed)
	select {
	case <-hits:
	case <-time.After(time.Second):
		t.Fatal("no search")
	}
	measure("cold")
	for _, v := range []string{"", "second", "latest", "latest"} {
		seed.Version = v
		db.QueuePatterns(seed)
	}
	snap.PatternSeed = seed
	close(release)
	select {
	case v := <-hits:
		if v != "latest" {
			t.Fatal(v)
		}
	case <-time.After(time.Second):
		t.Fatal("lost update")
	}
	deadline := time.Now().Add(time.Second)
	for db.patterns.ready.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	measure("warm")
	if got := db.WithPatterns(snap, in).Facts[0].Statement; strings.ContainsAny(got, "0123456789") || !strings.Contains(got, "above") || !db.WithPatterns(snap, in).Facts[0].HasPersonalPattern {
		t.Fatal(got)
	}
	if db.WithPatterns(snap, in).Facts[0].Statement == "" || in.Facts[0].Statement != "" || len(hits) > 0 {
		t.Fatal("missing or duplicate")
	}
	if new(DB).WithPatterns(snap, in).Facts[0].Statement != "" {
		t.Fatal("cross tenant")
	}
	db.briefingEpoch.Add(1)
	if db.WithPatterns(snap, in).Facts[0].Statement != "" || db.validSeed(PatternSeed{Epoch: 1, Zone: "UTC", Hour: seed.Hour - 3600}) {
		t.Fatal("stale")
	}
	stop()
	if db.patterns.ready.Load() != nil {
		t.Fatal("not cleared")
	}
}

func TestPatternSQL(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `create temporary table completed_night_sleep as
 select ('2026-12-14'::date-i)::text wake_date, case when i=0 then 9 else 7 end duration_hours,
 case when i=8 then 'other' else 'one' end as source,1 source_epoch,1 algorithm_version,
 case when i=9 then 'partial' else 'complete' end capture_completeness,'plausible' duration_assessment,'final' finalization_state,'eligible' claim_eligibility
 from generate_series(0,12) i;
 create temporary table sport as select 'swim' as name,'2026-12-13 18:00Z'::timestamptz-i*interval '1 day' start_time,'2026-12-13 19:00Z'::timestamptz-i*interval '1 day' end_time,3600 duration_sec from generate_series(0,5)i cross join generate_series(1,2)duplicate`)
	if err != nil {
		t.Fatal(err)
	}
	scores := map[string]int{}
	for i := 0; i <= 12; i++ {
		scores[subtractDays("2026-12-14", i)] = 60
	}
	scores["2026-12-14"] = 80
	raw, _ := json.Marshal(scores)
	build := dbtmetrics.InsightPatternsSQL
	run := func() map[string]int {
		rows, err := tx.Query(ctx, build("sport", "energy_snapshots", "hourly_metrics", "completed_night_sleep"), "2026-12-14", string(raw), "Europe/Belgrade", 540, time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC), time.Date(2026, 12, 14, 19, 30, 0, 0, time.UTC), -1)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]int{}
		for rows.Next() {
			var p Pattern
			if err := rows.Scan(&p.Kind, &p.Current, &p.Median, &p.N, &p.Direction, &p.Repeat); err != nil {
				t.Fatal(err)
			}
			got[p.Kind] = p.N
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return got
	}
	if g := run(); g["after_sport"] != 5 || g["sleep"] != 10 || g["recovery"] != 10 {
		t.Fatal(g)
	}
	if _, err := tx.Exec(ctx, `insert into completed_night_sleep
 select ('2026-12-14'::date-i)::text,7,'one',1,1,'complete','plausible','final','eligible' from unnest(array[30,31,90,91]) i;
 insert into sport select 'swim','2026-12-13 18:00Z'::timestamptz-i*interval '1 day','2026-12-13 19:00Z'::timestamptz-i*interval '1 day',3600 from unnest(array[30,31,90,91]) i`); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{30, 31, 90, 91} {
		scores[subtractDays("2026-12-14", n)] = 60
	}
	raw, _ = json.Marshal(scores)
	build = dbtmetrics.DiaryPatternsSQL
	if g := run(); g["after_sport"] != 8 || g["recovery"] != 11 || g["sleep"] != 11 {
		t.Fatal(g)
	}
	build = dbtmetrics.InsightPatternsSQL
	if _, err := tx.Exec(ctx, "delete from completed_night_sleep where wake_date='2026-12-13'"); err != nil {
		t.Fatal(err)
	}
	if g := run(); len(g) != 0 {
		t.Fatal(g)
	}
}

func TestPatternBlockedSearchAllowsGeneration(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "synthetic"}}}
	now := db.dailyInsightNow()
	db.dailyInsightNowFn = func() time.Time { return now }
	defer func() { db.dailyInsightNowFn = nil }()
	seed := PatternSeed{Date: db.Today(), Hour: patternHour(now), Zone: "UTC", Epoch: db.briefingEpoch.Load()}
	blocked := make(chan struct{})
	stop := db.StartPatterns(t.Context(), func(ctx context.Context, _ PatternSeed) ([]Pattern, error) {
		close(blocked)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	defer stop()
	db.QueuePatterns(seed)
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("worker not started")
	}
	snap := &health.DailyInsightSnapshot{Date: seed.Date, PatternSeed: seed}
	in := health.AIInsightInput{Date: seed.Date, Version: health.AIInsightInputVersion, Slot: "overall", Locale: "en", Facts: []health.DailyInsightNarrativeFact{{ID: "readiness_current", Domain: "recovery", Fresh: true, Statement: "Morning recovery recorded.", EditorSummary: "Morning recovery recorded."}}}
	hash, fp := health.AIInsightInputHash(in), AIInsightGenerationFingerprint(cfg, "en")
	if err := db.UpsertDailyInsightNarrativeSlot(t.Context(), DailyInsightNarrativeSlot{Date: seed.Date, Lang: "en", Slot: "overall", MaterialInputHash: hash, ProviderFingerprint: fp}); err != nil {
		t.Fatal(err)
	}
	called := false
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		called = true
		return ai.GenerationResult{Text: `{"version":"today-ai-insight-v1","locale":"en","slot":"overall","insight":null}`}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := db.EnsureAIInsightSlot(ctx, snap, cfg, in, hash, fp); err != nil || !called || ctx.Err() != nil {
		t.Fatal(err, called, ctx.Err())
	}
}

func TestPatternHistory(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create temporary table completed_night_sleep as
 select ('2026-12-14'::date-i)::text wake_date,case when i<3 then 10-i else 7 end duration_hours,
 'one' as source,1 source_epoch,1 algorithm_version,'complete' capture_completeness,'plausible' duration_assessment,'final' finalization_state,'eligible' claim_eligibility
 from generate_series(0,12) i;
 create temporary table sport as select ''::text as name,now() start_time,now() end_time,0 duration_sec where false;
 create temporary table banks as select ('2026-12-14'::date-i)::text date,
 '2026-12-14 19:10Z'::timestamptz-i*interval '1 day' ts_bucket,case when i<3 then 90-i else 65 end bank,1 formula_version,'{acute_stress}'::text[] flags
 from generate_series(0,49)i;
 create temporary table movement as select 'active_energy' metric_name,('2026-12-14'::date-i)::text||' '||lpad(h::text,2,'0')||':00' as hour,
 'phone' as source,case when h=case when i=0 then 8 else 13 end then 10 else 1 end avg_val
 from generate_series(0,10)i cross join generate_series(8,13)h`)
	scores := map[string]int{}
	for n := 0; n <= 12; n++ {
		v := 60
		if n < 3 {
			v = 80 - n
		}
		scores[subtractDays("2026-12-14", n)] = v
	}
	run := func() map[string]Pattern {
		t.Helper()
		raw, _ := json.Marshal(scores)
		start := time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC)
		rows, err := tx.Query(ctx, dbtmetrics.InsightPatternsSQL("sport", "banks", "movement", "completed_night_sleep"), "2026-12-14", string(raw), "Europe/Belgrade", 600, start, start.Add(30*time.Minute), 90)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		result := map[string]Pattern{}
		for rows.Next() {
			var p Pattern
			if err := rows.Scan(&p.Kind, &p.Current, &p.Median, &p.N, &p.Direction, &p.Repeat); err != nil {
				t.Fatal(err)
			}
			result[p.Kind] = p
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return result
	}
	g := run()
	if g["weekday"].N != 7 || g["same_hour"].Repeat != "outside" || g["rhythm"].Direction != "earlier" || g["trend_sleep"].Direction != "rose" || g["trend_recovery"].Direction != "rose" || !strings.Contains(g["joint"].Repeat, "2026-12-13") {
		t.Fatal(g)
	}
	delete(scores, "2026-12-13")
	exec(`update banks set formula_version=2 where date='2026-12-07';
 update banks set flags='{backfilled}' where date='2026-12-12';
 delete from movement where hour='2026-12-13 09:00';
 update completed_night_sleep set capture_completeness='partial' where wake_date='2026-12-13'`)
	g = run()
	for _, kind := range []string{"weekday", "rhythm", "joint", "trend_sleep", "trend_recovery"} {
		if _, ok := g[kind]; ok {
			t.Fatal(kind, g)
		}
	}
	if g["same_hour"].N != 26 {
		t.Fatal(g)
	}
	exec(`update banks set ts_bucket=ts_bucket-interval '1 hour' where date='2026-12-14';
 insert into movement select metric_name,'2026-12-13 09:00','watch',1 from movement limit 1`)
	g = run()
	if g["same_hour"].N != 0 || g["rhythm"].N != 0 {
		t.Fatal(g)
	}
}

func TestPatternEditorialContext(t *testing.T) {
	db := new(DB)
	now := time.Now().UTC()
	db.dailyInsightNowFn = func() time.Time { return now }
	k := PatternSeed{Date: now.Format(time.DateOnly), Zone: "UTC", Hour: patternHour(now)}
	snap := &health.DailyInsightSnapshot{PatternSeed: k}
	db.patterns.ready.Store(&patternPacket{k, []Pattern{{Kind: "joint", Repeat: "matched"}, {Kind: "weekday", Direction: "above"}, {Kind: "rhythm", Direction: "earlier"}, {Kind: "trend_recovery", Direction: "rose"}}})
	in := health.AIInsightInput{Date: k.Date, Slot: "overall", PreviousCard: &health.PreviousCard{Date: k.Date, Updated: []string{"readiness_current"}, Mentioned: []string{"today_load"}}}
	for _, id := range []string{"today_load", "energy_authoritative_state", "readiness_current"} {
		in.Facts = append(in.Facts, health.DailyInsightNarrativeFact{ID: id, Fresh: true})
	}
	out := db.WithPatterns(snap, in)
	if out.Facts[0].HasPersonalPattern || !strings.Contains(out.Facts[1].Statement, "weekday") || !strings.Contains(out.Facts[2].Statement, "rose") {
		t.Fatal(out.Facts)
	}
	in.Facts = append(in.Facts, health.DailyInsightNarrativeFact{ID: "headline_sleep_total", Fresh: true})
	if got := db.WithPatterns(snap, in).Facts[1].Statement; !strings.Contains(got, "matched") || strings.Contains(got, "weekday") {
		t.Fatal(got)
	}
	db.patterns.ready.Store(&patternPacket{k, []Pattern{{Kind: "trend_recovery", Direction: "rose"}, {Kind: "recovery", Direction: "above"}}})
	if got := db.WithPatterns(snap, in).Facts[2].Statement; !strings.Contains(got, "rose") || !strings.Contains(got, "above") {
		t.Fatal(got)
	}
}
