{% macro illness_pattern_days_v1(inputs) %}
with evidence as (
    select day, key, value, baseline, z_score, status = 'ok' as ok
    from {{ inputs }}
    where (key = 'rhr' and estimator = 'channel') or (key in ('resp', 'spo2', 'hrv', 'temp') and estimator = 'picked')
), days as (
    select day,
           coalesce(bool_or(key = 'resp' and ok and z_score >= 1.5)
                 or bool_or(key = 'spo2' and ok and (z_score <= -1.5 or baseline - value >= 0.7)), false) as primary_signal,
           coalesce(bool_or(key = 'rhr' and ok and z_score >= 1.0)
                 or bool_or(key = 'hrv' and ok and z_score <= -1.0)
                 or bool_or(key = 'temp' and ok and z_score >= 1.0), false) as support
    from evidence
    group by day
)
select (count(*) filter (where primary_signal and support))::int as pattern_days from days
{% endmacro %}
