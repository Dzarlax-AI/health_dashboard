select signals.load, array_remove(array[
		case when signals.acute then 'acute_stress' end,
		case when signals.sustained then 'sustained_load' end,
		case when signals.illness_signature then 'illness_signature' end,
		case when signals.recovery_debt then 'recovery_debt' end,
		case when signals.rebound then 'parasympathetic_rebound' end
	],null) from (select $1::float8[] as hour_z, $2::float8 as threshold,
		$3::float8 as temp,$4::float8 as resp,$5::float8 as hrv_drop,
		$6::float8 as rhr,$7::float8 as day_hr) i cross join lateral (-- Stress formula 3: every hrv_drop term uses the argument threshold (default 2.0). Replays of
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
            * coalesce((15.0)::float8 / (select count(*) from hours where z is not null), 1) end as load,
       exists(select from hours where z > 2) as acute,
       exists(select from runs where z > 1 group by run_id having count(*) >= 4) as sustained,
       coalesce(i.temp > 1 and i.temp < 'Infinity'::float8
            and i.resp > 1 and i.resp < 'Infinity'::float8
            and i.hrv_drop > 2.0 and i.hrv_drop < 'Infinity'::float8, false) as illness_signature,
       coalesce(i.hrv_drop > 2.0 and i.hrv_drop < 'Infinity'::float8
            and i.rhr > 0.5 and i.rhr < 'Infinity'::float8, false) as recovery_debt,
       coalesce(i.day_hr > 1 and i.day_hr < 'Infinity'::float8
            and i.hrv_drop < -(2.0) and i.hrv_drop > '-Infinity'::float8, false) as rebound) signals