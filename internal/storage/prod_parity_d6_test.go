package storage

// D6 production parity harness (plan 2026-12-07-full-dbt-migration, §4.1 step 6).
//
// For every formula that moved to a dbt macro, the former Go function lives on
// as an oracle in a _test.go file (or still in the health package). This test
// runs the oracle and the macro side by side on the real retained inputs of a
// local, restored copy of a production profile, for every date of its history,
// and reports counts only. It never runs against a remote host: the DSN must
// point at a loopback or socket PostgreSQL.
//
// Opt-in only:
//
//	HEALTH_D6_PARITY=1
//	HEALTH_D6_DSN=postgres://postgres@127.0.0.1:55434/d6?sslmode=disable
//	HEALTH_D6_SCHEMAS=health,health_mariia,...   (restored profile schemas)
//	HEALTH_D6_NOW=2026-12-07T10:28:00Z            (copy time; "now" for clock-relative formulas)
//	HEALTH_D6_REPORT=/private/scratch/d6.json      (optional machine-readable summary)
//	HEALTH_D6_ILLNESS_OUT=/private/scratch/ill.jsonl (optional: evidence documents
//	    for the illness classification oracle, which lives in package health;
//	    see internal/health/prod_parity_d6_test.go)
//	HEALTH_D6_FORMULAS=a,b                        (optional filter)
//
// The local copy must have dbt_decision_capture_v1 and
// dbt_decision_result_reads_v1 switched off so that the runtime evaluates the
// macro inline instead of returning a published worker result. The harness
// opens its connections read-only.
//
// Reported examples carry the date, the JSON path of the first difference,
// both values at that path and a SHA-256 digest of the inputs. Nothing here is
// written to the repository; the report goes to HEALTH_D6_REPORT.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

const d6RelTol = 1e-9

type d6Example struct {
	Date   string `json:"date"`
	Path   string `json:"path"`
	Oracle string `json:"oracle"`
	Macro  string `json:"macro"`
	Digest string `json:"inputs_digest"`
}

type d6Tally struct {
	Compared     int            `json:"compared"`
	Exact        int            `json:"exact"`
	Tolerance    int            `json:"tolerance"`
	Mismatch     int            `json:"mismatch"`
	NotCheckable int            `json:"not_checkable"`
	Errors       int            `json:"errors"`
	Reasons      map[string]int `json:"not_checkable_reasons,omitempty"`
	MismatchPath map[string]int `json:"mismatch_paths,omitempty"`
	ToleranceMax float64        `json:"tolerance_max_rel,omitempty"`
	Examples     []d6Example    `json:"mismatch_examples,omitempty"`
	ErrExamples  []string       `json:"error_examples,omitempty"`
}

type d6Profile struct {
	mu      sync.Mutex
	schema  string
	tallies map[string]*d6Tally
}

func (p *d6Profile) tally(formula string) *d6Tally {
	t := p.tallies[formula]
	if t == nil {
		t = &d6Tally{Reasons: map[string]int{}, MismatchPath: map[string]int{}}
		p.tallies[formula] = t
	}
	return t
}

