{% macro readiness_score_v4(captures, materialization="") %}
/*
  Readiness formula 4 (audit stage 2: items 2.4 and 2.9, D-13, D-17). readiness_score_v1 stays
  byte-identical for the v3 receipts that are still evaluable. Changes against v1:
  1. A score needs at least MIN_COMPONENTS (2) components that produced a z. It is decided by
     the COUNT, not by comparing the present weight to 0.6 (0.25+0.35 is not 0.6 in floating
     point). No component: status no_components; one: insufficient_components; raw, display,
     band and the cap columns are NULL, never a neutral 70. present_weight is information only.
  2. A missing same-day component no longer caps at 65: it is absent and the score renormalizes
     over the present ones. hrv_provisional, hrv_sparse, illness, headline and low sleep quality
     keep their caps.
  3. The sleep z part 0.6*z_today+0.4*z_recent is clamped to [SLEEP_Z_MIN, SLEEP_Z_MAX]; the
     duration and variability penalties are added after the clamp.
  `headline` is the headline_v1 key (readiness_headline_v4 computes it from the receipt).
*/
with consts as (
    select -2.5::float8 as sleep_z_min, 1.0::float8 as sleep_z_max, 2 as min_components
), stats as (
    select c.*, r.n as rhr_n, r.today as rhr_today,r.recent as rhr_recent,
           r.baseline as rhr_base,r.sd as rhr_sd,
           s.n as sleep_n,s.today as sleep_today,s.recent as sleep_recent,
           s.baseline as sleep_base,s.sd as sleep_sd,s.recent_sd as sleep_recent_sd,
           case when s.recent<5 then -1.5 when s.recent<5.5 then -1
                when s.recent<6 then -0.5 when s.recent>=10 then -1
                when s.recent>=9.5 then -0.5 else 0 end as sleep_duration_penalty,
           case when s.recent<0.1 then 0 when s.recent_sd/s.recent*100>25 then -0.5
                when s.recent_sd/s.recent*100>15 then -0.25 else 0 end as sleep_variability_penalty
    from {{ captures }} c
    cross join lateral (
        select count(*) as n,max(v) filter(where pos=1) as today,
               avg(v) filter(where pos<=7) as recent,stddev_pop(v) filter(where pos<=7) as recent_sd,
               avg(v) filter(where pos>7) as baseline,stddev_pop(v) filter(where pos>7) as sd
        from unnest(c.rhr) with ordinality as a(v,pos)
    ) r
    cross join lateral (
        select count(*) as n,max(v) filter(where pos=1) as today,
               avg(v) filter(where pos<=7) as recent,stddev_pop(v) filter(where pos<=7) as recent_sd,
               avg(v) filter(where pos>7) as baseline,stddev_pop(v) filter(where pos>7) as sd
        from unnest(c.sleep) with ordinality as a(v,pos)
    ) s
), contributions as (
    select stats.*,
        case when rhr_n>=9 and (reader='history' or rhr_present) then
            case when rhr_sd<1e-9 then 0 else
                -0.6*((rhr_today-rhr_base)/rhr_sd)-0.4*((rhr_recent-rhr_base)/rhr_sd) end
        end as rhr_z,
        case when sleep_n>=9 and (reader='history' or sleep_present) then
            case when sleep_sd<1e-9 then 0 else
                0.6*((sleep_today-sleep_base)/sleep_sd)+0.4*((sleep_recent-sleep_base)/sleep_sd) end
        end as sleep_z_raw
    from stats
), clipped as (
    select contributions.*,
        least(consts.sleep_z_max,greatest(consts.sleep_z_min,sleep_z_raw)) as sleep_z_clipped,
        consts.sleep_z_min,consts.sleep_z_max,consts.min_components
    from contributions cross join consts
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
    select *,case when n_components>=min_components
                  then floor(least(100,greatest(0,70+15*numerator/denominator))+0.5)::int end as raw_score,
       case when reader='morning' then
         case when hrv_provisional then 'hrv_provisional' when hrv_samples between 1 and 3 then 'hrv_sparse' end end as evidence_reason
    from weighted
), evidence_cap as (
    -- PostgreSQL least()/greatest() ignore NULL, so every cap step passes a missing
    -- score through as NULL explicitly: a day without a score never gains 65 or 0.
    select *, case when raw_score is null then null when evidence_reason is null then raw_score else least(raw_score,65) end as after_evidence
    from raw
), quality_cap as (
    select *,case when after_evidence is null then null when reader='morning' and low_sleep_quality
                  then least(65,greatest(0,after_evidence-10)) else after_evidence end as after_quality
    from evidence_cap
), reasons as (
    select *,case when reader='morning' and raw_score is not null then
      case when illness='high' then 'illness_suspicion_high'
           when illness='moderate' then 'illness_suspicion_moderate'
           when evidence_reason is not null then evidence_reason
           when low_sleep_quality then 'sleep_quality_low'
           when after_quality>65 and headline in ('stress','sleep_debt') then headline||'_headline' end
      end as cap_reason
    from quality_cap
), result as (
    select *,case when after_quality is null then null when cap_reason='illness_suspicion_high' then least(45,after_quality)
                  when cap_reason is not null then least(65,after_quality) else after_quality end as display_score
    from reasons
)
select case_id,profile,target_date,reader,
       case when not coalesce(captured,false) then coalesce(hrv_reason,'missing_capture')
            when n_components=0 then 'no_components'
            when n_components<min_components then 'insufficient_components' else 'calculated' end as status,
       case when captured then denominator end as present_weight,
       case when captured then components_present end as components_present,
       case when captured then sleep_z_raw end as sleep_z_raw,
       case when captured then sleep_z_clipped end as sleep_z_clipped,
       case when captured then sleep_z_min end as sleep_z_min,
       case when captured then sleep_z_max end as sleep_z_max,
       case when captured then hrv_weighted_z end as hrv_contribution,
       case when captured then rhr_z*0.25 end as rhr_contribution,
       case when captured then sleep_z*0.35 end as sleep_contribution,
       hrv_reason as hrv_skip_reason,
       case when captured and reader='morning' and not rhr_present then 'missing_same_day_evidence'
            when captured and rhr_n<9 then 'insufficient_observations' end as rhr_skip_reason,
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
       -- Additive explanation outputs. They never feed the columns above and
       -- sleep_z is built from the same penalty columns that are exposed here.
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
       case when captured and hrv_reason is null then z_today end as hrv_z_today,
       case when captured and hrv_reason is null then z_trend end as hrv_z_trend
from result
{% endmacro %}
