{% macro grid_night_z_v1(obs, picked='true') %}
-- Night vitals of the unified grid, rule 1: the same z the Energy verdict reads
-- (internal/health night_baseline.go + energy_night.go), for every wake date at
-- once. obs has one row per wake date and channel ('hr' | 'hrv'): date, channel,
-- value, cohort, quality (a caller with the nights of every device marks the one it
-- reads and passes that condition as picked; the rest only feed the baselines of
-- their own cohorts). The baseline of date D is the nights D-29..D-7 of the
-- cohort of the night of D with a value > 0, at least 7 of them and at least 3
-- in D-20..D-7 (fresh); mean and population SD, HRV on the ln scale with an SD
-- floor of ln(1.05), heart rate in bpm with a floor of 1. A missing night, a
-- warming or a stale baseline gives a NULL z, never 0. A limited HRV night
-- (3 samples) passes at most z = -0.75 unless the heart-rate z agrees (>= 1).
with o as (
    select x.*,
           case when channel='hrv' then ln(value) else value end as v
    from {{ obs }} x where value > 0
), base as (
    select t.date, t.channel, t.value, t.cohort, t.quality, t.v as today,
           count(b.date) as n,
           count(b.date) filter (where t.date::date - b.date::date <= 20) as fresh,
           sum(b.v order by b.date) / nullif(count(b.date),0) as mean
    from o t left join o b on b.channel=t.channel and b.cohort=t.cohort
         and t.date::date - b.date::date between 7 and 29
    where {{ picked }}
    group by t.date, t.channel, t.value, t.cohort, t.quality, t.v
), spread as (
    select t.*, greatest(sqrt(sum((b.v-t.mean)*(b.v-t.mean) order by b.date)/t.n),
                         case when t.channel='hrv' then ln(1.05) else 1.0 end) as sd
    from base t join o b on b.channel=t.channel and b.cohort=t.cohort
         and t.date::date - b.date::date between 7 and 29
    where t.n >= 7
    group by t.date, t.channel, t.value, t.cohort, t.quality, t.today, t.n, t.fresh, t.mean
), z as (
    select b.*, s.sd,
           case when b.n >= 7 and b.fresh >= 3 then (b.today - b.mean) / s.sd end as z,
           case when b.n < 7 then 'cohort_warming' when b.fresh < 3 then 'stale' end as reason
    from base b left join spread s using (date, channel)
), days as (
    select coalesce(h.date, r.date) as date,
           h.value as hrv, h.z as hrv_z_raw, h.mean as hrv_mean_ln, h.sd as hrv_sd_ln,
           coalesce(h.n,0) as hrv_n, coalesce(h.fresh,0) as hrv_fresh, h.cohort as hrv_cohort,
           h.quality as hrv_quality, h.reason as hrv_reason,
           r.value as rhr, r.z as rhr_z, r.mean as rhr_mean, r.sd as rhr_sd,
           coalesce(r.n,0) as rhr_n, coalesce(r.fresh,0) as rhr_fresh, r.cohort as rhr_cohort, r.reason as rhr_reason
    from (select * from z where channel='hrv') h
    full join (select * from z where channel='hr') r using (date)
)
select d.*,
       case when d.hrv_quality='limited' and d.hrv_z_raw < -0.75 and (d.rhr_z is null or d.rhr_z < 1)
            then -0.75 else d.hrv_z_raw end as hrv_z,
       (d.hrv_quality='limited' and d.hrv_z_raw < -0.75 and (d.rhr_z is null or d.rhr_z < 1)) is true as hrv_capped,
       1 as rule_version
from days d
{% endmacro %}
