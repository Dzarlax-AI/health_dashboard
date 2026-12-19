{% macro day_memory_v1(conclusions, checkins, workouts, goal, day, kind, reasons) %}
-- What the server already knows when it words the conclusion of a day, rule 1.
-- One JSON object; a key is absent when there is nothing to say.
--  * same: when this conclusion was last given and how many days in a row before.
--  * after: how soon recovery was usually back at the person's norm after days with
--    this conclusion and recovery well below it (today not far worse than those): next_day or two_days, from at least 8
--    such days and 60% of them. It is an observation, not the effect of the advice.
--  * repeat: for each of today's reasons, on how many of the last 14 days it held,
--    today included; only from 2. Days without data are not counted, so it never
--    overstates.
--  * sports: up to 3 sports done in 3 or more weeks of the last 90 days.
--  * sleep_goal_hours; wellbeing: the last check-in answer, today's or yesterday's.
-- conclusions: date, kind, reasons, score, score_usual. reasons: today's. checkins: date, answer.
-- workouts: date, name. goal: effective_date, goal_hours.
with days as materialized (
    select c.date::date as d, max(c.score - c.score_usual) as diff, bool_or(c.kind = {{ kind }}) as same
    from {{ conclusions }} c where c.date::date <= {{ day }}::date group by 1
), before as (
    select d, row_number() over (order by d desc) as n from days where same and d < {{ day }}::date
), outcomes as (
    select case when n1.diff >= -3 then 1 when n2.diff >= -3 then 2 else 3 end as back
    from days a join days n1 on n1.d = a.d + 1 join days n2 on n2.d = a.d + 2
    where a.same and a.diff <= -8 and a.d + 2 < {{ day }}::date and n1.diff is not null and n2.diff is not null
), after as (
    select count(*) as n, count(*) filter (where back = 1) as one, count(*) filter (where back <= 2) as two from outcomes
), repeats as (
    select x.reason, 1 + count(distinct c.date) as n
    from unnest({{ reasons }}) as x(reason)
    join {{ conclusions }} c on x.reason = any(c.reasons) and c.date::date between {{ day }}::date - 13 and {{ day }}::date - 1
    group by x.reason
), sports as (
    select name, count(distinct date) as days from {{ workouts }} w
    where date::date between {{ day }}::date - 90 and {{ day }}::date
    group by name having count(distinct date_trunc('week', date::date)) >= 3 order by days desc, name limit 3
)
select jsonb_strip_nulls(jsonb_build_object(
    'same', (select jsonb_build_object('days_ago', {{ day }}::date - max(d),
                'streak', count(*) filter (where {{ day }}::date - d = n)) from before having count(*) > 0),
    'after', (select jsonb_build_object('when', case when a.one >= 0.6 * a.n then 'next_day' else 'two_days' end, 'days', a.n)
              from after a join days t on t.d = {{ day }}::date and t.diff between -16 and -8 where a.n >= 8 and a.two >= 0.6 * a.n),
    'repeat', (select jsonb_object_agg(reason, n) from repeats),
    'sports', (select jsonb_agg(name order by days desc, name) from sports),
    'sleep_goal_hours', (select goal_hours from {{ goal }} g where effective_date <= {{ day }} order by effective_date desc limit 1),
    'wellbeing', (select jsonb_build_object('date', date, 'answer', answer) from {{ checkins }} k
                  where answer is not null and date::date between {{ day }}::date - 1 and {{ day }}::date order by date desc limit 1)
)) as memory
{% endmacro %}
