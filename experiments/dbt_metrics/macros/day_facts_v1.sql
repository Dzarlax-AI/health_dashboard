{% macro day_facts_v1(asked, series) %}
-- What stands out for a person at one hour of a day, rule 1. One row per metric
-- that has a value and a personal norm, most important first.
--  * asked: one row date, hour, night_partial.
--  * series: metric, date, value, for the 60 days before the date and the date
--    itself. Metrics that grow or fall through the day (steps, load, energy) hold
--    the value at the asked hour on every date, so an unfinished day is compared
--    with the same hours of other days.
-- usual is the median of the 28 days before (at least 14 values), of the nights
-- D-29..D-7 for night heart rate and HRV (the readiness norm), spread the
-- robust deviation around it with a floor per metric. days_highest / days_lowest
-- say "the highest (lowest) in N days", today included, and only when most of
-- those days have a value. week and week_before are the means of the last seven
-- days before the date and of the seven before them (at least 5 values each).
-- importance is what the text should be about:
--  * the deviation in personal spreads (up to 4), more for a rare value;
--  * nothing for a difference a person would not notice, for a partial night,
--    and for a small number while the day still goes on (before low_from);
--  * a worse night vital that no other sign of the same night confirms counts
--    for little (held = 'single_sign'), never enough to be notable: one odd night
--    is not news;
--  * steps and load describe the same movement: the second one counts half.
-- week_importance ranks the shift of the week the same way, for ordinary days.
with params as (
    select 28 as norm_days, 14 as min_days, 5 as min_week, 0.7 as min_share, 18 as low_from,
           30 as rare_days, 14 as seldom_days, 1.0 as sign_dev, 2.0 as notable
), spec(metric, better, min_delta, kind, clock) as (values
    ('sleep', 1, 0.5::float8, 'night', false), ('recovery', 1, 8, 'night', false),
    ('night_hr', -1, 3, 'night', false), ('night_hrv', 1, 6, 'night', false),
    ('steps', 1, 1500, 'activity', true), ('load', 0, 20, 'activity', true),
    ('energy', 1, 10, 'energy', true)
), ask as materialized (
    select a.date::date as d, a.hour::int as hour, coalesce(a.night_partial, false) as night_partial from {{ asked }} a
), vals as materialized (
    select s.metric, s.date::date as d, s.value::float8 as value from {{ series }} s where s.value is not null
), base as materialized (
    select v.metric, v.d, v.value from vals v cross join ask a cross join params p
    where case when v.metric in ('night_hr','night_hrv') then v.d between a.d - 29 and a.d - 7
               else v.d between a.d - p.norm_days and a.d - 1 end
), norm as (
    select v.metric, percentile_cont(0.5) within group (order by v.value) as usual, count(*) as norm_n
    from base v cross join params p group by v.metric, p.min_days having count(*) >= p.min_days
), spread as (
    select v.metric, 1.4826 * percentile_cont(0.5) within group (order by abs(v.value - n.usual)) as mad
    from base v join norm n using (metric) group by v.metric
), measured as (
    select a.d, a.hour, a.night_partial, c.*, t.value, n.usual, n.norm_n, greatest(s.mad, c.min_delta / 1.5) as spread,
           a.d - coalesce(h.higher, h.first) as run_high, a.d - coalesce(h.lower, h.first) as run_low,
           h.first, w.week, w.week_before
    from ask a cross join spec c cross join params p
    join vals t on t.metric = c.metric and t.d = a.d
    join norm n on n.metric = c.metric
    join spread s on s.metric = c.metric
    cross join lateral (
        select max(v.d) filter (where v.value >= t.value) as higher, max(v.d) filter (where v.value <= t.value) as lower, min(v.d) as first
        from vals v where v.metric = c.metric and v.d < a.d
    ) h
    cross join lateral (
        select case when count(*) filter (where v.d >= a.d - 7) >= p.min_week then avg(v.value) filter (where v.d >= a.d - 7) end as week,
               case when count(*) filter (where v.d < a.d - 7) >= p.min_week then avg(v.value) filter (where v.d < a.d - 7) end as week_before
        from vals v where v.metric = c.metric and v.d between a.d - 14 and a.d - 1
    ) w
), placed as (
    select m.*, (m.value - m.usual) / m.spread as dev,
           case when (select count(*) from vals v where v.metric = m.metric and v.d between m.d - m.run_high + 1 and m.d) >= p.min_share * m.run_high then m.run_high end as days_highest,
           case when (select count(*) from vals v where v.metric = m.metric and v.d between m.d - m.run_low + 1 and m.d) >= p.min_share * m.run_low then m.run_low end as days_lowest
    from measured m cross join params p
), signed as (
    select x.*, x.better * x.dev < 0 as worse,
           count(*) filter (where x.metric in ('sleep','night_hr','night_hrv') and x.better * x.dev <= -p.sign_dev) over () as signs
    from placed x cross join params p
), held as (
    select s.*, case
        when s.kind = 'night' and s.night_partial then 'night_partial'
        when s.clock and s.metric <> 'energy' and s.dev < 0 and s.hour < p.low_from then 'day_goes_on'
        when s.worse and s.metric in ('night_hr','night_hrv') and s.signs - (s.better * s.dev <= -p.sign_dev)::int < 1 then 'single_sign'
        when s.worse and s.metric = 'recovery' and s.signs < 2 then 'single_sign'
    end as held
    from signed s cross join params p
), scored as (
    select h.*, case when abs(h.value - h.usual) < h.min_delta or h.held in ('night_partial','day_goes_on') then 0
        else (least(abs(h.dev), 4) + case when r.days >= p.rare_days then 1.5 when r.days >= p.seldom_days then 0.75 else 0 end)
             * case when h.held = 'single_sign' then 0.3 else 1 end end as raw,
        case when abs(h.week - h.week_before) < h.min_delta / 2 then 0
             else 0.6 * least(abs(h.week - h.week_before) / (h.spread * sqrt(2.0/7)), 4) end as week_raw
    from held h cross join params p
    cross join lateral (select case when h.dev > 0 then h.days_highest else h.days_lowest end as days) r
), ranked as (
    select s.*, s.raw * case when s.kind = 'activity' and row_number() over (partition by s.kind order by s.raw desc, s.metric desc) > 1 then 0.5 else 1 end as importance
    from scored s
)
select r.metric, r.value, r.usual, r.norm_n::int as norm_days, r.dev, r.worse,
       case when r.dev > 0 and r.days_highest >= 7 then r.days_highest end as days_highest,
       case when r.dev < 0 and r.days_lowest >= 7 then r.days_lowest end as days_lowest,
       r.week, r.week_before, r.held, r.importance, r.importance >= p.notable as notable,
       coalesce(r.week_raw, 0) as week_importance
from ranked r cross join params p
order by r.importance desc, coalesce(r.week_raw, 0) desc, r.metric
{% endmacro %}
