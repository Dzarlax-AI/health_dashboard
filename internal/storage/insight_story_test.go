package storage

import (
	"testing"

	"health-receiver/internal/health"
)

func TestInsightStoryHistory(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	if err := db.EnsureDailyInsightNarrativeSlotsTableContext(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := db.pool.Exec(ctx, `insert into daily_insight_narrative_slots
 (date,lang,slot,material_input_hash,provider_fingerprint,narrative_input_hash,narrative,generation_state,updated_at)
 select day,'ru','overall','m','p','m','{"insight":{"text":"Старый заголовок","fact_ids":["today_load"]}}',state,ts::timestamptz
 from (values ('2026-12-01','ready','2026-12-01'),('2026-12-02','failed','2026-12-02'),
 ('2026-12-03','ready','2026-12-10'),('2026-08-01','ready','2026-08-01'),('2026-12-09','ready','2026-12-09')) v(day,state,ts)`)
	if err != nil {
		t.Fatal(err)
	}
	input := health.AIInsightInput{Date: "2026-12-08", Slot: "overall", Locale: "ru", Facts: []health.DailyInsightNarrativeFact{{ID: "today_load", Statement: "Пик утром.", Fresh: true}}}
	if err = db.PrepareInsightStory(ctx, &input); err != nil {
		t.Fatal(err)
	}
	if len(input.PreviousHeadlines) != 1 || input.PreviousHeadlines[0] != "7 дн. назад — Старый заголовок" || input.Story.Theme != "activity" {
		t.Fatalf("%+v %v", input.Story, input.PreviousHeadlines)
	}
	input.Facts = nil
	if err = db.PrepareInsightStory(ctx, &input); err != nil || len(input.Story.IDs) != 0 {
		t.Fatal(err, input.Story)
	}
}

func TestInsightStoryIsolatedMemory(t *testing.T) {
	ctx := t.Context()
	a, closeA := testIsolatedReadinessDB(t)
	defer closeA()
	b, closeB := testIsolatedReadinessDB(t)
	defer closeB()
	for _, db := range []*DB{a, b} {
		if err := db.EnsureDailyInsightNarrativeSlotsTableContext(ctx); err != nil {
			t.Fatal(err)
		}
		_, err := db.pool.Exec(ctx, `
 create table if not exists sleep_goal(effective_date text,goal_hours float8,updated_at timestamptz);
 create table if not exists workouts(name text,start_time timestamptz,end_time timestamptz,duration_sec int,external_id text);`)
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := a.pool.Exec(ctx, `insert into workouts(external_id,name,start_time,end_time,duration_sec)
 select i::text,sport,ts,ts+interval '1 hour',3600 from
 (select i,case when i<4 then 'Tennis' else 'Walking' end sport,
 '2026-12-14 12:00+00'::timestamptz-(i%4)*interval '7 days' ts from generate_series(1,6) i) w;
 insert into sleep_goal(effective_date,goal_hours,updated_at)
 values ('2026-11-01',8,'2026-11-01'),('2026-12-01',7,'2026-12-15')`)
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []*DB{a, b} {
		in := health.AIInsightInput{Date: "2026-12-14", Locale: "ru", Slot: "overall"}
		if err := db.PrepareInsightStory(ctx, &in); err != nil {
			t.Fatal(err)
		}
		m := in.Story.Memory
		if db == a && (len(m) != 2 || m[0] != "Цель сна с 2026-11-01 — 8 ч" || m[1] != "Теннис · за предыдущие 90 дней записано тренировочных дней — 3") {
			t.Fatal(m)
		}
		if db == b && len(m) != 0 {
			t.Fatal("cross-profile history")
		}
	}
}

func TestInsightStoryPriorSelection(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	if err := db.EnsureDailyInsightNarrativeSlotsTableContext(ctx); err != nil {
		t.Fatal(err)
	}
	gap := 12.
	in := health.AIInsightInput{Date: "2026-11-26", Slot: "overall", Locale: "ru", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Fresh: true, Statement: "load"},
		{ID: "today_steps", Fresh: true, Statement: "steps"},
		{ID: "energy_same_hour", StoryGap: &gap, Fresh: true, Statement: "same hour"},
		{ID: "energy_authoritative_state", Fresh: true, Statement: "energy"},
	}}
	prior := []acceptedStory{{"2026-11-27", "Future", []string{"energy_same_hour"}, ""}, {"2026-11-26", "Current", []string{"energy_same_hour"}, ""}}
	check := func(theme string, n int) {
		t.Helper()
		if err := db.prepareInsightStory(ctx, &in, prior); err != nil {
			t.Fatal(err)
		}
		if in.Story.Theme != theme || len(in.PreviousHeadlines) != n {
			t.Fatal(in.Story, in.PreviousHeadlines)
		}
	}
	check("energy", 0)
	prior = append(prior, acceptedStory{"2026-11-25", "Yesterday", []string{"today_energy_path", "energy_same_hour"}, ""})
	check("activity", 1)
	in.PreviousCard = &health.PreviousCard{Date: in.Date, Updated: []string{"energy_same_hour"}}
	check("energy", 1)
}
