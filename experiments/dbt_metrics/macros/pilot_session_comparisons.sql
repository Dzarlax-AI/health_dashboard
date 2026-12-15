{% macro pilot_session_comparisons(sessions, today, cutoff, zone, session_key, recovery_scores) %}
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
), target as (
select * from completed where local_start::date={{ today }}::date and encode(sha256(convert_to(current_schema() || ':' || external_id, 'UTF8')), 'hex')={{ session_key }}
), prior as (
select c.*,case when (c.end_time at time zone {{ zone }})::date+1 < {{ today }}::date then ({{ recovery_scores }}::jsonb->>to_char((c.end_time at time zone {{ zone }})::date+1,'YYYY-MM-DD'))::int end next_score
from completed c join target t on c.name=t.name and c.end_time<=t.start_time and c.external_id<>t.external_id
order by c.end_time desc,c.start_time desc,c.external_id limit 3
), stats as (
select count(*) n,round(avg(duration_sec)::numeric/60)::int mins,
case when count(pulse)=count(*) then round(avg(pulse))::int end hr,
case when count(kcal)=count(*) and min(kcal)>0 then round(avg(kcal))::int end energy,
case when count(km)=count(*) then round(avg(km),2) end distance,
case when count(distinct local_start::date)=count(*) and count(next_score)=count(*) and count(*)>=2 then round(avg(next_score))::int end recovery
from prior)
select n,sign(round(duration_sec::numeric/60)-mins)::int,sign(pulse-hr)::int,
case when kcal>0 then sign(kcal-energy)::int end,sign(km-distance)::int,recovery
from stats cross join target
{% endmacro %}
