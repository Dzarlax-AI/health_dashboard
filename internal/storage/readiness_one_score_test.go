package storage

import (
	"testing"

	"health-receiver/internal/health"
)

// The history, the day context and the latest value give the score Today shows, caps
// included. daily_scores keeps the score before the caps, which no reader may return.
func TestReadinessReadersGiveTheDisplayedScore(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	today := db.Today()
	capped, unscored, empty := subtractDays(today, 1), subtractDays(today, 2), subtractDays(today, 3)
	for _, date := range []string{capped, unscored} {
		gridExec(t, db, `insert into daily_scores (date,readiness,score_version) values ($1,90,$2)`, date, ScoreVersion)
	}
	const row = `insert into grid_daily_readiness (date,raw_score,display_score,status,confidence,cap_reason,components,receipt,formula_version,rule_version,provisional,computed_at)
		values ($1,$2,$3,'ok','high','',$4,'{}',9,1,false,now())`
	gridExec(t, db, row, capped, 90, 65, []string{"hrv", "sleep"})
	gridExec(t, db, row, unscored, nil, nil, []string{"sleep"})
	gridExec(t, db, row, empty, nil, nil, []string{})

	pts, _, err := db.readinessHistoryWithNoScore(ctx, 30)
	if err != nil || len(pts) != 2 || !pts[0].NoScore || pts[0].Date != unscored || pts[1].Date != capped || pts[1].Score != 65 {
		t.Fatalf("history = %+v, %v", pts, err)
	}
	served, err := db.GetReadinessHistoryContext(ctx, 30)
	if err != nil || len(served) != 1 || served[0].Score != 65 {
		t.Fatalf("served history = %+v, %v", served, err)
	}
	resp := &health.BriefingResponse{Today: today}
	db.AttachLatestValues(ctx, resp)
	if resp.ReadinessLatest == nil || resp.ReadinessLatest.Value != 65 || resp.ReadinessLatest.Date != capped {
		t.Fatalf("latest = %+v", resp.ReadinessLatest)
	}
}

// Without a norm of their own yet a person sees the load of a short history (load_f4),
// on Today as on the Energy screen.
func TestLatestLoadFallsBackToTheShortHistoryLoad(t *testing.T) {
	db, done := testDB(t)
	defer done()
	gridExec(t, db, `insert into grid_daily_composites (date,load_pct,load_f4,computed_at) values ('2026-03-01',120,100,now()),('2026-03-02',null,40,now())`)
	got, err := db.latestLoadValue(t.Context(), "2026-03-02")
	if err != nil || got == nil || got.Date != "2026-03-02" || got.Value != 40 {
		t.Fatalf("latest load = %+v, %v", got, err)
	}
}
