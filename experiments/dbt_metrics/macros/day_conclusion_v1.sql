{% macro day_conclusion_v1(dates, days, hours, workouts) %}
-- The one conclusion of a day at every local hour 4..23, rule 1. The first
-- matching rule wins: pause, unwell, enough/recover (recover_sleep when sleep is short too), bed, easy, low,
-- catch_up, room, then the calm ones, or learning while nothing is comparable. "Usual" is the median of the 28 days before (at least 10 values), for
-- load and energy at the same hour. The usual sleep is not counted here: every night
-- brings its own (night_state_v1), by the nights of the same device, so a change of
-- device is neither a short night nor a sleep debt.
--  * dates: date, now_hour, now_part. now_part is the elapsed share of now_hour
--    (1 for a past day); the usual of a running hour is read at that share.
--    Hours after now_hour say what holds if nothing new arrives.
--  * days: date, score, sleep, sleep_usual, night_partial, illness, sick and meh (the
--    person's own answer). A
--    night is a sleep claim only when it is complete and lasts 3 hours or more. A
--    low score of a partial night makes no claim: the rest may still arrive.
--  * hours: date, local_hour, load, bank. An hour uses the newest load and the
--    newest bank up to it, each on its own: the bank of a running hour does not
--    exist yet. Values more than 3 hours old make no claim.
--  * workouts: date, end_hour.
-- No call to train with a moderate illness signal, for 2 days after a strong one,
-- after a workout, once the day was loaded, when the person said they feel so-so,
-- or while energy is below usual for the hour by more than room_bank: a good night alone does not say that
-- the strength is there. Once that call is gone, it does not come back after noon.
-- "enough" holds to the end of the day. Leaving low needs a margin, so a
-- value at the threshold does not make the conclusion blink.
with recursive params as (
    select 4 as first_hour, 12 as day_hour, 18 as evening_hour, 3 as reach_hours, 10 as min_days,
           3.0 as min_night, 6.25 as short_night, 0.75 as short_gap, 0.5 as debt_gap, 0.4 as long_gap,
           8 as easy_gap, 15 as low_gap, 5 as low_margin, 8 as room_gap,
           130 as over_load, 100 as full_load, 35 as over_bank, 70 as room_load, 15 as room_over_usual, 3 as room_bank, 2 as illness_rest_days, 21 as quiet_until
), asked as materialized (
    select date, date::date as d, now_hour, now_part from {{ dates }} a
), day_rows as materialized (
    select date::date as d, score::float8 as score, coalesce(night_partial,false) as night_partial, illness, coalesce(sick,false) as sick, coalesce(meh,false) as meh,
           case when not coalesce(night_partial,false) and sleep >= p.min_night then sleep::float8 end as sleep, sleep_usual::float8 as sleep_usual
    from {{ days }} s cross join params p
), hour_rows as materialized (
    select date::date as d, local_hour::int as h, load::float8 as load, bank::float8 as bank from {{ hours }} s
), usual_day as materialized (
    select a.d,
           case when count(w.score) >= p.min_days then percentile_cont(0.5) within group (order by w.score) end as score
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
           t.score, ud.score as score_usual, case when not (coalesce(t.night_partial,false) and t.score < ud.score) then t.score - ud.score end as score_diff,
           t.illness, coalesce(t.illness = 'moderate', false) as illness_mild, coalesce(t.sick, false) as sick, coalesce(t.meh, false) as meh,
           coalesce(t.illness = 'moderate' or t.sick, false) as unwell,
           exists (select 1 from day_rows i where i.illness = 'high' and i.d between a.d - p.illness_rest_days and a.d - 1) as after_illness,
           coalesce(t.night_partial,false) as night_partial,
           t.sleep, coalesce(t.sleep_usual, s3.usual) as sleep_usual, s3.mean3 as sleep_3,
           coalesce(t.sleep < p.short_night and t.sleep < coalesce(t.sleep_usual - p.short_gap, p.short_night), false) as short_night,
           coalesce(s3.short3 > p.debt_gap, false) as sleep_debt,
           greatest(x.h, b.h) as data_hour, x.load, b.bank,
           case when x.h = a.now_hour then coalesce(u0.load + (u1.load - u0.load) * a.now_part, u1.load) else u1.load end as load_usual,
           case when b.h = a.now_hour then coalesce(v0.bank + (v1.bank - v0.bank) * a.now_part, v1.bank) else v1.bank end as bank_usual,
           exists (select 1 from {{ workouts }} w where w.date = a.date and w.end_hour <= g.h) as workout_done,
           ud.score is not null or coalesce(t.sleep_usual, s3.usual) is not null
               or exists (select 1 from usual_hour u where u.d = a.d and coalesce(u.load, u.bank) is not null) as known
    from asked a cross join params p
    cross join lateral generate_series(p.first_hour, 23) as g(h)
    left join day_rows t on t.d = a.d
    left join usual_day ud on ud.d = a.d
    -- Sleep debt: how much shorter than usual the last three nights were on average; before tonight's
    -- night arrives, the three before it.
    cross join lateral (select case when t.sleep is null then 1 else 0 end as back) m
    left join lateral (
        select avg(n.sleep) as mean3, case when count(n.sleep_usual) = 3 then avg(n.sleep_usual - n.sleep) end as short3,
               (array_agg(n.sleep_usual order by n.d desc))[1] as usual
        from day_rows n where n.d between a.d - 2 - m.back and a.d - m.back having count(n.sleep) = 3
    ) s3 on true
    left join lateral (
        select r.h, r.load from hour_rows r
        where r.d = a.d and r.load is not null and r.h between g.h - p.reach_hours and g.h order by r.h desc limit 1
    ) x on true
    left join lateral (
        select r.h, r.bank from hour_rows r
        where r.d = a.d and r.bank is not null and r.h between g.h - p.reach_hours and g.h order by r.h desc limit 1
    ) b on true
    left join usual_hour u1 on u1.d = a.d and u1.h = x.h
    left join usual_hour u0 on u0.d = a.d and u0.h = x.h - 1
    left join usual_hour v1 on v1.d = a.d and v1.h = b.h
    left join usual_hour v0 on v0.d = a.d and v0.h = b.h - 1
), signals as materialized (
    select f.*,
           coalesce(bool_or(f.load >= p.over_load or f.load >= p.full_load and f.bank <= p.over_bank)
               over (partition by f.d order by f.h), false) as over,
           f.load is not null and not f.after_illness and not f.workout_done and not f.meh
               and coalesce(f.bank >= f.bank_usual - p.room_bank, true)
               and not coalesce(bool_or(f.load >= greatest(p.room_load, coalesce(f.load_usual,0) + p.room_over_usual))
                   over (partition by f.d order by f.h), false) as room_left,
           coalesce(f.load <= f.load_usual - 10 and f.bank >= f.bank_usual + 5, false) as quiet
    from facts f cross join params p
), walk as (
    select s.d, s.h, k.kind, case when k.kind in ('quiet','calm') then k.kind end as evening, k.kind = 'room' as room_seen
    from signals s cross join params p
    cross join lateral (select {{ day_conclusion_kind_v1("''::text", "null::text", "false") }} as kind) k
    where s.h = p.first_hour
    union all
    select s.d, s.h, k.kind, case when k.kind in ('quiet','calm') then k.kind else w.evening end, w.room_seen or k.kind = 'room'
    from walk w join signals s on s.d = w.d and s.h = w.h + 1 cross join params p
    cross join lateral (select {{ day_conclusion_kind_v1("w.kind", "w.evening", "w.room_seen") }} as kind) k
)
select s.date, s.h::smallint as local_hour, w.kind, s.part, s.night_partial,
       (s.score is not null or s.sleep is not null or s.data_hour is not null or s.over) as has_data,
       array_remove(array[
           case when s.illness = 'high' then 'illness' when s.sick then 'sick' when s.illness_mild then 'illness_mild' end,
           case when s.workout_done then 'workout_done' end,
           case when s.load >= p.over_load then 'load_high' when s.load >= p.full_load or s.over and s.load is null then 'load_full' end,
           case when w.kind = 'low' or s.h >= p.day_hour and s.bank <= s.bank_usual - p.low_gap then 'energy_low' end,
           case when s.score_diff <= -p.easy_gap then 'recovery_low' when s.score_diff >= p.room_gap then 'recovery_high' end,
           case when s.short_night then 'night_short' when s.sleep_debt then 'sleep_debt'
                when s.sleep >= s.sleep_usual + p.long_gap then 'night_long' end
       ], null) as reasons,
       s.score, s.score_usual, s.sleep, s.sleep_usual, s.sleep_3, s.illness, s.data_hour::smallint as data_hour,
       s.load, s.load_usual, s.bank, s.bank_usual
from signals s join walk w on w.d = s.d and w.h = s.h cross join params p
{% endmacro %}
