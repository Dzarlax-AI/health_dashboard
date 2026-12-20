package main

import (
	"context"
	"errors"
	"health-receiver/internal/registry"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/storage"
	"health-receiver/internal/ui"
)

func TestInsightJournalOwnerIsolation(t *testing.T) {
	t.Setenv("HEALTH_INSIGHT_JOURNAL", "1")
	reg := sleepRolloutRegistry{}
	mgr, root := newIsolatedPairFixture(t, reg)
	ctx := t.Context()
	for _, schema := range []string{"rollout_a", "rollout_b"} {
		reg[schema].IsAdmin = true
		db, err := mgr.GetOrCreate(ctx, schema)
		if err != nil {
			t.Fatal(err)
		}
		configureOwnerJournal(ctx, db, reg, schema, "rollout_a-key")
	}
	id := uuid.NewString()
	if _, err := root.Exec(ctx, `INSERT INTO rollout_a.ai_insight_attempts(id,run_id,number,started_at,date,lang,slot,outcome,reason,payload)
 VALUES ($1,$1,1,now(),'2026-12-15','ru','overall','rejected','candidate_invalid','{"text":"private-test"}')`, id); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	ui.New(mgr, nil, false).Register(mux)
	check := func(schema, query string, want int, show bool) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/admin/insight-attempts"+query, nil)
		req.Header.Set("X-API-Key", schema+"-key")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "private-test") != show || (want == 200 && !strings.Contains(w.Header().Get("Cache-Control"), "no-store")) {
			t.Fatalf("profile %s query %s status %d or visibility wrong", schema, query, w.Code)
		}
	}
	check("rollout_a", "", 200, false)
	check("rollout_a", "?id="+id, 200, true)
	check("rollout_b", "?id="+id, 403, false)
	check("rollout_b", "?schema=rollout_a", 400, false)
	check("rollout_a", "?id="+id+"&slot=energy", 400, false)
	check("rollout_a", "?id="+uuid.NewString(), 200, false)
	// A rotated installation key disables access while the session is still valid.
	reg["rollout_a"].APIKey = "rotated"
	check("rollout_a", "?id="+id, 401, false)
	db, err := mgr.GetOrCreate(ctx, "rollout_a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsightJournal(ctx, "rollout_a", storage.InsightJournalQuery{ID: id}); !errors.Is(err, storage.ErrJournalForbidden) {
		t.Fatal("owner binding survived key rotation")
	}

	reg["rollout_b"].IsAdmin = false
	check("rollout_b", "", 403, false)
}

type recoveringJournalRegistry struct {
	sleepRolloutRegistry
	calls atomic.Int32
}

func (r *recoveringJournalRegistry) GetByAPIKey(ctx context.Context, key string) (*registry.User, error) {
	if r.calls.Add(1) == 1 {
		return nil, context.DeadlineExceeded
	}
	return r.sleepRolloutRegistry.GetByAPIKey(ctx, key)
}

func TestInsightJournalBindingRecovery(t *testing.T) {
	t.Setenv("HEALTH_INSIGHT_JOURNAL", "1")
	reg := &recoveringJournalRegistry{sleepRolloutRegistry: sleepRolloutRegistry{}}
	mgr, _ := newIsolatedPairFixture(t, reg.sleepRolloutRegistry)
	ctx := t.Context()
	reg.sleepRolloutRegistry["rollout_a"].IsAdmin = true
	db, err := mgr.GetOrCreate(ctx, "rollout_a")
	if err != nil {
		t.Fatal(err)
	}
	configureOwnerJournal(ctx, db, reg, "rollout_a", "rollout_a-key")
	if _, err := db.InsightJournal(ctx, "rollout_a", storage.InsightJournalQuery{}); !errors.Is(err, storage.ErrJournalForbidden) {
		t.Fatal("unverified journal opened")
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		_, err := db.InsightJournal(ctx, "rollout_a", storage.InsightJournalQuery{})
		if err == nil {
			return
		}
		if !errors.Is(err, storage.ErrJournalForbidden) {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("journal failed to recover")
}

func TestDeviceKeyCannotBindOwnerJournal(t *testing.T) {
	if !tryBindOwnerJournal(t.Context(), nil, nil, "health", "hdk_synthetic") {
		t.Fatal("device key must not retry binding")
	}
}
