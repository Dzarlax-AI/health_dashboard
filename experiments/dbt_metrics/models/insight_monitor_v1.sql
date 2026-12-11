{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- Monitor tiles of insight_day/1 for the receipt day (age 0) and the day before
-- (age 1; the findings need yesterday's state). Everything comes from the
-- receipt series. Personal norm: median and MAD * 1.4826 of the 30 days before
-- the tile day. Usual range: median -/+ max(z * sd, min_delta).
-- Order of the reasons for "insufficient": no_value_today, few_samples,
-- zero_spread, implausible.
--
-- insight_day/4, keys with partial_today: the receipt day's own value is
-- partial (Apple Health refines it during the day; the receipt is always taken
-- on its own day). Such a key has two rows per age: the shown row (tile day
-- d - age; with a value on the receipt day itself the state is "partial") and
-- the judged row of the last complete day (tile day d - age - 1) that the
-- findings read. Every other tile, and every tile of /1 to /3, has one row that
-- is both shown and judged.
--
-- insight_day/5: resting_hr and hrv are night values per wake date (the night
-- series of readiness, S4-1). The split applies only while the receipt says the
-- key's night of the receipt day is provisional (inputs.provisional lists the
-- key: the morning before the noon commitment, S4-5); then the shown row has
-- state "partial" with state_reason "provisional_night" (the preliminary
-- night). A committed night is one row, shown and judged like any other tile.
-- A night that is not there gives the latest night value with its date.
--
-- insight_day/6: the "implausible" rule does not apply to the night keys
-- resting_hr and hrv. max_jump was sized for calendar-day averages; a night
-- median is not a single reading, and a genuine first-night rise is the signal
-- to show. Other keys keep max_jump. Formulas 1 to 5 replay unchanged.
--
-- insight_day/7 (science audit, stage 5): resting_hr and hrv are judged against
-- the readiness night baseline of the tile day, which the receipt carries in
-- inputs.night_baselines.<key>.<tile date> (Go, health.BuildNightBaseline: nights
-- D-29..D-7 of the cohort of the night of D, at least 7, mean and population SD
-- with the spread floor 1 bpm / ln(1.05)), not against the median/MAD of the
-- receipt series. HRV is judged on the ln scale: the usual range is
-- center -/+ max(z * spread, ln(1 + min_delta / exp(center))), i.e. min_delta ms
-- above the baseline center, and usual_low / usual_high / median are returned in
-- ms (exp). Resting HR stays linear. A baseline that is warming (cohort_warming)
-- or absent from the receipt (few_samples) gives state "insufficient" but the
-- value is still shown with its date. Other keys, and formulas 1 to 6, are
-- unchanged (the judged columns equal the old ones there).
-- lag is the tile day's distance from the receipt
-- day; the statistics depend on it only.
with tiles as (
    select r.input_hash, r.d, r.policy, r.inputs, r.formula_version, a.age, b.shown, b.judged, a.age + b.shift as lag,
           r.d - a.age - b.shift as ref_day, sp.split,
           m.cfg, m.ord::int as ord, m.cfg->>'key' as key
    from {{ ref('insight_receipts_v1') }} r
    cross join (values (0), (1)) a(age)
    cross join lateral jsonb_array_elements(r.policy->'monitor') with ordinality m(cfg, ord)
    cross join lateral (
        select coalesce((m.cfg->>'partial_today')::boolean is true
                        and case when r.formula_version >= 5
                                 then jsonb_typeof(r.inputs->'provisional') = 'array' and (r.inputs->'provisional') ? (m.cfg->>'key')
                                 else r.formula_version = 4 end, false) as split
    ) sp
    cross join lateral (
        select * from (values (true, not sp.split, 0), (false, true, 1)) v(shown, judged, shift)
        where v.shift = 0 or sp.split
    ) b
), lags as (
    select distinct input_hash, lag, ref_day, key, (policy->>'window_days')::int as window_days from tiles
), samples as (
    select t.input_hash, t.lag as age, t.key, s.value
    from lags t
    join {{ ref('insight_series_v1') }} s
      on s.input_hash = t.input_hash and s.key = t.key and s.usable
     and s.day between t.ref_day - t.window_days and t.ref_day - 1
), stats as (
    {{ insight_baseline_stats() }}
), observed as (
    select t.input_hash, t.d, t.formula_version, t.age, t.shown, t.judged, t.lag, t.split, t.ref_day, t.ord, t.key, t.cfg,
           (t.cfg->>'min_delta')::float8 as min_delta,
           (t.cfg->>'max_jump')::float8 as max_jump,
           (t.cfg->>'deviation')::boolean is true as deviation,
           (t.policy->>'z')::float8 as z,
           case when t.key = 'sleep_duration' then (t.policy->>'sleep_min_nights')::int
                else (t.policy->>'min_samples')::int end as min_samples,
           coalesce(st.sample_count, 0) as n, st.median, st.sd,
           v0.value as v, v1.value as v_prev, lastv.value as last_value, lastv.day as last_day,
           nb.night_base, nb.b as nb
    from tiles t
    cross join lateral (
        select t.formula_version >= 7 and t.key in ('resting_hr', 'hrv') as night_base,
               case when t.formula_version >= 7 and t.key in ('resting_hr', 'hrv')
                         and jsonb_typeof(t.inputs->'night_baselines'->t.key->to_char(t.ref_day, 'YYYY-MM-DD')) = 'object'
                    then t.inputs->'night_baselines'->t.key->to_char(t.ref_day, 'YYYY-MM-DD') end as b
    ) nb
    left join stats st on st.input_hash = t.input_hash and st.age = t.lag and st.key = t.key
    left join {{ ref('insight_series_v1') }} v0
      on v0.input_hash = t.input_hash and v0.key = t.key and v0.day = t.ref_day and v0.usable
    left join {{ ref('insight_series_v1') }} v1
      on v1.input_hash = t.input_hash and v1.key = t.key and v1.day = t.ref_day - 1 and v1.usable
    left join lateral (
        select l.value, l.day from {{ ref('insight_series_v1') }} l
        where l.input_hash = t.input_hash and l.key = t.key and l.usable and l.day <= t.ref_day
        order by l.day desc limit 1
    ) lastv on true
), based as (
    -- jv / jc / jsd / jmd: the value, center, spread and min_delta on the judging
    -- scale. They equal v / median / sd / min_delta except for the /7 night keys.
    select o.*, b.*,
           case when o.night_base then b.nb_center else o.median end as jc,
           case when o.night_base then b.nb_spread else o.sd end as jsd,
           case when o.night_base and b.nb_ln then
                    case when b.nb_center is not null then ln(1 + o.min_delta / exp(b.nb_center)) end
                else o.min_delta end as jmd,
           case when o.night_base and b.nb_ln then case when o.v > 0 then ln(o.v) end
                else o.v end as jv
    from observed o
    cross join lateral (
        select o.nb->>'scale' = 'ln' as nb_ln,
               {{ insight_json_float("o.nb->'center'") }} as nb_center,
               {{ insight_json_float("o.nb->'spread'") }} as nb_spread,
               case when jsonb_typeof(o.nb->'n') = 'number' then (o.nb->>'n')::numeric::int end as nb_n,
               nullif(o.nb->>'reason', '') as nb_reason,
               o.nb is not null and nullif(o.nb->>'reason', '') is null as nb_usable
    ) b
), judged as (
    select o.*,
           greatest(o.z * o.jsd, o.jmd) as spread,
           o.max_jump is not null
             and not (o.formula_version >= 6 and o.key in ('resting_hr', 'hrv'))
             and abs(o.v - o.median) > o.max_jump
             and not (o.v_prev is not null and abs(o.v_prev - o.median) > o.max_jump
                      and sign(o.v_prev - o.median) = sign(o.v - o.median)) as implausible
    from based o
), stated as (
    select j.*,
           case when j.v is null then 'insufficient'
                when j.split and j.lag = 0 then 'partial'
                when j.night_base and (j.nb is null or j.nb_reason is not null or j.jv is null) then 'insufficient'
                when not j.night_base and j.n < j.min_samples then 'insufficient'
                when j.jsd is null or j.jsd = 0 or (j.night_base and j.jmd is null) then 'insufficient'
                when j.implausible then 'insufficient'
                when j.jv > j.jc + j.spread then 'above'
                when j.jv < j.jc - j.spread then 'below'
                else 'usual' end as state,
           case when j.v is null then 'no_value_today'
                when j.split and j.lag = 0 and j.formula_version >= 5 then 'provisional_night'
                when j.split and j.lag = 0 then 'partial_day'
                when j.night_base and j.nb is null then 'few_samples'
                when j.night_base and j.nb_reason is not null then j.nb_reason
                when j.night_base and j.jv is null then 'no_value_today'
                when not j.night_base and j.n < j.min_samples then 'few_samples'
                when j.jsd is null or j.jsd = 0 or (j.night_base and j.jmd is null) then 'zero_spread'
                when j.implausible then 'implausible' end as state_reason,
           -- the usual range exists whenever a state could be (a partial value is shown against it)
           case when j.night_base then j.nb_usable and j.jsd > 0 and j.jmd is not null
                else j.n >= j.min_samples and j.sd > 0 end as has_range
    from judged j
)
select input_hash, age, shown, judged, ord, key,
       cfg->>'domain' as domain, cfg->>'category' as category,
       (cfg->>'signal')::boolean is true as signal,
       cfg->>'adverse' as adverse_dir, cfg->>'unit' as unit,
       (cfg->>'decimals')::int as decimals, cfg->>'explanation_key' as explanation_key,
       state, state_reason,
       ((state = 'above' and cfg->>'adverse' = 'above') or (state = 'below' and cfg->>'adverse' = 'below')) as adverse,
       v, case when night_base and nb_ln then exp(jc) else jc end as median, jsd as sd,
       case when night_base then coalesce(nb_n, 0) else n end as sample_count, spread, deviation,
       -- a partial value is not judged, but the usual range it is shown against
       -- exists whenever a state could be (enough samples with a spread)
       -- (/7 HRV: the ln bounds back in ms)
       case when state in ('usual', 'above', 'below') or (state = 'partial' and has_range)
            then case when night_base and nb_ln then exp(jc - spread) else jc - spread end end as usual_low,
       case when state in ('usual', 'above', 'below') or (state = 'partial' and has_range)
            then case when night_base and nb_ln then exp(jc + spread) else jc + spread end end as usual_high,
       -- Tile value: the day's value (a deviation from the median for
       -- temperature); the last known value when today has none; nothing for an
       -- implausible jump. A deviation has no value until a baseline exists:
       -- an absolute reading in a "degrees from usual" field would mislead, and so
       -- would a deviation from fewer than min_samples days.
       -- (a partial value is always shown: it is the day so far, not a verdict)
       case when state = 'partial' then case when deviation then v - median else v end
            when state_reason = 'implausible' then null
            when deviation and (median is null or n < min_samples) then null
            when v is not null then case when deviation then v - median else v end
            else case when deviation then last_value - median else last_value end end as shown_value,
       case when v is not null then ref_day else last_day end as as_of,
       case when jsd > 0 then abs(jv - jc) / jsd end as z_abs
from stated
