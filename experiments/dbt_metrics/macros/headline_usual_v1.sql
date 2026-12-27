{% macro headline_usual_v1(headline, usual) %}
-- The headline told against the one usual value of each metric, rule 1. The verdict macros
-- (headline_v2, headline_v3) judge by their own mean, which stays the test of the readiness
-- formula; what a person reads as "usually about" is the value every other reader shows.
--  * headline: one row key, severity, metrics, deviation, steps of a verdict macro.
--  * usual: metric, value. Night heart rate and HRV: the median of the readiness norm; sleep:
--    usual_hours of grid_sleep_days. A metric without a row has no usual value yet.
--  * stress and sleep_debt keep their decision; the numbers beside them are told against usual.
--  * A deviation stands only when it is as large, and to the same side, against usual. Else the
--    next candidate of the verdict is told; with none left the day is 'stable', or has no
--    headline when a candidate could not be judged for want of a usual value.
with h as materialized (
    select * from {{ headline }} x
), usual as materialized (
    select u.metric, u.value::float8 as value from {{ usual }} u where u.value > 0
), cand as (
    select c.j->>'metric' as metric, (c.j->>'z_score')::float8 as z, c.ord,
           (c.j->>'value')::float8 as value, (c.j->>'min_abs')::float8 as min_abs, u.value as usual, c.j
    from h cross join lateral jsonb_array_elements(coalesce(h.steps->'deviation'->'candidates', '[]'::jsonb)) with ordinality c(j, ord)
    left join usual u on u.metric = c.j->>'metric'
    where h.key = 'single_deviation' and (c.j->>'plausible')::boolean and (c.j->>'meaningful')::boolean
), best as (
    select * from cand
    where usual is not null and abs(value - usual) >= min_abs and sign(value - usual) = sign(z)
    order by abs(z) desc, ord limit 1
), told as (
    select jsonb_agg(m.j || case
               when (m.j->>'baseline')::float8 <= 0 then '{}'::jsonb
               when u.value is null then '{"baseline":0,"delta_abs":0,"delta_pct":0}'::jsonb
               else jsonb_build_object('baseline', u.value, 'delta_abs', (m.j->>'value')::float8 - u.value,
                                       'delta_pct', ((m.j->>'value')::float8 - u.value) / u.value * 100) end order by m.ord) as metrics
    from h cross join lateral jsonb_array_elements(case when jsonb_typeof(h.metrics) = 'array' then h.metrics else '[]'::jsonb end) with ordinality m(j, ord)
    left join usual u on u.metric = m.j->>'metric'
), one as (
    select b.metric, b.z, jsonb_build_array(jsonb_build_object('metric', b.metric, 'value', b.value, 'baseline', b.usual,
               'delta_abs', b.value - b.usual, 'delta_pct', (b.value - b.usual) / b.usual * 100, 'z_score', b.z,
               'unit', case b.metric when 'night_heart_rate' then 'bpm' when 'heart_rate_variability' then 'ms' else 'h' end)) as metrics
    from best b
)
select case when h.key <> 'single_deviation' or o.metric is not null then h.key
            when exists (select 1 from cand where usual is null) then null
            else 'stable' end as key,
       case when h.key <> 'single_deviation' then h.severity
            when o.metric is null then case when exists (select 1 from cand where usual is null) then null else 'info' end
            when (o.metric = 'night_heart_rate') = (o.z < 0) then 'positive'
            when abs(o.z) >= 1.5 then 'warning' else 'info' end as severity,
       case when h.key = 'single_deviation' then o.metrics else t.metrics end as metrics,
       case when o.z > 0 then 'above_baseline' when o.z < 0 then 'below_baseline' end as deviation,
       h.steps
from h cross join told t left join one o on true
{% endmacro %}
