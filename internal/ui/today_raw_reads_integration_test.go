package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// rawReadTracer records every query over the raw tables with the Go functions
// that issued it.
type rawReadTracer struct {
	mu    sync.Mutex
	total int
	reads []rawRead
}

// rawRead is one query over a raw table and its Go callers, innermost first.
type rawRead struct {
	sql   string
	stack []string
}

var rawTables = regexp.MustCompile(`\b(metric_points|hourly_metrics|minute_metrics)\b`)

func (r *rawReadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total++
	if !rawTables.MatchString(d.SQL) {
		return ctx
	}
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var stack []string
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, "health-receiver/") && !strings.Contains(f.Function, "rawReadTracer") {
			stack = append(stack, f.Function[strings.LastIndex(f.Function, ".")+1:])
		}
		if !more {
			break
		}
	}
	if len(stack) > 0 {
		r.reads = append(r.reads, rawRead{d.SQL, stack})
	}
	return ctx
}

func (r *rawReadTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The whole Today screen is assembled from rows the grid pass stored. The raw
// tables are read only for what is not a computed value: whether newer data has
// arrived and how long each device has been silent. A new reader of raw points
// on this screen fails here.
func TestTodayReadsStoredRowsOnly(t *testing.T) {
	// Each exception names a fragment its query must contain, so a second raw
	// query in the same function is not covered by it.
	const newestDate = "order by substring(hour,1,10) desc limit 1"
	allowed := map[string]string{
		"briefingFlightKey":         newestDate,               // cache key
		"getHealthBriefingOpts":     newestDate,               // date of the briefing
		"DataFreshnessContext":      "with seen as",           // silence of the sleep source, watch and phone
		"GetTypicalWakeTimeContext": "as wake_hhmm",           // fallback of a profile without stored wake times
		"todayObservations":         "grid_hourly_measured g", // grid hours; hourly_metrics for a date without them
		"OxygenDay":                 "oxygen_samples AS",      // today's own SpO2 readings with their time of day
	}
	f := screenReadsFixture(t)
	ctx := t.Context()
	today := time.Now().UTC()
	from, to := today.AddDate(0, 0, -44).Format(time.DateOnly), today.Format(time.DateOnly)
	if _, err := f.admin.Exec(ctx, `with rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select m.metric, (d::date + m.day)::text||' '||m.clock||' +0000','Apple Watch',m.units,m.qty,'live','ok',rec.id
		from generate_series($1::date,$2::date,interval '1 day') d cross join rec cross join (values
			('respiratory_rate',0,'01:00:00','count/min',14.5),('respiratory_rate',0,'03:00:00','count/min',15.1),
			('blood_oxygen_saturation',0,'02:00:00','%',96.0),('wrist_temperature',0,'00:30:00','degC',35.5),
			('sleep_core',-1,'23:00:00','hr',3.5),('sleep_deep',0,'02:30:00','hr',1.5),('sleep_rem',0,'04:00:00','hr',2.0)) m(metric,day,clock,units,qty)`, from, to); err != nil {
		t.Fatal(err)
	}
	// The callback stands in for the coordinator: every phase has just run over
	// the whole history, so the journalled dates are done.
	finish := func([]string) error {
		state, err := f.db.LoadCacheMaintenance(ctx)
		if err != nil {
			return err
		}
		return f.db.CompleteCacheDirty(ctx, state.Dirty)
	}
	if err := f.db.RunCacheMaintenance(ctx, "UTC", finish); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SaveSettings(map[string]string{screenFlag("today"): "true"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("READINESS_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	tracer := &rawReadTracer{}
	cfg.ConnConfig.RuntimeParams["search_path"] = f.schema
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	mgr := &tenants.Manager{}
	if err := mgr.SetLegacyMode(storage.NewFromPool(pool), "trace", ""); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	New(mgr, nil, false).Register(mux)
	for _, path := range []string{
		"/api/today-insights?lang=en&include_today=catalog7", "/api/screens/today?lang=en&catalog=7",
		"/api/health-briefing?lang=en", "/api/monitor-series?key=respiratory_rate", "/api/monitor-series?key=wrist_temp",
	} {
		tracer.mu.Lock()
		tracer.total, tracer.reads = 0, nil
		tracer.mu.Unlock()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-API-Key", "trace")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", path, w.Code, w.Body.String())
		}
		tracer.mu.Lock()
		if tracer.total == 0 {
			t.Errorf("%s: nothing traced", path)
		}
		for _, read := range tracer.reads {
			fragment := allowed[read.stack[0]]
			if fragment == "" || !strings.Contains(strings.ToLower(read.sql), fragment) {
				t.Errorf("%s reads raw tables: %s\n%.300s", path, strings.Join(read.stack, " < "), read.sql)
			}
		}
		tracer.mu.Unlock()
	}
}
