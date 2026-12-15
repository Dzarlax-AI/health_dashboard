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
), compared(name, ago, sessions_on_day, minutes, pulse, typical, public_id,
            day_label, time_label, peak, kcal, km, valid_zones, recent, end_time, start_time, external_id, samples, mean_minutes, mean_hr, mean_energy, mean_km) as (
select l.name, {{ today }} - local_start::date, sessions_on_day,
       round(l.duration_sec::numeric / 60)::int as minutes, pulse,
       case when hist.samples=3 then hist.mean_minutes end as typical,
       encode(sha256(convert_to(current_schema() || ':' || l.external_id, 'UTF8')), 'hex'),
       to_char(local_start,'YYYY-MM-DD'),to_char(local_start,'HH24:MI'), peak,kcal,km,
       case when array_position(zones,null) is null and 0 <= all(zones)
                 and (select sum(s) from unnest(zones) s) between 1 and duration_sec+5
            then zones end,
       local_start::date >= {{ today }} - 2 or
           coalesce(received_at between {{ cutoff }} - interval '72 hours' and {{ cutoff }}, false),
       end_time,start_time,external_id,
       hist.samples, hist.mean_minutes, hist.mean_hr, hist.mean_energy, hist.mean_km
from latest l
cross join lateral (
    select count(*)::int as samples, round(avg(duration_sec)::numeric/60)::int as mean_minutes,
           case when count(pulse)=count(*) then round(avg(pulse))::int end as mean_hr,
           case when count(kcal)=count(*) and min(kcal)>0 then round(avg(kcal))::int end as mean_energy,
           case when count(km)=count(*) then round(avg(km),2) end as mean_km
    from (
        select c.duration_sec,c.pulse,c.kcal,c.km from completed c
        where c.name=l.name and c.end_time<=l.start_time and c.external_id<>l.external_id
        order by c.end_time desc,c.start_time desc,c.external_id limit 3
    ) prior
) hist)
select name, ago, sessions_on_day, minutes, pulse, typical, public_id,
       day_label, time_label, peak, kcal, km, valid_zones, recent,
       sign(minutes - typical)::int as vs_previous, samples,
       sign(minutes-mean_minutes)::int, sign(pulse-mean_hr)::int,
       case when kcal>0 then sign(kcal-mean_energy)::int end, sign(km-mean_km)::int
from compared order by end_time desc,start_time desc,external_id
{% endmacro %}
