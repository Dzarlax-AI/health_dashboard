{{ config(enabled=var('energy_bank_shadow', false)) }}

-- The raw contributions must reconcile before clamping or rounding. A measured
-- zero and a pending channel have different meanings, even with equal balances.
with cases(capture_id,kcal,load,expected_activity,expected_heart,expected_bank) as (
    values ('tie',102.5,0.3125,10.25,0.25,90),
           ('floor',1600,5,160,4,-50),
           ('zero',0,0,0,0,100),
           ('pending',null,5,null,null,100),
           ('unknown',100,null,10,null,90)
), runs as (
    select 'p'::text as profile, capture_id, date '2026-03-21' as target_day,
           'observed_intraday'::text as snapshot_kind, 6 as formula_version,
           0.08::float8 as alpha, 1.25::float8 as factor, true as stress_enabled, 0.8::float8 as beta
    from cases
), days as (
    select profile, capture_id, target_day-n as day, 8::float8 as sleep_total,
           null::float8 as deep, null::float8 as rem, null::float8 as awake, null::float8 as core,
           kcal::float8 as active_kcal, load::float8 as hr_load, null::text[] as stress_flags,
           null::float8 as sleep_need
    from runs join cases using(capture_id) cross join generate_series(0,20) n
), solved as ({{ energy_bank_v3('runs','days') }})
select capture_id, signed_bank, components
from cases left join solved using(capture_id)
where signed_bank is distinct from expected_bank
   or components->'drain_activity' is distinct from to_jsonb(expected_activity)
   or components->'drain_heart' is distinct from to_jsonb(expected_heart)
   or components->'drain_heart_enabled' is distinct from '1'::jsonb
   or components->'drain' is distinct from to_jsonb(coalesce(expected_activity,0)+coalesce(expected_heart,0))
