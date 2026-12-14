//go:build stand

package handler

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/storage"
)

type standCut struct {
	Day   string
	At    time.Time
	Delay int
}

// A uniform arrival delay preserves receipt order. Instead of writing the
// stream three times, observe its prefixes at preparation minus each delay.
func TestStandArrival(t *testing.T) {
	var cfg struct {
		Socket, Start, End string
		Port               uint16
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
	_, db, pool := historyFixture(t, "arrival")
	t.Setenv("REPORT_TZ", "Europe/Belgrade")
	check := func(err error, stage string) {
		t.Helper()
		if err != nil {
			t.Fatalf("arrival %s failed (%T)", stage, err)
		}
	}
	rows, err := src.Query(ctx, `select epoch_id,start_date,end_date,kind,detected_by,confirmed from source_epochs where kind='source_epoch'`)
	check(err, "epochs")
	for rows.Next() {
		var id, start, kind, by string
		var end *string
		var confirmed bool
		check(rows.Scan(&id, &start, &end, &kind, &by, &confirmed), "epoch read")
		_, err = pool.Exec(ctx, `insert into source_epochs(epoch_id,start_date,end_date,kind,detected_by,confirmed,description) values($1,$2,$3,$4,$5,$6,'stand') on conflict(epoch_id) do nothing`, id, start, end, kind, by, confirmed)
		check(err, "epoch seed")
	}
	check(rows.Err(), "epochs end")
	rows.Close()
	rows, err = src.Query(ctx, `select distinct on(local_date) local_date,prepared_at from report_history where kind='morning' and not is_preview and local_date between $1 and $2 order by local_date,revision,prepared_at`, cfg.Start, cfg.End)
	check(err, "mornings")
	var cuts []standCut
	for rows.Next() {
		var day string
		var at time.Time
		check(rows.Scan(&day, &at), "morning")
		for _, delay := range []int{0, 24, 72} {
			cuts = append(cuts, standCut{day, at.Add(-time.Duration(delay) * time.Hour), delay})
		}
	}
	check(rows.Err(), "mornings end")
	rows.Close()
	slices.SortFunc(cuts, func(a, b standCut) int { return a.At.Compare(b.At) })
	if len(cuts) == 0 {
		t.Fatal("missing morning cutoffs")
	}
	for _, cut := range cuts {
		key := "report:morning:" + cut.Day
		token, ok, err := db.ReserveNotificationDelivery(ctx, key)
		check(err, "reserve")
		if ok != (cut.Delay == 72) {
			t.Fatal("delivery reservation mismatch")
		}
		if ok {
			check(db.CompleteNotificationDelivery(ctx, key, token, "sent", ""), "local completion")
		}
	}
	t.Logf("arrival simulated reservations=%d duplicates suppressed=%d", len(cuts)/3, len(cuts)*2/3)
	mornings := slices.Clone(cuts)
	observed := map[int]map[string]int{0: {}, 24: {}, 72: {}}
	observe := func(cut standCut) {
		scores, err := db.StandHistory(ctx, []string{cut.Day})
		check(err, "as-of")
		if score, ok := scores[cut.Day]; ok {
			observed[cut.Delay][cut.Day] = score
		}
	}
	// Removed auto-export samples remain in health_records. Fail closed if
	// this snapshot still uses any of them for a replayed channel.
	floor := addDays(cfg.Start, -34)
	var retired int
	check(src.QueryRow(ctx, `select count(*) from metric_points p join health_records r on r.id=p.health_record_id
	where left(date,10) between $1 and $2 and (metric_name like 'sleep_%' or metric_name in ('night_sleep_total','heart_rate','heart_rate_variability'))
	and automation_name in ('Health dash - Hourly','Health dash - Vitals')`, floor, cfg.End).Scan(&retired), "retired")
	if retired != 0 {
		t.Fatal("mixed auto-export history")
	}
	rows, err = src.Query(ctx, `select received_at,processing_kind,payload,content_type,coalesce(automation_aggregation,'') from health_records
	where processing_status='complete' and content_type not like 'apple-health-import%'
	and coalesce(automation_name,'') not in ('Health dash - Hourly','Health dash - Vitals')
	and received_at::date <= $1::text::date order by received_at,id`, cfg.End)
	check(err, "stream")
	var n, used, corrections, packages int
	type key struct{ metric, date, source string }
	seen := map[key]float64{}

	for rows.Next() {
		var at time.Time
		var kind, content, agg string
		var body []byte
		check(rows.Scan(&at, &kind, &body, &content, &agg), "read")
		for len(cuts) > 0 && cuts[0].At.Before(at) {
			observe(cuts[0])
			cuts = cuts[1:]
		}
		parsed, err := parseMetricPayload(body)
		check(err, "parser")
		n++
		var pts []storage.MetricPoint
		hasHRV := false
		for _, p := range filterPointsByKind(parsed.Points, kind) {
			if len(p.Date) < 10 || p.Date[:10] < floor || p.Date[:10] > cfg.End || !(p.MetricName == "heart_rate" || p.MetricName == "heart_rate_variability" || p.MetricName == "night_sleep_total" || strings.HasPrefix(p.MetricName, "sleep_")) {
				continue
			}
			k := key{p.MetricName, p.Date, p.Source}
			// Exact HR repeats cannot change the night median. HRV repeats
			// still matter because their measurement method can change.
			if prev, ok := seen[k]; ok {
				if prev != p.Qty {
					corrections++
				} else if p.MetricName == "heart_rate" {
					continue
				}
			}
			hasHRV = hasHRV || p.MetricName == "heart_rate_variability"
			seen[k] = p.Qty
			pts = append(pts, p)
		}
		inRange := func(d string) bool { return d >= floor && d <= cfg.End }
		var cov []storage.NightSleepCoverageCommitment
		for _, v := range parsed.NightSleepCoverage {
			if inRange(v.WakeDate) {
				cov = append(cov, v)
			}
		}
		if len(pts) == 0 && len(cov) == 0 && len(parsed.SleepPeriodCoverage) == 0 {
			continue
		}
		used++
		// HRV provenance is joined through the winning receipt. Keep
		// only the original HRV members in the disposable database.
		payloadText := "{}"
		if hasHRV {
			var wire struct {
				Data struct {
					Metrics []json.RawMessage `json:"metrics"`
				} `json:"data"`
			}
			check(json.Unmarshal(body, &wire), "members")
			var members []json.RawMessage
			for _, raw := range wire.Data.Metrics {
				var m struct{ Name string }
				check(json.Unmarshal(raw, &m), "member")
				if m.Name == "heart_rate_variability" {
					members = append(members, raw)
				}
			}
			wire.Data.Metrics = members
			buf, err := json.Marshal(wire)
			check(err, "provenance")
			payloadText = string(buf)
		}
		id, err := db.InsertRaw(storage.Record{ContentType: content, AutomationAggregation: agg, Payload: payloadText, PendingProcessing: true, ProcessingKind: kind})
		check(err, "receipt")
		_, err = pool.Exec(ctx, "update health_records set received_at=$1 where id=$2", at, id)
		check(err, "clock")
		_, _, err = db.InsertAcceptedPointsWithDates(id, pts, cov)
		check(err, "points")
		for _, v := range parsed.SleepPeriodCoverage {
			if !inRange(v.WakeDate) {
				continue
			}
			_, err = db.ApplyIngestSleepPeriodSnapshot(ctx, id, v, parsed.CompletedSleepEpisodes[v.WakeDate])
			check(err, "period")
			packages++
		}
	}
	check(rows.Err(), "stream end")
	rows.Close()
	for _, cut := range cuts {
		observe(cut)
	}
	var dates []string
	for d := cfg.Start; d <= cfg.End; d = addDays(d, 1) {
		dates = append(dates, d)
	}
	final, err := db.StandHistory(ctx, dates)
	check(err, "final")
	ref, err := storage.NewFromPool(src).StandHistory(ctx, dates)
	check(err, "reference")
	diff := func(a, b map[string]int) (paired, changed, lost, gained int) {
		for _, d := range dates {
			x, xok := a[d]
			y, yok := b[d]
			switch {
			case xok && yok:
				paired++
				if x != y {
					changed++
				}
			case xok:
				lost++
			case yok:
				gained++
			}
		}
		return
	}
	// A late recomputation must not reopen a completed delivery.
	checked := 0
	for _, cut := range mornings {
		if cut.Delay != 0 {
			continue
		}
		_, ok, err := db.ReserveNotificationDelivery(ctx, "report:morning:"+cut.Day)
		check(err, "post-replay reservation")
		if ok {
			t.Fatal("arrival reopened completed delivery")
		}
		checked++
	}
	t.Logf("arrival post-replay duplicates suppressed=%d", checked)
	paired, changed, lost, gained := diff(ref, final)
	t.Logf("arrival records=%d relevant=%d correctedPoints=%d periods=%d finalPaired=%d changed=%d lost=%d gained=%d", n, used, corrections, packages, paired, changed, lost, gained)
	for _, delay := range []int{24, 72} {
		p, c, l, g := diff(observed[0], observed[delay])
		t.Logf("arrival delay=%dh paired=%d changed=%d lost=%d gained=%d", delay, p, c, l, g)
	}
	if changed+lost+gained != 0 || paired == 0 {
		t.Error("arrival parity incomplete")
	}
}
