package ui

import (
	"net/http"

	"health-receiver/internal/explain"
	"health-receiver/internal/health"
)

// explanation serves GET /api/explanations/{key}: the one canonical operation
// behind every "Why?" affordance. The tenant is the authenticated context
// only. Presenters live in internal/explain and never compute; this handler
// only fetches the already-computed value and picks the language.
func (h *Handler) explanation(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if key != explain.KeyReadiness && key != explain.KeySleepDuration {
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
	case explain.KeyReadiness:
		briefing, err := db.GetHealthBriefing(lang)
		if err != nil {
			jsonError(w, "failed to load readiness", http.StatusInternalServerError)
			return
		}
		if briefing == nil || briefing.ReadinessExplanation == nil {
			jsonError(w, "no explanation available", http.StatusNotFound)
			return
		}
		e := *briefing.ReadinessExplanation
		if date != "" && date != e.Date {
			jsonError(w, "no explanation available for this date", http.StatusNotFound)
			return
		}
		jsonResponse(w, explain.PresentReadiness(e, explain.DefaultCatalog, lang))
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
