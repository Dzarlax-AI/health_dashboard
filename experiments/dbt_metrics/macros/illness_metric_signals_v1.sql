{% macro illness_metric_signals_v1(inputs) %}
with specs(ord, slot, spec_metric, role, category, direction, mild_z, strong_z, high_is_bad, mild_text, strong_text) as (
    values
    (10, 'resp', 'respiratory_rate', 'primary', 'respiratory', 'high', 1.5, 2.0, true,
     'Respiratory rate is elevated versus personal baseline.', 'Respiratory rate is strongly elevated versus personal baseline.'),
    (20, 'spo2', 'blood_oxygen_saturation', 'primary', 'oxygen', 'low', -1.5, -2.0, false,
     'SpO2 average is below personal baseline.', 'SpO2 average is below personal baseline.'),
    (40, 'rhr', 'resting_heart_rate', 'support', 'autonomic', 'high', 1.0, 1.5, true,
     'Resting heart rate is above personal baseline.', 'Resting heart rate is strongly above personal baseline.'),
    (50, 'hrv', 'heart_rate_variability', 'support', 'autonomic', 'low', -1.0, -1.5, false,
     'HRV is below personal baseline.', 'HRV is strongly below personal baseline.'),
    (60, 'temp', 'wrist_temperature', 'support', 'temperature', 'high', 1.0, 1.5, true,
     'Wrist temperature is above personal baseline.', 'Wrist temperature is strongly above personal baseline.'),
    (70, 'sleep', 'sleep_disruption', 'support', 'sleep', 'low', -1.0, -1.5, false,
     'Sleep was disrupted versus personal baseline.', 'Sleep was strongly disrupted versus personal baseline.'),
    (80, 'load', 'sustained_hr_load', 'support', 'autonomic', 'high', 1.5, 2.0, true, '', '')
), evidence as (
    select d.profile, d.capture, s.*, e.j,
           coalesce(nullif(e.j->>'metric', ''), s.spec_metric) as metric,
           (e.j->>'value')::float8 as value, (e.j->>'baseline')::float8 as baseline,
           (e.j->>'z_score')::float8 as z, nullif(e.j->>'unit', '') as unit,
           nullif(e.j->>'method', '') as method, coalesce(nullif(e.j->>'status', ''), 'ok') as status,
           nullif(e.j->>'activity_context', '') as ctx,
           -- personal load thresholds (illness_hr_load_v2); a document without them keeps 1.5 / 2.0
           coalesce((e.j->>'mild_threshold')::float8, 1.5) as load_mild,
           coalesce((e.j->>'strong_threshold')::float8, 2.0) as load_strong
    from {{ inputs }} d
    cross join specs s
    cross join lateral (select d.doc->s.slot as j) e
    where jsonb_typeof(e.j) = 'object'
), measured as (
    select *, value - baseline as delta,
           case when slot = 'load' then
                    case when value >= load_strong then 'strong' when value >= load_mild then 'mild' end
                when slot = 'spo2' then
                    case when z <= -2.0 or baseline - value >= 1.0 then 'strong'
                         when z <= -1.5 or baseline - value >= 0.7 then 'mild' end
                when high_is_bad then case when z >= strong_z then 'strong' when z >= mild_z then 'mild' end
                else case when z <= strong_z then 'strong' when z <= mild_z then 'mild' end end as strength
    from evidence
), shaped as (
    select *, status = 'ok' and strength is not null as signalled, slot = 'load' and ctx = 'high' as confounded from measured
)
select profile, capture, ord, 0 as sub,
       case when status <> 'ok' then
                jsonb_build_object('metric', metric, 'kind', 'metric', 'role', role, 'category', category,
                    'direction', direction, 'strength', status, 'status', status, 'method', method,
                    'evidence', metric || ' evidence is ' || status || '.')
            when slot = 'load' then
                jsonb_build_object('metric', metric, 'kind', 'metric', 'role', role, 'category', category,
                    'direction', direction, 'strength', strength,
                    'status', case when confounded then 'confounded' else 'ok' end,
                    'value', value, 'unit', 'z-hours', 'method', method, 'activity_context', ctx,
                    'evidence', 'Daytime HR load is elevated; activity context: ' || coalesce(ctx, 'unknown') || '.')
            else
                jsonb_build_object('metric', metric, 'kind', 'metric', 'role', role, 'category', category,
                    'direction', direction, 'strength', strength, 'status', 'ok', 'value', value,
                    'baseline', baseline, 'delta_abs', delta, 'z_score', z, 'unit', unit, 'method', method,
                    'activity_context', ctx,
                    'evidence', case when strength = 'strong' then strong_text else mild_text end)
       end as signal,
       case when status <> 'ok' then jsonb_build_object('contributes', false)
            when slot = 'load' then jsonb_build_object('contributes', false, 'strong', strength = 'strong', 'confounder', confounded)
            else jsonb_build_object('contributes', true, 'objective', true, 'primary_signal', role = 'primary',
                    'auto_or_temp', category in ('autonomic', 'temperature'), 'strong', strength = 'strong')
       end as ops
from shaped
where status <> 'ok' or signalled
{% endmacro %}
