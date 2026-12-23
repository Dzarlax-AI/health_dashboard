package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// haeTimeLayout is the timestamp format Health Auto Export uses in workout
// fields (e.g. "2026-05-05 17:25:36 +0200"). It is the same on both manual
// JSON exports and Auto Export REST payloads.
const haeTimeLayout = "2006-01-02 15:04:05 -0700"

// maxWorkoutsBodyBytes caps the request body for /health/workouts. A typical
// outdoor run is ~500 KB JSON; 32 MB comfortably covers any realistic batch
// (a week of workouts including multiple runs with route polylines) while
// preventing pathological uploads from blowing memory.
const maxWorkoutsBodyBytes = 32 * 1024 * 1024

type qtyUnits struct {
	Qty   float64 `json:"qty"`
	Units string  `json:"units"`
}

type hrSample struct {
	Avg  float64 `json:"Avg"`
	Date string  `json:"date"`
}

type qtyDate struct {
	Qty  float64 `json:"qty"`
	Date string  `json:"date"`
}

// lenientText is an optional label: any other JSON type reads as "" instead of
// failing the whole payload.
type lenientText string

func (t *lenientText) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = ""
	}
	*t = lenientText(text)
	return nil
}

// haeWorkout matches the manual-export shape produced by Health Auto Export.
// The Auto Export REST payload uses the same per-workout structure inside
// `data.workouts`. We deliberately do not deserialise route, walkingAndRunningDistance,
// activeEnergy, stepCount samples or speed timeseries — they are not used.
type haeWorkout struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Start    string  `json:"start"`
	End      string  `json:"end"`
	Duration float64 `json:"duration"`
	IsIndoor bool    `json:"isIndoor"`
	Location string  `json:"location"`
	// The app or device that recorded the workout (newer health-sync builds).
	SourceName lenientText `json:"sourceName,omitempty"`

	AvgHeartRate       *qtyUnits `json:"avgHeartRate,omitempty"`
	MaxHeartRate       *qtyUnits `json:"maxHeartRate,omitempty"`
	ActiveEnergyBurned *qtyUnits `json:"activeEnergyBurned,omitempty"`
	Intensity          *qtyUnits `json:"intensity,omitempty"`
	Distance           *qtyUnits `json:"distance,omitempty"`
	AvgSpeed           *qtyUnits `json:"avgSpeed,omitempty"`
	MaxSpeed           *qtyUnits `json:"maxSpeed,omitempty"`
	ElevationUp        *qtyUnits `json:"elevationUp,omitempty"`
	StepCadence        *qtyUnits `json:"stepCadence,omitempty"`
	Temperature        *qtyUnits `json:"temperature,omitempty"`
	Humidity           *qtyUnits `json:"humidity,omitempty"`

	// Read only to compute per-zone seconds. Discarded after that.
	HeartRateData []hrSample `json:"heartRateData,omitempty"`
	// Read only to compute total step count. Discarded after that.
	StepCount []qtyDate `json:"stepCount,omitempty"`
}

type workoutsPayload struct {
	Data struct {
		Workouts []haeWorkout `json:"workouts"`
	} `json:"data"`
}

// parseWorkoutsBody accepts three top-level shapes:
//  1. {"data":{"workouts":[…]}}   — manual export and Auto Export REST default
//  2. {"workouts":[…]}            — bare object (defensive)
//  3. […]                          — top-level array (defensive)
func parseWorkoutsBody(body []byte) ([]haeWorkout, error) {
	var p workoutsPayload
	if err := json.Unmarshal(body, &p); err == nil && len(p.Data.Workouts) > 0 {
		return p.Data.Workouts, nil
	}
	var bare struct {
		Workouts []haeWorkout `json:"workouts"`
	}
	if err := json.Unmarshal(body, &bare); err == nil && len(bare.Workouts) > 0 {
		return bare.Workouts, nil
	}
	var arr []haeWorkout
	if err := json.Unmarshal(body, &arr); err == nil && len(arr) > 0 {
		return arr, nil
	}
	return nil, fmt.Errorf("payload contains no workouts")
}

