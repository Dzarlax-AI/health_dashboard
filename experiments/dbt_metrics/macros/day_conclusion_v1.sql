{% macro day_conclusion_v1(dates, days, hours, workouts) %}
-- The one conclusion of a day at every local hour 4..23, rule 1. The first
-- matching rule wins: pause, enough/recover, bed, easy, low, room, then the calm
-- ones. "Usual" is the median of the 28 days before (at least 10 values), for
-- load and energy at the same hour.
--  * dates: date, now_hour, now_part. now_part is the elapsed share of now_hour
--    (1 for a past day); the usual of a running hour is read at that share.
--    Hours after now_hour say what holds if nothing new arrives.
--  * days: date, score, sleep, night_partial, illness. A night is a sleep claim
--    only when it is complete and lasts 3 hours or more.
--  * hours: date, local_hour, load, bank. An hour uses the newest values up to
--    it; values more than 3 hours old make no load or energy claim.
--  * workouts: date, end_hour.
-- "enough" holds to the end of the day. Returning from easy, low and room needs a
-- margin, so a value at a threshold does not make the conclusion blink.
with recursive params as (
    select 4 as first_hour, 12 as day_hour, 18 as evening_hour, 3 as reach_hours, 10 as min_days,
           3.0 as min_night, 6.25 as short_night, 0.75 as short_gap, 0.5 as debt_gap, 0.4 as long_gap,
           8 as easy_gap, 3 as easy_margin, 15 as low_gap, 5 as low_margin, 3 as room_gap, 2 as room_margin,
           130 as over_load, 100 as full_load, 35 as over_bank, 70 as room_load, 15 as room_over_usual
), asked as materialized (
    select date, date::date as d, now_hour, now_part from {{ dates }} a
), day_rows as materialized (
    select date::date as d, score::float8 as score, coalesce(night_partial,false) as night_partial, illness,
           case when not coalesce(night_partial,false) and sleep >= p.min_night then sleep::float8 end as sleep
    from {{ days }} s cross join params p
), hour_rows as materialized (
    select date::date as d, local_hour::int as h, load::float8 as load, bank::float8 as bank from {{ hours }} s
), usual_day as materialized (
    select a.d,
           case when count(w.score) >= p.min_days then percentile_cont(0.5) within group (order by w.score) end as score,
           case when count(w.sleep) >= p.min_days then percentile_cont(0.5) within group (order by w.sleep) end as sleep
    from asked a cross join params p left join day_rows w on w.d between a.d - 28 and a.d - 1
    group by a.d, p.min_days
), usual_hour as materialized (
    select a.d, w.h,
           case when count(w.load) >= p.min_days then percentile_cont(0.5) within group (order by w.load) end as load,
           case when count(w.bank) >= p.min_days then percentile_cont(0.5) within group (order by w.bank) end as bank
    from asked a cross join params p join hour_rows w on w.d between a.d - 28 and a.d - 1
    group by a.d, w.h, p.min_days
), facts as materialized (
    select a.date, a.d, g.h,
           case when g.h < p.day_hour then 'morning' when g.h < p.evening_hour then 'day' else 'evening' end as part,
           t.score, ud.score as score_usual, t.score - ud.score as score_diff, t.illness,
           coalesce(t.night_partial,false) as night_partial,
           t.sleep, ud.sleep as sleep_usual, s3.mean3 as sleep_3,
           coalesce(t.sleep < p.short_night and t.sleep < ud.sleep - p.short_gap, false) as short_night,
           coalesce(s3.mean3 < ud.sleep - p.debt_gap, false) as sleep_debt,
           x.h as data_hour, x.load, x.bank,
           case when x.h = a.now_hour then coalesce(u0.load + (u1.load - u0.load) * a.now_part, u1.load) else u1.load end as load_usual,
           case when x.h = a.now_hour then coalesce(u0.bank + (u1.bank - u0.bank) * a.now_part, u1.bank) else u1.bank end as bank_usual,
           exists (select 1 from {{ workouts }} w where w.date = a.date and w.end_hour <= g.h) as workout_done
    from asked a cross join params p
    cross join lateral generate_series(p.first_hour, 23) as g(h)
    left join day_rows t on t.d = a.d
    left join usual_day ud on ud.d = a.d
    left join lateral (
        select avg(n.sleep) as mean3 from day_rows n where n.d between a.d - 2 and a.d having count(n.sleep) = 3
    ) s3 on true
    left join lateral (
        select r.h, r.load, r.bank from hour_rows r
        where r.d = a.d and r.h between g.h - p.reach_hours and g.h order by r.h desc limit 1
    ) x on true
    left join usual_hour u1 on u1.d = a.d and u1.h = x.h
    left join usual_hour u0 on u0.d = a.d and u0.h = x.h - 1
), signals as materialized (
    select f.*,
           coalesce(bool_or(f.load >= p.over_load or f.load >= p.full_load and f.bank <= p.over_bank)
               over (partition by f.d order by f.h), false) as over,
           coalesce(f.load < greatest(p.room_load, coalesce(f.load_usual,0) + p.room_over_usual), false) as room_left,
           coalesce(f.load <= f.load_usual - 10 and f.bank >= f.bank_usual + 5, false) as quiet
    from facts f cross join params p
), walk as (
    select s.d, s.h, k.kind, case when k.kind in ('quiet','calm') then k.kind end as evening
    from signals s cross join params p
    cross join lateral (select {{ day_conclusion_kind_v1("''::text", "null::text") }} as kind) k
    where s.h = p.first_hour
    union all
    select s.d, s.h, k.kind, coalesce(w.evening, case when k.kind in ('quiet','calm') then k.kind end)
    from walk w join signals s on s.d = w.d and s.h = w.h + 1 cross join params p
    cross join lateral (select {{ day_conclusion_kind_v1("w.kind", "w.evening") }} as kind) k
)
select s.date, s.h::smallint as local_hour, w.kind, s.part, s.night_partial,
       (s.score is not null or s.sleep is not null or s.data_hour is not null or s.over) as has_data,
       array_remove(array[
           case when s.illness = 'high' then 'illness' end,
           case when s.workout_done then 'workout_done' end,
           case when s.load >= p.over_load then 'load_high' when s.load >= p.full_load then 'load_full' end,
           case when s.h >= p.day_hour and s.bank <= s.bank_usual - p.low_gap then 'energy_low' end,
           case when s.score_diff <= -6 then 'recovery_low' when s.score_diff >= p.room_gap then 'recovery_high' end,
           case when s.short_night then 'night_short' when s.sleep_debt then 'sleep_debt'
                when s.sleep >= s.sleep_usual + p.long_gap then 'night_long' end
       ], null) as reasons,
       s.score, s.score_usual, s.sleep, s.sleep_usual, s.sleep_3, s.illness, s.data_hour::smallint as data_hour,
       s.load, s.load_usual, s.bank, s.bank_usual
from signals s join walk w on w.d = s.d and w.h = s.h cross join params p
{% endmacro %}
