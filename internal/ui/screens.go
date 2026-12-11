package ui

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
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

// screen serves GET /api/screens/{key}. A screen whose profile setting is not
// "true" answers enabled=false, which tells clients to show their built-in
// screen and drop any stored copy.
func (h *Handler) screen(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !slices.Contains(clientapi.ScreenKeys, key) {
		jsonError(w, "unknown screen key", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	db := h.tenantDB(r)
	if db == nil {
		jsonResponse(w, clientapi.ScreenView{Key: key, Enabled: false, Blocks: []clientapi.ScreenBlock{}})
		return
	}
	// enabled=false makes clients drop their stored screen, so a failed
	// flag read must not look like "off".
	flag, err := db.GetSettingStrictContext(r.Context(), screenSleepSetting)
	if err != nil {
		log.Printf("screens: sleep: read flag: %v", err)
		jsonError(w, "could not build the sleep screen", http.StatusServiceUnavailable)
		return
	}
	if flag != "true" {
		jsonResponse(w, clientapi.ScreenView{Key: key, Enabled: false, Blocks: []clientapi.ScreenBlock{}})
		return
	}
	lang := r.URL.Query().Get("lang")
	if lang != "en" && lang != "ru" && lang != "sr" {
		stored, err := db.GetSettingStrictContext(r.Context(), "report_lang")
		if err != nil {
			log.Printf("screens: sleep: read language: %v", err)
			jsonError(w, "could not build the sleep screen", http.StatusServiceUnavailable)
			return
		}
		if stored == "" {
			stored = explain.DefaultLang
		}
		lang = explain.ClampLang(stored)
	}
	view, err := h.composeSleepScreen(r.Context(), db, h.tenantSchema(r), lang)
	if err != nil {
		log.Printf("screens: sleep: %v", err)
		jsonError(w, "could not build the sleep screen", http.StatusServiceUnavailable)
		return
	}
	if err := view.Validate(); err != nil {
		log.Printf("screens: sleep view is invalid: %v", err)
		jsonError(w, "could not build the sleep screen", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, view)
}

// composeSleepScreen reads the newest night, its duration comparison and the
// 90-day range in the current metrics contract, then hands them to the pure
// composer. Any read error fails the whole screen: no partial response.
func (h *Handler) composeSleepScreen(ctx context.Context, db *storage.DB, schema, lang string) (clientapi.ScreenView, error) {
	input := screens.SleepInput{Lang: lang, GeneratedAt: time.Now()}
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
			return screens.BuildSleep(input), nil
		}
		comparison, err := db.SleepDurationComparisonContext(ctx, latest.Date)
		if err != nil {
			return clientapi.ScreenView{}, err
		}
		input.Latest, input.Comparison, input.Nights = latest, comparison, nights
		return screens.BuildSleep(input), nil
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
	return screens.BuildSleep(input), nil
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
