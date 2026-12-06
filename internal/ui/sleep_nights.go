package ui

import (
	"net/http"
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
// efficiency verdict) in one call. It reads the six sleep_* day series through
// the same contract-aware readers as /api/metrics/data so values match what
// clients already display, then applies health.ComputeSleepEfficiency.
func (h *Handler) sleepNights(w http.ResponseWriter, r *http.Request) {
	version, ok := metriccontract.Read(w, r)
	if !ok {
		return
	}
	db := h.tenantDB(r)
	q := r.URL.Query()
	to := strings.TrimSpace(q.Get("to"))
	if to == "" {
		to = tenantLocalToday(h, db, h.tenantSchema(r))
	}
	toDate, err := time.Parse(time.DateOnly, to)
	if err != nil {
		jsonError(w, "to must be YYYY-MM-DD", http.StatusBadRequest)
		return
	}
	from := strings.TrimSpace(q.Get("from"))
	if from == "" {
		from = toDate.AddDate(0, 0, -29).Format(time.DateOnly)
	}
	fromDate, err := time.Parse(time.DateOnly, from)
	if err != nil || fromDate.After(toDate) || toDate.Sub(fromDate) > maxSleepNightsDays*24*time.Hour {
		jsonError(w, "from and to must be a valid ascending YYYY-MM-DD range of at most 366 days", http.StatusBadRequest)
		return
	}

	legacy := version == metriccontract.Legacy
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
	jsonResponse(w, clientapi.NewSleepNightsResponse(from, to, series))
}