func d6Digest(inputs any) string {
	b, err := json.Marshal(inputs)
	if err != nil {
		return "unmarshalable"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// record compares the JSON documents of the oracle and the macro result.
func (p *d6Profile) record(formula, date string, oracle, macro, inputs any) {
	ob, oerr := json.Marshal(oracle)
	mb, merr := json.Marshal(macro)
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.tally(formula)
	if oerr != nil || merr != nil {
		t.Errors++
		if len(t.ErrExamples) < 5 {
			t.ErrExamples = append(t.ErrExamples, fmt.Sprintf("%s: marshal oracle=%v macro=%v", date, oerr, merr))
		}
		return
	}
	t.Compared++
	if bytes.Equal(ob, mb) {
		t.Exact++
		return
	}
	var ov, mv any
	_ = json.Unmarshal(ob, &ov)
	_ = json.Unmarshal(mb, &mv)
	c := d6Cmp{}
	c.walk("$", ov, mv)
	switch {
	case c.mismatch:
		t.Mismatch++
		t.MismatchPath[d6GenericPath(c.path)]++
		if len(t.Examples) < 8 {
			t.Examples = append(t.Examples, d6Example{Date: date, Path: c.path, Oracle: c.a, Macro: c.b, Digest: d6Digest(inputs)})
		}
	case c.tol:
		t.Tolerance++
		if c.maxRel > t.ToleranceMax {
			t.ToleranceMax = c.maxRel
		}
	default:
		// Equal after decoding (e.g. number spelling); count as exact.
		t.Exact++
	}
}

func (p *d6Profile) fail(formula, date string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.tally(formula)
	t.Errors++
	if len(t.ErrExamples) < 5 {
		msg := err.Error()
		if len(msg) > 300 {
			msg = msg[:300]
		}
		t.ErrExamples = append(t.ErrExamples, date+": "+msg)
	}
}

func (p *d6Profile) skip(formula, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.tally(formula)
	t.NotCheckable++
	t.Reasons[reason]++
}

type d6Cmp struct {
	mismatch, tol bool
	maxRel        float64
	path, a, b    string
}

func d6Short(v any) string {
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return s
}

func (c *d6Cmp) diff(path string, a, b any) {
	if !c.mismatch {
		c.mismatch, c.path, c.a, c.b = true, path, d6Short(a), d6Short(b)
	}
}

func (c *d6Cmp) walk(path string, a, b any) {
	if c.mismatch {
		return
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			c.diff(path, a, b)
			return
		}
		keys := map[string]bool{}
		for k := range x {
			keys[k] = true
		}
		for k := range y {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			xv, xok := x[k]
			yv, yok := y[k]
			if xok != yok {
				c.diff(path+"."+k, xv, yv)
				return
			}
			c.walk(path+"."+k, xv, yv)
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			c.diff(path, a, b)
			return
		}
		for i := range x {
			c.walk(fmt.Sprintf("%s[%d]", path, i), x[i], y[i])
		}
	case float64:
		y, ok := b.(float64)
		if !ok {
			c.diff(path, a, b)
			return
		}
		if x == y {
			return
		}
		rel := math.Abs(x-y) / math.Max(1, math.Max(math.Abs(x), math.Abs(y)))
		if rel <= d6RelTol {
			c.tol = true
			c.maxRel = math.Max(c.maxRel, rel)
			return
		}
		c.diff(path, a, b)
	default:
		if !reflect.DeepEqual(a, b) {
			c.diff(path, a, b)
		}
	}
}

// d6GenericPath drops array indexes so mismatch paths aggregate.
func d6GenericPath(p string) string {
	var out strings.Builder
	skip := false
	for _, r := range p {
		switch {
		case r == '[':
			skip = true
			out.WriteString("[]")
		case r == ']':
			skip = false
		case !skip:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func d6LocalDSN(t *testing.T, dsn string) string {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host := cfg.ConnConfig.Host
	if !(filepath.IsAbs(host) || host == "localhost" || net.ParseIP(host).IsLoopback()) {
		t.Fatal("D6 parity runs only against a local restored copy")
	}
	return dsn
}

func d6OpenProfile(t *testing.T, ctx context.Context, dsn, schema string) *DB {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 6
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.ConnConfig.RuntimeParams["jit"] = "off"
	quoted := pgx.Identifier{schema}.Sanitize()
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET search_path = "+quoted)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := &DB{pool: pool}
	// Published worker results and the decision journal must be off on the
	// copy, otherwise the runtime would not evaluate the macro inline.
	for _, key := range []string{SettingDecisionCapture, SettingDecisionResultReads} {
		var v *string
		_ = pool.QueryRow(ctx, `select value from settings where key=$1`, key).Scan(&v)
		if v != nil && *v == "true" {
			t.Fatalf("%s: %s is on in the local copy; switch it off before the D6 run", schema, key)
		}
	}
	return db
}

func d6Wanted(name string) bool {
	f := os.Getenv("HEALTH_D6_FORMULAS")
	if f == "" {
		return true
	}
	for _, w := range strings.Split(f, ",") {
		if strings.TrimSpace(w) == name || strings.HasPrefix(name, strings.TrimSpace(w)+"/") {
			return true
		}
	}
	return false
}

// d6ForEach runs fn for every item on a few workers.
func d6ForEach(items []string, workers int, fn func(string)) {
	ch := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range ch {
				fn(it)
			}
		}()
	}
	for _, it := range items {
		ch <- it
	}
	close(ch)
	wg.Wait()
}

func TestD6ProductionParity(t *testing.T) {
	if os.Getenv("HEALTH_D6_PARITY") != "1" {
		t.Skip("D6 production parity: opt-in, local restored copy only")
	}
	dsn := d6LocalDSN(t, os.Getenv("HEALTH_D6_DSN"))
	schemas := strings.Split(os.Getenv("HEALTH_D6_SCHEMAS"), ",")
	now := time.Now().UTC()
	if v := os.Getenv("HEALTH_D6_NOW"); v != "" {
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			t.Fatal(err)
		}
		now = parsed
	}
	var illnessOut *os.File
	var illnessMu sync.Mutex
	if path := os.Getenv("HEALTH_D6_ILLNESS_OUT"); path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		illnessOut = f
	}
	report := map[string]map[string]*d6Tally{}
	var reportMu sync.Mutex
	for _, schema := range schemas {
		schema = strings.TrimSpace(schema)
		if schema == "" {
			continue
		}
		t.Run(schema, func(t *testing.T) {
			ctx := context.Background()
			db := d6OpenProfile(t, ctx, dsn, schema)
			p := &d6Profile{schema: schema, tallies: map[string]*d6Tally{}}
			start := time.Now()
			d6RunProfile(t, ctx, db, p, now, func(date string, in health.IllnessEvidenceInput) {
				if illnessOut == nil {
					return
				}
				b, err := json.Marshal(map[string]any{"schema": schema, "date": date, "evidence": in})
				if err != nil {
					p.fail("illness_classification", date, err)
					return
				}
				illnessMu.Lock()
				_, _ = illnessOut.Write(append(b, '\n'))
				illnessMu.Unlock()
			})
			names := make([]string, 0, len(p.tallies))
			for n := range p.tallies {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				x := p.tallies[n]
				t.Logf("%-28s compared=%d exact=%d tol=%d mismatch=%d not_checkable=%d errors=%d", n, x.Compared, x.Exact, x.Tolerance, x.Mismatch, x.NotCheckable, x.Errors)
			}
			t.Logf("profile done in %s", time.Since(start).Round(time.Second))
			reportMu.Lock()
			report[schema] = p.tallies
			reportMu.Unlock()
		})
	}
	if path := os.Getenv("HEALTH_D6_REPORT"); path != "" {
		b, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// d6RawMetrics assembles the historical briefing input of one date exactly as
// BuildHistoricalDailyInsightSnapshot does. It is called once per side so that
// neither evaluator can see the other's mutations.
func d6RawMetrics(db *DB, date string) *health.RawMetrics {
	data := db.rawMetricsFromDailyScoresAt(date, true)
	if data == nil {
		data = db.rawMetricsFromPoints(date)
	}
	if data == nil {
		return nil
	}
	db.supplementWristTemp(data, date)
	db.populateHistoricalActivityContext(data, date)
	return data
}

var d6BriefingGroups = map[string]string{
	"readiness_score": "readiness_morning", "readiness_band": "readiness_morning", "readiness_label": "readiness_morning",
	"readiness_tip": "readiness_morning", "readiness_raw_score": "readiness_morning", "readiness_display_score": "readiness_morning",
	"readiness_confidence": "readiness_morning", "readiness_cap_reason": "readiness_morning", "readiness_components": "readiness_morning",
	"readiness_serving": "readiness_morning", "recovery_source": "readiness_morning", "recovery_pct": "readiness_morning",
	"readiness_today": "readiness_morning", "readiness_today_band": "readiness_morning", "readiness_today_label": "readiness_morning",
	"headline": "headline", "sections": "briefing_sections", "highlights": "briefing_sections", "overall": "briefing_sections",
	"sleep": "weekly_sleep", "sleep_regularity_index": "weekly_sleep", "sleep_regularity_nights": "weekly_sleep",
	"sleep_quality": "dashboard_sleep_quality", "metric_cards": "card_trends", "energy_bank": "energy_legacy",
}

func d6SplitBriefing(resp *health.BriefingResponse) (map[string]map[string]json.RawMessage, error) {
	b, err := json.Marshal(resp)
	if err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return nil, err
	}
	out := map[string]map[string]json.RawMessage{}
	for k, v := range top {
		g := d6BriefingGroups[k]
		if g == "" {
			g = "briefing_other"
		}
		if out[g] == nil {
			out[g] = map[string]json.RawMessage{}
		}
		out[g][k] = v
	}
	return out, nil
}

func d6Checkin(db *DB, date string) *health.SubjectiveCheckinSummary {
	row, err := db.GetCanonicalTodayCheckin(date)
	if err != nil || row == nil {
		return nil
	}
	return &health.SubjectiveCheckinSummary{Status: row.Status, Answer: row.Answer}
}

// d6LatestRow mirrors the selected-date row assembly of
// rawMetricsFromDailyScoresAt (the evidence input), without the evidence call.
func d6LatestRow(ctx context.Context, db *DB, date string) (dailyScoreRow, *dayRow, bool, error) {
	all, err := readDailyCatalogRows(ctx, db, `
		SELECT date, CASE WHEN repair.key IS NULL THEN hrv_avg END, rhr_avg, sleep_total, sleep_deep, sleep_rem,
		       sleep_core, sleep_unspecified, sleep_awake, steps, calories, exercise_min,
		       spo2_avg, vo2_avg, resp_avg, baseline_hr_overnight
		FROM %s AS daily_scores
		LEFT JOIN settings repair ON repair.key=$3 || daily_scores.date
		WHERE date >= $1 AND date <= $2
		  AND (hrv_avg IS NOT NULL OR sleep_total IS NOT NULL OR steps IS NOT NULL)
		ORDER BY date DESC
		LIMIT 30`, scanDailyScoreRow, subtractDays(date, 29), date, hrvRepairKeyPrefix)
	if err != nil {
		return dailyScoreRow{}, nil, false, err
	}
	fresh := db.freshDayFromRaw(date)
	if fresh != nil && (len(all) == 0 || all[0].date != date) {
		all = append([]dailyScoreRow{{date: date}}, all...)
	}
	if len(all) == 0 {
		return dailyScoreRow{}, nil, false, nil
	}
	r := all[0]
	if r.date == date && fresh != nil {
		r.hrv, r.rhr, r.slp = coalesce(fresh.hrv, r.hrv), coalesce(fresh.rhr, r.rhr), coalesce(fresh.slp, r.slp)
		r.deep, r.rem, r.core = coalesce(fresh.deep, r.deep), coalesce(fresh.rem, r.rem), coalesce(fresh.core, r.core)
		r.unspecified, r.awake = coalesce(fresh.unspecified, r.unspecified), coalesce(fresh.awake, r.awake)
		r.steps, r.cal, r.ex = coalesce(fresh.steps, r.steps), coalesce(fresh.cal, r.cal), coalesce(fresh.ex, r.ex)
		r.spo2, r.vo2, r.resp = coalesce(fresh.spo2, r.spo2), coalesce(fresh.vo2, r.vo2), coalesce(fresh.resp, r.resp)
	}
	return r, fresh, true, nil
}

type d6DayResult struct {
	headline string
	illness  *health.IllnessSuspicion
}

func d6RunProfile(t *testing.T, ctx context.Context, db *DB, p *d6Profile, now time.Time, emitIllness func(string, health.IllnessEvidenceInput)) {
	var dates []string
	rows, err := db.pool.Query(ctx, `select date from daily_scores order by date`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		dates = append(dates, d)
	}
	rows.Close()
	if len(dates) == 0 {
		t.Log("no daily_scores dates")
		return
	}
	loc := db.reportTZLocation()
	ls := health.GetStrings("en")

	// History reader: one global evaluation (ComputeReadinessScore oracle) whose
	// rows also serve as the explanation history.
	history := map[string]readinessMacroRow{}
	var historyInputs []readinessScoreInput
	if d6Wanted("readiness_history") || d6Wanted("readiness_explanation") {
		hrvMap, rhrMap, sleepMap, err := db.readinessSourceMaps(ctx, subtractDays(dates[0], readinessHistoryWindowDays), dates[len(dates)-1])
		if err != nil {
			t.Fatal(err)
		}
		set := map[string]bool{}
		for _, m := range []map[string]float64{hrvMap, rhrMap, sleepMap} {
			for d := range m {
				set[d] = true
			}
		}
		var hdates []string
		for d := range set {
			hdates = append(hdates, d)
		}
		sort.Strings(hdates)
		historyInputs = readinessHistoryInputs(hdates, hrvMap, rhrMap, sleepMap)
		for i := 0; i < len(historyInputs); i += 400 {
			chunk := historyInputs[i:min(len(historyInputs), i+400)]
			got, err := db.readReadinessMacroRows(ctx, "history", chunk, "", "")
			if err != nil {
				t.Fatal(err)
			}
			for n, row := range got {
				history[chunk[n].Date] = row
			}
		}
		if d6Wanted("readiness_history") {
			for _, in := range historyInputs {
				row, ok := history[in.Date]
				if !ok {
					p.fail("readiness_history", in.Date, fmt.Errorf("no macro row"))
					continue
				}
				score := health.ComputeReadinessScore(in.HRV, in.RHR, in.Sleep)
				p.record("readiness_history", in.Date,
					map[string]any{"raw": score, "display": score, "band": health.ReadinessBand(score)},
					map[string]any{"raw": row.Raw, "display": row.Display, "band": row.Band}, in)
			}
		}
	}

	// Daily formulas.
	d6ForEach(dates, 4, func(date string) {
		var day d6DayResult
		d6Briefing(ctx, db, p, date, ls, &day, history, emitIllness)
		if d6Wanted("readiness_evidence") {
			latest, fresh, ok, err := d6LatestRow(ctx, db, date)
			switch {
			case err != nil:
				p.fail("readiness_evidence", date, err)
			case !ok:
				p.skip("readiness_evidence", "no daily row in the 30-day window")
			default:
				want := buildReadinessEvidence(date, latest, fresh)
				got, err := readinessEvidenceSQL(ctx, db.pool, date, latest, fresh)
				if err != nil {
					p.fail("readiness_evidence", date, err)
				} else {
					p.record("readiness_evidence", date, want, got, []any{latest.date, fresh != nil})
				}
			}
		}
		if d6Wanted("energy_bank") {
			d6EnergyBank(ctx, db, p, date)
		}
		if d6Wanted("insight_sleep_need") || d6Wanted("insight_typical_wake") {
			d6Insight(ctx, db, p, date, loc)
		}
		if d6Wanted("wake_confirmation") {
			d6Wake(ctx, db, p, date, loc)
		}
		if d6Wanted("sleep_duration_balance") {
			d6SleepBalance(ctx, db, p, date, loc)
		}
	})

	if d6Wanted("sleep_night_assessment") || d6Wanted("recovery_sleep_assessment") {
		d6SleepRows(ctx, db, p)
	}
	if d6Wanted("completed_night") {
		d6CompletedNights(ctx, db, p, loc, now)
	}
	if d6Wanted("hr_awake_baseline") {
		d6HRAwake(ctx, db, p, dates, loc)
	}
	if d6Wanted("data_freshness") {
		want := oracleComputeFreshness(db, now)
		got := db.DataFreshnessContext(ctx, now)
		group := func(g SourceFreshness, known bool, d, limit time.Duration) [2]map[string]any {
			o := map[string]any{"known": known, "stale": !known || d > limit, "silence_h": int(limit / time.Hour)}
			m := map[string]any{"known": g.Known, "stale": g.Stale, "silence_h": g.SilenceHours}
			if known {
				o["age_h"] = int(d / time.Hour)
				m["age_h"] = g.AgeHours
			}
			return [2]map[string]any{o, m}
		}
		s := group(got.Sleep, want.sleepKnown, want.sleep, oracleSilenceSleep)
		w := group(got.Watch, want.watchKnown, want.watch, oracleSilenceWatch)
		ph := group(got.Phone, want.phoneKnown, want.phone, oracleSilencePhone)
		p.record("data_freshness", now.Format(time.RFC3339), []any{s[0], w[0], ph[0]}, []any{s[1], w[1], ph[1]}, now)
	}
	if d6Wanted("weekly_quality") {
		for _, days := range []int{7, 14, 30} {
			want := oracleWeeklyQuality(t, db, days, now)
			got, err := db.weeklyQualityReportAt(days, now)
			if err != nil {
				p.fail("weekly_quality", fmt.Sprint(days), err)
				continue
			}
			p.record("weekly_quality", fmt.Sprintf("now-%dd", days), want, got, days)
		}
	}
}

func d6Briefing(ctx context.Context, db *DB, p *d6Profile, date string, ls health.LangStrings, day *d6DayResult, history map[string]readinessMacroRow, emitIllness func(string, health.IllnessEvidenceInput)) {
	wantBriefing := d6Wanted("readiness_morning") || d6Wanted("headline") || d6Wanted("briefing_sections") || d6Wanted("weekly_sleep") ||
		d6Wanted("dashboard_sleep_quality") || d6Wanted("card_trends") || d6Wanted("energy_legacy") || d6Wanted("briefing_other") ||
		d6Wanted("energy_guidance") || d6Wanted("energy_display") || d6Wanted("today_guidance") || d6Wanted("decision_boundary") ||
		d6Wanted("readiness_explanation")
	// Illness: evidence builder (oracle vs macro) and the evidence for the
	// classification oracle in package health.
	var illness *health.IllnessSuspicion
	if d6Wanted("illness_evidence") || d6Wanted("illness_classification") || wantBriefing {
		checkin := d6Checkin(db, date)
		got, err := db.buildIllnessEvidenceInput(ctx, date, checkin, nil)
		if err != nil {
			p.fail("illness_evidence", date, err)
		} else {
			if d6Wanted("illness_evidence") {
				want := db.oracleBuildIllnessEvidenceInput(ctx, date, checkin, nil)
				p.record("illness_evidence", date, want, got, []any{date, checkin != nil})
			}
			emitIllness(date, got)
			if ill, err := db.classifyIllness(ctx, got); err == nil {
				illness = ill
			} else {
				p.fail("illness_classification", date, err)
			}
		}
	}
	day.illness = illness
	if !wantBriefing {
		return
	}
	oracleData := d6RawMetrics(db, date)
	macroData := d6RawMetrics(db, date)
	if oracleData == nil || macroData == nil {
		p.skip("briefing", "no retained metrics for the date")
		return
	}
	digest := d6Digest(macroData)
	oracle := health.ComputeBriefing(*oracleData, "en")
	inputs := []readinessScoreInput{morningReadinessInput(macroData)}
	payload, err := json.Marshal(inputs)
	if err != nil {
		p.fail("readiness_morning", date, err)
		return
	}
	scores, err := db.evaluateReadinessScores(ctx, "morning", inputs, payload, false)
	if err != nil || len(scores) != 1 {
		p.fail("readiness_morning", date, fmt.Errorf("morning macro: %v (%d rows)", err, len(scores)))
		return
	}
	macro, err := db.computeBriefingSQL(ctx, macroData, "en", &scores[0])
	if err != nil {
		p.fail("briefing", date, err)
		return
	}
	// The explanation key and steps exist only on the macro result (as in
	// TestBriefingSectionsMacroMatchesGoScorers); they are not formula output.
	stripExplanationData(oracle.Sections)
	stripExplanationData(macro.Sections)
	og, err1 := d6SplitBriefing(oracle)
	mg, err2 := d6SplitBriefing(macro)
	if err1 != nil || err2 != nil {
		p.fail("briefing", date, fmt.Errorf("split: %v %v", err1, err2))
		return
	}
	groups := map[string]bool{}
	for g := range og {
		groups[g] = true
	}
	for g := range mg {
		groups[g] = true
	}
	for g := range groups {
		if d6Wanted(g) {
			p.record(g, date, og[g], mg[g], digest)
		}
	}
	if d6Wanted("headline") {
		ru := health.GetStrings("ru")
		want := health.ComputeHeadline(*oracleData, ru)
		got, err := db.headlineSQL(ctx, *macroData, ru)
		if err != nil {
			p.fail("headline", date, err)
		} else {
			p.record("headline", date+"/ru", want, got, digest)
		}
	}
	if macro.Headline != nil {
		day.headline = macro.Headline.Key
	}

	// Readiness explanation (oracleExplanationCalc vs readiness_explanation_v1).
	if d6Wanted("readiness_explanation") {
		finalIllness := ""
		if illness != nil {
			finalIllness = illness.Confidence
		}
		today, err := db.readReadinessMacroRows(ctx, "morning", inputs, day.headline, finalIllness)
		if err != nil || len(today) != 1 {
			p.fail("readiness_explanation", date, fmt.Errorf("morning rows: %v", err))
		} else {
			from, through := subtractDays(date, 30), subtractDays(date, 1)
			var hist []readinessMacroRow
			for d := from; d <= through; d = subtractDays(d, -1) {
				if r, ok := history[d]; ok {
					hist = append(hist, r)
				}
			}
			got, err := db.readReadinessExplanationCalc(ctx, today[0], hist)
			if err != nil {
				p.fail("readiness_explanation", date, err)
			} else {
				want := oracleExplanationCalc(today[0], hist)
				p.record("readiness_explanation", date, want, got, []any{digest, len(hist)})
			}
		}
	}

	// Energy: snapshot display, v2 guidance, Today guidance and the decision
	// boundary, on the historical reconstruction of the day.
	resp := macro
	resp.IllnessSuspicion = illness
	var snapshot *LatestEnergySnapshot
	if resp.EnergyBank != nil {
		snapshot, err = db.GetLatestEnergySnapshotForDate(ctx, date)
		if err != nil {
			p.fail("energy_display", date, err)
			snapshot = nil
		}
	}
	if snapshot == nil {
		p.skip("energy_display", "no energy snapshot or no legacy energy for the date")
		p.skip("energy_guidance", "no energy snapshot or no legacy energy for the date")
	} else {
		if d6Wanted("energy_display") {
			for _, stale := range []bool{false, true} {
				want := energyDisplayGoOracle(snapshot.Bank, snapshot.DrainDelta, stale)
				got, err := db.evaluateEnergyDisplay(ctx, snapshot.Bank, snapshot.DrainDelta, stale)
				if err != nil {
					p.fail("energy_display", date, err)
					continue
				}
				m := energyDisplayOracle{Status: got.Status, Morning: got.MorningLevel, Fill: got.FillPct}
				if got.Display != nil {
					m.Display = *got.Display
				}
				if got.Drain != nil {
					m.Drain = *got.Drain
				}
				if got.Capacity != nil {
					m.Capacity = *got.Capacity
				}
				if got.Band != nil {
					m.Band = *got.Band
				}
				p.record("energy_display", fmt.Sprintf("%s/stale=%t", date, stale), want, m, []int{snapshot.Bank, snapshot.DrainDelta})
			}
		}
		// applyHistoricalEnergySnapshot, with the oracle guidance beside it.
		display := max(0, min(100, snapshot.Bank))
		drain := max(0, snapshot.DrainDelta)
		resp.EnergyBank.Current = display
		resp.EnergyBank.Capacity = min(100, display+drain)
		resp.EnergyBank.DrainSoFar = drain
		resp.EnergyBank.Components = nil
		resp.EnergyBank.Flags = snapshot.Flags
		bands, bandsErr := db.ComputeUserVerdictBandsThrough(ctx, date)
		if bandsErr != nil {
			bands = health.DefaultV2VerdictBands()
		}
		z := resp.EnergyBank.HRVZRaw
		v := health.ChooseVerdictV2(z, display, bands)
		r := health.BuildVerdictReasonV2(v, display, z, ls)
		v, r, _ = health.ApplyStressFlagVerdictOverride(v, r, snapshot.Flags, ls)
		oracleResp := &health.BriefingResponse{EnergyBank: &health.EnergyBank{ActionVerdict: v, VerdictReason: r}, IllnessSuspicion: illness}
		health.ApplyIllnessSafetyCap(oracleResp, ls)
		if err := db.applySnapshotGuidanceSQL(ctx, resp, bands, ls); err != nil {
			p.fail("energy_guidance", date, err)
		} else if d6Wanted("energy_guidance") {
			p.record("energy_guidance", date,
				map[string]string{"verdict": oracleResp.EnergyBank.ActionVerdict, "reason": oracleResp.EnergyBank.VerdictReason},
				map[string]string{"verdict": resp.EnergyBank.ActionVerdict, "reason": resp.EnergyBank.VerdictReason},
				[]any{display, z, snapshot.Flags, bands, illness})
		}
	}
	health.ApplyIllnessSafetyCap(resp, ls)
	health.EnrichLabels(resp, ls)

	if d6Wanted("today_guidance") {
		for _, lang := range []string{"en", "ru"} {
			lls := health.GetStrings(lang)
			in := TodayGuidanceInput{Energy: resp.EnergyBank, Readiness: resp.ReadinessServing, Illness: resp.IllnessSuspicion, Sleep: resp.SleepQuality}
			want := oracleResolveDashboardTodayGuidance(in.Energy, in.Readiness, in.Illness, in.Sleep, lls)
			got, err := db.ResolveTodayGuidance(ctx, lls, in)
			if err != nil || len(got) != 1 {
				p.fail("today_guidance", date, fmt.Errorf("resolve: %v", err))
				continue
			}
			var g *health.DashboardTodayGuidance
			if got[0] != nil {
				g = got[0].Guidance
			}
			p.record("today_guidance", date+"/"+lang, want, g, d6Digest(in))
			if lang == "en" {
				resp.TodayGuidance = g
			}
		}
	}
	if d6Wanted("decision_boundary") {
		row := DecisionBoundaryInput{Readiness: resp.ReadinessToday}
		if resp.TodayGuidance != nil {
			row.GuidanceAction = &resp.TodayGuidance.Action
		}
		if resp.EnergyBank != nil {
			row.BankAction = &resp.EnergyBank.ActionVerdict
		}
		if resp.IllnessSuspicion != nil {
			c := resp.IllnessSuspicion.Confidence
			row.Illness = &c
		}
		if resp.SleepQuality != nil {
			c := resp.SleepQuality.Confidence
			row.Sleep = &c
		}
		want := health.BuildDailyDecision(resp)
		got, err := db.DecisionBoundaries(ctx, []DecisionBoundaryInput{row})
		if err != nil || len(got) != 1 {
			p.fail("decision_boundary", date, fmt.Errorf("boundary: %v", err))
		} else {
			domain := ""
			if len(want.EvidenceDomains) > 0 {
				domain = want.EvidenceDomains[0]
			}
			p.record("decision_boundary", date, map[string]any{"mode": want.Mode, "domain": domain, "domains": len(want.EvidenceDomains)},
				map[string]any{"mode": got[0].Mode, "domain": got[0].Domain, "domains": 1}, row)
		}
	}
}

func d6EnergyBank(ctx context.Context, db *DB, p *d6Profile, date string) {
	cfg, err := db.energyConfigFor(ctx)
	if err != nil {
		p.fail("energy_bank", date, err)
		return
	}
	inputs, err := db.loadDailyEnergyInputs(ctx, subtractDays(date, energyWindowDays-1), date)
	if err != nil {
		p.fail("energy_bank", date, err)
		return
	}
	oracle, precise := calculateCalendarEnergyBank(inputs, date, cfg)
	got, trace, err := db.evaluateEnergyBankSQL(ctx, date, cfg, nil, false)
	if err != nil {
		p.fail("energy_bank", date, err)
		return
	}
	norm := func(b BankResult, unrounded float64) map[string]any {
		flags := b.Flags
		if len(flags) == 0 {
			flags = nil
		}
		return map[string]any{"bank": b.Bank, "display": b.Display, "state": b.State, "drain": b.TodayDrain,
			"restore": b.TodayRestore, "version": b.FormulaVersion, "flags": flags, "alpha": b.AlphaUsed,
			"components": b.Components, "unrounded_bank": unrounded}
	}
	p.record("energy_bank", date, norm(oracle, precise), norm(got, trace.bank), inputs)
}

func d6Insight(ctx context.Context, db *DB, p *d6Profile, date string, loc *time.Location) {
	day, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		p.fail("insight_sleep_need", date, err)
		return
	}
	if d6Wanted("insight_sleep_need") {
		from := day.AddDate(0, 0, -(insightDayWindowDays - 1)).Format(time.DateOnly)
		rows, err := db.pool.Query(ctx, insightSleepNightsSQL, from, date)
		if err != nil {
			p.fail("insight_sleep_need", date, err)
			return
		}
		var nights []insightNightRow
		for rows.Next() {
			var n insightNightRow
			if err := rows.Scan(&n.date, &n.status, &n.minutes, &n.source, &n.epoch, &n.algorithm, &n.finalization); err != nil {
				rows.Close()
				p.fail("insight_sleep_need", date, err)
				return
			}
			nights = append(nights, n)
		}
		rows.Close()
		var goal *float64
		if g, err := db.GetEffectiveSleepGoal(ctx, date); err == nil && g != nil && g.Hours > 0 {
			h := g.Hours
			goal = &h
		}
		if len(nights) == 0 && goal == nil {
			p.skip("insight_sleep_need", "no completed nights in D-44..D and no goal")
		} else {
			wantNeed, wantBasis := oracleSleepNeed(nights, date, goal)
			if wantBasis == "" {
				wantBasis = "none"
			}
			in := newReceipt(date)
			applyInsightNights(in, nights, day)
			in.SleepGoalH = goal
			raw, err := in.Canonical()
			if err != nil {
				p.fail("insight_sleep_need", date, err)
				return
			}
			var need *float64
			var basis string
			err = db.pool.QueryRow(ctx, `select need_h, basis from (`+
				dbtmetrics.InsightSleepNeedSQL(`(select 'h'::text as input_hash, $1::jsonb as inputs, $2::date as d)`)+`) x`,
				json.RawMessage(raw), date).Scan(&need, &basis)
			if err != nil {
				p.fail("insight_sleep_need", date, err)
			} else {
				p.record("insight_sleep_need", date, map[string]any{"need": wantNeed, "basis": wantBasis},
					map[string]any{"need": need, "basis": basis}, json.RawMessage(raw))
			}
		}
	}
	if d6Wanted("insight_typical_wake") {
		wantMin, wantOK, err := typicalDerivedWakeMinutes(ctx, db.pool, date, 14, loc)
		if err != nil {
			p.fail("insight_typical_wake", date, err)
			return
		}
		wakes, err := derivedWakeTimes(ctx, db.pool, date, 14, loc)
		if err != nil {
			p.fail("insight_typical_wake", date, err)
			return
		}
		if len(wakes) == 0 && !wantOK {
			p.skip("insight_typical_wake", "no derived wake times in D-14..D-1")
			return
		}
		in := newReceipt(date)
		in.WakeTimes = wakes
		raw, err := in.Canonical()
		if err != nil {
			p.fail("insight_typical_wake", date, err)
			return
		}
		var got *int
		err = db.pool.QueryRow(ctx, `select wake_min from (`+
			dbtmetrics.InsightTypicalWakeSQL(`(select 'h'::text as input_hash, $1::jsonb as inputs, $2::date as d)`)+`) x`,
			json.RawMessage(raw), date).Scan(&got)
		if err != nil {
			p.fail("insight_typical_wake", date, err)
			return
		}
		var want *int
		if wantOK {
			want = &wantMin
		}
		p.record("insight_typical_wake", date, want, got, json.RawMessage(raw))
	}
}

