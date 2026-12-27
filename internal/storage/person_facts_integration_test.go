package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"health-receiver/internal/conclusion"
)

func TestPersonFactsColdWindowAndPause(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := t.Context()
	yesterday, tomorrow := gridDay(today, 1), gridDay(today, -1)
	gridExec(t, db, `insert into grid_daily_readiness
		(date,display_score,status,confidence,cap_reason,receipt,formula_version,rule_version,provisional,computed_at)
		select d,70,'ok','high','','{}',8,1,false,now() from unnest($1::text[]) d`, []string{yesterday, today, tomorrow})
	one := 1
	for _, code := range []string{"cold", "back", "arm", "leg"} {
		if err := db.AddPersonFact(ctx, code, &one); err != nil {
			t.Fatal(err)
		}
	}
	kinds := func() string {
		t.Helper()
		now, _ := time.Parse(isoDate, tomorrow)
		var result string
		err := db.pool.QueryRow(ctx, `select string_agg(kind,',' order by date) from (`+db.gridConclusionSQL(yesterday, tomorrow, now.Add(12*time.Hour), true)+`) c where local_hour=10`).Scan(&result)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := kinds(); got != "learning,unwell,learning" {
		t.Fatal(got)
	}
	gridExec(t, db, `insert into grid_daily_illness(date,confidence,suspicion,rule_version,computed_at) values($1,'high','{}',1,now())`, today)
	if got := kinds(); got != "learning,pause,learning" {
		t.Fatal(got)
	}
	gridExec(t, db, `delete from grid_daily_illness where date=$1`, today)
	// A renewed cold keeps the days it already covered, but not the rest of the old term.
	gridExec(t, db, `update person_facts set starts_on=$1, expires_on=$2 where code='cold'`, yesterday, tomorrow)
	if err := db.AddPersonFact(ctx, "cold", &one); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); got != "unwell,unwell,learning" {
		t.Fatal(got)
	}
	gridExec(t, db, `update person_facts set status='forgotten', ended_at=now() where code='cold'`)
	if got := kinds(); got != "learning,learning,learning" {
		t.Fatal(got)
	}
}

func TestPersonFactReplacementExpiryAndForgetting(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := t.Context()
	tellConclusion(t, db, today, 1, "room", "first")
	now, _ := time.Parse(isoDate, today)
	hash := func(word string) string {
		t.Helper()
		c, err := db.DayConclusionForDate(ctx, today)
		if err != nil || c == nil {
			t.Fatal(c, err)
		}
		f := c.facts("en", now)
		b, _ := conclusion.BriefFor(f, "en", "")
		p, _ := conclusion.Ready(f, "en")
		if b.Restricted != (word != "") || !strings.Contains(b.Action, word) || !strings.Contains(p.Text, word) {
			t.Fatalf("wanted %q: %+v %+v", word, b, p)
		}
		h, _ := conclusionWordingHash(f, "en")
		return h
	}
	list := func(n int) []PersonFact {
		t.Helper()
		facts, err := db.PersonFacts(ctx, today, "ru")
		if err != nil || len(facts) != n {
			t.Fatalf("got %+v %v", facts, err)
		}
		return facts
	}
	plain := hash("")
	for range 2 {
		if err := db.AddPersonFact(ctx, "leg", nil); err != nil {
			t.Fatal(err)
		}
	}
	leg := list(1)[0]
	if leg.Label != "Беречь ногу" || leg.ExpiresOn == nil || *leg.ExpiresOn != gridDay(today, -27) || hash("your leg") == plain {
		t.Fatal(leg)
	}
	var replaced int
	if err := db.pool.QueryRow(ctx, `select count(*) from person_facts where status='replaced' and ended_at is not null`).Scan(&replaced); err != nil || replaced != 1 {
		t.Fatal(replaced, err)
	}
	if err := db.ForgetPersonFact(ctx, uuid.MustParse(leg.ID)); err != nil {
		t.Fatal(err)
	}
	list(0)
	if hash("") != plain {
		t.Fatal("forgotten fact still in wording")
	}
	if err := db.AddPersonFact(ctx, "arm", nil); err != nil {
		t.Fatal(err)
	}
	hash("your arm")
	gridExec(t, db, `update person_facts set starts_on=$1::text::date-2,expires_on=$1::text::date-1 where code='arm'`, today)
	list(0)
	if hash("") != plain {
		t.Fatal("expired fact still in wording")
	}
	dirty, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil || len(dirty) != 1 || dirty[today] == 0 {
		t.Fatal(dirty, err)
	}
}