func (h *Handler) workouts(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxWorkoutsBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		log.Printf("workouts: read body: %v", err)
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	// The request only validates and stores the receipt. The rows are written on
	// the tenant lane: the write waits for the cache lock, which the history
	// recomputation can hold for many seconds, and the phone must not.
	workouts, parseErr := parseWorkoutsBody(body)
	accepted, failed := 0, 0
	for _, hw := range workouts {
		// No zones: the zone seconds need the database and belong to the job.
		if _, err := convertHAEWorkout(hw, health.HRZones{}, nil); err != nil {
			failed++
			continue
		}
		accepted++
	}
	db := ctxdb.FromContext(r.Context())
	recordID, err := db.InsertRaw(storage.Record{
		AutomationName:    r.Header.Get("automation-name"),
		AutomationID:      r.Header.Get("automation-id"),
		SessionID:         r.Header.Get("session-id"),
		ContentType:       r.Header.Get("Content-Type"),
		Payload:           string(body),
		PendingProcessing: accepted > 0,
		ProcessingKind:    workoutsProcessingKind,
	})
	if err != nil {
		log.Printf("workouts: insert raw: %v", err)
		http.Error(w, "failed to save record", http.StatusInternalServerError)
		return
	}
	response := map[string]any{"status": "ok", "id": recordID, "ingested": accepted}
	if parseErr != nil {
		log.Printf("record %d: parse workouts: %v", recordID, parseErr)
		response["error"] = parseErr.Error()
	} else {
		response["failed"] = failed
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
	if accepted > 0 {
		h.enqueueRecord(db, recordID, nil, h.processWorkoutsJob(db, recordID, body))
	}
}

// processWorkoutsJob writes the workouts of one accepted receipt. A workout
// that cannot be read is skipped (the response already counted it); a failed
// zone calculation or write leaves the receipt pending for the replay.
func (h *Handler) processWorkoutsJob(db *storage.DB, id int64, body []byte) func() {
	return func() {
		workouts, err := parseWorkoutsBody(body)
		if err != nil {
			log.Printf("record %d: parse workouts: %v", id, err)
			_ = db.SetHealthRecordProcessing(id, "failed", err)
			return
		}
		ingested, invalid := 0, 0
		var retry, rejected error
		for _, hw := range workouts {
			if _, err := convertHAEWorkout(hw, health.HRZones{}, nil); err != nil {
				log.Printf("record %d: convert workout %q: %v", id, hw.ID, err)
				invalid++
				continue
			}
			summary, err := convertHAEWorkout(hw, h.hrZones, db.WorkoutZoneSeconds)
			if err == nil {
				err = db.UpsertWorkout(id, summary)
			}
			if err != nil {
				log.Printf("record %d: save workout %s: %v", id, hw.ID, err)
				if permanentWorkoutError(err) {
					rejected = err
				} else {
					retry = err
				}
				continue
			}
			ingested++
		}
		if ingested > 0 {
			db.NotifyInsightUpdate()
		}
		log.Printf("record %d: workouts ingested=%d invalid=%d total=%d", id, ingested, invalid, len(workouts))
		status, problem := "complete", rejected
		if rejected != nil {
			status = "failed"
		}
		if retry != nil {
			status, problem = "pending", retry
		}
		if err := db.SetHealthRecordProcessing(id, status, problem); err != nil {
			log.Printf("record %d: mark workouts %s: %v", id, status, err)
		}
	}
}

// permanentWorkoutError reports a value the database will never accept (data
// exception or constraint violation): replaying it would never end.
func permanentWorkoutError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23"))
}