// d6Wake replays the wake confirmation of each detected candidate at four
// decision times. The quiet clock is not retained historically, so it is set
// to the latest ingest (the earliest value the writer can store); both sides
// receive the same value.
func d6Wake(ctx context.Context, db *DB, p *d6Profile, date string, loc *time.Location) {
	candidate, ok, err := db.loadWakeCandidateContext(ctx, date, loc)
	if err != nil {
		p.fail("wake_confirmation", date, err)
		return
	}
	if !ok {
		p.skip("wake_confirmation", "no wake candidate")
		return
	}
	candidate.IngestQuietSince = candidate.LatestIngest
	typical, typicalOK, err := typicalDerivedWakeMinutes(ctx, db.pool, date, 14, loc)
	if err != nil {
		p.fail("wake_confirmation", date, err)
		return
	}
	for _, after := range []time.Duration{20 * time.Minute, time.Hour, 100 * time.Minute, 3 * time.Hour} {
		now := candidate.Wake.Add(after)
		steps, err := postWakeSteps(ctx, db.pool, date, candidate.Wake, now)
		if err != nil {
			p.fail("wake_confirmation", date, err)
			continue
		}
		want := evaluateMorningWake(candidate, now, steps, typical, typicalOK, loc)
		got, err := queryWakeConfirmationSQL(ctx, db.pool, candidate, now, steps, typical, typicalOK, loc)
		if err != nil {
			p.fail("wake_confirmation", date, err)
			continue
		}
		p.record("wake_confirmation", fmt.Sprintf("%s/+%s", date, after), want, got, []any{candidate, steps, typical, typicalOK})
	}
}

