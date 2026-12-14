//go:build stand

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/handler"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

func TestStandWorker(t *testing.T) {
	var cfg struct {
		Socket, End string
		Port        uint16
	}
	if os.Getenv("STAND_NIGHT_CONFIG") == "" {
		t.Skip("offline stand only")
	}
	if json.Unmarshal([]byte(os.Getenv("STAND_NIGHT_CONFIG")), &cfg) != nil || !filepath.IsAbs(cfg.Socket) || cfg.Port == 0 {
		t.Fatal("invalid config")
	}
	dest, err := pgxpool.ParseConfig(os.Getenv("READINESS_TEST_DSN"))
	if err != nil || !strings.HasPrefix(dest.ConnConfig.Host, "/private/tmp/health-audit.") || dest.ConnConfig.Port != 55789 || len(dest.ConnConfig.Fallbacks) != 0 {
		t.Fatal("disposable cluster required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	pc, err := pgxpool.ParseConfig("user=postgres dbname=aistack sslmode=disable")
	if err != nil {
		t.Fatal("source config")
	}
	c := pc.ConnConfig
	c.Host, c.Port, c.Fallbacks = cfg.Socket, cfg.Port, nil
	c.RuntimeParams = map[string]string{"default_transaction_read_only": "on", "search_path": "pg_catalog,health", "timezone": "Europe/Belgrade"}
	src, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal("source pool")
	}
	defer src.Close()
	var safe bool
	if src.QueryRow(ctx, `select inet_server_addr() is null and current_setting('transaction_read_only')='on' and count(*)=1 and bool_and(is_admin and schema_name='health' and password_hash='stand-disabled-no-login') from health_registry.users`).Scan(&safe) != nil || !safe {
		t.Fatal("stand marker")
	}
	old := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(old)

	t.Setenv("REPORT_TZ", "Europe/Belgrade")
	check := func(stage string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("worker %s failed (%T)", stage, err)
		}
	}
	type receipt struct {
		at                 time.Time
		body               []byte
		content, agg, kind string
	}
	// Anchor the replay to the tenant day used by the live Today worker.
	// Keep the original queue timestamps so all receipts qualify for recovery.
	loc, err := time.LoadLocation("Europe/Belgrade")
	check("zone", err)
	today := time.Now().In(loc).Format(time.DateOnly)
	anchor, err := time.Parse(time.DateOnly, cfg.End)
	check("anchor", err)
	endDay, err := time.Parse(time.DateOnly, today)
	check("today", err)
	shift := int(endDay.Sub(anchor) / (24 * time.Hour))
	iso := regexp.MustCompile(`"[0-9]{4}-[0-9]{2}-[0-9]{2}[T "]`)
	var records, history []receipt
	rows, err := src.Query(ctx, `select received_at,payload,content_type,coalesce(automation_aggregation,''),processing_kind from health_records
 where processing_status='complete' and content_type not like 'apple-health-import%'
 and coalesce(automation_name,'') not in ('Health dash - Hourly','Health dash - Vitals')
 and received_at::date between $1::text::date-34 and $1::text::date order by received_at,id`, cfg.End)
	check("source", err)
	for rows.Next() {
		var r receipt
		check("receipt", rows.Scan(&r.at, &r.body, &r.content, &r.agg, &r.kind))
		r.body = iso.ReplaceAllFunc(r.body, func(raw []byte) []byte {
			d, err := time.Parse(time.DateOnly, string(raw[1:11]))
			check("payload date", err)
			return []byte(`"` + d.AddDate(0, 0, shift).Format(time.DateOnly) + string(raw[11:]))
		})
		if r.at.In(loc).Format(time.DateOnly) < cfg.End {
			history = append(history, r)
		} else if r.kind == "all" {
			records = append(records, r)
		}
	}
	check("stream", rows.Err())
	rows.Close()
	if len(records) < 3 {
		t.Fatal("worker insufficient receipts")
	}
	type result struct {
		points, scores, energy, bundles, inputs int
		facts, banks, hash, cached              string
		readiness                               map[string]int
	}
	run := func(name string, ends ...int) result {
		dsn := testdb.DSN(t)
		admin, err := testdb.NewPool(ctx, dsn, "")
		check("admin", err)
		defer admin.Close()
		schema := testdb.SchemaName("worker")
		tenant := uuid.New()
		role := "health_t_" + strings.ReplaceAll(tenant.String(), "-", "")
		_, err = admin.Exec(ctx, "create role "+role+" login; create schema "+schema+" authorization "+role)
		check("role", err)
		// initdb uses trust on this private socket only.
		scoped := dsn + " user=" + role + " password=" + uuid.NewString()
		secret := filepath.Join(t.TempDir(), "dsn")
		check("secret", os.WriteFile(secret, []byte(scoped), 0400))
		defer testdb.DropSchema(context.Background(), admin, schema)
		pool, err := testdb.NewPool(ctx, scoped, schema)
		check("pool", err)
		defer pool.Close()
		db := storage.NewFromPool(pool)
		check("migrate", db.MigrateSchemaContractContext(ctx))
		check("identity", db.EnsureTenantIdentity(ctx, tenant, uuid.New()))
		_, err = pool.Exec(ctx, "update hdbt_state set shadow_enabled=true")
		check("enable", err)
		epochs, err := src.Query(ctx, `select epoch_id,(start_date::date+$1::int)::text,(end_date::date+$1::int)::text,detected_by,confirmed from source_epochs where kind='source_epoch'`, shift)
		check("epochs", err)
		for epochs.Next() {
			var id, from, by string
			var to *string
			var confirmed bool
			check("epoch", epochs.Scan(&id, &from, &to, &by, &confirmed))
			_, err = pool.Exec(ctx, `insert into source_epochs(epoch_id,start_date,end_date,kind,detected_by,confirmed,description) values($1,$2,$3,'source_epoch',$4,$5,'stand') on conflict(epoch_id) do nothing`, id, from, to, by, confirmed)
			check("epoch seed", err)
		}
		check("epochs end", epochs.Err())
		epochs.Close()
		floor := endDay.AddDate(0, 0, -34).Format(time.DateOnly)
		seen := map[[2]string]float64{}
		for _, r := range history {
			id, err := db.InsertRaw(storage.Record{Payload: string(r.body), ContentType: r.content, AutomationAggregation: r.agg, ProcessingKind: r.kind})
			check("history raw", err)
			_, err = pool.Exec(ctx, "update health_records set received_at=$1 where id=$2", r.at, id)
			check("history clock", err)
			check("history seed", handler.StandSeedNight(ctx, db, id, r.body, r.kind, floor, seen))
		}
		t.Logf("worker history=%d", len(history))
		var warmDates []string
		for i := 34; i > 0; i-- {
			warmDates = append(warmDates, endDay.AddDate(0, 0, -i).Format(time.DateOnly))
		}
		check("warm cache", db.RefreshChangedCache(ctx, warmDates))
		var res result
		start := 0
		for _, end := range ends {
			for offset, r := range records[start:end] {
				id, err := db.InsertRaw(storage.Record{Payload: string(r.body), ContentType: r.content, AutomationAggregation: r.agg, ProcessingKind: "all", PendingProcessing: true})
				check("accept", err)
				_, err = pool.Exec(ctx, "update health_records set received_at=$1 where id=$2", r.at, id)
				check("clock", err)
				if name == "restart" && start > 0 && offset == 0 {
					// Disconnect only this private tenant's own session before
					// the completion marker commits. A sequence survives rollback.
					_, err = pool.Exec(ctx, `create sequence stand_interruption;
                        create function stand_disconnect() returns trigger language plpgsql as $$
                        begin
                          perform nextval('stand_interruption');
                          perform pg_terminate_backend(pg_backend_pid());
                          raise exception 'interrupted';
                        end $$;
                        create trigger interrupt_completion before update of processing_status on health_records
                        for each row when (new.processing_status='complete') execute function stand_disconnect()`)
					check("inject", err)
					interrupted := handler.New(nil, nil, health.HRZones{})
					if interrupted.StandReplayPending(ctx, db) != 1 {
						t.Fatal("worker interruption queue")
					}
					check("interrupted shutdown", interrupted.Shutdown(ctx))
					var retained bool
					check("interruption", pool.QueryRow(ctx, `select is_called and (select processing_status='pending' from health_records where id=$1) from stand_interruption`, id).Scan(&retained))
					if !retained {
						t.Fatal("worker lost interrupted receipt")
					}
					_, err = pool.Exec(ctx, "drop trigger interrupt_completion on health_records")
					check("resume", err)
					t.Log("worker interrupted completion retained pending receipt")
				}
			}
			coord := storage.NewTodayDerivedStateCoordinator(storage.NewEnergyV2Orchestrator())
			refresh := makeTodayDerivedStateRefresh(ctx, db, schema, storage.NotifyConfig{Lang: "en", Timezone: "Europe/Belgrade"}, coord, func() storage.AIConfig { return storage.AIConfig{} })
			h := handler.New(nil, func(_ *storage.DB, dates []string, ready bool) { dispatchIngestRefresh(dates, ready, refresh, nil) }, health.HRZones{})
			queued := h.StandReplayPending(ctx, db)
			if queued != end-start {
				t.Fatalf("worker %s queue=%d expected=%d", name, queued, end-start)
			}
			t.Logf("worker %s queued=%d", name, queued)
			if h.StandReplayPending(ctx, db) != 0 {
				t.Fatal("worker unconsumed receipts")
			}
			check("shutdown", h.Shutdown(ctx))
			wait, stop := context.WithTimeout(ctx, 90*time.Second)
			err = coord.WaitForIdleWhileHealthy(wait, db)
			stop()
			check("idle", err)
			state, err := db.LoadCacheMaintenance(ctx)
			check("cache state", err)
			pending, err := db.PendingSleepBalanceDirtyDates(ctx)
			check("sleep", err)
			var incomplete int
			check("counts", pool.QueryRow(ctx, `select
    (select count(*) from health_records where processing_status<>'complete'),
    (select count(*) from metric_points),(select count(*) from daily_scores),
    (select count(*) from energy_snapshots),(select count(*) from daily_insight_bundles),
    (select count(*) from hdbt_decision_inputs where metric='insight_day')`).Scan(&incomplete, &res.points, &res.scores, &res.energy, &res.bundles, &res.inputs))
			t.Logf("worker %s completed=%d dirty=%d sleep=%d incomplete=%d points=%d days=%d energy=%d bundles=%d inputs=%d", name, end, len(state.Dirty), pending, incomplete, res.points, res.scores, res.energy, res.bundles, res.inputs)
			if incomplete+len(state.Dirty)+pending != 0 || res.points == 0 || res.scores == 0 || res.energy == 0 || res.bundles == 0 || res.inputs == 0 {
				t.Fatal("worker incomplete pipeline")
			}
			if start == 0 {
				_, waiting, err := db.BuildTodayInsight(ctx, "en", time.Now())
				check("waiting briefing", err)
				pendingRev, err := db.InsightDay(ctx, waiting)
				check("pending read", err)
				if pendingRev.Fresh() || pendingRev.DesiredHash == "" || waiting.DailyDecision == nil {
					t.Fatal("worker invalid unpublished decision")
				}
				t.Log("worker provisional decision before dbt publication")
			}
			drainStandDBT(t, ctx, schema, tenant.String(), secret)
			_, briefing, err := db.BuildTodayInsight(ctx, "en", time.Now())
			check("briefing", err)
			rev, err := db.InsightDay(ctx, briefing)
			check("read", err)
			if !rev.Fresh() {
				t.Fatal("worker missing exact publication")
			}
			res.hash = rev.DesiredHash
			t.Log("worker exact publication")
			start = end
		}
		check("digest", pool.QueryRow(ctx, `select md5(string_agg(jsonb_build_array(metric_name,date,source,qty)::text,',' order by metric_name,date,source,qty)) from metric_points`).Scan(&res.facts))
		// Each pass may cross a wall-clock bucket. Compare what readers see
		// for each day while preserving earlier intraday observations.
		check("bank", pool.QueryRow(ctx, `select md5(string_agg(jsonb_build_array(date,bank,drain_delta,restore_delta,formula_version)::text,',' order by date))
        from (select distinct on (date) * from energy_snapshots order by date,ts_bucket desc) latest`).Scan(&res.banks))
		check("cache", pool.QueryRow(ctx, `select md5(string_agg(jsonb_build_array(date,readiness,score_version)::text,',' order by date)) from daily_scores`).Scan(&res.cached))
		var dates []string
		end := endDay
		for i := 6; i >= 0; i-- {
			dates = append(dates, end.AddDate(0, 0, -i).Format(time.DateOnly))
		}
		res.readiness, err = db.StandHistory(ctx, dates)
		check("readiness", err)
		return res
	}
	a := run("continuous", len(records))
	b := run("restart", len(records)/2, len(records))
	t.Logf("worker comparison readiness=%d banks=%t insight=%t cached=%t points=%t", len(a.readiness), a.banks == b.banks, a.hash == b.hash, a.cached == b.cached, a.facts == b.facts)
	if len(a.readiness) == 0 || a.cached != b.cached || a.banks != b.banks || a.hash != b.hash || a.facts != b.facts || a.scores != b.scores || !reflect.DeepEqual(a.readiness, b.readiness) {
		t.Fatal("worker final state diverged")
	}
	t.Logf("worker converged receipts=%d readiness=%d", len(records), len(a.readiness))
}

