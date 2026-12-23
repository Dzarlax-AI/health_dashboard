package ui

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

const (
	screenSleepSetting = "screen_config_sleep_enabled"
	// screenChartDays is the range of nights the stages chart carries.
	screenChartDays = 90
)

// screenSpec describes one screen of the registry.
type screenSpec struct {
	// flag is the profile setting that turns the screen on ("true").
	flag string
	// minCatalog is the lowest catalog a client must ask for; below it the
	// screen answers enabled=false.
	minCatalog int
	// params normalizes the raw query: unknown names are dropped, invalid
	// values fall back to the default. It never fails. Nil means no params.
	params func(url.Values) map[string]string
	// compose builds the screen. catalog is already clamped to the server maximum.
	compose func(h *Handler, ctx context.Context, db *storage.DB, schema, lang string, catalog int, params map[string]string) (clientapi.ScreenView, error)
}

func screenFlag(key string) string { return "screen_config_" + key + "_enabled" }

// screenRegistry maps every key of clientapi.ScreenKeys to its spec. Later
// screens register here and in clientapi.ScreenKeys.
var screenRegistry = map[string]screenSpec{
	clientapi.ScreenKeyMetric: {
		flag: screenFlag(clientapi.ScreenKeyMetric), minCatalog: clientapi.ScreenCatalogV6,
		params: metricScreenParams, compose: (*Handler).composeMetricScreen,
	},
	clientapi.ScreenKeyEnergy: {
		flag: screenFlag(clientapi.ScreenKeyEnergy), minCatalog: clientapi.ScreenCatalogV2,
		params: energyScreenParams, compose: (*Handler).composeEnergyScreen,
	},
	clientapi.ScreenKeyTrends: {
		flag: screenFlag(clientapi.ScreenKeyTrends), minCatalog: clientapi.ScreenCatalogV2,
		params: trendsParams, compose: (*Handler).composeTrendsScreen,
	},
	clientapi.ScreenKeySection: {
		flag:       screenFlag(clientapi.ScreenKeySection),
		minCatalog: clientapi.ScreenCatalogV2,
		params:     sectionScreenParams,
		compose:    (*Handler).composeSectionScreen,
	},
	clientapi.ScreenKeyToday: {
		flag:       screenFlag(clientapi.ScreenKeyToday),
		minCatalog: clientapi.ScreenCatalogV2,
		compose:    (*Handler).composeTodayScreen,
	},
	// The widget shows Today's values, so it is on exactly when Today is.
	clientapi.ScreenKeyWidget: {
		flag:       screenFlag(clientapi.ScreenKeyToday),
		minCatalog: clientapi.ScreenCatalogV2,
		compose:    (*Handler).composeWidgetScreen,
	},
	clientapi.ScreenKeySleep: {
		flag:       screenSleepSetting,
		minCatalog: clientapi.ScreenCatalogV1,
		compose: func(h *Handler, ctx context.Context, db *storage.DB, schema, lang string, catalog int, _ map[string]string) (clientapi.ScreenView, error) {
			return h.composeSleepScreen(ctx, db, schema, lang, catalog)
		},
	},
}

// screenCatalog reads the catalog query: absent, invalid or below 2 means v1,
// a larger value than the server maximum is the maximum.
func screenCatalog(q url.Values) int {
	n, err := strconv.Atoi(q.Get("catalog"))
	if err != nil || n < clientapi.ScreenCatalogV2 {
		return clientapi.ScreenCatalogV1
	}
	return min(n, clientapi.ScreenCatalogMax)
}