func d6SleepBalance(ctx context.Context, db *DB, p *d6Profile, date string, loc *time.Location) {
	endDay, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		p.fail("sleep_duration_balance", date, err)
		return
	}
	windowStart := endDay.AddDate(0, 0, -(health.SleepDurationBalanceWindowDays - 1)).Format(time.DateOnly)
	goals, err := db.listSleepGoals(ctx, date)
	if err != nil {
		p.fail("sleep_duration_balance", date, err)
		return
	}
	coverage, err := db.listSleepPeriodCoverage(ctx, windowStart, date)
	if err != nil {
		p.fail("sleep_duration_balance", date, err)
		return
	}
	episodes, err := db.listCompletedSleepEpisodes(ctx, windowStart, date, loc)
	if err != nil {
		p.fail("sleep_duration_balance", date, err)
		return
	}
	if len(coverage) == 0 && len(episodes) == 0 {
		p.skip("sleep_duration_balance", "no coverage or episodes in the window")
		return
	}
	want, werr := health.CalculateSleepDurationBalance(date, goals, coverage, episodes, loc)
	got, gerr := calculateSleepDurationBalanceSQL(ctx, db, date, goals, coverage, episodes, loc)
	errText := func(e error) string {
		if e == nil {
			return ""
		}
		return "error"
	}
	if werr != nil || gerr != nil {
		p.record("sleep_duration_balance", date, map[string]string{"err": errText(werr)}, map[string]string{"err": errText(gerr)}, []any{goals, coverage, episodes})
		return
	}
	p.record("sleep_duration_balance", date, want, got, []any{goals, coverage, episodes})
}

