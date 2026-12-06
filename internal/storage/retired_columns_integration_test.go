package storage

import "testing"

func TestMigrateSchemaContractDropsRetiredTelegramColumns(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()

	// Recreate the v27 state: Telegram-only columns present and populated.
	legacy := `
		ALTER TABLE subjective_checkins ADD COLUMN prompt_message_id BIGINT;
		ALTER TABLE derived_metric_feedback ADD COLUMN prompt_message_id BIGINT;
		ALTER TABLE context_prompt_interactions ADD COLUMN prompt_message_id BIGINT;
		ALTER TABLE report_history ADD COLUMN rich_body TEXT NOT NULL DEFAULT '';
		ALTER TABLE report_history ALTER COLUMN rich_body DROP DEFAULT;
		INSERT INTO subjective_checkins (date, source, status, answer, prompt_message_id, prompted_at, expires_at)
			VALUES ('2026-01-02', 'telegram', 'answered', 'ok', 101, now(), now() + interval '1 hour');
		INSERT INTO derived_metric_feedback (metric_name, metric_date, channel, proposed_value, prompt_message_id, prompted_at)
			VALUES ('wake_time', '2026-01-02', 'telegram', '"x"', 102, now());
		INSERT INTO context_prompt_interactions (prompt_id, signal_date, prompt_local_date, detected_reason, detector_version, status, prompt_message_id, expires_at)
			VALUES (gen_random_uuid(), '2026-01-02', '2026-01-02', 'low_sleep', 'v', 'prompted', 103, now() + interval '1 hour');
		INSERT INTO report_history (id, delivery_key, revision, kind, format_revision, local_date, timezone, language, prepared_at, is_preview, plain_body, rich_body, decision_id, context, ai_metadata, fallback_reason)
			VALUES (gen_random_uuid(), 'report:morning:2026-01-02', 1, 'morning', 'v1', '2026-01-02', 'UTC', 'en', now(), false, 'plain text', '<b>rich</b>', 'd', '{}', '{}', '')`
	if _, err := db.pool.Exec(ctx, legacy); err != nil {
		t.Fatalf("create v27 fixture: %v", err)
	}

	countColumns := func() int {
		var n int
		if err := db.pool.QueryRow(ctx, `
			SELECT count(*) FROM information_schema.columns
			 WHERE table_schema = current_schema()
			   AND ((table_name IN ('subjective_checkins','derived_metric_feedback','context_prompt_interactions') AND column_name = 'prompt_message_id')
			     OR (table_name = 'report_history' AND column_name = 'rich_body'))`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := countColumns(); got != len(retiredContractColumns) {
		t.Fatalf("fixture has %d retired columns, want %d", got, len(retiredContractColumns))
	}
	// The runtime gate must not drop anything, but must keep v27 writable:
	// rich_body is NOT NULL without default there and inserts no longer set it.
	if err := db.EnsureSchemaContractContext(ctx); err != nil {
		t.Fatalf("runtime gate on v27 schema: %v", err)
	}
	if err := db.EnsureSchemaContractContext(ctx); err != nil {
		t.Fatalf("runtime gate rerun: %v", err)
	}
	key := "report:morning:2026-01-03"
	report := &ReportHistory{DeliveryKey: &key, Kind: "morning", LocalDate: "2026-01-03", Timezone: "UTC",
		Language: "en", PlainBody: "after runtime ensure", DecisionID: "d",
		Context: []byte(`{}`), AIMetadata: []byte(`{}`)}
	if _, reserved, err := db.ReserveArchivedReport(ctx, report); err != nil || !reserved {
		t.Fatalf("report insert on v27 schema after runtime ensure: reserved=%v err=%v", reserved, err)
	}
	if got := countColumns(); got != len(retiredContractColumns) {
		t.Fatalf("runtime gate changed retired columns: %d remain", got)
	}

	for run := 1; run <= 2; run++ {
		if err := db.MigrateSchemaContractContext(ctx); err != nil {
			t.Fatalf("migrate run %d: %v", run, err)
		}
		if got := countColumns(); got != 0 {
			t.Fatalf("run %d: %d retired columns remain", run, got)
		}
	}

	var answer, plain string
	var feedbackRows, promptRows int
	if err := db.pool.QueryRow(ctx, `SELECT answer FROM subjective_checkins WHERE date='2026-01-02' AND source='telegram'`).Scan(&answer); err != nil || answer != "ok" {
		t.Fatalf("subjective_checkins data lost: %q %v", answer, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT plain_body FROM report_history WHERE delivery_key='report:morning:2026-01-02'`).Scan(&plain); err != nil || plain != "plain text" {
		t.Fatalf("report_history data lost: %q %v", plain, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM derived_metric_feedback WHERE channel='telegram'`).Scan(&feedbackRows); err != nil || feedbackRows != 1 {
		t.Fatalf("derived_metric_feedback rows = %d, %v", feedbackRows, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM context_prompt_interactions WHERE status='prompted'`).Scan(&promptRows); err != nil || promptRows != 1 {
		t.Fatalf("context_prompt_interactions rows = %d, %v", promptRows, err)
	}
	if err := db.VerifySchemaContractContext(ctx); err != nil {
		t.Fatalf("verify after migration: %v", err)
	}
	if err := db.EnsureSchemaContractContext(ctx); err != nil {
		t.Fatalf("runtime gate after migration: %v", err)
	}
}

func TestLegacyRelaxRetiredColumnsKeepsV27Writable(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()

	if _, err := db.pool.Exec(ctx, `
		ALTER TABLE report_history ADD COLUMN rich_body TEXT NOT NULL DEFAULT '';
		ALTER TABLE report_history ALTER COLUMN rich_body DROP DEFAULT`); err != nil {
		t.Fatalf("create v27 rich_body: %v", err)
	}
	// The legacy single-user startup path runs only individual Ensure methods
	// plus this hook; it must be enough for report inserts to succeed.
	for run := 1; run <= 2; run++ {
		if err := db.RelaxRetiredColumns(); err != nil {
			t.Fatalf("relax run %d: %v", run, err)
		}
	}
	key := "report:morning:2026-01-04"
	report := &ReportHistory{DeliveryKey: &key, Kind: "morning", LocalDate: "2026-01-04", Timezone: "UTC",
		Language: "en", PlainBody: "legacy path", DecisionID: "d",
		Context: []byte(`{}`), AIMetadata: []byte(`{}`)}
	if _, reserved, err := db.ReserveArchivedReport(ctx, report); err != nil || !reserved {
		t.Fatalf("report insert after legacy relax: reserved=%v err=%v", reserved, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'report_history' AND column_name = 'rich_body'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("legacy relax must not drop rich_body; columns=%d", n)
	}
}
