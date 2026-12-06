package health

// Quality validators — Layer 3, "hard-impossible" gate.
//
// Goal: drop sensor glitches at ingest time so they never poison the metric_points
// table or downstream baselines. We only filter values that are *physiologically
// impossible* (or strongly indicative of sensor malfunction), never values that
// are merely unusual. A sick user with HRV 8 ms or RHR 105 is a real signal —
// don't suppress it.
//
// References for ranges:
//   - HRV: Shaffer & Ginsberg 2017 (RMSSD typical 15–60 ms; clinical <10 still real
//     but ≤4 = sensor floor; >300 = motion artifact in PPG).
//   - HR / RHR: Spodick 1992; Avram et al. 2019. Adult resting HR floor ≈ 30 bpm
//     in elite endurance athletes; max HR ceiling is ~220 - age; allow 250 to
//     cover monitor errors during arrhythmia detection.
//   - SpO2: SpO2 < 70 is a medical emergency requiring intervention, not a daily
//     report. Apple Watch sensor bottoms out around 50 in error states.
//   - Respiratory rate: normal 12–20; >40 sustained = ventilator territory; <4 =
//     near apnea. Apple Watch only reports during sleep so artifacts cluster low.
//   - Body mass: human range with margin.
//   - Step count: per-data-point, can be a daily total or sub-day chunk. 100k cap
//     is generous (ultra-runners log ~80k); higher = double-counted source.

// qualityRange is the inclusive physiological window for a metric. Values
// strictly outside are dropped at ingest. Missing entry = no validation.
type qualityRange struct {
	Min, Max float64
}

