{% macro readiness_score_v8(captures, materialization="") %}
/*
  Readiness formula 8 = formula 7 without the long-sleep penalty (science audit stage 7, sleep #11, hrv P10).
  readiness_score_v7 stays byte-identical for the formula 7 receipts. Changes:
    a. The duration penalty only lowers short sleep (7-day mean <5 h -1.5, <5.5 h -1, <6 h -0.5). Formula 7 also
       subtracted 0.5 at a 7-day mean >= 9.5 h and 1 at >= 10 h; long sleep no longer lowers the score. The
       positive sleep z stays clamped at +1.0, so long sleep cannot raise it without bound either.
    b. Today's night is counted once (sleep #14 d). Formula 7 compared today with the baseline (0.6) and the mean of
       positions 1..7 with the baseline (0.4), so today's night entered both terms. The trend term now uses the
       mean of the six previous nights (positions 2..7): sleep z = 0.6*(today - base)/sd + 0.4*(prior6 - base)/sd.
       The duration and variability penalties keep the 7-day window with today (sleep_recent, sleep_recent_sd).
    c. Extra display columns sleep_z_today, sleep_z_trend (the two terms before the 0.6/0.4 blend) and
       sleep_prior6 (the mean the trend term used); the explanation takes the terms instead of recomputing them.
  The headline is decided by readiness_headline_v6 (headline_v3), as in formula 7. Everything below describes
  formula 7.

  Readiness formula 7 = formula 6 with one spread definition and baseline freshness (science audit stage 5,
  baselines F4/F15, rule 7). readiness_score_v6 stays byte-identical for the formula 6 receipts. Changes:
    a. Heart-rate spread floor: the heart-rate z divides by greatest(sd_pop, 1 bpm), the floor of the shared
       night baseline (internal/health/night_baseline.go, NightSpreadFloorHRBpm) that the monitor
       (insight_day/7+) already uses; formula 6 divided by the unfloored SD (and gave 0 below 1e-9). The
       HRV ln floor ln(1.05) is unchanged. Readiness and the monitor now get the same z for the same night.
    b. Freshness: a night channel also needs at least FRESH_MIN_NIGHTS (3) baseline nights dated D-20..D-7
       (health.NightBaselineFreshMinNights). Otherwise the channel is absent (skip reason 'stale_baseline'):
       the night value is still shown, the score renormalizes over the other components, no penalty or cap.
    c. A night value <= 0 is not a measurement on either channel (formula 6 dropped it only from the HRV ln
       statistics): it is neither the night of D nor a baseline or recent night. Nights are counted in
       dates (one per wake date, distinct on date), as before.
    d. Extra display columns rhr_z_today, rhr_z_trend (the two parts of the heart-rate z before the 0.6/0.4
       blend and the sign), rhr_fresh_n and hrv_fresh_n.
    e. No stress headline cap (science audit stress §3.15): headline 'stress' no longer caps the score at 65;
       sleep_debt keeps its cap. headline_v3 also requires an autonomic signal (night HR or HRV) for stress.
  The headline is decided by readiness_headline_v6 (headline_v3: the same freshness and heart-rate floor).
  Everything below describes formula 6.

  Readiness formula 6 = formula 5 (docs/ai-plans/2026-12-08-readiness-v5-night-window.md, 3.4-3.6, O3, O4, O9)
  with the HRV z on the natural-log scale (science audit stand 4.E: linear night SDNN z was right-skewed,
  skew 0.72 and P(z>2) 7.6 %, ln SDNN gave skew 0.04 and P(z>2) 3.8 %). Everything below describes formula 5
  and holds for formula 6 except the HRV change stated here:
    hrv_z_today = (ln today - mean ln baseline) / sd_pop ln baseline
    hrv_z_trend = (mean ln recent - mean ln baseline) / sd_pop ln baseline
  over the same cohort and calendar windows; a night value <= 0 has no logarithm and is left out of the ln
  statistics (a night of D with value <= 0 gives no HRV z); the channel still needs MIN_BASELINE_NIGHTS
  baseline nights with a logarithm. The ln spread has the floor ln(1.05) (same as the shared night baseline,
  internal/health/night_baseline.go): the denominator is greatest(sd_ln, ln(1.05)), so a flat baseline no longer gives z = 0.
  The ms outputs (hrv_current_ms, hrv_recent7_mean_ms, hrv_baseline_mean_ms, hrv_baseline_sd_ms) stay linear
  and are display-only. Heart rate stays linear. The blend 0.6 / 0.4, the weight 0.40 and every other rule
  are those of formula 5. readiness_score_v5 stays byte-identical for the formula 5 receipts.
  readiness_score_v1 and readiness_score_v4 stay byte-identical for the v3 and v4 receipts. The
  weights (HRV 0.40, resting/night heart rate 0.25, sleep 0.35), the z blend (0.6 today + 0.4
  recent), the score scale, the sleep z clamp and the sleep penalties are those of formula 4.
  Changes against v4:
  1. Heart rate and HRV are night values, one per night (readiness_night_vitals_v1). The input
     columns night_hr and night_hrv are jsonb arrays of night objects
       {date, value, n, coverage_h, device, epoch, method, points_version}
     (date = wake date, text YYYY-MM-DD). Only nights of the same cohort as the night of
     target_date are used (device + epoch + method, null-safe equality); a night of another
     cohort never enters the baseline. Windows are calendar windows over the dates, not
     positions: today = the night dated target_date, recent = nights dated D-6..D (today
     included), baseline = nights dated D-29..D-7. A channel needs the night of D and at least
     MIN_BASELINE_NIGHTS (7) baseline nights; otherwise it is absent. Nights dated after D are
     ignored (as-of). Dates are unique per channel in the input.
  2. No HRV cap: hrv_provisional / hrv_sparse do not exist, the receipt fields Provisional and
     Samples are not read. hrv_quality (input night_hrv_quality, 'final' for n >= 4, 'limited'
     for n = 3) and the night n are display-only columns and never enter the score.
  3. A missing night, an absent baseline or a missing component gives no cap, no penalty and
     no debt (O9 a): the score renormalizes over the components present, at least MIN_COMPONENTS
     (2) of them; otherwise raw, display, band and the cap columns are NULL. components_used /
     components_total / components_basis ('full' for 3 of 3, 'partial' for 2 of 3) state the
     basis; the label "по 2 из 3" is built by the reader from components_used and components_total.
  4. Kept from v4: illness, headline and low-sleep-quality caps (the headline comes from headline_v2
     over the receipt's night series and its HeadlineSleep / HeadlineAwake, readiness_headline_v5). The sleep
     component is not a night-window series: it keeps the positional windows and the n >= 9
     rule of formula 4 on the `sleep` array. Its baseline_n is the count of positions beyond 7.
  Other input columns: case_id, profile, target_date (date or text), reader, captured, night_hrv_quality, sleep
  float8[], sleep_present, low_sleep_quality, illness, headline. Columns of the v4 shape not
  listed here (rhr, hrv, hrv_present, hrv_provisional, ...) are ignored. case_id is unique.
  The output carries every readiness_v3_columns() column.
*/
with consts as (
    select -2.5::float8 as sleep_z_min, 1.0::float8 as sleep_z_max, 2 as min_components,
           7 as min_baseline_nights, 3 as fresh_min_nights, 1.0::float8 as rhr_sd_floor
), base as {{ materialization }} (
    select c.*, c.target_date::date as d0 from {{ captures }} c
), night_rows as (
    select distinct on (c.case_id, x.ch, (e->>'date')::date)
           c.case_id, x.ch, c.d0, (e->>'date')::date as d, (e->>'value')::float8 as v,
           case when (e->>'value')::float8 > 0 then ln((e->>'value')::float8) end as lv,
           (e->>'n')::int as n, (e->>'coverage_h')::float8 as coverage_h,
           e->>'device' as device, e->>'epoch' as epoch, e->>'method' as method
    from base c
    cross join lateral (values ('rhr', c.night_hr), ('hrv', c.night_hrv)) x(ch, arr)
    cross join lateral jsonb_array_elements(case when jsonb_typeof(x.arr)='array' then x.arr else '[]'::jsonb end) e
    where (e->>'value') is not null and (e->>'date') is not null and (e->>'value')::float8 > 0
    order by c.case_id, x.ch, (e->>'date')::date
), night_today as (
    select * from night_rows where d = d0
), night_stats as (
    -- one row per (case, channel) that has the night of D; the cohort is that night's cohort
    select t.case_id, t.ch, t.v as today, t.lv as today_ln, t.n as today_n, t.coverage_h as today_coverage_h, t.device as today_device,
           count(*) as win_n,
           count(*) filter (where r.d >= r.d0 - 6) as recent_n,
           avg(r.v) filter (where r.d >= r.d0 - 6) as recent,
           count(*) filter (where r.d <= r.d0 - 7) as baseline_n,
           count(*) filter (where r.d between r.d0 - 20 and r.d0 - 7) as fresh_n,
           avg(r.v) filter (where r.d <= r.d0 - 7) as baseline,
           stddev_pop(r.v) filter (where r.d <= r.d0 - 7) as sd,
           count(r.lv) filter (where r.d <= r.d0 - 7) as baseline_ln_n,
           avg(r.lv) filter (where r.d >= r.d0 - 6) as recent_ln,
           avg(r.lv) filter (where r.d <= r.d0 - 7) as baseline_ln,
           stddev_pop(r.lv) filter (where r.d <= r.d0 - 7) as sd_ln
    from night_today t
    join night_rows r on r.case_id = t.case_id and r.ch = t.ch
         and r.d between r.d0 - 29 and r.d0
         and r.device is not distinct from t.device and r.epoch is not distinct from t.epoch
         and r.method is not distinct from t.method
    group by t.case_id, t.ch, t.v, t.lv, t.n, t.coverage_h, t.device
), stats as (
    select c.*, s.n as sleep_n,s.today as sleep_today,s.recent as sleep_recent,s.prior6 as sleep_prior6,
           s.baseline as sleep_base,s.sd as sleep_sd,s.recent_sd as sleep_recent_sd,s.baseline_n as sleep_baseline_n,
           case when s.recent<5 then -1.5 when s.recent<5.5 then -1
                when s.recent<6 then -0.5 else 0 end as sleep_duration_penalty,
           case when s.recent<0.1 then 0 when s.recent_sd/s.recent*100>25 then -0.5
                when s.recent_sd/s.recent*100>15 then -0.25 else 0 end as sleep_variability_penalty,
           r.today as rhr_today, r.recent as rhr_recent, r.baseline as rhr_base, r.sd as rhr_sd,
           r.win_n as rhr_n, r.baseline_n as rhr_baseline_n, r.recent_n as rhr_recent_n,
           r.today_n as rhr_night_n, r.today_coverage_h as rhr_coverage_h, r.today_device as rhr_device,
           r.fresh_n as rhr_fresh_n, h.fresh_n as hrv_fresh_n,
           h.today as current_ms, h.recent as recent7_mean_ms, h.baseline as baseline_mean_ms, h.sd as baseline_sd_ms,
           h.today_ln as hrv_ln_today, h.recent_ln as hrv_ln_recent, h.baseline_ln as hrv_ln_base, h.sd_ln as hrv_ln_sd,
           h.baseline_ln_n as hrv_baseline_ln_n,
           h.win_n as hrv_n, h.baseline_n as hrv_baseline_n, h.recent_n as hrv_recent_n,
           h.today_n as hrv_night_n, h.today_coverage_h as hrv_coverage_h, h.today_device as hrv_device
    from base c
    cross join lateral (
        select count(*) as n,max(v) filter(where pos=1) as today,
               avg(v) filter(where pos<=7) as recent,stddev_pop(v) filter(where pos<=7) as recent_sd,
               avg(v) filter(where pos between 2 and 7) as prior6,
               count(*) filter(where pos>7) as baseline_n,
               avg(v) filter(where pos>7) as baseline,stddev_pop(v) filter(where pos>7) as sd
        from unnest(c.sleep) with ordinality as a(v,pos)
    ) s
    left join night_stats r on r.case_id = c.case_id and r.ch = 'rhr'
    left join night_stats h on h.case_id = c.case_id and h.ch = 'hrv'
), contributions as (
    select stats.*,
        case when rhr_today is not null and rhr_baseline_n >= (select min_baseline_nights from consts)
                  and rhr_fresh_n >= (select fresh_min_nights from consts) then
            (rhr_today-rhr_base)/greatest(rhr_sd,(select rhr_sd_floor from consts))
        end as rhr_z_today_v,
        case when rhr_today is not null and rhr_baseline_n >= (select min_baseline_nights from consts)
                  and rhr_fresh_n >= (select fresh_min_nights from consts) then
            (rhr_recent-rhr_base)/greatest(rhr_sd,(select rhr_sd_floor from consts))
        end as rhr_z_trend_v,
        case when hrv_ln_today is not null and hrv_baseline_ln_n >= (select min_baseline_nights from consts)
                  and hrv_fresh_n >= (select fresh_min_nights from consts) then
            (hrv_ln_today-hrv_ln_base)/greatest(hrv_ln_sd,ln(1.05::float8))
        end as hrv_z_today_v,
        case when hrv_ln_today is not null and hrv_baseline_ln_n >= (select min_baseline_nights from consts)
                  and hrv_fresh_n >= (select fresh_min_nights from consts) then
            (hrv_ln_recent-hrv_ln_base)/greatest(hrv_ln_sd,ln(1.05::float8))
        end as hrv_z_trend_v,
        case when sleep_n>=9 and (reader='history' or sleep_present) then
            case when sleep_sd<1e-9 then 0 else (sleep_today-sleep_base)/sleep_sd end
        end as sleep_z_today_v,
        case when sleep_n>=9 and (reader='history' or sleep_present) then
            case when sleep_sd<1e-9 then 0 else (sleep_prior6-sleep_base)/sleep_sd end
        end as sleep_z_trend_v,
        -- Today's night enters only the today term; the trend term is the six previous nights (formula 8 b).
        case when sleep_n>=9 and (reader='history' or sleep_present) then
            case when sleep_sd<1e-9 then 0 else
                0.6*((sleep_today-sleep_base)/sleep_sd)+0.4*((sleep_prior6-sleep_base)/sleep_sd) end
        end as sleep_z_raw
    from stats
), rhr_part as (
    select contributions.*, -0.6*rhr_z_today_v-0.4*rhr_z_trend_v as rhr_z
    from contributions
), hrv_part as (
    select rhr_part.*,
           (hrv_z_today_v*0.60+hrv_z_trend_v*0.40) as hrv_blended_z,
           (hrv_z_today_v*0.60+hrv_z_trend_v*0.40)*0.40 as hrv_weighted_z,
           case when hrv_z_today_v is not null then 0.40::float8 end as hrv_weight
    from rhr_part
), clipped as (
    select hrv_part.*,
        least(consts.sleep_z_max,greatest(consts.sleep_z_min,sleep_z_raw)) as sleep_z_clipped,
        consts.sleep_z_min,consts.sleep_z_max,consts.min_components,consts.min_baseline_nights
    from hrv_part cross join consts
), signed as (
    select *,case when sleep_z_raw is not null
                  then sleep_z_clipped+sleep_duration_penalty+sleep_variability_penalty end as sleep_z
    from clipped
), weighted as {{ materialization }} (
    select *,coalesce(hrv_weighted_z,0)+coalesce(rhr_z*0.25,0)+coalesce(sleep_z*0.35,0) as numerator,
           coalesce(hrv_weight,0)+(case when rhr_z is null then 0 else .25 end)
               +(case when sleep_z is null then 0 else .35 end) as denominator,
           (case when hrv_weight is null then 0 else 1 end)+(case when rhr_z is null then 0 else 1 end)
               +(case when sleep_z is null then 0 else 1 end) as n_components,
           array_remove(array[case when hrv_weight is not null then 'hrv' end,
                              case when rhr_z is not null then 'rhr' end,
                              case when sleep_z is not null then 'sleep' end],null) as components_present
    from signed
), raw as {{ materialization }} (
    -- No evidence cap: a missing or thin night is absent, never a cap (O3, O9 a).
    select *,case when n_components>=min_components
                  then floor(least(100,greatest(0,70+15*numerator/denominator))+0.5)::int end as raw_score,
           null::text as evidence_reason
    from weighted
), evidence_cap as (
    select *, raw_score as after_evidence from raw
), quality_cap as (
    -- PostgreSQL least()/greatest() ignore NULL, so every cap step passes a missing score as NULL.
    select *,case when after_evidence is null then null when reader='morning' and low_sleep_quality
                  then least(65,greatest(0,after_evidence-10)) else after_evidence end as after_quality
    from evidence_cap
), reasons as (
    select *,case when reader='morning' and raw_score is not null then
      case when illness='high' then 'illness_suspicion_high'
           when illness='moderate' then 'illness_suspicion_moderate'
           when low_sleep_quality then 'sleep_quality_low'
           when after_quality>65 and headline='sleep_debt' then 'sleep_debt_headline' end
      end as cap_reason
    from quality_cap
), result as (
    select *,case when after_quality is null then null when cap_reason='illness_suspicion_high' then least(45,after_quality)
                  when cap_reason is not null then least(65,after_quality) else after_quality end as display_score
    from reasons
)
select case_id,profile,target_date,reader,
       case when not coalesce(captured,false) then 'missing_capture'
            when n_components=0 then 'no_components'
            when n_components<min_components then 'insufficient_components' else 'calculated' end as status,
       case when captured then denominator end as present_weight,
       case when captured then components_present end as components_present,
       case when captured then n_components end as components_used,
       case when captured then 3 end as components_total,
       case when captured and raw_score is not null then
            case when n_components=3 then 'full' else 'partial' end end as components_basis,
       case when captured then sleep_z_raw end as sleep_z_raw,
       case when captured then sleep_z_clipped end as sleep_z_clipped,
       case when captured then sleep_z_min end as sleep_z_min,
       case when captured then sleep_z_max end as sleep_z_max,
       case when captured then hrv_weighted_z end as hrv_contribution,
       case when captured then rhr_z*0.25 end as rhr_contribution,
       case when captured then sleep_z*0.35 end as sleep_contribution,
       case when captured and hrv_z_today_v is null then
            case when current_ms is null then 'missing_night_value'
                 when hrv_baseline_ln_n >= min_baseline_nights then 'stale_baseline'
                 else 'insufficient_observations' end end as hrv_skip_reason,
       case when captured and rhr_z is null then
            case when rhr_today is null then 'missing_night_value'
                 when rhr_baseline_n >= min_baseline_nights then 'stale_baseline'
                 else 'insufficient_observations' end end as rhr_skip_reason,
       case when captured and reader='morning' and not sleep_present then 'missing_same_day_evidence'
            when captured and sleep_n<9 then 'insufficient_observations' end as sleep_skip_reason,
       case when captured then numerator end as weighted_sum,
       case when captured then denominator end as available_weight,
       case when captured then raw_score end as raw_score,
       case when captured then display_score end as display_score,
       case when captured and display_score is not null then {{ readiness_band_v1('display_score') }} end as band,
       case when captured and reader='morning' and raw_score is not null then case when illness='high' then 'low'
           when cap_reason is not null then 'provisional' else 'final' end end as confidence,
       case when captured then cap_reason end as cap_reason,
       case when captured then evidence_reason end as evidence_reason,
       case when captured then after_evidence end as after_evidence,
       case when captured then after_quality end as after_quality,
       case when captured then numerator end as numerator,
       case when captured then denominator end as denominator,
       case when captured then low_sleep_quality end as low_sleep_quality,
       case when captured then rhr_z end as rhr_z,
       case when captured then sleep_z end as sleep_z,
       case when captured then rhr_n end as rhr_n,
       case when captured then rhr_today end as rhr_today,
       case when captured then rhr_recent end as rhr_recent,
       case when captured then rhr_base end as rhr_base,
       case when captured then rhr_sd end as rhr_sd,
       case when captured then sleep_n end as sleep_n,
       case when captured then sleep_today end as sleep_today,
       case when captured then sleep_recent end as sleep_recent,
       case when captured then sleep_base end as sleep_base,
       case when captured then sleep_sd end as sleep_sd,
       case when captured then sleep_recent_sd end as sleep_recent_sd,
       case when captured and sleep_z is not null then sleep_duration_penalty end as sleep_duration_penalty,
       case when captured and sleep_z is not null then sleep_variability_penalty end as sleep_variability_penalty,
       case when captured then current_ms end as hrv_current_ms,
       case when captured then recent7_mean_ms end as hrv_recent7_mean_ms,
       case when captured then baseline_mean_ms end as hrv_baseline_mean_ms,
       case when captured then baseline_sd_ms end as hrv_baseline_sd_ms,
       case when captured and hrv_z_today_v is not null then hrv_z_today_v end as hrv_z_today,
       case when captured and hrv_z_trend_v is not null then hrv_z_trend_v end as hrv_z_trend,
       -- Night channel facts for the explanation and the display (never feed the score).
       case when captured then hrv_n end as hrv_n,
       case when captured then rhr_baseline_n end as rhr_baseline_n,
       case when captured then hrv_baseline_n end as hrv_baseline_n,
       case when captured then sleep_baseline_n end as sleep_baseline_n,
       case when captured then rhr_recent_n end as rhr_recent_n,
       case when captured then hrv_recent_n end as hrv_recent_n,
       case when captured then rhr_night_n end as rhr_night_n,
       case when captured then hrv_night_n end as hrv_night_n,
       case when captured then rhr_coverage_h end as rhr_coverage_h,
       case when captured then hrv_coverage_h end as hrv_coverage_h,
       case when captured then rhr_device end as rhr_device,
       case when captured then hrv_device end as hrv_device,
       case when captured then night_hrv_quality end as hrv_quality,
       case when captured then rhr_z_today_v end as rhr_z_today,
       case when captured then rhr_z_trend_v end as rhr_z_trend,
       case when captured then rhr_fresh_n end as rhr_fresh_n,
       case when captured then hrv_fresh_n end as hrv_fresh_n,
       case when captured then sleep_z_today_v end as sleep_z_today,
       case when captured then sleep_z_trend_v end as sleep_z_trend,
       case when captured then sleep_prior6 end as sleep_prior6
from result
{% endmacro %}
