{% macro workout_day_context_v1(sessions, today, cutoff, zone, days, row_limit) %}
with completed as (
    select external_id, coalesce(name,'') as name, start_time, end_time, duration_sec, received_at,
           (start_time at time zone {{ zone }}) as local_start,
           case when avg_hr_bpm > 0 and avg_hr_bpm < 300 then round(avg_hr_bpm)::int end as pulse,
           case when max_hr_bpm > 0 and max_hr_bpm < 300 then round(max_hr_bpm)::int end as peak,
           case when energy_kcal between 0 and 100000 then round(energy_kcal)::int end as kcal,
           case when distance_km > 0 and distance_km < 10000 then round(distance_km::numeric,2) end as km,
           array[hr_z1_sec,hr_z2_sec,hr_z3_sec,hr_z4_sec,hr_z5_sec] as zones
    from {{ sessions }}
    where end_time <= {{ cutoff }} and end_time > start_time
      and duration_sec >= 30 and duration_sec <= extract(epoch from end_time-start_time)+1
), latest as (
    select *, count(*) over (partition by local_start::date) as sessions_on_day
    from completed
    where local_start::date between {{ today }} - ({{ days }} - 1) and {{ today }}
    order by end_time desc, start_time desc, external_id
    limit {{ row_limit }}
)
select l.name, {{ today }} - local_start::date, sessions_on_day,
       round(l.duration_sec::numeric / 60)::int, pulse,
       (select round(avg(prev.duration_sec)::numeric / 60)::int from (
           select c.duration_sec from completed c
           where c.name=l.name and c.end_time <= l.start_time
           order by c.end_time desc, c.start_time desc, c.external_id
           limit 3
       ) prev having count(*) = 3),
       encode(sha256(convert_to(current_schema() || ':' || l.external_id, 'UTF8')), 'hex'),
       to_char(local_start,'YYYY-MM-DD'),to_char(local_start,'HH24:MI'), peak,kcal,km,
       case when array_position(zones,null) is null and 0 <= all(zones)
                 and (select sum(s) from unnest(zones) s) between 1 and duration_sec+5
            then zones end,
       local_start::date >= {{ today }} - 2 or
           coalesce(received_at between {{ cutoff }} - interval '72 hours' and {{ cutoff }}, false)
from latest l order by end_time desc,start_time desc,external_id
{% endmacro %}
