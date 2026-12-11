package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type briefingNightQueryCounter struct {
	storagePool
	shared, direct atomic.Int32
}

func (counter *briefingNightQueryCounter) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	switch query {
	case briefingNightsSQL:
		counter.shared.Add(1)
	case readinessNightsSQL:
		counter.direct.Add(1)
	}
	return counter.storagePool.Query(ctx, query, args...)
}

func TestHealthBriefingNightMemoJSONParity(t *testing.T) {
	fixture, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	seedV5Fixture(t, fixture, v5Last, 61, 11)
	if _, err := fixture.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val)
		VALUES ('step_count',$1,'synthetic',10,1,10,10)`, v5Last+" 08"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `UPDATE daily_scores SET readiness=60,score_version=$1`, ScoreVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, readinessExplanationSetting); err != nil {
		t.Fatal(err)
	}

	counter := &briefingNightQueryCounter{storagePool: fixture.pool}
	db := &DB{pool: counter}
	reference, err := db.healthBriefingWithoutLatest(ctx, "en")
	if err != nil {
		t.Fatal(err)
	}
	db.AttachLatestValues(ctx, reference)
	if reference.Date != v5Last || reference.LatestNightHR == nil || reference.LatestNightHRV == nil ||
		reference.IllnessSuspicion == nil || reference.ReadinessExplanation == nil {
		t.Fatal("fixture must exercise daily night values, illness and readiness explanation")
	}
	if counter.direct.Load() < 3 || counter.shared.Load() != 0 {
		t.Fatalf("reference query counts: shared=%d direct=%d", counter.shared.Load(), counter.direct.Load())
	}
	want, err := json.Marshal(reference)
	if err != nil {
		t.Fatal(err)
	}
	counter.direct.Store(0)
	for request := int32(1); request <= 2; request++ {
		got, err := db.GetHealthBriefingContext(ctx, "en")
		if err != nil {
			t.Fatal(err)
		}
		if got.ReadinessExplanation == nil {
			t.Fatal("memoized briefing lost its explanation")
		}
		// AsOf records the instant the response was built, independently of its inputs.
		if _, err := time.Parse(time.RFC3339, got.ReadinessExplanation.AsOf); err != nil {
			t.Fatal(err)
		}
		got.ReadinessExplanation.AsOf = reference.ReadinessExplanation.AsOf
		body, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(body, want) {
			t.Fatalf("memoized briefing differs from reference:\n%s\n%s", body, want)
		}
		if counter.shared.Load() != request || counter.direct.Load() != 0 {
			t.Fatalf("after request %d: shared=%d direct=%d", request, counter.shared.Load(), counter.direct.Load())
		}
	}
}

func TestBriefingNightMemoMatchesOriginalStageBoundsUnderGermanDateStyle(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	seedV5Fixture(t, db, v5Last, 61, 11)
	firstIllnessDay := subtractDays(v5Last, illnessNightSeriesLookbackDays)
	if _, err := db.pool.Exec(ctx, `UPDATE completed_sleep_episode
		SET start_at=(wake_date || ' 00:01:00+00')::timestamptz WHERE wake_date=$1`, firstIllnessDay); err != nil {
		t.Fatal(err)
	}
	id := insertTestRawRecord(t, db, "night-memo-stage-boundary")
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,date,source,units,qty,origin,quality)
		VALUES($1,'sleep_awake',$2,'Apple Watch','hr',23,'live','ok')`,
		id, subtractDays(firstIllnessDay, 2)+" 22:25:00 -0400"); err != nil {
		t.Fatal(err)
	}
	wide, err := db.readinessNights(ctx, subtractDays(v5Last, 60), v5Last)
	if err != nil {
		t.Fatal(err)
	}
	// Pin the memo query to this session. Direct reference reads use the fixture's default DateStyle.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL DateStyle = 'German, DMY'"); err != nil {
		t.Fatal(err)
	}
	germanDB := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	memoCtx := withBriefingNightMemo(ctx)
	bindBriefingNightMemo(memoCtx, germanDB, v5Last)
	for _, bounds := range [][2]string{
		{firstIllnessDay, v5Last},
		{subtractDays(v5Last, 29), v5Last},
		{subtractDays(v5Last, 60), subtractDays(v5Last, 1)},
		{subtractDays(v5Last, 60), v5Last},
	} {
		reference, err := db.readinessNights(ctx, bounds[0], bounds[1])
		if err != nil {
			t.Fatal(err)
		}
		if bounds[0] == firstIllnessDay && reflect.DeepEqual(wide[firstIllnessDay], reference[firstIllnessDay]) {
			t.Fatal("fixture did not distinguish wide from narrow stage bounds")
		}
		if bounds[1] == v5Last && (reference[v5Last] == nil || reference[v5Last].HRV == nil) {
			t.Fatal("fixture must supply HRV on the last night")
		}
		got, err := germanDB.readinessNights(memoCtx, bounds[0], bounds[1])
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, reference) {
			t.Fatalf("night values differ for %v", bounds)
		}
	}
}