func TestPersonFactPromptRetryAndRenewal(t *testing.T) {
	db := setupStage3DB(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if err := db.SaveSettings(map[string]string{SettingProactiveContextPrompts: "true", SettingAPNSPushEnabled: "false", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	ask := func(choice string) {
		t.Helper()
		if created, err := db.PublishPersonFactPrompt(ctx, now); err != nil || !created {
			t.Fatal(created, err)
		}
		questions, err := db.ListPendingInboxPrompts(ctx, now.Format(isoDate), now, InboxContractV2)
		if err != nil || len(questions) != 1 {
			t.Fatal(questions, err)
		}
		for _, status := range []string{CheckinAnswerStatusSaved, CheckinAnswerStatusAlreadyAnswered} {
			res, err := db.AnswerContextPromptByInboxID(ctx, questions[0].ID, CheckinChannelIOSApp, choice, now)
			if err != nil || res.Status != status {
				t.Fatal(res, err)
			}
		}
	}
	if created, err := db.PublishPersonFactPrompt(ctx, now.Add(-6*time.Hour)); err != nil || created {
		t.Fatal("question outside prompt hours", err)
	}
	ask("cold")
	var count int
	if err := db.pool.QueryRow(ctx, `select count(*) from person_facts where source='inbox'`).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if created, err := db.PublishPersonFactPrompt(ctx, now.AddDate(0, 0, 1)); err != nil || created {
		t.Fatal("repeated question", err)
	}
	now = now.AddDate(0, 0, 6)
	ask("yes")
	facts, err := db.PersonFacts(ctx, now.Format(isoDate), "en")
	if err != nil || len(facts) != 1 || facts[0].ExpiresOn == nil || *facts[0].ExpiresOn != now.AddDate(0, 0, 7).Format(isoDate) {
		t.Fatal("renewal must add seven days", facts, err)
	}
	now = now.AddDate(0, 0, 7)
	ask("no")
	if facts, err := db.PersonFacts(ctx, now.Format(isoDate), "en"); err != nil || len(facts) != 0 {
		t.Fatal(facts, err)
	}
	// A fact forgotten in settings ends its open question, whatever the answer.
	for i, choice := range []string{"yes", "no"} {
		now = now.AddDate(0, 0, 1) // One question a day.
		code, day := []string{"leg", "arm"}[i], now.Format(isoDate)
		gridExec(t, db, `insert into person_facts(kind,code,status,source,starts_on,expires_on) values('restriction',$1,'active','web',$2::text::date,$2::text::date)`, code, day)
		if created, err := db.PublishPersonFactPrompt(ctx, now); err != nil || !created {
			t.Fatal(created, err)
		}
		gridExec(t, db, `update person_facts set status='forgotten', ended_at=now() where status='active'`)
		questions, err := db.ListPendingInboxPrompts(ctx, day, now, InboxContractV2)
		if err != nil || len(questions) != 1 {
			t.Fatal(questions, err)
		}
		if _, err := db.AnswerContextPromptByInboxID(ctx, questions[0].ID, CheckinChannelIOSApp, choice, now); !errors.Is(err, ErrContextPromptExpired) {
			t.Fatal(choice, err)
		}
		if left, err := db.ListPendingInboxPrompts(ctx, day, now, InboxContractV2); err != nil || len(left) != 0 {
			t.Fatal("the question stays open", left, err)
		}
	}
}
