package storage

import "context"

// The unified time grid (schema contract 33) keeps three typed layers on one
// hourly axis: what was measured, the personal baselines a composite is
// compared with, and the composites themselves. Every composite row carries
// the inputs and denominators it was computed from (its receipt) and its rule
// version, so a past number can be explained without re-running windows.
// Columns of later phases (energy, day stress) exist from the start and stay
// NULL until their phase; later phases change only dbt models.
//
// Axis: a row is one tenant-local wall hour (date, local_hour), the same key
// hourly_metrics and daily_scores already use, so hours always add up to the
// day. hour_utc is that hour's instant, for joins with other clocks. Archived
// XML offsets are export-time, so two label dates can name one instant; the
// wall key keeps them apart. On a fall-back day the repeated hour is one row
// covering both, as in hourly_metrics. A missing hour has no row.
//
// Only offline provisioning and fleet migrations may install these objects.
func (s *DB) ensureGridSchema(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, gridSchemaDDL)
	return err
}

// EnsureGridSchemaForTest installs the grid tables in a test schema that is not built
// by the contract migration.
func (s *DB) EnsureGridSchemaForTest(ctx context.Context) error { return s.ensureGridSchema(ctx) }

const gridSchemaDDL = `
CREATE TABLE IF NOT EXISTS grid_hourly_measured (
	date TEXT NOT NULL,
	local_hour SMALLINT NOT NULL,
	hour_utc TIMESTAMPTZ NOT NULL,
	steps REAL,
	steps_source TEXT,
	active_kcal REAL,
	kcal_source TEXT,
	exercise_min REAL,
	hr_sum DOUBLE PRECISION,
	hr_n INTEGER NOT NULL DEFAULT 0,
	hr_slots SMALLINT NOT NULL DEFAULT 0,
	source_mode TEXT NOT NULL,
	ingestion TEXT NOT NULL,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date, local_hour)
);

CREATE TABLE IF NOT EXISTS grid_daily_measured (
	date TEXT PRIMARY KEY,
	steps REAL,
	active_kcal REAL,
	exercise_min REAL,
	hours_with_data SMALLINT NOT NULL,
	worn_hours SMALLINT NOT NULL,
	wear_minutes INTEGER NOT NULL,
	low_wear BOOLEAN NOT NULL,
	source_mode TEXT NOT NULL,
	ingestion TEXT NOT NULL,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS grid_daily_baselines (
	date TEXT PRIMARY KEY,
	usual_steps_mean DOUBLE PRECISION,
	usual_steps_median DOUBLE PRECISION,
	steps_days SMALLINT NOT NULL,
	usual_kcal_mean DOUBLE PRECISION,
	usual_kcal_median DOUBLE PRECISION,
	kcal_days SMALLINT NOT NULL,
	usual_pace JSONB,
	hrv_mean_ln DOUBLE PRECISION,
	hrv_sd_ln DOUBLE PRECISION,
	hrv_base_nights SMALLINT NOT NULL DEFAULT 0,
	hrv_base_fresh SMALLINT NOT NULL DEFAULT 0,
	hrv_cohort TEXT,
	rhr_mean DOUBLE PRECISION,
	rhr_sd DOUBLE PRECISION,
	rhr_base_nights SMALLINT NOT NULL DEFAULT 0,
	rhr_base_fresh SMALLINT NOT NULL DEFAULT 0,
	rhr_cohort TEXT,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL,
	rest_hr_center DOUBLE PRECISION,
	rest_hr_spread DOUBLE PRECISION,
	rest_base_days SMALLINT,
	rest_base_hours SMALLINT,
	rest_base_kind TEXT,
	stress_p90 REAL,
	stress_p90_days SMALLINT
);

CREATE TABLE IF NOT EXISTS grid_hourly_composites (
	date TEXT NOT NULL,
	local_hour SMALLINT NOT NULL,
	hour_utc TIMESTAMPTZ NOT NULL,
	steps_so_far REAL,
	kcal_so_far REAL,
	load_pct REAL,
	load_f4 SMALLINT,
	usual_pace_pct REAL,
	load_version INTEGER,
	energy_bank SMALLINT,
	energy_drain REAL,
	energy_restore REAL,
	energy_version INTEGER,
	hr_load_z REAL,
	stress_version INTEGER,
	flags TEXT[] NOT NULL DEFAULT '{}',
	computed_at TIMESTAMPTZ NOT NULL,
	rest_hour BOOLEAN,
	stress_z REAL,
	day_stress_so_far REAL,
	PRIMARY KEY (date, local_hour)
);

CREATE TABLE IF NOT EXISTS grid_daily_composites (
	date TEXT PRIMARY KEY,
	load_pct REAL,
	load_f4 SMALLINT,
	load_version INTEGER,
	night_hrv DOUBLE PRECISION,
	night_rhr DOUBLE PRECISION,
	night_hrv_z REAL,
	night_rhr_z REAL,
	night_hrv_quality TEXT,
	night_hrv_capped BOOLEAN NOT NULL DEFAULT false,
	night_version INTEGER,
	energy_eod SMALLINT,
	energy_version INTEGER,
	day_stress REAL,
	stress_version INTEGER,
	flags TEXT[] NOT NULL DEFAULT '{}',
	computed_at TIMESTAMPTZ NOT NULL,
	rest_hours SMALLINT
);

CREATE TABLE IF NOT EXISTS grid_pending_settled (
	date TEXT NOT NULL,
	layer TEXT NOT NULL,
	noted_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date, layer)
);

-- Contract 34 (grid rule 3, day stress): additive, nullable columns. A tenant
-- built on contract 33 gets them here; a new tenant has them from CREATE.
ALTER TABLE grid_daily_baselines ADD COLUMN IF NOT EXISTS rest_hr_center DOUBLE PRECISION;
ALTER TABLE grid_daily_baselines ADD COLUMN IF NOT EXISTS rest_hr_spread DOUBLE PRECISION;
ALTER TABLE grid_daily_baselines ADD COLUMN IF NOT EXISTS rest_base_days SMALLINT;
ALTER TABLE grid_daily_baselines ADD COLUMN IF NOT EXISTS rest_base_hours SMALLINT;
ALTER TABLE grid_daily_baselines ADD COLUMN IF NOT EXISTS rest_base_kind TEXT;
ALTER TABLE grid_daily_baselines ADD COLUMN IF NOT EXISTS stress_p90 REAL;
ALTER TABLE grid_daily_baselines ADD COLUMN IF NOT EXISTS stress_p90_days SMALLINT;
ALTER TABLE grid_hourly_composites ADD COLUMN IF NOT EXISTS rest_hour BOOLEAN;
ALTER TABLE grid_hourly_composites ADD COLUMN IF NOT EXISTS stress_z REAL;
ALTER TABLE grid_hourly_composites ADD COLUMN IF NOT EXISTS day_stress_so_far REAL;
ALTER TABLE grid_daily_composites ADD COLUMN IF NOT EXISTS rest_hours SMALLINT;

-- Contract 35: the illness signal of a past day, computed after the fact from
-- the data as it is now (illness_daily.go). It is kept for research and caps the
-- history verdict of that day. A row computed before the day settled is
-- provisional and is recomputed on the next read.
CREATE TABLE IF NOT EXISTS grid_daily_illness (
	date TEXT PRIMARY KEY,
	confidence TEXT NOT NULL,
	pattern TEXT,
	suspicion JSONB NOT NULL,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

-- Contract 36: the morning readiness of each day, written by the grid pass
-- (grid rule 4, grid_readiness.go) with the reader and macro the briefing uses.
-- receipt is the exact scored input; provisional marks today's row.
CREATE TABLE IF NOT EXISTS grid_daily_readiness (
	date TEXT PRIMARY KEY,
	raw_score SMALLINT,
	display_score SMALLINT,
	status TEXT NOT NULL,
	confidence TEXT NOT NULL,
	cap_reason TEXT NOT NULL,
	present_weight REAL,
	components TEXT[] NOT NULL DEFAULT '{}'::text[],
	night_hr REAL,
	night_hrv REAL,
	night_hrv_quality TEXT,
	latest_night_hr JSONB,
	latest_night_hrv JSONB,
	receipt JSONB NOT NULL,
	formula_version INTEGER NOT NULL,
	rule_version INTEGER NOT NULL,
	provisional BOOLEAN NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

-- Contract 37: the energy verdict of each day, written by the grid pass (grid
-- rule 5, grid_verdict.go) with grid_energy_verdict_v1: the morning capacity of
-- the day, the bands from the mornings of the 180 days before, the day's stress
-- flags (daily_scores.stress_flags) and illness (grid_daily_illness) as safety
-- inputs. A day without a usable morning has no row; provisional marks today.
CREATE TABLE IF NOT EXISTS grid_daily_verdict (
	date TEXT PRIMARY KEY,
	verdict TEXT NOT NULL,
	reason TEXT NOT NULL,
	morning_capacity SMALLINT NOT NULL,
	band_mode TEXT NOT NULL,
	band_rest SMALLINT NOT NULL,
	band_recovery SMALLINT NOT NULL,
	band_push SMALLINT NOT NULL,
	band_used_days INTEGER NOT NULL,
	stress_flags TEXT[] NOT NULL DEFAULT '{}'::text[],
	illness_confidence TEXT,
	illness_pattern TEXT,
	rule_version INTEGER NOT NULL,
	provisional BOOLEAN NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

-- Contract 39: the language-neutral briefing results of each date, written by
-- the grid pass (grid rule 7, grid_guidance.go) from the same morning window as
-- grid_daily_readiness: the headline verdict (NULL: no headline), the card
-- trends, the weekly sleep summary, the dashboard sleep quality and the section
-- results. The briefing renders them in its language. provisional marks today.
CREATE TABLE IF NOT EXISTS grid_daily_guidance (
	date TEXT PRIMARY KEY,
	headline JSONB,
	trends JSONB NOT NULL,
	weekly_sleep JSONB,
	sleep_quality JSONB NOT NULL,
	sections JSONB NOT NULL,
	rule_version INTEGER NOT NULL,
	provisional BOOLEAN NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

-- Contract 40: the raw-table inputs of each date's briefing window, written by
-- the grid pass (grid rule 8, grid_inputs.go): the date's raw-point values
-- (fresh, NULL when the date has none), the per-source-max daily sums of
-- night_sleep_total and nap_total, the daily AVG of wrist_temperature, the
-- hourly active energy and the per-source sleep breakdown. observed marks a date with an hourly observation, so
-- the briefing keeps its date without the raw tables. provisional marks today.
CREATE TABLE IF NOT EXISTS grid_daily_inputs (
	date TEXT PRIMARY KEY,
	observed BOOLEAN NOT NULL,
	fresh JSONB,
	night_sleep_total DOUBLE PRECISION,
	nap_total DOUBLE PRECISION,
	wrist_temp DOUBLE PRECISION,
	active_energy_today DOUBLE PRECISION NOT NULL,
	sleep_sources JSONB NOT NULL,
	rule_version INTEGER NOT NULL,
	provisional BOOLEAN NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

-- Contract 41: the night values the health monitor and the Today facts read,
-- per wake date, written by the grid pass (grid rule 9, grid_nights.go): the
-- night heart rate and HRV observation (night, NULL without a night), the
-- baselines that judge them, the ordered observed-night points of breathing
-- rate, SpO2 and wrist temperature, and the sleep hours of the sleep tile. For
-- the unsettled dates also the recorded episode of the night version
-- episode_key and its sleep phase fact. provisional marks today.
CREATE TABLE IF NOT EXISTS grid_daily_nights (
	date TEXT PRIMARY KEY,
	night JSONB,
	hr_baseline JSONB NOT NULL,
	hrv_baseline JSONB NOT NULL,
	resp_points DOUBLE PRECISION[] NOT NULL,
	spo2_points DOUBLE PRECISION[] NOT NULL,
	wrist_points DOUBLE PRECISION[] NOT NULL,
	sleep_hours DOUBLE PRECISION,
	episode_key TEXT,
	episode JSONB,
	episode_status TEXT,
	sleep_phase JSONB,
	rule_version INTEGER NOT NULL,
	provisional BOOLEAN NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

-- Contract 45: what every device measured, written by the grid pass (grid rule
-- 13, device_nights.go). Night channels (hr, hrv, sleep, resp, spo2) are keyed by
-- wake date, rhr by calendar date. value of sleep is the hours asleep by the
-- device's own stages; reason says why a recorded night has no usable sleep. The
-- other channels have a row only with a value. window_source names the device
-- whose sleep window was read; quality is the kind of stages of sleep and the
-- sample quality of hrv.
CREATE TABLE IF NOT EXISTS grid_device_nights (
	date TEXT NOT NULL,
	channel TEXT NOT NULL,
	source TEXT NOT NULL,
	epoch TEXT NOT NULL,
	window_source TEXT,
	value DOUBLE PRECISION,
	n INTEGER,
	coverage DOUBLE PRECISION,
	quality TEXT,
	reason TEXT,
	provisional BOOLEAN NOT NULL,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date, channel, source)
);

-- Contract 46 (grid rule 14): the norm of the same device for that night
-- (device_norm_v1; hrv in ln ms), and the device that leads the night and the day
-- of each date (lead_device_v1). auto_source, candidate and candidate_days are the
-- state of the automatic choice, which goes on under a manual one.
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS norm_nights SMALLINT;
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS norm_fresh SMALLINT;
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS norm_mean DOUBLE PRECISION;
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS norm_sd DOUBLE PRECISION;
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS norm_reason TEXT;
-- Contract 47 (rule 3 of the device nights): what a night receipt carries, and on
-- sleep rows the total the device itself sent for the date.
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS hours_hit INTEGER;
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS window_hours DOUBLE PRECISION;
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS points_version TEXT;
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS sent_hours DOUBLE PRECISION;
-- Contract 48 (rule 5 of the device nights): the moments asleep of a sleep row, and
-- the sleep of each day by the stages of the one device its night is read from
-- (sleep_day_v1). A date without a row keeps the total the phone sent.
ALTER TABLE grid_device_nights ADD COLUMN IF NOT EXISTS asleep TSTZMULTIRANGE;
CREATE TABLE IF NOT EXISTS grid_sleep_days (
	date TEXT NOT NULL,
	source TEXT NOT NULL,
	night_hours DOUBLE PRECISION NOT NULL,
	nap_hours DOUBLE PRECISION NOT NULL,
	total_hours DOUBLE PRECISION NOT NULL,
	deep_hours DOUBLE PRECISION,
	rem_hours DOUBLE PRECISION,
	core_hours DOUBLE PRECISION,
	unspecified_hours DOUBLE PRECISION,
	awake_hours DOUBLE PRECISION,
	provisional BOOLEAN NOT NULL,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date)
);
-- Contract 50 (rule 3 of the sleep days): every date with sleep has a row, with the
-- ends of the very sleep its hours count and the time the night is over
-- (night_state_v1). A device without stages may have sent no main night.
ALTER TABLE grid_sleep_days ADD COLUMN IF NOT EXISTS method TEXT;
ALTER TABLE grid_sleep_days ADD COLUMN IF NOT EXISTS sleep_at TIMESTAMPTZ;
ALTER TABLE grid_sleep_days ADD COLUMN IF NOT EXISTS wake_at TIMESTAMPTZ;
ALTER TABLE grid_sleep_days ADD COLUMN IF NOT EXISTS usual_hours DOUBLE PRECISION;
ALTER TABLE grid_sleep_days ADD COLUMN IF NOT EXISTS over_at TIMESTAMPTZ;
ALTER TABLE grid_sleep_days ADD COLUMN IF NOT EXISTS over_reason TEXT;
ALTER TABLE grid_sleep_days ALTER COLUMN night_hours DROP NOT NULL;
ALTER TABLE grid_sleep_days ALTER COLUMN nap_hours DROP NOT NULL;
CREATE TABLE IF NOT EXISTS grid_lead_device (
	date TEXT NOT NULL,
	role TEXT NOT NULL,
	source TEXT NOT NULL,
	reason TEXT NOT NULL,
	auto_source TEXT NOT NULL,
	candidate TEXT,
	candidate_days SMALLINT NOT NULL,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date, role)
);

-- Contract 38: the sleep results of each wake date, written by the grid pass
-- (grid rule 6, grid_sleep.go). Sleep regularity (SRI, sleep_regularity_result)
-- is anchored at the date: the 14 completed local days before it. provisional
-- marks today.
CREATE TABLE IF NOT EXISTS grid_daily_sleep (
	date TEXT PRIMARY KEY,
	sri REAL,
	sri_nights SMALLINT NOT NULL,
	sri_status TEXT NOT NULL,
	sri_preferred_source TEXT NOT NULL DEFAULT '',
	rule_version INTEGER NOT NULL,
	provisional BOOLEAN NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);

-- Contract 43: the conclusion layer (grid rule 11, grid_conclusion.go).
-- grid_hourly_conclusions holds the day's one conclusion at every local hour 4..23
-- with the values behind it, for the last 400 days; hours of today after now say
-- what holds if nothing new arrives.
CREATE TABLE IF NOT EXISTS grid_hourly_conclusions (
	date TEXT NOT NULL,
	local_hour SMALLINT NOT NULL,
	kind TEXT NOT NULL,
	part TEXT NOT NULL,
	reasons TEXT[] NOT NULL,
	night_partial BOOLEAN NOT NULL,
	has_data BOOLEAN NOT NULL,
	score DOUBLE PRECISION,
	score_usual DOUBLE PRECISION,
	sleep DOUBLE PRECISION,
	sleep_usual DOUBLE PRECISION,
	sleep_3 DOUBLE PRECISION,
	illness TEXT,
	data_hour SMALLINT,
	load DOUBLE PRECISION,
	load_usual DOUBLE PRECISION,
	bank DOUBLE PRECISION,
	bank_usual DOUBLE PRECISION,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date, local_hour)
);

-- What the person was told, in order: a row per changed conclusion of a day, why
-- it changed (change, cause) and what the server knew then (memory). Written for
-- today only; a rebuild never rewrites it.
CREATE TABLE IF NOT EXISTS grid_day_conclusions (
	date TEXT NOT NULL,
	revision INTEGER NOT NULL,
	local_hour SMALLINT NOT NULL,
	kind TEXT NOT NULL,
	part TEXT NOT NULL,
	reasons TEXT[] NOT NULL,
	night_partial BOOLEAN NOT NULL,
	score DOUBLE PRECISION,
	sleep DOUBLE PRECISION,
	illness TEXT,
	past_hour SMALLINT,
	past_load DOUBLE PRECISION,
	past_bank DOUBLE PRECISION,
	change TEXT NOT NULL,
	cause TEXT,
	previous_kind TEXT,
	memory JSONB NOT NULL,
	rule_version INTEGER NOT NULL,
	published_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date, revision)
);

-- The activity norm of each day (norm_shift_v1): the last announced norm, the
-- days the new one has held, and direction 1 / -1 on the day a shift is called.
CREATE TABLE IF NOT EXISTS grid_daily_norm (
	date TEXT PRIMARY KEY,
	ref_steps DOUBLE PRECISION,
	ref_kcal DOUBLE PRECISION,
	ref_device TEXT,
	run SMALLINT NOT NULL,
	last_shift TEXT,
	last_direction SMALLINT,
	index_pct DOUBLE PRECISION,
	direction SMALLINT NOT NULL,
	old_steps DOUBLE PRECISION,
	old_kcal DOUBLE PRECISION,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL
);`
