package ui

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/storage"
)

// maxSleepNightsDays bounds one request; the per-metric day reads are the same
// ones /api/metrics/data serves.
const maxSleepNightsDays = 366

// sleepNights serves the whole sleep-night series (stages plus the canonical
// efficiency verdict and stage coverage) in one call. It reads the six sleep_* day series through
// the same contract-aware readers as /api/metrics/data so values match what
// clients already display, then takes the efficiency verdict and stage composition from the dbt macros
// recovery_sleep_assessment_v1 and sleep_night_composition_v1.
func (h *Handler) sleepNights(w http.ResponseWriter, r *http.Request) {
	version, ok := metriccontract.Read(w, r)
	if !ok {
		return
	}
	db := h.tenantDB(r)
	q := r.URL.Query()
	legacyContract := version == metriccontract.Legacy
	latest := q.Get("latest") == "1"
	days := 0
	// days is ignored (not validated) when latest=1 or an explicit from wins.
	if raw := strings.TrimSpace(q.Get("days")); raw != "" && !latest && strings.TrimSpace(q.Get("from")) == "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxSleepNightsDays {
			jsonError(w, "days must be an integer from 1 to 366", http.StatusBadRequest)
			return
		}
		days = n
	}
	to := strings.TrimSpace(q.Get("to"))
	if to == "" {
		to = tenantLocalToday(h, db, h.tenantSchema(r))
	}
	if latest {
		// latest=1 returns only the newest night that has sleep data,
		// whatever its age; from, to and days are ignored.
		_, newest, err := db.MetricDateRangeForContract("sleep_total", legacyContract)
		if err != nil {
			jsonError(w, "could not read sleep metrics", http.StatusInternalServerError)
			return
		}
		if newest != "" {
			to = newest
			q.Set("from", newest)
			days = 0
		}
	}
	toDate, err := time.Parse(time.DateOnly, to)
	if err != nil {
		jsonError(w, "to must be YYYY-MM-DD", http.StatusBadRequest)
		return
	}
	from := strings.TrimSpace(q.Get("from"))
	if from == "" && days > 0 {
		from = toDate.AddDate(0, 0, -(days - 1)).Format(time.DateOnly)
	}
	if from == "" {
		from = toDate.AddDate(0, 0, -29).Format(time.DateOnly)
	}
	fromDate, err := time.Parse(time.DateOnly, from)
	if err != nil || fromDate.After(toDate) || toDate.Sub(fromDate) > maxSleepNightsDays*24*time.Hour {
		jsonError(w, "from and to must be a valid ascending YYYY-MM-DD range of at most 366 days", http.StatusBadRequest)
		return
	}

	legacy := legacyContract
	read := func(metric string) ([]storage.DataPoint, bool) {
		agg := "AVG"
		if !legacy {
			agg = storage.CurrentMetricAggregation(metric, "")
		}
		points, err := db.MetricDataForContractContext(r.Context(), metric, from, to+" 23:59:59", "day", agg, legacy)
		if err != nil {
			jsonError(w, "could not read sleep metrics", http.StatusInternalServerError)
			return nil, false
		}
		return points, true
	}
	var series clientapi.SleepNightMetricSeries
	for _, target := range []struct {
		metric string
		dst    *[]storage.DataPoint
	}{
		{"sleep_total", &series.Total},
		{"sleep_deep", &series.Deep},
		{"sleep_rem", &series.REM},
		{"sleep_core", &series.Core},
		{"sleep_unspecified", &series.Unspecified},
		{"sleep_awake", &series.Awake},
	} {
		points, ok := read(target.metric)
		if !ok {
			return
		}
		*target.dst = points
	}
	sources, err := db.SleepNightSources(r.Context(), from, to+" 23:59:59")
	if err != nil {
		jsonError(w, "could not read sleep sources", http.StatusInternalServerError)
		return
	}
	series.Sources = sources
	series.Assessments, err = db.AssessSleepNights(r.Context(), clientapi.SleepNightRows(series))
	if err != nil {
		jsonError(w, "could not assess sleep nights", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, clientapi.NewSleepNightsResponse(from, to, series))
}
