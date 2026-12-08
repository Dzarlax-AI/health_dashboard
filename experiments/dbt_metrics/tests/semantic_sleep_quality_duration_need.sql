{{ config(enabled=var('semantic_shadow', false) or var('tenant_native_catalog', false)) }}

-- Sleep audit #4, #6: duration = min(1, total / need) with need = goal else 7 h;
-- unobserved awake is NULL, so continuity is unknown and no score is issued;
-- a recorded zero (also the structural zero the callers pass when the stages add up
-- to the total, see semantic_sleep_quality_v1) is kept as a recorded zero.
with inputs as (
    select * from (values
      ('six_no_goal',   6.0::float8, 1.2::float8, 1.5::float8, 0.3::float8,  null::float8, true, 'ok', 'final'),
      ('six_goal_6',    6.0, 1.2, 1.5, 0.3, 6.0, true, 'ok', 'final'),
      ('six_goal_8',    6.0, 1.2, 1.5, 0.3, 8.0, true, 'ok', 'final'),
      ('eight_no_goal', 8.0, 1.5, 1.8, 0.5, null, true, 'ok', 'final'),
      ('awake_absent',  6.0, 1.2, 1.5, null, null, true, 'ok', 'final'),
      ('awake_zero',    6.0, 1.2, 1.5, 0.0,  null, true, 'ok', 'final'),
      ('no_night',      null, null, null, null, null, false, 'missing', '')
    ) v(id,total_hours,deep_hours,rem_hours,awake_hours,sleep_need_hours,evidence_present,evidence_freshness,evidence_confidence)
), q as ({{ semantic_sleep_quality('inputs') }}),
expected(id, quality) as (
    values
      ('six_no_goal',   '{"confidence":"final","duration_pct":86,"continuity_pct":95,"structure_pct":100,"score_pct":82}'::jsonb),
      ('six_goal_6',    '{"confidence":"final","duration_pct":100,"continuity_pct":95,"structure_pct":100,"score_pct":95}'::jsonb),
      ('six_goal_8',    '{"confidence":"final","duration_pct":75,"continuity_pct":95,"structure_pct":100,"score_pct":71}'::jsonb),
      ('eight_no_goal', '{"confidence":"final","duration_pct":100,"continuity_pct":94,"structure_pct":100,"score_pct":94}'::jsonb),
      ('awake_absent',  '{"confidence":"partial","duration_pct":86}'::jsonb),
      ('awake_zero',    '{"confidence":"final","duration_pct":86,"continuity_pct":100,"structure_pct":100,"score_pct":86}'::jsonb),
      ('no_night',      '{"confidence":"missing","duration_pct":0}'::jsonb)
)
select e.id, q.quality, e.quality as expected
from expected e join q using (id)
where q.quality is distinct from e.quality
