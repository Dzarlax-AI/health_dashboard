{% macro briefing_stress_signals(hrv_drop_threshold='2.0', load_hours='15.0') %}
-- Stress formula 3: every hrv_drop term uses the argument threshold (default 2.0). Replays of
-- formula 1/2 receipts pass 1.0 (briefing_signals_v1).
-- Stress formula 4 (science audit stage 5): the load is the sum of (z - threshold) over the scored hours
-- (finite z) divided by their number and multiplied by load_hours (default 15, the 07:00-22:00 fallback
-- awake window): a mean excess per scored hour on a 15-hour-day scale, so a long day or a densely covered
-- day no longer has a larger load than a short one with the same hours. Replays of formula 1-3 receipts
-- pass null: the factor is then exactly 1 and the raw sum is unchanged.
with hours as (
    select position, case when z > '-Infinity'::float8 and z < 'Infinity'::float8 then z end as z
    from unnest(i.hour_z) with ordinality as h(z, position)
), runs as (
    select z, position, count(*) filter (where z is null or z <= 1)
           over (order by position) as run_id
    from hours
)
-- A day with no usable hourly z-value (no series, or every hour NaN) was not
-- measured: its load is NULL, never 0. A measured day with no hour above the
-- threshold is a genuine 0.
select case when not exists(select from hours where z is not null) then null
       else coalesce((select sum(z - i.threshold order by position) from hours
                 where i.threshold > '-Infinity'::float8 and i.threshold < 'Infinity'::float8
                   and z > i.threshold), 0)
            * coalesce(({{ load_hours }})::float8 / (select count(*) from hours where z is not null), 1) end as load,
       exists(select from hours where z > 2) as acute,
       exists(select from runs where z > 1 group by run_id having count(*) >= 4) as sustained,
       coalesce(i.temp > 1 and i.temp < 'Infinity'::float8
            and i.resp > 1 and i.resp < 'Infinity'::float8
            and i.hrv_drop > {{ hrv_drop_threshold }} and i.hrv_drop < 'Infinity'::float8, false) as illness_signature,
       coalesce(i.hrv_drop > {{ hrv_drop_threshold }} and i.hrv_drop < 'Infinity'::float8
            and i.rhr > 0.5 and i.rhr < 'Infinity'::float8, false) as recovery_debt,
       coalesce(i.day_hr > 1 and i.day_hr < 'Infinity'::float8
            and i.hrv_drop < -({{ hrv_drop_threshold }}) and i.hrv_drop > '-Infinity'::float8, false) as rebound
{% endmacro %}