func d6SleepRows(ctx context.Context, db *DB, p *d6Profile) {
	rows, err := db.pool.Query(ctx, `select date, sleep_total::text::float8, sleep_deep::text::float8, sleep_rem::text::float8,
		sleep_core::text::float8, sleep_unspecified::text::float8, sleep_awake::text::float8
		from daily_scores where coalesce(sleep_total,sleep_deep,sleep_rem,sleep_core,sleep_unspecified,sleep_awake) is not null order by date`)
	if err != nil {
		p.fail("sleep_night_assessment", "", err)
		return
	}
	var all []health.SleepRow
	for rows.Next() {
		var r health.SleepRow
		if err := rows.Scan(&r.Date, &r.Total, &r.Deep, &r.REM, &r.Core, &r.Unspecified, &r.Awake); err != nil {
			rows.Close()
			p.fail("sleep_night_assessment", "", err)
			return
		}
		all = append(all, r)
	}
	rows.Close()
	for i := 0; i < len(all); i += 500 {
		chunk := all[i:min(len(all), i+500)]
		if d6Wanted("sleep_night_assessment") {
			got, err := db.AssessSleepNights(ctx, chunk)
			if err != nil {
				p.fail("sleep_night_assessment", chunk[0].Date, err)
			} else {
				for _, r := range chunk {
					a := got[r.Date]
					want := map[string]any{"eff": health.ComputeSleepEfficiency(r)}
					have := map[string]any{"eff": a.Efficiency}
					if cov, inBed, pct, ok := webComposition(r); ok {
						want["coverage"], want["in_bed"], want["pct"] = cov, inBed, pct
					}
					if a.Coverage != "" || a.InBedHours != nil || a.StagePct != nil {
						have["coverage"] = a.Coverage
						if a.InBedHours != nil {
							have["in_bed"] = *a.InBedHours
						}
						if a.StagePct != nil {
							have["pct"] = [4]float64{a.StagePct.Deep, a.StagePct.REM, a.StagePct.Core, a.StagePct.Unspecified}
						}
					}
					p.record("sleep_night_assessment", r.Date, want, have, r)
				}
			}
		}
		if d6Wanted("recovery_sleep_assessment") {
			eff, caps, err := db.assessRecoverySleepRows(ctx, chunk)
			if err != nil {
				p.fail("recovery_sleep_assessment", chunk[0].Date, err)
				continue
			}
			for _, r := range chunk {
				p.record("recovery_sleep_assessment", r.Date,
					map[string]any{"eff": health.ComputeSleepEfficiency(r), "capture": health.ComputeSleepCaptureConfidence(r)},
					map[string]any{"eff": eff[r.Date], "capture": caps[r.Date]}, r)
			}
		}
	}
}

