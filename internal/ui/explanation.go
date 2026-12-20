package ui

import (
	"log"
	"net/http"
	"slices"
	"time"

	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// explanation serves GET /api/explanations/{key}: the one canonical operation
// behind every "Why?" affordance. The tenant is the authenticated context
// only. Presenters live in internal/explain and never compute; this handler
// only fetches the already-computed value and picks the language.
func (h *Handler) explanation(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !slices.Contains(explain.Keys, key) {
		jsonError(w, "unknown explanation key", http.StatusNotFound)
		return
	}
	db := h.tenantDB(r)
	date := r.URL.Query().Get("date")
	if date != "" {
		if _, err := health.ParseSleepComparisonDate(date); err != nil {
			jsonError(w, "date must be a valid YYYY-MM-DD date", http.StatusBadRequest)
			return
		}
	}
	lang := r.URL.Query().Get("lang")
	if lang != "en" && lang != "ru" && lang != "sr" {
		lang = explain.ClampLang(db.GetSetting("report_lang", explain.DefaultLang))
	}
	w.Header().Set("Cache-Control", "private, no-store")

	switch key {
	case explain.KeyReadiness, explain.KeyRestingHR, explain.KeyHRV, explain.KeyEnergy, explain.KeySleepScore, explain.KeySectionSleep, explain.KeySectionRecovery:
		briefing, err := db.GetHealthBriefingContext(r.Context(), lang)
		if err != nil {
			jsonError(w, "failed to load "+key, http.StatusInternalServerError)
			return
		}
		h.presentBriefingExplanation(w, r, key, date, lang, briefing)
	case explain.KeySleepDuration:
		if date == "" {
			date = db.Today()
		}
		comparison := db.GetSleepDurationComparison(r.Context(), date)
		if comparison == nil {
			jsonError(w, "no explanation available", http.StatusNotFound)
			return
		}
		env := comparison.Envelope()
		jsonResponse(w, explain.PresentSleepDuration(env.Date, env.RuleVersion, *env.SleepDuration, explain.DefaultCatalog, lang))
	case explain.KeySleepNeed:
		briefing, err := db.GetHealthBriefingContext(r.Context(), lang)
		if err != nil {
			jsonError(w, "failed to load "+key, http.StatusInternalServerError)
			return
		}
		if briefing == nil || (date != "" && date != briefing.Date) {
			jsonError(w, "no explanation available for this date", http.StatusNotFound)
			return
		}
		rev, err := db.InsightDay(r.Context(), briefing)
		if err != nil {
			jsonError(w, "failed to load "+key, http.StatusInternalServerError)
			return
		}
		var published *insight.Result
		if rev != nil {
			published = rev.Result
		}
		jsonResponse(w, sleepNeedExplanation(published, briefing.Date, lang))
	}
}

// sleepNeedExplanation presents the sleep need of the published insight_day
// result the surfaces show. Only a /2 result carries it; without one the
// explanation says it is not available.
func sleepNeedExplanation(res *insight.Result, date, lang string) explain.ExplanationView {
	var need *insight.ResultSleepNeed
	if res != nil {
		need = res.SleepNeed
	}
	return explain.PresentSleepNeed(date, need, explain.DefaultCatalog, lang)
}

// presentBriefingExplanation serves the keys whose source is the briefing the
// dashboard shows: readiness, resting_hr, hrv, energy and sleep_score. Every
// number comes from that briefing (for energy, restore and the formula inputs travel on the EnergyBank itself, from the same result as the bank), so
// an explanation never disagrees with the screen it explains.
func (h *Handler) presentBriefingExplanation(w http.ResponseWriter, r *http.Request, key, date, lang string, briefing *health.BriefingResponse) {
	notFound := func(msg string) { jsonError(w, msg, http.StatusNotFound) }
	if briefing == nil {
		notFound("no explanation available")
		return
	}
	switch key {
	case explain.KeyReadiness, explain.KeyRestingHR, explain.KeyHRV:
		if briefing.ReadinessExplanation == nil {
			notFound("no explanation available")
			return
		}
		e := *briefing.ReadinessExplanation
		if date != "" && date != e.Date {
			notFound("no explanation available for this date")
			return
		}
		if key == explain.KeyReadiness {
			jsonResponse(w, explain.PresentReadiness(e, explain.DefaultCatalog, lang))
			return
		}
		if e.Date != "" && e.Date == h.tenantDB(r).Today() {
			// Today's resting heart rate and HRV are still refined during the
			// day: the value is shown without a verdict, like the monitor tile.
			jsonResponse(w, explain.PresentVitalPartialDay(key, e, explain.DefaultCatalog, lang))
			return
		}
		jsonResponse(w, explain.PresentVital(key, e, explain.DefaultCatalog, lang))
	case explain.KeySectionSleep, explain.KeySectionRecovery:
		if briefing.Date == "" || (date != "" && date != briefing.Date) {
			notFound("no explanation available for this date")
			return
		}
		want := "sleep"
		if key == explain.KeySectionRecovery {
			want = "recovery"
		}
		var section *health.BriefingSection
		for i := range briefing.Sections {
			if briefing.Sections[i].Key == want {
				section = &briefing.Sections[i]
			}
		}
		jsonResponse(w, explain.PresentSection(key, briefing.Date, section, explain.DefaultCatalog, lang))
	case explain.KeyEnergy, explain.KeySleepScore:
		if briefing.Date == "" || (date != "" && date != briefing.Date) {
			notFound("no explanation available for this date")
			return
		}
		if key == explain.KeySleepScore {
			jsonResponse(w, explain.PresentSleepScore(briefing.Date, briefing.SleepQuality, explain.DefaultCatalog, lang))
			return
		}
		db := h.tenantDB(r)
		if db != nil && briefing.EnergyBank != nil && slices.Contains(briefing.EnergyBank.Flags, "missing_sleep_input") {
			// A held day explains the value published for its value_date, like the briefing.
			if err := db.ApplyHeldEnergyValue(r.Context(), briefing, lang); err != nil {
				log.Printf("[ENERGY] held value (date=%s): %v", briefing.Date, err)
			}
		}
		e := energyExplanation(briefing, briefing.EnergyBank)
		if db != nil && e.Bank != nil {
			hasConclusion, err := db.HasInsightConclusion(r.Context(), briefing, lang, time.Now(), h.mgr.NotifyDefaultsFor(h.tenantSchema(r)))
			if err != nil {
				log.Printf("[ENERGY] insight conclusion (date=%s): %v", briefing.Date, err)
			}
			e.FactsOnly = hasConclusion || err != nil
		}
		jsonResponse(w, explain.PresentEnergy(e, explain.DefaultCatalog, lang))
	}
}

func energyExplanation(b *health.BriefingResponse, bank *health.EnergyBank) health.EnergyExplanation {
	if bank == nil {
		return health.NewEnergyExplanation(b.Date, nil, nil, nil)
	}
	e := health.NewEnergyExplanation(b.Date, bank, bank.RestoreDelta, bank.SnapshotComponents)
	e.ValueDate = bank.ValueDate
	e.FactsOnly = b.Verdict != nil && b.Verdict.Conclusion != ""
	return e
}
