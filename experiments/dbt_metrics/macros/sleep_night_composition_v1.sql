{% macro sleep_night_composition_v1(inputs) %}
{# Per-night stage composition and coverage for /api/sleep/nights. Inputs: one row per night with
   total, awake, deep, rem, core, unspecified (hours, NULL = not reported). Missing values count as 0,
   negatives are clamped to 0, and a missing/non-positive total falls back to the staged sum, exactly like
   the former client rule. Coverage tolerance is 0.08 h. A core-only night (no deep/rem/unspecified beyond
   tolerance) is "coarse" and reported as unspecified; a gap between total and the staged sum is reported
   as unspecified, and "partial" when it exceeds the tolerance. Nights with neither a total nor any stage
   time return NULL coverage. #}
with clamped as (
    select i.*,
           greatest(coalesce(deep,0),0) as c_deep, greatest(coalesce(rem,0),0) as c_rem,
           greatest(coalesce(core,0),0) as c_core, greatest(coalesce(unspecified,0),0) as c_unspecified,
           greatest(coalesce(awake,0),0) as c_awake,
           case when coalesce(total,0)<=0
                then coalesce(deep,0)+coalesce(rem,0)+coalesce(core,0)+coalesce(unspecified,0)
                else total end as raw_total
    from {{ inputs }} i
), basis as (
    select *,greatest(raw_total,0) as c_total,
           c_deep+c_rem+c_core+c_unspecified as known,
           (raw_total>0 or coalesce(deep,0)+coalesce(rem,0)+coalesce(core,0)+coalesce(unspecified,0)>0) as has_sleep,
           (c_deep<=0.08 and c_rem<=0.08 and c_core>0 and c_unspecified<=0.08) as is_coarse
    from clamped
), resolved as (
    select *,case when is_coarse then case when greatest(raw_total,0)>0 then c_total else c_core end
                  else case when c_total>0 then c_total else known end end as target
    from basis
), composed as (
    select *,case when is_coarse then target else c_unspecified+greatest(target-known,0) end as res_unspecified,
           case when is_coarse then 0.0 else c_deep end as res_deep,
           case when is_coarse then 0.0 else c_rem end as res_rem,
           case when is_coarse then 0.0 else c_core end as res_core,
           case when is_coarse then target
                else c_deep+c_rem+c_core+c_unspecified+greatest(target-known,0) end as asleep
    from resolved
)
select *,
       case when not has_sleep then null
            when is_coarse then 'coarse'
            when greatest(target-known,0)>0.08 or abs(asleep-target)>0.08 then 'partial'
            else 'complete' end as coverage,
       case when has_sleep then case when is_coarse then asleep else greatest(target,asleep) end+c_awake end as in_bed_hours,
       case when has_sleep and asleep>0 then res_deep/asleep*100 end as deep_pct,
       case when has_sleep and asleep>0 then res_rem/asleep*100 end as rem_pct,
       case when has_sleep and asleep>0 then res_core/asleep*100 end as core_pct,
       case when has_sleep and asleep>0 then res_unspecified/asleep*100 end as unspecified_pct
from composed
{% endmacro %}
