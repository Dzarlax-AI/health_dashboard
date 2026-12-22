{% macro illness_pattern_signals_v1(inputs) %}
with cluster_in as (
    select d.profile, d.capture, c.doc as j, coalesce(nullif(c.doc->>'status', ''), 'ok') as status,
           coalesce((c.doc->>'below94')::int, 0) as below94, coalesce((c.doc->>'below92')::int, 0) as below92,
           -- judged against the person's usual share (oxygen_low_level_v1); a document without it keeps the fixed counts
           c.doc->>'level' as level
    from {{ inputs }} d
    cross join lateral (select d.doc->'cluster' as doc) c
    where jsonb_typeof(c.doc) = 'object'
), cluster_judged as (
    select *, case when level is not null then level = 'strong' else below92 >= 3 end as strong,
           case when level is not null then level in ('strong', 'mild') else below92 >= 3 or below94 >= 2 end as signalled
    from cluster_in
), cluster_signal as (
    select profile, capture, 30 as ord, 0 as sub,
           case when status <> 'ok' then
                    jsonb_build_object('metric', 'blood_oxygen_saturation', 'kind', 'spo2_cluster', 'role', 'primary',
                        'category', 'oxygen', 'direction', '', 'strength', status, 'status', status,
                        'method', 'same_day_low_count', 'evidence', 'SpO2 low-cluster evidence is ' || status || '.')
                else
                    jsonb_build_object('metric', 'blood_oxygen_saturation', 'kind', 'spo2_cluster', 'role', 'primary',
                        'category', 'oxygen', 'direction', 'low',
                        'strength', case when strong then 'strong' when signalled then 'mild' else 'weak' end,
                        'status', 'ok', 'value', (j->>'min')::float8, 'unit', '%',
                        'method', 'same_day_low_count', 'evidence', 'SpO2 has low readings on the evaluated date.',
                        'sources', case when jsonb_typeof(j->'sources') = 'array' and jsonb_array_length(j->'sources') > 0 then j->'sources' end)
           end as signal,
           case when status <> 'ok' then jsonb_build_object('contributes', false)
                else jsonb_build_object('contributes', signalled, 'objective', signalled,
                        'primary_signal', signalled, 'strong', strong) end as ops
    from cluster_judged
    where status <> 'ok' or below94 > 0 or below92 > 0
), prodrome as (
    select d.profile, d.capture,
           coalesce((d.doc->>'autonomic_days')::int, 0) as days, (d.doc->'rhr'->>'z_score')::float8 as rhr_z,
           coalesce(nullif(d.doc->'load'->>'activity_context', ''), 'unknown') as ctx
    from {{ inputs }} d
    where jsonb_typeof(d.doc->'rhr') = 'object' and coalesce(nullif(d.doc->'rhr'->>'status', ''), 'ok') = 'ok'
      and jsonb_typeof(d.doc->'load') = 'object' and coalesce(nullif(d.doc->'load'->>'status', ''), 'ok') = 'ok'
      and (d.doc->'load'->>'value')::float8 >= coalesce((d.doc->'load'->>'strong_threshold')::float8, 2.0)
      and d.doc->'load'->>'activity_context' = 'normal'
), prodrome_signal as (
    select profile, capture, 90 as ord, 0 as sub,
           jsonb_build_object('metric', 'autonomic_prodrome', 'kind', 'autonomic_pattern', 'role', 'context',
               'category', 'autonomic', 'direction', 'present',
               'strength', case when days >= 3 or rhr_z >= 1.5 then 'strong' else 'mild' end, 'status', 'ok',
               'value', days::float8, 'z_score', rhr_z, 'unit', 'days', 'method', 'rolling_4_day_sustained_hr_load_rhr',
               'activity_context', ctx,
               'evidence', 'Repeated normal-activity HR load with elevated resting heart rate suggests autonomic strain or recovery load.') as signal,
           jsonb_build_object('contributes', true, 'objective', true, 'auto_or_temp', true,
               'strong', days >= 3 or rhr_z >= 1.5, 'prodrome', true) as ops
    from prodrome
    where (days >= 2 and rhr_z >= 1.0) or (days >= 3 and rhr_z >= 0.8)
), persistence_signal as (
    select d.profile, d.capture, 100 as ord, 0 as sub,
           jsonb_build_object('metric', 'objective_illness_pattern', 'kind', 'objective_persistence', 'role', 'context',
               'category', 'persistence', 'direction', 'present',
               'strength', case when (d.doc->>'objective_days')::int >= 3 then 'strong' else 'mild' end, 'status', 'ok',
               'value', (d.doc->>'objective_days')::float8, 'unit', 'days', 'method', 'rolling_3_day_objective_pattern',
               'evidence', 'Objective respiratory/oxygen evidence with autonomic support persists across recent days.') as signal,
           jsonb_build_object('contributes', true, 'strong', (d.doc->>'objective_days')::int >= 3, 'persistence', true) as ops
    from {{ inputs }} d
    where coalesce((d.doc->>'objective_days')::int, 0) >= 2
), flag_signal as (
    select d.profile, d.capture, 110 as ord, f.pos::int as sub,
           jsonb_build_object('metric', 'stress_flags', 'kind', 'stress_flag', 'role', 'context', 'category', 'stress_flag',
               'direction', 'present', 'strength', 'mild', 'status', 'ok', 'method', 'stress_flags',
               'evidence', 'Existing stress flag present: ' || f.flag || '.') as signal,
           jsonb_build_object('contributes', f.flag = 'illness_signature', 'objective', f.flag = 'illness_signature',
               'auto_or_temp', f.flag = 'illness_signature', 'strong', f.flag = 'illness_signature',
               'illness_signature', f.flag = 'illness_signature') as ops
    from {{ inputs }} d
    cross join lateral jsonb_array_elements_text(case when jsonb_typeof(d.doc->'flags') = 'array' then d.doc->'flags' else '[]'::jsonb end) with ordinality as f(flag, pos)
    where f.flag <> ''
), checkin_signal as (
    select d.profile, d.capture, 120 as ord, 0 as sub,
           jsonb_build_object('metric', 'subjective_checkin', 'kind', 'subjective', 'role', 'support',
               'category', 'subjective', 'direction', 'present',
               'strength', case when d.doc->>'checkin' = 'sick' then 'strong' else 'mild' end, 'status', 'ok',
               'method', 'subjective_checkin', 'evidence', 'Subjective check-in is present.') as signal,
           jsonb_build_object('contributes', d.doc->>'checkin' = 'sick', 'strong', d.doc->>'checkin' = 'sick',
               'subjective_sick', d.doc->>'checkin' = 'sick') as ops
    from {{ inputs }} d
    where coalesce(d.doc->>'checkin', '') <> ''
)
select * from cluster_signal union all select * from prodrome_signal union all select * from persistence_signal
union all select * from flag_signal union all select * from checkin_signal
{% endmacro %}
