package storage

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// seedInstantScale stores `stored` XML rows (+0100 renderings, one per minute
// across five metrics) and stages `staged` rows of the same instants rendered
// in +0200 into a fresh import run, as a re-export from another DST season.
func seedInstantScale(t *testing.T, db *DB, stored, staged int) *ImportSession {
	t.Helper()
	ctx, cancel := longCtx()
	defer cancel()
	seed := insertTestRawRecord(t, db, "instant-scale-seed")
	if _, err := db.pool.Exec(ctx, `UPDATE health_records SET content_type='apple-health-import' WHERE id=$1`, seed); err != nil {
		t.Fatal(err)
	}
	const series = `SELECT g, (ARRAY['heart_rate','active_energy','basal_energy_burned','respiratory_rate','walking_speed'])[g%5+1] AS metric_name,
		timestamp '2019-01-01' + (g/5) * interval '1 minute' AS utc FROM generate_series(0,$1-1) g`
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,origin,source_snapshot_at)
		SELECT $2, metric_name, 'u', to_char(utc + interval '1 hour','YYYY-MM-DD HH24:MI:SS')||' +0100', 1+(g%97), 'Apple Watch', 'apple_health_xml', now()-interval '1 day'
		FROM (`+series+`) s`, stored, seed); err != nil {
		t.Fatalf("seed stored rows: %v", err)
	}
	// Production keeps one receipt per sync; a handful of receipts would make a
	// per-row scan of one page cheaper than the primary key and hide the shape.
	if _, err := db.pool.Exec(ctx, `INSERT INTO health_records (automation_name,content_type,payload)
		SELECT 'instant-scale-receipt', 'test', '{}' FROM generate_series(1,20000)`); err != nil {
		t.Fatalf("seed receipts: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE metric_points; ANALYZE health_records`); err != nil {
		t.Fatal(err)
	}
	session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: "instant-scale", SnapshotAt: time.Now(), UnverifiedCoverage: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO import_stage_points (import_run_id,metric_name,units,date,qty,source,local_date)
		SELECT $2, metric_name, 'u', d, 1+(g%97), 'Apple Watch', substring(d,1,10)
		FROM (SELECT s.*, to_char(utc + interval '2 hour','YYYY-MM-DD HH24:MI:SS')||' +0200' AS d FROM (`+series+`) s) x`, staged, session.runID); err != nil {
		t.Fatalf("stage rows: %v", err)
	}
	session.counters.ParsedPoints = int64(staged)
	return session
}

type explainNode struct {
	NodeType     string        `json:"Node Type"`
	RelationName string        `json:"Relation Name"`
	IndexName    string        `json:"Index Name"`
	SubplanName  string        `json:"Subplan Name"`
	Plans        []explainNode `json:"Plans"`
}

func explainPlan(t *testing.T, tx pgx.Tx, sql string, args ...any) explainNode {
	t.Helper()
	var raw []byte
	if err := tx.QueryRow(context.Background(), `EXPLAIN (FORMAT JSON) `+sql, args...).Scan(&raw); err != nil {
		t.Fatalf("explain: %v", err)
	}
	var plans []struct {
		Plan explainNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode plan %s: %v", raw, err)
	}
	return plans[0].Plan
}

// assertInstantPlanShape rejects the shapes that made the first version
// quadratic: a scan of health_records or metric_points that is not a keyed
// index probe, and any correlated SubPlan other than the per-match receipt
// lookup. CTEs and the one-row receipt InitPlan are fine.
func assertInstantPlanShape(t *testing.T, plan explainNode) {
	t.Helper()
	var usesInstant bool
	var walk func(n explainNode, path string)
	walk = func(n explainNode, path string) {
		path += " > " + n.NodeType
		if n.RelationName != "" {
			path += "(" + n.RelationName + ")"
		}
		switch n.RelationName {
		case "metric_points", "health_records":
			if !strings.HasPrefix(n.NodeType, "Index") {
				t.Errorf("%s is read by %s, not an index probe: %s", n.RelationName, n.NodeType, path)
			}
		}
		if n.IndexName == metricPointInstantIndex {
			usesInstant = true
		}
		if n.RelationName == "health_records" && n.IndexName != "health_records_pkey" {
			t.Errorf("health_records is not read by primary key: %s", path)
		}
		if strings.HasPrefix(n.SubplanName, "SubPlan") && !(n.RelationName == "health_records" && n.IndexName == "health_records_pkey") {
			t.Errorf("unexpected subplan %q: %s", n.SubplanName, path)
		}
		for _, child := range n.Plans {
			walk(child, path)
		}
	}
	walk(plan, "")
	if !usesInstant {
		t.Errorf("plan does not probe %s", metricPointInstantIndex)
	}
}

// The real XML and live statements must resolve every key by an instant index
// probe, with health_records read only by primary key for rows that match.
// Staging statistics are deliberately left stale, as in production.
func TestEquivalentDatePlansAreKeyedProbes(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	session := seedInstantScale(t, db, 50000, 2000)
	defer session.Abort(nil)
	ctx := context.Background()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	assertInstantPlanShape(t, explainPlan(t, tx, stagedEquivalentDatesSQL(), session.runID))

	live := insertTestRawRecord(t, db, "instant-plan-live")
	assertInstantPlanShape(t, explainPlan(t, tx, liveEquivalentDatesSQL,
		[]string{"heart_rate", "active_energy"}, []string{"Apple Watch", "Apple Watch"},
		[]string{"2019-01-01 03:00:00 +0200", "2019-01-01 03:01:00 +0200"}, []string{"u", "u"}, []float64{1, 2}, live))

	// The resolution itself rewrites every staged key to the stored text.
	tag, err := tx.Exec(ctx, stagedEquivalentDatesSQL(), session.runID)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 2000 {
		t.Fatalf("rewritten staged rows = %d, want 2000", tag.RowsAffected())
	}
}

// HEALTH_INSTANT_BENCH_ROWS=1000000 times the staged resolution and the whole
// promotion for a full re-export of N stored rows in another DST season.
func TestEquivalentDateResolutionBenchmark(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("HEALTH_INSTANT_BENCH_ROWS"))
	if n <= 0 {
		t.Skip("set HEALTH_INSTANT_BENCH_ROWS to run")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	started := time.Now()
	session := seedInstantScale(t, db, n, n)
	t.Logf("seeded %d stored + %d staged rows in %s", n, n, time.Since(started))

	ctx := context.Background()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE, BUFFERS OFF) `+stagedEquivalentDatesSQL(), session.runID)
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	rows.Close()
	_ = tx.Rollback(ctx)
	t.Logf("staged resolution plan:\n%s", plan.String())

	started = time.Now()
	counters, err := session.Commit()
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	t.Logf("full promotion of %d staged rows: %s, counters %+v", n, time.Since(started), counters)
	var total int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM metric_points WHERE source='Apple Watch'`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != n {
		t.Fatalf("metric_points rows = %d, want %d (no duplicate renderings)", total, n)
	}

	// The live path for a large sync batch of the same renderings.
	// An import receipt shares the archive grain of the stored rows.
	live := insertTestRawRecord(t, db, "instant-bench-live")
	if _, err := db.pool.Exec(ctx, `UPDATE health_records SET content_type='apple-health-import' WHERE id=$1`, live); err != nil {
		t.Fatal(err)
	}
	const batch = 5000
	points := make([]MetricPoint, 0, batch)
	metrics := []string{"heart_rate", "active_energy", "basal_energy_burned", "respiratory_rate", "walking_speed"}
	base := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
	for g := 0; g < batch; g++ {
		at := base.Add(time.Duration(g/5) * time.Minute).In(time.FixedZone("", 7200))
		points = append(points, MetricPoint{MetricName: metrics[g%5], Units: "u", Date: at.Format("2006-01-02 15:04:05 -0700"), Qty: float64(1 + g%97), Source: "Apple Watch"})
	}
	tx, err = db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	started = time.Now()
	out, err := canonicalizeEquivalentPointDates(ctx, tx, live, points)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("live resolution of %d points: %s", batch, time.Since(started))
	for i := range out {
		if strings.HasSuffix(out[i].Date, "+0200") {
			t.Fatalf("live point %d not resolved: %s", i, out[i].Date)
		}
	}
}
