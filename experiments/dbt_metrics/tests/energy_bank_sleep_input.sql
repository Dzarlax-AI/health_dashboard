{{ config(enabled=var('energy_bank_shadow', false)) }}

-- Plan 2.5 / 2.6 / 2.10 (science audit sleep #4, #6, load #2, #3): sleep need
-- denominator, unrecorded awake (a structural zero when deep+rem+core add up to the
-- total within 2%, unknown otherwise), and a night without sleep input. A night whose total is
-- outside the plausible 3.0-14 h range counts as having no sleep input (1.25 h holds the
-- bank, 3.0 h is used). Every other day
-- is a normal 8 h night (deep 1.5 h, rem 1.8 h, awake 0.5 h) with no drain, so the
-- bank follows b' = b + (100-b)*sq from 50 at the seventh calendar day.
with scenarios(capture_id, sleep_total, deep, rem, awake, core, sleep_need, miss_day, exp_sq, exp_status, exp_flags) as (
    values
      ('normal_8h',            8.0, 1.5, 1.8, 0.5,  4.2, null::float8, null::int, 8.0/8.5,                    'complete',           array[]::text[]),
      ('six_no_goal',          6.0, 1.2, 1.5, 0.3,  3.0, null,         null,      6.0/7.0*6.0/6.3,            'complete',           array[]::text[]),
      ('six_goal_6',           6.0, 1.2, 1.5, 0.3,  3.0, 6.0,          null,      1.0*6.0/6.3,                'complete',           array[]::text[]),
      ('six_goal_8',           6.0, 1.2, 1.5, 0.3,  3.0, 8.0,          null,      6.0/8.0*6.0/6.3,            'complete',           array[]::text[]),
      ('goal_not_positive',    6.0, 1.2, 1.5, 0.3,  3.0, 0.0,          null,      6.0/7.0*6.0/6.3,            'complete',           array[]::text[]),
      ('seven_default_need',   7.0, 1.4, 1.6, 0.4,  3.6, null,         null,      1.0*7.0/7.4,                'complete',           array[]::text[]),
      ('awake_absent_stages_sum', 6.0, 1.2, 1.5, null, 3.3, null,      null,      6.0/7.0,                    'complete',           array[]::text[]),
      ('awake_absent_within_2pct', 6.0, 1.2, 1.5, null, 3.2, null,     null,      6.0/7.0,                    'complete',           array[]::text[]),
      ('awake_absent',         6.0, 1.2, 1.5, null, 2.0, null,         null,      6.0/7.0,                    'efficiency_unknown', array['efficiency_unknown']),
      ('awake_absent_no_core', 6.0, 1.2, 1.5, null, null, null,        null,      6.0/7.0,                    'efficiency_unknown', array['efficiency_unknown']),
      ('awake_recorded_zero',  6.0, 1.2, 1.5, 0.0,  3.3, null,         null,      6.0/7.0,                    'complete',           array[]::text[]),
      ('coarse_duration_only', 6.0, null, null, 0.3,  null, null,     null,      6.0/7.0,                    'duration_only',      array['duration_only']),
      ('missing_target',       null, null, null, null, null, null,     20,        null::float8,               'missing',            array['missing_sleep_input']),
      ('missing_mid_history',  8.0, 1.5, 1.8, 0.5,  4.2, null,         12,        8.0/8.5,                    'complete',           array[]::text[]),
      ('short_1_25h_no_stages', 1.25, null, null, null, null, null,    null,      null::float8,               'missing',            array['missing_sleep_input']),
      ('short_1_25h_stages',   1.25, 0.3, 0.3, 0.1, 0.55, null,       null,      null::float8,               'missing',            array['missing_sleep_input']),
      ('long_14_5h',           14.5, 2.5, 3.0, 0.5, 8.5, null,         null,      null::float8,               'missing',            array['missing_sleep_input']),
      ('lower_bound_3h',       3.0, 0.6, 0.7, 0.2,  1.5, null,         null,      3.0/7.0*3.0/3.2,            'complete',           array[]::text[]),
      ('upper_bound_14h',      14.0, 2.5, 3.0, 0.5, 8.5, null,         null,      1.0*14.0/14.5,              'complete',           array[]::text[])
), runs as (
    select 'p'::text as profile, capture_id, date '2026-03-21' as target_day, 'observed_intraday'::text as snapshot_kind,
           5 as formula_version, 0.08::float8 as alpha, 1.0::float8 as factor, false as stress_enabled, 0::float8 as beta
    from scenarios
), days as (
    select 'p'::text as profile, s.capture_id, (date '2026-03-21' - (20 - n)) as day,
           case when n = 20 then s.sleep_total when n = s.miss_day then null else 8.0 end as sleep_total,
           case when n = 20 then s.deep when n = s.miss_day then null else 1.5 end as deep,
           case when n = 20 then s.rem when n = s.miss_day then null else 1.8 end as rem,
           case when n = 20 then s.awake when n = s.miss_day then null else 0.5 end as awake,
           case when n = 20 then s.core when n = s.miss_day then null else 4.2 end as core,
           0::float8 as active_kcal, null::float8 as hr_load, null::text[] as stress_flags,
           case when n = 20 then s.sleep_need end as sleep_need
    from scenarios s cross join generate_series(0,20) n
), solved as ({{ energy_bank_v3('runs','days') }}),
-- bank after the 13 normal transitions before the target day (days 7..19), and one more normal step
expected as (
    select capture_id, exp_status, exp_flags,
           case when capture_id in ('missing_target','short_1_25h_no_stages','short_1_25h_stages','long_14_5h') then 100.0 - 50.0*power(1.0 - 8.0/8.5, 13)
                when capture_id in ('missing_mid_history') then 100.0 - 50.0*power(1.0 - 8.0/8.5, 13)
                else (100.0 - 50.0*power(1.0 - 8.0/8.5, 13)) + (100.0 - (100.0 - 50.0*power(1.0 - 8.0/8.5, 13)))*exp_sq end as exp_bank,
           exp_sq
    from scenarios
)
select e.capture_id, s.unrounded_bank, e.exp_bank, s.sleep_input_status, s.flags, s.restore_delta, s.components
from expected e join solved s using (capture_id)
where abs(s.unrounded_bank - e.exp_bank) > 1e-9
   or s.sleep_input_status <> e.exp_status
   or s.flags is distinct from e.exp_flags
   or (e.exp_sq is null and (s.components ? 'sleep_quality' or s.restore_delta <> 0))
   or (e.exp_sq is not null and e.capture_id <> 'missing_mid_history'
       and abs((s.components->>'sleep_quality')::float8 - e.exp_sq) > 1e-9)
   or (e.capture_id in ('awake_absent','awake_absent_no_core') and (s.components->>'efficiency_used')::boolean)
   or (e.capture_id in ('awake_absent_stages_sum','awake_absent_within_2pct') and not (s.components->>'efficiency_used')::boolean)
   or (e.capture_id = 'six_no_goal' and ((s.components->>'sleep_need_h')::float8 <> 7.0 or not (s.components->>'efficiency_used')::boolean))
   or (e.capture_id = 'six_goal_8' and (s.components->>'sleep_need_h')::float8 <> 8.0)