// d6CompletedNights canonicalizes every stored coverage candidate with the
// Go oracle and the completed_night_sleep_v1 macro at three decision times.
func d6CompletedNights(ctx context.Context, db *DB, p *d6Profile, loc *time.Location, now time.Time) {
	rows, err := db.pool.Query(ctx, `
		SELECT c.wake_date,c.source,c.source_epoch,c.capture_completeness,
		       c.coverage_generation,c.covered_interval_start,c.covered_interval_end,c.observed_at,c.input_hash,
		       COALESCE(m.qty,0)
		  FROM night_sleep_coverage_commitments c
		  LEFT JOIN metric_points m ON m.metric_name='night_sleep_total' AND m.date=c.metric_date AND m.source=c.source
		 ORDER BY c.wake_date, c.source`)
	if err != nil {
		p.fail("completed_night", "", err)
		return
	}
	type cand struct {
		in health.CanonicalNightInput
	}
	var cands []cand
	for rows.Next() {
		var c cand
		var start, end time.Time
		if err := rows.Scan(&c.in.WakeDate, &c.in.Source, &c.in.SourceEpoch, &c.in.CaptureCompleteness, &c.in.CoverageGeneration,
			&start, &end, &c.in.ObservedAt, &c.in.InputHash, &c.in.DurationHours); err != nil {
			rows.Close()
			p.fail("completed_night", "", err)
			return
		}
		c.in.CoveredIntervalStart, c.in.CoveredIntervalEnd = &start, &end
		c.in.AlgorithmVersion = CompletedNightSleepAlgorithmVersion
		cands = append(cands, c)
	}
	rows.Close()
	if len(cands) == 0 {
		p.skip("completed_night", "no night coverage commitments")
		return
	}
	for _, c := range cands {
		for _, at := range []time.Time{c.in.ObservedAt.Add(time.Hour), c.in.ObservedAt.Add(30 * time.Hour), now} {
			want, werr := health.CanonicalizeCompletedNight(c.in, at, loc)
			got, gerr := canonicalizeCompletedNight(ctx, db.pool, c.in, at, loc, nil, nil)
			key := c.in.WakeDate + "/" + at.Sub(c.in.ObservedAt).Round(time.Hour).String()
			if werr != nil || gerr != nil {
				p.record("completed_night", key, map[string]bool{"err": werr != nil}, map[string]bool{"err": gerr != nil}, c.in)
				continue
			}
			p.record("completed_night", key, want, got, c.in)
		}
	}
}

