package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAIInsightBackgroundRejectsWritableReplay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if _, err := db.NewDiaryReplay(context.Background(), "2026-01-01"); err == nil || db.dailyInsightNowFn != nil {
		t.Fatal("replay must not change a live clock or accept a writable source")
	}
}

func TestAIInsightBackgroundDiaryReplayClock(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "Europe/Belgrade"}); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDailyInsightNarrativeSlotsTableContext(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `insert into daily_insight_narrative_slots(date,lang,slot,material_input_hash,provider_fingerprint,narrative_input_hash,narrative,generation_state,updated_at)
 select d,'ru','overall','h','x','h',jsonb_build_object('insight',jsonb_build_object('text',msg)),state,ts::timestamptz
 from (values ('2025-03-29','Вчерашняя прогулка.','ready','2025-03-29 20:00Z'),('2025-03-28','Поздняя правка.','ready','2025-03-29 23:00Z'),
 ('2025-03-27','Отклонено.','failed','2025-03-27 09:00Z'),('2025-03-26','Привет Алексей!','ready','2025-03-26 09:00Z')) as v(d,msg,state,ts)`); err != nil {
		t.Fatal(err)
	}
	cfg := db.pool.(*pgxpool.Pool).Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	source := NewFromPool(pool)
	defer source.Close()
	if _, err := source.NewDiaryReplay(ctx, "2999-01-01"); err == nil {
		t.Fatal("accepted future date")
	}
	replay, err := source.NewDiaryReplay(ctx, "2025-03-30")
	if err != nil {
		t.Fatal(err)
	}
	if source.dailyInsightNowFn != nil || replay.dailyInsightNow().Format(time.RFC3339) != "2025-03-30T23:59:59+02:00" {
		t.Fatal("incorrect replay clock")
	}
	archive, e := replay.DiaryArchive(ctx)
	if e != nil || len(archive) != 1 || archive[0] != "1 дн. назад — Вчерашняя прогулка." {
		t.Fatal("archive did not isolate dates and accepted text", e, len(archive))
	}
	snap, err := replay.BuildDiaryReplay(ctx, "ru")
	if err != nil || snap == nil || snap.Date != "2025-03-30" || snap.DayPart != "evening" {
		t.Fatalf("invalid replay: %v", err)
	}
	replay.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}
