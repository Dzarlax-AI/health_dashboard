//go:build insightpilot

// Private offline pilot. Default mode checks evidence without provider calls.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/cmd/internal/insightprobe"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"health-receiver/internal/mcpserver"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// Keep replay diagnostics out of the shared journal API.
type replayAttempt struct {
	ai.JournalAttempt
	Warning string `json:"style_warning,omitempty"`
	Partial bool   `json:"partial_evidence,omitempty"`
}

type sample struct {
	in    health.AIInsightInput
	day   int
	sport string
}

func main() {
	dates := flag.String("dates", "", "comma-separated completed dates, ascending")
	run := flag.Bool("run", false, "allow paid calls and private JSON output")
	variant := flag.String("variant", "letter", "story, brief, thread, letter or evening")
	used := flag.Int64("used", 0, "prior budget units")
	compare := flag.Bool("compare", false, "compare two day letters with Luna review")
	only := flag.Bool("luna-only", false, "run only Luna, carrying accepted history forward")
	quality := flag.Bool("quality", false, "separate blind writing assessment on Luna-only replay")
	rewrite := flag.Bool("rewrite", false, "edit the original once before verification, on Luna-only replay")
	flag.Parse()
	if *rewrite && (!*only || *quality) {
		log.Fatal("rewrite needs luna-only without quality")
	}
	if *quality && !*only {
		log.Fatal("quality needs luna-only")
	}
	if *only && !*compare {
		log.Fatal("luna-only needs compare")
	}
	days := strings.Split(*dates, ",")
	if len(days) > 10 || *variant != "story" && *variant != "brief" && *variant != "thread" && *variant != "letter" && *variant != "evening" {
		log.Fatal("bad series")
	}
	resume := insightprobe.ResumeBudget
	if *compare {
		resume = insightprobe.ResumeReadabilityBudget
	}
	budget, err := resume(*used)
	if err != nil {
		log.Fatal("budget")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	isolation, err := tenants.ParseTenantIsolationConfig(os.LookupEnv)
	if err != nil || !isolation.Enabled {
		log.Fatal("isolation")
	}
	reg, err := registry.NewWithExpectedIdentity(ctx, isolation.RegistryDSN, tenants.DatabaseRegistryRole)
	if err != nil {
		log.Fatal("registry")
	}
	defer reg.Close()
	u, e := reg.GetByAPIKey(ctx, os.Getenv("API_KEY"))
	if e != nil || u == nil || !u.IsAdmin {
		log.Fatal("identity unavailable")
	}
	source, e := openReadOnlyReviewSource(ctx, u.SchemaName)
	if e != nil {
		log.Fatal("read-only error")
	}
	defer source.Close()
	var inputs []sample
	for i, day := range days {
		if i > 0 && day <= days[i-1] {
			log.Fatal("order")
		}
		db, e := source.NewDiaryReplay(ctx, day)
		if e != nil {
			log.Fatal("bad replay")
		}
		batch := prepare(ctx, db, u.SchemaName, i+1, *compare)
		if *compare {
			batch = batch[:1]
			in := &batch[0].in
			if in.Date != day || db.PrepareInsightStory(ctx, in) != nil || in.Story == nil {
				log.Fatal("story preparation failed")
			}
			fmt.Println("snapshot", day, in.Story.Theme, len(in.Story.Memory), len(in.PreviousHeadlines))
			if !*run {
				for _, f := range in.Facts {
					if f.ID == "energy_same_hour" && f.Fresh && f.StoryGap != nil {
						direction := "equal"
						if *f.StoryGap < 0 {
							direction = "below"
						} else if *f.StoryGap > 0 {
							direction = "above"
						}
						fmt.Println("same-hour", day, direction)
					}
				}
			}
		}
		inputs = append(inputs, batch...)
	}
	fmt.Println("prepared", len(inputs))
	if !*run && !*compare {
		return
	}
	settings, err := reg.LoadAllGlobalSettings(ctx)
	if err != nil {
		log.Fatal("settings")
	}
	cfg := storage.AIConfig{Provider: "openai", Providers: map[string]storage.AIProviderSettings{}, MaxOutputTokens: 4096}
	cfg.SetSettingsFor("openai", storage.AIProviderSettings{APIKey: settings["openai_api_key"], Model: "gpt-6-luna", ReasoningEffort: "medium"})
	if settings["ai_provider"] != "openai" || !storage.TodayAIInsightGenerationEnabled(source, cfg) {
		log.Fatal("disabled")
	}
	if *compare {
		luna := storage.LabRole{Provider: "openai", Model: "gpt-6-luna", Effort: "medium"}
		for _, author := range []storage.LabRole{{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: "medium"}, luna} {
			if *only && author != luna {
				continue
			}
			var history storage.DiaryMemory
			pair := storage.LabPair{Author: author, Reviewer: luna}
			provider, c, err := source.DiaryPair(ctx, cfg, pair, budget.Wrap)
			if err != nil {
				log.Fatal("route unavailable ", author.Model)
			}
			fmt.Println("route", author.Model)
			if !*run {
				continue
			}
			for _, sample := range inputs {
				in := sample.in
				if *only && history.Select(ctx, source, &in) != nil {
					log.Fatal("story update failed")
				}
				attempts := []replayAttempt{}
				bounded, stop := context.WithTimeout(ctx, 90*time.Second)
				journal := ai.WithInsightJournal(ai.WithSingleAttempt(bounded), func(a ai.JournalAttempt) {
					a.Facts = nil
					attempts = append(attempts, replayAttempt{JournalAttempt: a, Warning: a.StyleWarning, Partial: a.PartialEvidence})
				})
				_, before := budget.Snapshot()
				start := time.Now()
				var original ai.UncheckedDraft
				var result ai.AIInsightSlotResult
				var e error
				if *rewrite {
					original, result, e = ai.GenerateEditedLetter(journal, provider, c, in)
				} else {
					result, e = ai.GenerateLetter(journal, provider, c, in, nil)
				}
				stop()
				status := "failed"
				if e == nil && result.Insight == nil {
					status = "no_added_value"
				} else if e == nil && result.Review != nil {
					status = "ready"
					if *only {
						history.Remember(in, result.Insight)
					}
				} else if len(attempts) > 0 {
					status = attempts[len(attempts)-1].Reason
				}
				elapsed := time.Since(start).Milliseconds()
				var assessments []ai.CopyAssessment
				if *quality {
					for _, a := range attempts {
						bounded, stop := context.WithTimeout(ctx, 60*time.Second)
						assessments = append(assessments, ai.AssessDiaryCopy(bounded, provider, c, a.Text))
						stop()
					}
				}
				used, calls := budget.Snapshot()
				calls = calls[len(before):]
				data, _ := json.Marshal(map[string]any{"date": in.Date, "original": original, "model": author.Model, "theme": in.Story.Theme, "observations": ai.DiaryObservationCount(in), "basis": in.Story.Basis, "ids": in.Story.IDs, "attempts": attempts, "status": status, "calls": calls, "used": used, "ms": elapsed, "total_ms": time.Since(start).Milliseconds(), "quality": assessments})
				fmt.Println("RESULT", string(data))
				for _, call := range calls {
					if call.Unknown {
						log.Fatal("unconfirmed usage")
					}
				}
			}
		}
		return
	}
	p, c, e := storage.ResolveInsightProviders(cfg)
	if e != nil || c.APIKey == "" || c.Model != "gpt-6-luna" || c.ReasoningEffort != "medium" {
		log.Fatal("invalid provider")
	}
	c.MaxOutputTokens = 4096
	provider := budget.Wrap(p)
	var last string
	for _, s := range inputs {
		if s.sport == "" && last != "" {
			s.in.PreviousHeadlines = append(s.in.PreviousHeadlines, last)
		}
		var prior *ai.EditorialDraft
		for step := 0; step < 2; step++ {
			_, before := budget.Snapshot()
			start := time.Now()
			bounded, stop := context.WithTimeout(ctx, 90*time.Second)
			d := ai.GenerateEditorialDraft(bounded, provider, c, s.in, prior, *variant)
			stop()
			total, calls := budget.Snapshot()
			calls = calls[len(before):]
			if len(calls) == 0 && d.Status != "no_added_value" {
				log.Fatal("no calls; check budget")
			}
			out, _ := json.Marshal(map[string]any{"n": s.day, "sport": s.sport, "step": step, "ms": time.Since(start).Milliseconds(), "used": total, "calls": calls, "draft": d})
			fmt.Println("RESULT", string(out))
			for _, call := range calls {
				if call.Unknown {
					log.Fatal("unknown usage")
				}
			}
			if d.Status == "ready" && s.sport == "" {
				last = s.in.Date + " · " + d.Text
			}
			if !d.CanEdit() || ((*variant == "thread" || *variant == "letter" || *variant == "evening") && d.Status == "ready") {
				break
			}
			prior = &d
		}
	}
}
func prepare(ctx context.Context, db *storage.DB, schema string, index int, compare bool) []sample {
	var archive []string
	if !compare {
		var err error
		archive, err = db.DiaryArchive(ctx)
		if err != nil {
			log.Fatal("archive")
		}
	}
	stop := db.StartPatterns(ctx, mcpserver.PatternSearch(db, schema))
	defer stop()
	snap, e := db.BuildDiaryReplay(ctx, "ru")
	if e != nil || snap == nil {
		log.Fatal("snapshot")
	}
	entries, e := db.GetDailyInsightNarrativeSlots(snap.Date, "ru")
	if e != nil {
		log.Fatal("slots")
	}
	loc := db.ReplayLocation()
	var siblings []health.AIInsightSibling
	for _, slot := range []string{"sleep", "recovery", "energy"} {
		a := health.AIInsightSibling{Slot: slot, State: storage.DailyInsightStateDisabled}
		v := entries[slot]
		if in, eligible := health.BuildAIInsightInput(snap, "ru", slot, nil); eligible && v.UpdatedAt.In(loc).Format(time.DateOnly) <= snap.Date && v.MaterialInputHash == health.AIInsightInputHash(in) && v.ProviderFingerprint == entries["overall"].ProviderFingerprint {
			a.State = v.GenerationState
			if a.State == storage.DailyInsightStateReady {
				var section health.AIInsightSlotResponse
				if json.Unmarshal(v.Narrative, &section) != nil {
					log.Fatal("slot decode")
				}
				val, e := health.ValidateAIInsightSlot(in, section)
				if e != nil || val == nil {
					log.Fatal("invalid sibling")
				}
				a.Text = val.Text
				a.AlternativeAction = val.AlternativeAction
			}
		}
		siblings = append(siblings, a)
	}
	in, ok := health.BuildAIInsightInput(snap, "ru", "overall", siblings)
	if !ok || in.DayPart != "evening" || (!compare && len(snap.PersonalFacts) < 2) {
		log.Fatal("insufficient data")
	}
	in = db.ProbePatterns(ctx, snap, in)
	in.PreviousHeadlines = append(in.PreviousHeadlines, archive...)
	ws, err := db.SessionProbe(ctx, snap.PatternSeed.Scores)
	if err != nil || (snap.RecentWorkout != nil) != (len(ws) > 0) {
		log.Fatal("session mismatch")
	}
	// Today's sessions remain evidence. Only the dedicated session card
	// requires the recent_workout citation.
	for j := range in.Facts {
		if !compare && in.Facts[j].ID == "recent_workout" {
			in.Facts[j].ID = "today_workout_1"
		}
	}
	out := []sample{{in, index, ""}}
	for _, w := range ws {
		if w.Date != in.Date || len(w.Facts) != 1 || w.Facts[0].ID != "recent_workout" {
			log.Fatal("bad session")
		}
		sport, _, _ := strings.Cut(w.Facts[0].Statement, " · ")
		out = append(out, sample{w, index, sport})
	}
	for _, v := range out {
		raw, e := json.Marshal(v.in)
		if e != nil || ai.RejectSensitiveMetrics(raw) != nil {
			log.Fatal("input privacy")
		}
	}
	fmt.Println("day", index, len(in.Facts), len(ws), len(archive))
	return out
}
func openReadOnlyReviewSource(ctx context.Context, schema string) (*storage.DB, error) {
	cfg, err := tenants.ParseTenantIsolationConfig(os.LookupEnv)
	if err != nil || !cfg.Enabled {
		return nil, fmt.Errorf("isolated environment required")
	}
	reg, err := registry.NewWithExpectedIdentity(ctx, cfg.RegistryDSN, tenants.DatabaseRegistryRole)
	if err != nil {
		return nil, err
	}
	defer reg.Close()
	u, err := reg.GetBySchema(ctx, schema)
	if err != nil || u == nil || !u.DBIsolationReady || u.ProvisioningState != registry.ProvisioningStateActive || u.TenantID == uuid.Nil || u.DBRole != tenants.TenantRoleName(u.TenantID) || u.SchemaName != schema {
		return nil, fmt.Errorf("active isolated identity required")
	}
	password, err := cfg.Credentials.Derive(u.TenantID, u.DBRole, u.DBCredentialVersion)
	if err != nil {
		return nil, err
	}
	poolCfg, err := storage.RestrictedTenantPoolConfig(cfg.TenantDSNBase, u.DBRole, password, schema)
	if err != nil {
		return nil, err
	}
	poolCfg.MaxConns = 2
	poolCfg.MinConns = 0
	poolCfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = "20000"
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, err
	}
	fail := func(e error) (*storage.DB, error) { pool.Close(); return nil, e }
	var sessionUser, currentUser, currentSchema, readOnly string
	if err = pool.QueryRow(ctx, `SELECT session_user,current_user,current_schema(),current_setting('default_transaction_read_only')`).Scan(&sessionUser, &currentUser, &currentSchema, &readOnly); err != nil {
		return fail(err)
	}
	if sessionUser != u.DBRole || currentUser != u.DBRole || currentSchema != schema || readOnly != "on" {
		return fail(fmt.Errorf("read-only tenant identity mismatch"))
	}
	// This offline reader supports the existing schema while testing new pure
	// logic. Its permanent identity must still match the active registry exactly;
	// no migration/Ensure path or request-serving pool is opened here.
	var tenantID uuid.UUID
	var version int
	var checksum string
	if err = pool.QueryRow(ctx, `SELECT tenant_id,schema_contract_version,schema_contract_checksum FROM __tenant_identity`).Scan(&tenantID, &version, &checksum); err != nil {
		return fail(err)
	}
	if tenantID != u.TenantID || version != u.SchemaContractVersion || checksum != u.SchemaContractChecksum {
		return fail(fmt.Errorf("permanent tenant identity mismatch"))
	}
	return storage.NewFromPool(pool), nil
}
