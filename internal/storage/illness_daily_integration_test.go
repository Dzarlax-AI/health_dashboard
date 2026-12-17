package storage

import (
	"context"
	"testing"
)

func illnessRow(t *testing.T, db *DB, date string) (confidence string, ok bool) {
	t.Helper()
	err := db.pool.QueryRow(context.Background(), `select confidence from grid_daily_illness where date = $1`, date).Scan(&confidence)
	if err != nil {
		if err.Error() == "no rows in result set" {
			return "", false
		}
		t.Fatal(err)
	}
	return confidence, true
}

func TestRefreshIllnessDaysAndHistoryCap(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	d := func(back int) string { return gridDay(today, back) }
	for i := 0; i <= 6; i++ {
		gridDaily(t, db, d(i), 50, nil, nil, nil, nil)
		gridMorning(t, db, d(i), 95, nil)
	}
	// d(5) has a settled row of the current rule (computed 4 days after the day):
	// it stays. d(1) has a provisional row (computed on the day): it is redone.
	gridExec(t, db, `insert into grid_daily_illness values ($1,'high','mixed','{}'::jsonb,$2,($1::date + 4)::timestamp at time zone 'UTC')`, d(5), IllnessDailyRuleVersion)
	gridExec(t, db, `insert into grid_daily_illness values ($1,'high','mixed','{}'::jsonb,$2,now())`, d(1), IllnessDailyRuleVersion)
	// d(6): an older rule is redone even when settled.
	gridExec(t, db, `insert into grid_daily_illness values ($1,'high','mixed','{}'::jsonb,0,($1::date + 4)::timestamp at time zone 'UTC')`, d(6))

	n, err := db.RefreshIllnessDays(ctx, d(6), d(0), 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 { // d(1)..d(4) and d(6); not d(5), not today
		t.Fatalf("written = %d, want 5", n)
	}
	if _, ok := illnessRow(t, db, d(0)); ok {
		t.Fatal("today must not be stored")
	}
	for _, back := range []int{1, 2, 3, 4, 6} {
		if c, ok := illnessRow(t, db, d(back)); !ok || c != "none" {
			t.Fatalf("d(%d) = %q %v, want none", back, c, ok)
		}
	}
	if c, _ := illnessRow(t, db, d(5)); c != "high" {
		t.Fatalf("settled row was recomputed: %q", c)
	}
	// A limit takes the newest days first; nothing is left to do now except the
	// provisional rows, which are recomputed again.
	gridExec(t, db, `delete from grid_daily_illness where date in ($1, $2)`, d(3), d(4))
	if n, err := db.RefreshIllnessDays(ctx, d(6), d(0), 1); err != nil || n != 1 {
		t.Fatalf("limited refresh = %d, %v", n, err)
	}

	// History: the stored high signal of d(5) caps that day's stored verdict
	// (grid rule 5) to rest; a day stored as none keeps the plain grid verdict.
	if err := db.rebuildGridVerdict(ctx, d(6), d(0)); err != nil {
		t.Fatal(err)
	}
	verdicts, err := db.energyHistoryVerdicts(ctx, d(6), d(0))
	if err != nil {
		t.Fatal(err)
	}
	if verdicts[d(5)] != "rest" {
		t.Fatalf("d(5) verdict = %q, want rest (%v)", verdicts[d(5)], verdicts)
	}
	if verdicts[d(2)] == "rest" || verdicts[d(2)] == "" {
		t.Fatalf("d(2) verdict = %q, want an uncapped grid verdict", verdicts[d(2)])
	}

	// A rebuilt day (corrected or late history) is recomputed by the grid pass
	// (rule 4) from the evidence as it is now: the stale settled "high" goes.
	if err := db.rebuildGridRange(ctx, d(5), d(5)); err != nil {
		t.Fatal(err)
	}
	if c, ok := illnessRow(t, db, d(5)); !ok || c != "none" {
		t.Fatalf("a rebuilt day must be recomputed: %q %v", c, ok)
	}
	if c, ok := illnessRow(t, db, d(6)); !ok || c != "none" {
		t.Fatalf("a day outside the rebuilt range keeps its row: %q %v", c, ok)
	}
}
