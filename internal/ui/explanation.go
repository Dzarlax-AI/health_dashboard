package ui

import (
	"net/http"
	"slices"

	"health-receiver/internal/explain"
	"health-receiver/internal/health"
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
	case explain.KeyReadiness, explain.KeyRestingHR, explain.KeyHRV, explain.KeyEnergy, explain.KeySleepScore:
		briefing, err := db.GetHealthBriefing(lang)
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
	}
}

// presentBriefingExplanation serves the keys whose source is the briefing the
// dashboard shows: readiness, resting_hr, hrv, energy and sleep_score. Every
// number comes from that briefing (and, for energy, the snapshot it reads), so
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
		jsonResponse(w, explain.PresentVital(key, e, explain.DefaultCatalog, lang))
	case explain.KeyEnergy, explain.KeySleepScore:
		if briefing.Date == "" || (date != "" && date != briefing.Date) {
			notFound("no explanation available for this date")
			return
		}
		if key == explain.KeySleepScore {
			jsonResponse(w, explain.PresentSleepScore(briefing.Date, briefing.SleepQuality, explain.DefaultCatalog, lang))
			return
		}
		var restore *int
		var components map[string]float64
		if briefing.EnergyBank != nil {
			snap, err := h.tenantDB(r).GetLatestEnergySnapshotForDate(r.Context(), briefing.Date)
			if err != nil {
				jsonError(w, "failed to load energy", http.StatusInternalServerError)
				return
			}
			if snap != nil {
				rd := snap.RestoreDelta
				restore, components = &rd, snap.Components
			}
		}
		jsonResponse(w, explain.PresentEnergy(health.NewEnergyExplanation(briefing.Date, briefing.EnergyBank, restore, components), explain.DefaultCatalog, lang))
	}
}
