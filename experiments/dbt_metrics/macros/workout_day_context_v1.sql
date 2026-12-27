{% macro workout_day_context_v1(sessions, today, cutoff, zone, days, row_limit) %}
with valid as not materialized (
    {{ workout_valid_v1(sessions, cutoff) }}
), completed as (
    select external_id, name, start_time, end_time, duration_sec, received_at,
           (start_time at time zone {{ zone }}) as local_start,
           round(pulse)::int as pulse, round(peak)::int as peak, round(kcal)::int as kcal,
           round(km::numeric,2) as km, zones
    from valid
), latest as (
    select *, count(*) over (partition by local_start::date) as sessions_on_day
    from completed
    where local_start::date between {{ today }} - ({{ days }} - 1) and {{ today }}
    order by end_time desc, start_time desc, external_id
    limit {{ row_limit }}
), usual as (
    {{ workout_usual_v1('valid', 'latest') }}
), compared(name, ago, sessions_on_day, minutes, pulse, typical, public_id,
            day_label, time_label, peak, kcal, km, valid_zones, recent, end_time, start_time, external_id, samples, mean_minutes, mean_hr, mean_energy, mean_km) as (
select l.name, {{ today }} - local_start::date, sessions_on_day,
       round(l.duration_sec::numeric / 60)::int as minutes, l.pulse,
       round(u.minutes::numeric)::int as typical,
       encode(sha256(convert_to(current_schema() || ':' || l.external_id, 'UTF8')), 'hex'),
       to_char(local_start,'YYYY-MM-DD'),to_char(local_start,'HH24:MI'), l.peak,l.kcal,l.km,
       case when array_position(zones,null) is null and 0 <= all(zones)
                 and (select sum(s) from unnest(zones) s) between 1 and duration_sec+5
            then zones end,
       local_start::date >= {{ today }} - 2 or
           coalesce(received_at between {{ cutoff }} - interval '72 hours' and {{ cutoff }}, false),
       end_time,start_time,l.external_id,
       u.samples, round(u.minutes::numeric)::int, round(u.pulse::numeric)::int,
       round(u.kcal::numeric)::int, round(u.km::numeric,2)
from latest l
join usual u on u.external_id = l.external_id)
select name, ago, sessions_on_day, minutes, pulse, typical, public_id,
       day_label, time_label, peak, kcal, km, valid_zones, recent,
       sign(minutes - typical)::int as vs_previous, samples,
       sign(minutes-mean_minutes)::int, sign(pulse-mean_hr)::int,
       case when kcal>0 then sign(kcal-mean_energy)::int end, sign(km-mean_km)::int
from compared order by end_time desc,start_time desc,external_id
{% endmacro %}
