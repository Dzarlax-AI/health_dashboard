{% macro workout_usual_v1(valid, targets) %}
-- The usual workout of a sport, the only rule for it: the mean of up to five
-- sessions of the same name that finished before the target started, within 180
-- days of it, and only when there are at least three. Each measure needs three
-- values of its own. Unrounded.
--   valid:   rows of workout_valid_v1;
--   targets: external_id, name, start_time.
-- samples is the number of sessions the usual is taken from, 0 without one.
select t.external_id, u.samples, u.minutes, u.pulse, u.kcal, u.km
from {{ targets }} t
cross join lateral (
    select case when count(*) >= 3 then count(*) else 0 end::int as samples,
           case when count(*) >= 3 then avg(duration_sec)::float8/60 end as minutes,
           case when count(pulse) >= 3 then avg(pulse)::float8 end as pulse,
           case when count(*) filter (where kcal > 0) >= 3 then (avg(kcal) filter (where kcal > 0))::float8 end as kcal,
           case when count(km) >= 3 then avg(km)::float8 end as km
    from (
        select p.duration_sec, p.pulse, p.kcal, p.km from {{ valid }} p
        where p.name = t.name and p.external_id <> t.external_id and p.end_time <= t.start_time
          and p.start_time > t.start_time - interval '180 days'
        order by p.end_time desc, p.start_time desc, p.external_id
        limit 5
    ) prior
) u
{% endmacro %}