var qualityRanges = map[string]qualityRange{
	"heart_rate_variability":  {Min: 4, Max: 300},
	"heart_rate":              {Min: 25, Max: 250},
	"resting_heart_rate":      {Min: 28, Max: 150},
	"walking_heart_rate":      {Min: 40, Max: 200},
	"oxygen_saturation":       {Min: 70, Max: 100},
	"blood_oxygen_saturation": {Min: 70, Max: 100},
	"respiratory_rate":        {Min: 4, Max: 50},
	"body_mass":               {Min: 20, Max: 300},
	"body_fat_percentage":     {Min: 3, Max: 70},
	"vo2_max":                 {Min: 10, Max: 90},
	"step_count":              {Min: 0, Max: 100000},
	"active_energy":           {Min: 0, Max: 15000},
	"basal_energy_burned":     {Min: 0, Max: 5000},
	"apple_exercise_time":     {Min: 0, Max: 1440}, // minutes/day; 24h hard ceiling
	"apple_stand_time":        {Min: 0, Max: 1440},
	"flights_climbed":         {Min: 0, Max: 1000},
	"sleep_total":             {Min: 0, Max: 14},
	"sleep_deep":              {Min: 0, Max: 8},
	"sleep_rem":               {Min: 0, Max: 8},
	"sleep_core":              {Min: 0, Max: 12},
	"sleep_unspecified":       {Min: 0, Max: 14}, // coarse asleep total — sources without stages
	"sleep_awake":             {Min: 0, Max: 6},
	"night_sleep_total":       {Min: 0, Max: 14},  // matches sleep_total
	"nap_total":               {Min: 0, Max: 8},   // pathological if >8h of naps
	"wrist_temperature":       {Min: 25, Max: 42}, // °C; pyrexia cap
	// Rhythm and effort types added with the live HealthKit ingress expansion.
	"breathing_disturbances":         {Min: 0, Max: 120}, // count/hr during sleep; 120 is one per 30 s
	"workout_effort_score":           {Min: 0, Max: 10},  // Apple Effort scale
	"estimated_workout_effort_score": {Min: 0, Max: 10},
	"basal_body_temperature":         {Min: 34, Max: 39}, // °C; morning oral/wrist reading
	// Sensitive categories (cycle, symptoms, mood): ordinals chosen by the
	// HealthKit ingress catalog, never raw HealthKit enum values.
	"menstrual_flow":                                 {Min: 0, Max: 3},
	"menstrual_cycle_start":                          {Min: 0, Max: 1},
	"intermenstrual_bleeding":                        {Min: 0, Max: 1},
	"ovulation_test_result":                          {Min: 0, Max: 2},
	"mood_valence":                                   {Min: -1, Max: 1},
	"mood_valence_daily":                             {Min: -1, Max: 1},
	"symptom_abdominal_cramps":                       {Min: 0, Max: 3},
	"symptom_acne":                                   {Min: 0, Max: 3},
	"symptom_bladder_incontinence":                   {Min: 0, Max: 3},
	"symptom_bloating":                               {Min: 0, Max: 3},
	"symptom_breast_pain":                            {Min: 0, Max: 3},
	"symptom_chest_tightness_or_pain":                {Min: 0, Max: 3},
	"symptom_chills":                                 {Min: 0, Max: 3},
	"symptom_constipation":                           {Min: 0, Max: 3},
	"symptom_coughing":                               {Min: 0, Max: 3},
	"symptom_diarrhea":                               {Min: 0, Max: 3},
	"symptom_dizziness":                              {Min: 0, Max: 3},
	"symptom_dry_skin":                               {Min: 0, Max: 3},
	"symptom_fainting":                               {Min: 0, Max: 3},
	"symptom_fatigue":                                {Min: 0, Max: 3},
	"symptom_fever":                                  {Min: 0, Max: 3},
	"symptom_generalized_body_ache":                  {Min: 0, Max: 3},
	"symptom_hair_loss":                              {Min: 0, Max: 3},
	"symptom_headache":                               {Min: 0, Max: 3},
	"symptom_heartburn":                              {Min: 0, Max: 3},
	"symptom_hot_flashes":                            {Min: 0, Max: 3},
	"symptom_loss_of_smell":                          {Min: 0, Max: 3},
	"symptom_loss_of_taste":                          {Min: 0, Max: 3},
	"symptom_lower_back_pain":                        {Min: 0, Max: 3},
	"symptom_memory_lapse":                           {Min: 0, Max: 3},
	"symptom_nausea":                                 {Min: 0, Max: 3},
	"symptom_night_sweats":                           {Min: 0, Max: 3},
	"symptom_pelvic_pain":                            {Min: 0, Max: 3},
	"symptom_rapid_pounding_or_fluttering_heartbeat": {Min: 0, Max: 3},
	"symptom_runny_nose":                             {Min: 0, Max: 3},
	"symptom_shortness_of_breath":                    {Min: 0, Max: 3},
	"symptom_sinus_congestion":                       {Min: 0, Max: 3},
	"symptom_skipped_heartbeat":                      {Min: 0, Max: 3},
	"symptom_sore_throat":                            {Min: 0, Max: 3},
	"symptom_vaginal_dryness":                        {Min: 0, Max: 3},
	"symptom_vomiting":                               {Min: 0, Max: 3},
	"symptom_wheezing":                               {Min: 0, Max: 3},
	"symptom_mood_changes":                           {Min: 0, Max: 3},
	"symptom_sleep_changes":                          {Min: 0, Max: 3},
}

// IsImpossible reports whether (metric, value) is outside the physiological
// range for that metric. Metrics without a configured range always return
// false (safe default — better to keep an unvalidated point than to drop it
// blindly). NaN is always impossible.
func IsImpossible(metric string, value float64) bool {
	if value != value { // NaN check without importing math
		return true
	}
	r, ok := qualityRanges[metric]
	if !ok {
		return false
	}
	return value < r.Min || value > r.Max
}

// QualityRange returns the configured range for a metric and whether it
// exists. Used by the audit reporter and by tests.
func QualityRange(metric string) (min, max float64, ok bool) {
	r, found := qualityRanges[metric]
	if !found {
		return 0, 0, false
	}
	return r.Min, r.Max, true
}