func drainStandDBT(t *testing.T, ctx context.Context, schema, tenant, secret string) {
	project, err := filepath.Abs("../../experiments/dbt_metrics")
	if err != nil {
		t.Fatal("worker project")
	}
	bin := filepath.Join(project, ".venv", "bin")
	dir := t.TempDir()
	statusCode := regexp.MustCompile(`^[a-z_]+$`)
	for i := 0; i < 16; i++ {
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "python"), "-B", filepath.Join(project, "scripts", "tenant_aggregate_worker.py"), "--once")
		cmd.Env = []string{
			"HOME=" + dir, "TMPDIR=" + dir, "PATH=" + bin + ":" + os.Getenv("PATH"), "DBT_SEND_ANONYMOUS_USAGE_STATS=false", "PYTHONDONTWRITEBYTECODE=1",
			"HEALTH_DBT_WORKER_ENABLED=true",
			"HEALTH_DBT_TENANT_ID=" + tenant,
			"HEALTH_DBT_TENANT_SCHEMA=" + schema,
			"HEALTH_DBT_TENANT_DSN_FILE=" + secret,
			"HEALTH_DBT_PARSE_CACHE_DIR=",
			"HEALTH_DBT_DEBOUNCE_QUIET_SECONDS=0",
		}
		out, err := cmd.Output()
		lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
		var msg struct{ Status string }
		if json.Unmarshal(lines[len(lines)-1], &msg) != nil || !statusCode.MatchString(msg.Status) {
			t.Fatal("worker invalid dbt status")
		}
		t.Logf("worker dbt %s", msg.Status)
		if err != nil {
			t.Fatal("worker dbt failed")
		}
		if msg.Status == "idle" {
			return
		}
	}
	t.Fatal("worker dbt never idle")
}