// d6HRAwake runs the replaced EXISTS semi-join and the LATERAL baseline SQL
// over the production awake windows (baselineSource) of consecutive 30-day
// spans covering the whole history, under UTC and the tenant time zone.
func d6HRAwake(ctx context.Context, db *DB, p *d6Profile, dates []string, loc *time.Location) {
	pool, ok := db.pool.(*pgxpool.Pool)
	if !ok {
		p.skip("hr_awake_baseline", "no pool")
		return
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		p.fail("hr_awake_baseline", "", err)
		return
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), "RESET TimeZone")
		conn.Release()
	}()
	first, _ := time.ParseInLocation(time.DateOnly, dates[0], loc)
	last, _ := time.ParseInLocation(time.DateOnly, dates[len(dates)-1], loc)
	read := func(sql string, args []any) ([]string, error) {
		rows, err := conn.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v *float64
			var clock string
			if err := rows.Scan(&v, &clock); err != nil {
				return nil, err
			}
			value := "NULL"
			if v != nil {
				value = fmt.Sprint(*v)
			}
			out = append(out, clock+"|"+value)
		}
		sort.Strings(out)
		return out, rows.Err()
	}
	for from := first; !from.After(last); from = from.AddDate(0, 0, 30) {
		until := from.AddDate(0, 0, 30)
		sql, args, err := db.baselineSource(ctx, ChannelHRAwake, from, until, loc)
		if err != nil {
			p.fail("hr_awake_baseline", from.Format(time.DateOnly), err)
			continue
		}
		if sql == "" || len(args) != 2 || len(args[0].([]string)) == 0 {
			p.skip("hr_awake_baseline", "no awake windows in span")
			continue
		}
		for _, tz := range []string{"UTC", loc.String()} {
			if _, err := conn.Exec(ctx, "SELECT set_config('TimeZone', $1, false)", tz); err != nil {
				p.fail("hr_awake_baseline", tz, err)
				return
			}
			want, err1 := read(legacyHRAwakeBaselineSQL, args)
			got, err2 := read(sql, args)
			if err1 != nil || err2 != nil {
				p.fail("hr_awake_baseline", from.Format(time.DateOnly), fmt.Errorf("%v %v", err1, err2))
				continue
			}
			if len(want) == 0 && len(got) == 0 {
				p.skip("hr_awake_baseline", "no scored hours in span")
				continue
			}
			p.record("hr_awake_baseline", from.Format(time.DateOnly)+"/"+tz, want, got, args)
		}
	}
}
