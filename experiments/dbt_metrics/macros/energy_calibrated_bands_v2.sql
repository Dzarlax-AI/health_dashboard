{% macro energy_calibrated_bands_v2() %}
-- Bands formula 2 on the morning-capacity scale. One scale with the display bands: the
-- defaults are the display edges (below 40 low, below 70 medium) and 90 for push. Personal
-- thresholds are p10 / p30 / p70 of the person's own mornings (formula 1: p20 / p50 / p80, which
-- put half of all days into recovery by construction); an ordinary morning is `moderate`.
-- Degeneracy guard (load #11.3): a distribution whose push - rest is under 10 points (a profile
-- pinned near one value) is not used; the next mode or the defaults apply.
-- The provisional mode (20-29 days) uses the same percentiles without the formula 1 floors at the
-- defaults: a floor made a person's thresholds stricter when one day dropped out of a 30-day
-- history (rule 7). Below 20 days the defaults apply; that cold-start boundary is accepted. The percentile set is
-- provisional until the stand (plan stage 6, D-14).
percentiles as (
  select profile,capture_id,sample,count(*) as n,
         percentile_cont(array[0.10,0.30,0.70]) within group(order by bank) as thresholds
  from samples where rn=1 group by profile,capture_id,sample
), distribution as (
  select d.*,coalesce(l.n,0) as latest_days,coalesce(c.n,0) as compatible_days,
         l.thresholds as latest,c.thresholds as compatible,
         trunc(c.thresholds[1])::int as provisional_rest,
         trunc(c.thresholds[2])::int as provisional_recovery,
         trunc(c.thresholds[3])::int as provisional_push
  from decisions d
  left join percentiles l on l.profile=d.profile and l.capture_id=d.capture_id and l.sample='latest'
  left join percentiles c on c.profile=d.profile and c.capture_id=d.capture_id and c.sample='compatible'
), calibration as (
  select *,case when latest_days>=30 and trunc(latest[3])-trunc(latest[1])>=10 then 'personal_latest_formula'
                when compatible_days>=30 and trunc(compatible[3])-trunc(compatible[1])>=10 then 'personal_mixed_formula_warmup'
                when compatible_days>=20 and provisional_rest<=provisional_recovery and provisional_recovery<provisional_push
                     and trunc(compatible[3])-trunc(compatible[1])>=10
                then 'provisional_compatible_formula_warmup' else 'default_warmup' end as mode
  from distribution
), bands as (
  select *,case mode when 'personal_latest_formula' then latest when 'personal_mixed_formula_warmup' then compatible
             when 'provisional_compatible_formula_warmup' then array[provisional_rest,provisional_recovery,provisional_push]
             else array[40,70,90] end as thresholds,
         case mode when 'personal_latest_formula' then latest_days when 'default_warmup' then 0 else compatible_days end as used_days
  from calibration
)
{% endmacro %}