func convertHAEWorkout(hw haeWorkout, zones health.HRZones, zoneSeconds func(health.WorkoutZoneInput) ([5]int, error)) (storage.Workout, error) {
	if hw.ID == "" {
		return storage.Workout{}, fmt.Errorf("missing id")
	}
	start, err := time.Parse(haeTimeLayout, hw.Start)
	if err != nil {
		return storage.Workout{}, fmt.Errorf("parse start %q: %w", hw.Start, err)
	}
	end, err := time.Parse(haeTimeLayout, hw.End)
	if err != nil {
		return storage.Workout{}, fmt.Errorf("parse end %q: %w", hw.End, err)
	}
	if end.Before(start) {
		return storage.Workout{}, fmt.Errorf("end %q is before start %q", hw.End, hw.Start)
	}
	if strings.ContainsRune(hw.ID+hw.Name+hw.Location, 0) {
		return storage.Workout{}, fmt.Errorf("text contains a NUL character")
	}
	out := storage.Workout{
		ExternalID:  hw.ID,
		Name:        hw.Name,
		StartTime:   start,
		EndTime:     end,
		DurationSec: hw.Duration,
		IsIndoor:    hw.IsIndoor,
		Location:    hw.Location,
		SourceName:  string(hw.SourceName),
	}
	if hw.AvgHeartRate != nil {
		v := hw.AvgHeartRate.Qty
		out.AvgHRBPM = &v
	}
	if hw.MaxHeartRate != nil {
		v := hw.MaxHeartRate.Qty
		out.MaxHRBPM = &v
	}
	if hw.ActiveEnergyBurned != nil {
		v := health.NormalizeEnergyKcal(hw.ActiveEnergyBurned.Qty, hw.ActiveEnergyBurned.Units)
		out.EnergyKcal = &v
	}
	if hw.Intensity != nil {
		v := hw.Intensity.Qty
		out.Intensity = &v
	}
	if hw.Distance != nil {
		v := health.NormalizeDistanceKm(hw.Distance.Qty, hw.Distance.Units)
		out.DistanceKm = &v
	}
	if hw.AvgSpeed != nil {
		v := health.NormalizeSpeedKmh(hw.AvgSpeed.Qty, hw.AvgSpeed.Units)
		out.AvgSpeedKmh = &v
	}
	if hw.MaxSpeed != nil {
		v := health.NormalizeSpeedKmh(hw.MaxSpeed.Qty, hw.MaxSpeed.Units)
		out.MaxSpeedKmh = &v
	}
	if hw.ElevationUp != nil {
		v := health.NormalizeMeters(hw.ElevationUp.Qty, hw.ElevationUp.Units)
		out.ElevationUpM = &v
	}
	if hw.StepCadence != nil {
		v := hw.StepCadence.Qty
		out.StepCadenceSpm = &v
	}
	if hw.Temperature != nil {
		v := health.NormalizeTempC(hw.Temperature.Qty, hw.Temperature.Units)
		out.TemperatureC = &v
	}
	if hw.Humidity != nil {
		v := hw.Humidity.Qty
		out.HumidityPct = &v
	}
	if len(hw.StepCount) > 0 {
		var n int
		for _, s := range hw.StepCount {
			n += int(s.Qty + 0.5)
		}
		out.StepCountTotal = &n
	}
	if zones.IsConfigured() && len(hw.HeartRateData) > 0 {
		samples := make([]health.HRSample, 0, len(hw.HeartRateData))
		var skipped int
		for _, s := range hw.HeartRateData {
			t, err := time.Parse(haeTimeLayout, s.Date)
			if err != nil {
				skipped++
				continue
			}
			samples = append(samples, health.HRSample{Time: t, Avg: s.Avg})
		}
		// One log line per workout when timestamps don't parse — silent
		// continue would hide a future HAE format change. Capped at the
		// loop level (one workout = one log entry).
		if skipped > 0 {
			log.Printf("workout %s: %d/%d heart-rate samples have unparseable timestamps (skipped)",
				hw.ID, skipped, len(hw.HeartRateData))
		}
		var secs [5]int
		if len(samples) > 0 {
			secs, err = zoneSeconds(health.NewWorkoutZoneInput(samples, end, zones))
			if err != nil {
				return storage.Workout{}, fmt.Errorf("compute workout HR zones: %w", err)
			}
		}
		z1, z2, z3, z4, z5 := secs[0], secs[1], secs[2], secs[3], secs[4]
		out.HRZ1Sec, out.HRZ2Sec, out.HRZ3Sec, out.HRZ4Sec, out.HRZ5Sec = &z1, &z2, &z3, &z4, &z5
	}
	return out, nil
}
