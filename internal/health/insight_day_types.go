package health

import "time"

// Client-facing shapes of the insight_day/1 revision (insights v2, design
// docs/ai-plans/2026-12-06-insights-v2-design.md section 6). Every field is
// optional for released clients: the iOS app decodes unknown or missing fields
// leniently and keeps reading primary, changes[] and domains[]. Texts are
// resolved by internal/insight from the presentation catalog; this package
// only carries the data.

// InsightVerdict is the verdict of the day: a title that depends on the time
// of day, one reason, one action, and when it was assessed or updated.
type InsightVerdict struct {
	Routine bool `json:"-"`
	// WordingState is the state of the AI wording of the conclusion; ready means
	// Title and Reason are worded by AI.
	WordingState string `json:"-"`
	// Conclusion is the key of the one conclusion of the day (pause, enough,
	// recover, bed, easy, low, room, catch_up, quiet, calm, usual) when the verdict
	// is worded from it. Reason then ends with the advice and there is no action.
	Conclusion string `json:"conclusion,omitempty"`
	// State is ready, night (the new day began by date but it is still before
	// the usual wake time and no night has arrived: a bedtime nudge, no
	// assessment), preliminary (past the usual wake time, before the morning
	// cap, still no night: a provisional verdict from pulse and HRV that the
	// night will update), waiting_sleep, stale_watch (the watch has been
	// silent), no_measurements (it synced recently but sent no resting heart
	// rate or HRV yet) or updating (the revision of this snapshot is still being
	// calculated). Clients must render an unknown state as a calm status with
	// the server title.
	State string `json:"state" jsonschema:"enum=ready,enum=night,enum=preliminary,enum=waiting_sleep,enum=stale_watch,enum=no_measurements,enum=updating"`
	// Mode is the today_decision mode the verdict rests on.
	Mode string `json:"mode,omitempty"`
	// Title is the localized headline for the current part of the day.
	Title string `json:"title"`
	// Badge is a short localized label shown next to the title ("Preliminary"
	// for the preliminary state); empty otherwise.
	Badge string `json:"badge,omitempty"`
	// DayPart is morning, day or evening (profile time).
	DayPart string `json:"day_part" jsonschema:"enum=morning,enum=day,enum=evening"`
	// Reason is one short sentence without the numbers of the rings.
	Reason string `json:"reason,omitempty"`
	// Action is the single action of the whole screen.
	Action *InsightAction `json:"action,omitempty"`
	// Readiness is the final readiness of the same briefing capture the
	// verdict was built from, equal to readiness_today.
	Readiness *int `json:"readiness,omitempty"`
	// AssessedAt is when the delivered morning revision was captured (the
	// current revision without a delivery); AssessedLabel is its caption.
	AssessedAt    *time.Time `json:"assessed_at,omitempty"`
	AssessedLabel string     `json:"assessed_label,omitempty"`
	// UpdatedAt, UpdateReason and UpdateLabel are present only when the mode
	// or the reason of the current revision differ from the delivered one.
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
	UpdateReason string     `json:"update_reason,omitempty" jsonschema:"enum=sleep_corrected,enum=illness_signal,enum=recovery_changed,enum=other"`
	UpdateLabel  string     `json:"update_label,omitempty"`
	// ReasonFindingKey names the finding the reason comes from.
	ReasonFindingKey string `json:"reason_finding_key,omitempty"`
	// Revision identifies the insight_day revision the screen shows.
	Revision *InsightRevisionInfo `json:"revision,omitempty"`
}

// NormChange announces that the usual activity of the person has moved. It is
// shown for a few days after Date.
type NormChange struct {
	Date      string `json:"date"`
	Direction string `json:"direction" jsonschema:"enum=up,enum=down"`
	Title     string `json:"title"`
	Text      string `json:"text"`
	// Steps compares the earlier and the new usual day; empty when unknown.
	Steps string `json:"steps,omitempty"`
}

// InsightAction is an action id from the shared vocabulary with its text.
type InsightAction struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// InsightRevisionInfo says which revision a response is built from. Source is
// exact (the desired input hash is published), delivered (the revision of the
// morning delivery stands in while the desired one is calculated), published (with no delivery yet, the
// latest published revision of the day stands in, for display only) or fallback (verdict and readiness of
// the briefing only, no findings).
type InsightRevisionInfo struct {
	Source    string `json:"source" jsonschema:"enum=exact,enum=delivered,enum=published,enum=fallback"`
	InputHash string `json:"input_hash,omitempty"`
	PolicyRev string `json:"policy_rev,omitempty"`
}

// InsightMonitorTile is one tile of the health monitor.
type InsightMonitorTile struct {
	Key   string `json:"key" jsonschema:"enum=resting_hr,enum=hrv,enum=respiratory_rate,enum=wrist_temp,enum=spo2,enum=sleep_duration"`
	Label string `json:"label"`
	// Value is the number the tile shows; for the wrist temperature it is the
	// deviation from the personal norm. ValueText is the formatted value with
	// its unit.
	Value     *float64 `json:"value,omitempty"`
	ValueText string   `json:"value_text,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	// UsualLow and UsualHigh bound the personal range of the last 30 days.
	UsualLow  *float64 `json:"usual_low,omitempty"`
	UsualHigh *float64 `json:"usual_high,omitempty"`
	RangeText string   `json:"range_text,omitempty"`
	// State partial (insight_day/4): the value is the receipt day's own
	// resting heart rate or HRV, which Apple Health still refines during the
	// day; it is shown without a verdict and is neither adverse nor favorable.
	State string `json:"state" jsonschema:"enum=usual,enum=above,enum=below,enum=insufficient,enum=partial"`
	// StateLabel is the localized status word ("as usual", "above usual").
	StateLabel string `json:"state_label"`
	// Adverse marks a deviation in the bad direction (warning colour).
	Adverse bool `json:"adverse,omitempty"`
	// Favorable marks a deviation in the good direction (good colour) of a
	// metric with a good direction. Within usual, insufficient, partial and
	// metrics without a good direction it is false (neutral).
	Favorable bool   `json:"favorable,omitempty"`
	AsOf      string `json:"as_of,omitempty"`
	// Note says how the value was taken ("overnight" for breathing and SpO2).
	Note           string `json:"note,omitempty"`
	ExplanationKey string `json:"explanation_key,omitempty"`
}

// InsightFinding is one card of "what to look at": a fact and the personal norm.
// It never carries advice: the only action is the verdict's.
type InsightFinding struct {
	Key       string `json:"key"`
	Kind      string `json:"kind" jsonschema:"enum=signal,enum=combined,enum=multiday,enum=trend_positive"`
	Direction string `json:"direction,omitempty"`
	Novelty   string `json:"novelty" jsonschema:"enum=new,enum=repeat,enum=chronic"`
	Rank      int    `json:"rank,omitempty"`
	Safety    bool   `json:"safety,omitempty"`
	// Text is the fact line; Detail is the personal norm line shown on tap.
	Text           string                  `json:"text"`
	Detail         string                  `json:"detail,omitempty"`
	ExplanationKey string                  `json:"explanation_key,omitempty"`
	Destination    DailyInsightDestination `json:"destination"`
}

// InsightEvening is the sleep landmark shown from 19:00 profile time.
type InsightEvening struct {
	Wake    string `json:"wake"`
	Bedtime string `json:"bedtime"`
	Text    string `json:"text"`
}
