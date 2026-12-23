{% macro workout_pulse_v1(sessions, points) %}
-- The average pulse of a workout whose own record carries none (a ring's walk),
-- from the heart rate a watch measured during it.
--   sessions: id, start_time, end_time;
--   points:   id, instant, qty, source: heart-rate points of the sessions.
-- Only a watch counts: a ring reads far too low while the hand moves. The watch
-- with the most readings wins, never a mix of two. It needs at least three
-- readings and one per ten minutes on average; with fewer there is no value.
-- No peak and no zones: readings minutes apart miss them.
with readings as (
    select distinct p.id, p.source, p.instant, p.qty
    from {{ points }} p
    where p.qty between 30 and 250 and {{ device_kind_v1('p.source') }} = 'watch'
), devices as (
    select id, source, count(distinct instant) as n, avg(qty)::float8 as pulse
    from readings group by id, source
)
select distinct on (s.id) s.id, d.pulse, d.source
from {{ sessions }} s join devices d on d.id = s.id
where d.n >= 3 and d.n * 600 >= extract(epoch from s.end_time - s.start_time)
order by s.id, d.n desc, d.source collate "C"
{% endmacro %}
