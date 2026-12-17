package storage

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestAnswerCheckinMarksDateDirty(t *testing.T) {
	db, cleanup := setupInboxTestDB(t, "checkin_dirty")
	defer cleanup()
	ctx := context.Background()
	promptedAt := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		date   string
		byDate bool
	}{{"2026-11-25", false}, {"2026-11-26", true}} {
		promptID, _, _, err := db.EnsureCanonicalCheckinPrompt(ctx, tc.date, promptedAt, promptedAt.Add(2*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		g := gsGeneration(t, db)
		if got := gsDirtyAfter(t, db, g); len(got) != 0 {
			t.Fatalf("dirty before answer: %v", got)
		}
		answer := func() *CheckinAnswerResult {
			var res *CheckinAnswerResult
			var err error
			if tc.byDate {
				res, err = db.AnswerCheckinByDate(ctx, tc.date, tc.date, CheckinChannelWeb, CheckinAnswerOK, promptedAt.Add(time.Minute))
			} else {
				res, err = db.AnswerCheckinByPromptID(ctx, promptID, tc.date, CheckinChannelWeb, CheckinAnswerOK, promptedAt.Add(time.Minute))
			}
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		if res := answer(); res.Status != CheckinAnswerStatusSaved {
			t.Fatalf("status %q", res.Status)
		}
		if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{tc.date}) {
			t.Fatalf("%s: dirty after answer = %v", tc.date, got)
		}
		// A repeated answer changes nothing and marks nothing.
		g = gsGeneration(t, db)
		if res := answer(); res.Status != CheckinAnswerStatusAlreadyAnswered {
			t.Fatalf("status %q", res.Status)
		}
		if got := gsDirtyAfter(t, db, g); len(got) != 0 {
			t.Fatalf("%s: repeat marked %v", tc.date, got)
		}
	}
}

func TestSaveUserSettingsMarksDirtyOnlyOnChange(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC", PreferredSleepSourceSetting: "Watch"}); err != nil {
		t.Fatal(err)
	}
	cutoff := func(loc *time.Location) string {
		return subtractDays(time.Now().In(loc).Format(isoDate), gridSettledDays)
	}
	g := gsGeneration(t, db)
	// Same values: nothing.
	if err := db.SaveUserSettings(ctx, map[string]string{"timezone": "UTC", PreferredSleepSourceSetting: "Watch"}); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); len(got) != 0 {
		t.Fatalf("unchanged save marked %v", got)
	}
	// Preferred source changed.
	if err := db.SaveUserSettings(ctx, map[string]string{PreferredSleepSourceSetting: ""}); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{cutoff(time.UTC)}) {
		t.Fatalf("source change marked %v", got)
	}
	// Timezone change marks the earlier of old and new "today - 7".
	g = gsGeneration(t, db)
	if err := db.SaveUserSettings(ctx, map[string]string{"timezone": "Pacific/Kiritimati"}); err != nil {
		t.Fatal(err)
	}
	want := cutoff(time.UTC)
	if k := cutoff(mustLoc(t, "Pacific/Kiritimati")); k < want {
		want = k
	}
	if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{want}) {
		t.Fatalf("timezone change marked %v want %s", got, want)
	}
	// Unrelated key marks nothing.
	g = gsGeneration(t, db)
	if err := db.SaveUserSettings(ctx, map[string]string{"some_other_setting": "x"}); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); len(got) != 0 {
		t.Fatalf("unrelated key marked %v", got)
	}
}

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestSaveSettingsMarkingDirtyEnergyAndChronicLoad(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	want := subtractDays(time.Now().UTC().Format(isoDate), gridSettledDays)
	g := gsGeneration(t, db)
	if err := db.SaveSettingsMarkingDirty(ctx, map[string]string{"energy.beta": "0.5", "chronic_load.min_breach_days": "3"}); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{want}) {
		t.Fatalf("first save marked %v", got)
	}
	// Identical resend marks nothing.
	g = gsGeneration(t, db)
	if err := db.SaveSettingsMarkingDirty(ctx, map[string]string{"energy.beta": "0.5", "chronic_load.min_breach_days": "3"}); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); len(got) != 0 {
		t.Fatalf("identical resend marked %v", got)
	}
	// A different prefix marks nothing even when it changes.
	if err := db.SaveSettingsMarkingDirty(ctx, map[string]string{"unrelated.key": "1"}); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); len(got) != 0 {
		t.Fatalf("unrelated key marked %v", got)
	}
	// One changed value among unchanged ones marks.
	if err := db.SaveSettingsMarkingDirty(ctx, map[string]string{"energy.beta": "0.5", "energy.z_threshold": "1.2"}); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{want}) {
		t.Fatalf("changed value marked %v", got)
	}
}

func TestUpsertWorkoutContentChangeMarksDirty(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	mk := func() Workout {
		return Workout{ExternalID: "wc1", Name: "Running", StartTime: start, EndTime: start.Add(45 * time.Minute), DurationSec: 2700}
	}
	if err := db.UpsertWorkout(0, mk()); err != nil {
		t.Fatal(err)
	}
	g := gsGeneration(t, db)
	if err := db.UpsertWorkout(0, mk()); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); len(got) != 0 {
		t.Fatalf("identical resend marked %v", got)
	}
	w := mk()
	z := 600
	w.HRZ3Sec = &z
	if err := db.UpsertWorkout(0, w); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, []string{"2026-11-20"}) {
		t.Fatalf("zone change marked %v", got)
	}
	g = gsGeneration(t, db)
	if err := db.UpsertWorkout(0, w); err != nil {
		t.Fatal(err)
	}
	if got := gsDirtyAfter(t, db, g); len(got) != 0 {
		t.Fatalf("resend after zone change marked %v", got)
	}
}
