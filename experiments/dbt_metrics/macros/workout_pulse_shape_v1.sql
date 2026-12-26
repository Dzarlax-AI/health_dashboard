{% macro workout_pulse_shape_v1(sessions, points) %}
-- How the pulse went through a workout: a calm start, where it stood highest and
-- how soon it came down after that. No kind of sport is named here: a workout
-- without dense readings has no row, whatever it was.
--   sessions: id, start_time, end_time;
--   points:   id, instant, qty, source: heart-rate points of the sessions and of
--             the five minutes after them.
-- One watch only, the one with the most minutes. It must cover four fifths of
-- the minutes of a workout of at least 20 minutes, two readings in each: sparse
-- readings miss the peaks. Minutes count from the start, 0 first.
--   calm_start: the first ten minutes were at least 15 beats below the rest (from
--               30 minutes on);
--   peak_at:    the middle of the highest three minutes as a share of the workout,
--               null when they are less than 15 beats above the mean;
--   fell:       the beats lost two to three minutes after those three.
with minutes as materialized (
    select p.id, p.source, floor(extract(epoch from p.instant - s.start_time) / 60)::int as m, avg(p.qty)::float8 as hr
    from {{ sessions }} s join {{ points }} p on p.id = s.id
    where p.qty between 30 and 250 and p.instant >= s.start_time and {{ device_kind_v1('p.source') }} = 'watch'
    group by 1, 2, 3 having count(distinct p.instant) >= 2
), lengths as (
    select id, floor(extract(epoch from end_time - start_time) / 60)::int as n from {{ sessions }}
), devices as (
    select distinct on (m.id) m.id, m.source, l.n
    from minutes m join lengths l on l.id = m.id and m.m < l.n
    where l.n >= 20
    group by m.id, m.source, l.n having count(*) >= 0.8 * l.n
    order by m.id, count(*) desc, m.source collate "C"
), course as (
    select d.id, d.n, m.m, m.hr from devices d join minutes m on m.id = d.id and m.source = d.source
), means as (
    select id, n, avg(hr) as mean, avg(hr) filter (where m < 10) as first_ten, avg(hr) filter (where m >= 10) as rest
    from course where m < n group by id, n
), highest as (
    select distinct on (a.id) a.id, a.m, (a.hr + b.hr + c.hr) / 3 as hr
    from course a join course b on b.id = a.id and b.m = a.m + 1 join course c on c.id = a.id and c.m = a.m + 2
    where a.m + 2 < a.n order by a.id, 3 desc, a.m
)
select e.id, coalesce(e.n >= 30 and e.rest - e.first_ten >= 15, false) as calm_start,
       case when h.hr - e.mean >= 15 then (h.m + 1.5) / e.n end::float8 as peak_at,
       case when h.hr - e.mean >= 15 then h.hr - (
           select avg(c.hr) from course c where c.id = e.id and c.m between h.m + 4 and h.m + 5 having count(*) = 2) end::float8 as fell
from means e join highest h on h.id = e.id
{% endmacro %}