// screen serves GET /api/screens/{key}. A screen whose profile setting is not
// "true" answers enabled=false, which tells clients to show their built-in
// screen and drop any stored copy. The same holds for a client whose catalog
// is below the screen's minimum.
func (h *Handler) screen(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	spec, ok := screenRegistry[key]
	if !ok || !slices.Contains(clientapi.ScreenKeys, key) {
		jsonError(w, "unknown screen key", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	disabled := clientapi.ScreenView{Key: key, Enabled: false, Blocks: []clientapi.ScreenBlock{}}
	failure := fmt.Sprintf("could not build the %s screen", key)
	db := h.tenantDB(r)
	if db == nil {
		jsonResponse(w, disabled)
		return
	}
	query := r.URL.Query()
	catalog := screenCatalog(query)
	var params map[string]string
	if spec.params != nil {
		params = spec.params(query)
	}
	// enabled=false makes clients drop their stored screen, so a failed
	// flag read must not look like "off".
	flag, err := db.GetSettingStrictContext(r.Context(), spec.flag)
	if err != nil {
		log.Printf("screens: %s: read flag: %v", key, err)
		jsonError(w, failure, http.StatusServiceUnavailable)
		return
	}
	if flag != "true" || catalog < spec.minCatalog {
		jsonResponse(w, disabled)
		return
	}
	lang := query.Get("lang")
	if lang != "en" && lang != "ru" && lang != "sr" {
		stored, err := db.GetSettingStrictContext(r.Context(), "report_lang")
		if err != nil {
			log.Printf("screens: %s: read language: %v", key, err)
			jsonError(w, failure, http.StatusServiceUnavailable)
			return
		}
		if stored == "" {
			stored = explain.DefaultLang
		}
		lang = explain.ClampLang(stored)
	}
	view, err := spec.compose(h, r.Context(), db, h.tenantSchema(r), lang, catalog, params)
	if err != nil {
		log.Printf("screens: %s: %v", key, err)
		jsonError(w, failure, http.StatusServiceUnavailable)
		return
	}
	if !view.Enabled {
		jsonResponse(w, disabled)
		return
	}
	if catalog >= clientapi.ScreenCatalogV2 {
		view.Catalog = catalog
		if len(params) > 0 {
			view.Params = params
		}
	}
	if err := view.ValidateCatalog(catalog); err != nil {
		log.Printf("screens: %s view is invalid: %v", key, err)
		jsonError(w, failure, http.StatusInternalServerError)
		return
	}
	jsonResponse(w, view)
}

// composeSleepScreen reads the newest night, its duration comparison and the
// 90-day range in the current metrics contract, then hands them to the pure
// composer. Any read error fails the whole screen: no partial response.
func (h *Handler) composeSleepScreen(ctx context.Context, db *storage.DB, schema, lang string, catalog int) (clientapi.ScreenView, error) {
	input := screens.SleepInput{Lang: lang, GeneratedAt: time.Now(), ClientCatalog: catalog}
	build := func() (clientapi.ScreenView, error) {
		optional, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		input.Briefing = sleepBriefing(optional, db, input)
		view := screens.BuildSleep(input)
		if catalog >= clientapi.ScreenCatalogV9 && view.Hero != nil {
			view.Panels = sleepPanels(optional, db, input)
		}
		return view, nil
	}
	wake, err := latestSleepNightDate(ctx, db, false)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	today := tenantLocalToday(h, db, schema)
	to, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	from := to.AddDate(0, 0, -(screenChartDays - 1)).Format(time.DateOnly)
	if wake == "" {
		// No total sleep yet; the range may still hold nights with other
		// sleep values (an import with awake intervals only).
		series, err := readSleepNightSeries(ctx, db, from, today, false)
		if err != nil {
			return clientapi.ScreenView{}, err
		}
		nights := clientapi.NewSleepNightsResponse(from, today, series).Nights
		latest := newestNight(nights)
		if latest == nil {
			return build()
		}
		comparison, err := db.SleepDurationComparisonContext(ctx, latest.Date)
		if err != nil {
			return clientapi.ScreenView{}, err
		}
		input.Latest, input.Comparison, input.Nights = latest, comparison, nights
		return build()
	}

	var (
		wg                       sync.WaitGroup
		comparison               *health.SleepDurationComparison
		comparisonErr, seriesErr error
		series                   clientapi.SleepNightMetricSeries
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		comparison, comparisonErr = db.SleepDurationComparisonContext(ctx, wake)
	}()
	go func() {
		defer wg.Done()
		series, seriesErr = readSleepNightSeries(ctx, db, from, today, false)
	}()
	wg.Wait()
	if comparisonErr != nil {
		return clientapi.ScreenView{}, comparisonErr
	}
	if seriesErr != nil {
		return clientapi.ScreenView{}, seriesErr
	}
	nights := clientapi.NewSleepNightsResponse(from, today, series).Nights
	latest := nightOn(nights, wake)
	if latest == nil {
		// The newest night is older (or newer) than the chart range.
		single, err := readSleepNightSeries(ctx, db, wake, wake, false)
		if err != nil {
			return clientapi.ScreenView{}, err
		}
		latest = nightOn(clientapi.NewSleepNightsResponse(wake, wake, single).Nights, wake)
		if latest != nil && from <= wake && wake <= today {
			// It became readable after the range read: chart it too.
			nights = append(nights, *latest)
		}
	}
	if latest == nil {
		// The raw night has arrived but its aggregate is not readable yet:
		// show the newest readable night of the range, with its own
		// comparison, rather than an empty screen.
		latest = newestNight(nights)
		if latest == nil {
			return clientapi.ScreenView{}, fmt.Errorf("newest night %s is not readable yet", wake)
		}
		if comparison, err = db.SleepDurationComparisonContext(ctx, latest.Date); err != nil {
			return clientapi.ScreenView{}, err
		}
	}
	input.Latest, input.Comparison, input.Nights = latest, comparison, nights
	return build()
}

func newestNight(nights []clientapi.SleepNight) *clientapi.SleepNight {
	var newest *clientapi.SleepNight
	for k := range nights {
		if newest == nil || nights[k].Date > newest.Date {
			n := nights[k]
			newest = &n
		}
	}
	return newest
}

func nightOn(nights []clientapi.SleepNight, date string) *clientapi.SleepNight {
	for k := range nights {
		if nights[k].Date == date {
			n := nights[k]
			return &n
		}
	}
	return nil
}
