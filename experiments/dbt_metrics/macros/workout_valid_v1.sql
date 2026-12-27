{% macro workout_valid_v1(sessions, cutoff) %}
-- The finished sessions every reader of workouts may use: at least 30 seconds, not
-- longer than their interval, and each measure only inside its plausible range.
-- Values stay unrounded; readers round what they display.
select external_id, coalesce(name,'') as name, start_time, end_time, duration_sec, received_at,
       case when avg_hr_bpm > 0 and avg_hr_bpm < 300 then avg_hr_bpm end as pulse,
       case when max_hr_bpm > 0 and max_hr_bpm < 300 then max_hr_bpm end as peak,
       case when energy_kcal between 0 and 100000 then energy_kcal end as kcal,
       case when distance_km > 0 and distance_km < 10000 then distance_km end as km,
       array[hr_z1_sec,hr_z2_sec,hr_z3_sec,hr_z4_sec,hr_z5_sec] as zones
from {{ sessions }}
where end_time <= {{ cutoff }} and end_time > start_time
  and duration_sec >= 30 and duration_sec <= extract(epoch from end_time-start_time)+1
{% endmacro %}
