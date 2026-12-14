{% macro workout_day_context_v1(sessions, today, cutoff, zone) %}
with completed as (
    select name, start_time, end_time, duration_sec, avg_hr_bpm,
           (start_time at time zone {{ zone }})::date as local_day
    from {{ sessions }}
    where end_time <= {{ cutoff }} and end_time > start_time
      and duration_sec >= 30 and duration_sec <= extract(epoch from end_time-start_time)+1
), latest as (
    select *, count(*) over (partition by local_day) as sessions_on_day
    from completed
    where local_day between {{ today }} - 2 and {{ today }}
    order by end_time desc, start_time desc, name, duration_sec desc, avg_hr_bpm desc nulls last
    limit 1
)
select coalesce(l.name,''), {{ today }} - local_day, sessions_on_day,
       round(l.duration_sec::numeric / 60)::int,
       case when avg_hr_bpm > 0 and avg_hr_bpm < 300 then round(avg_hr_bpm)::int end,
       (select round(avg(prev.duration_sec)::numeric / 60)::int from (
           select c.duration_sec from completed c
           where c.name = l.name and c.end_time <= l.start_time
           order by c.end_time desc, c.start_time desc, c.duration_sec desc
           limit 3
       ) prev having count(*) = 3)
from latest l
{% endmacro %}
