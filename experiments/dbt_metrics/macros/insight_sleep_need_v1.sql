{% macro insight_sleep_need_v1(receipts) %}
-- A goal or night hours that cannot be represented as float8 (1e-400, 1e400) read as unknown: the receipt falls back to the usual need or none, the batch is not aborted.
-- A receipt with sleep_usual carries the usual duration of the night as grid_sleep_days stores it
-- (night_state_v1: 28 days, at least ten nights). Only an older receipt is still read by its own rule:
-- the median of at least seven nights of sleep_history over 30 days.
select r.input_hash,
       case when g.goal > 0 then g.goal
            when u.usual is not null then floor(u.usual * 1000 + 0.5) / 1000 end as need_h,
       case when g.goal > 0 then 'goal' when u.usual is not null then 'usual' else 'none' end as basis,
       u.n as n,
       r.d - case when u.stored then 28 else 30 end as window_from,
       r.d - 1 as window_to
from {{ receipts }} r
cross join lateral (select {{ insight_json_float("r.inputs->'sleep_goal_h'") }} as goal) g
cross join lateral (
    select count(*)::int as n,
           avg(s.hours) filter (where s.rn in (floor((s.cnt + 1) / 2.0), floor(s.cnt / 2.0) + 1)) as median
    from (
        select h.hours, row_number() over (order by h.hours) as rn, count(*) over () as cnt
        from (
            select {{ insight_json_float("n->'hours'") }} as hours,
                   n->>'date' as night_date, n->>'status' as status, n->>'finalization' as finalization,
                   n->>'source' as source, n->>'epoch' as epoch, n->>'algorithm' as algorithm
            from jsonb_array_elements(case when jsonb_typeof(r.inputs->'sleep_history') = 'array'
                                           then r.inputs->'sleep_history' else '[]'::jsonb end) n
        ) h
        where h.hours is not null and h.status = 'available' and h.finalization = 'final'
          and h.night_date >= (r.d - 30)::text and h.night_date < r.d::text
          and h.source = r.inputs->'sleep_anchor'->>'source'
          and h.epoch = r.inputs->'sleep_anchor'->>'epoch'
          and h.algorithm = r.inputs->'sleep_anchor'->>'algorithm'
    ) s
) c
cross join lateral (
    select s.stored,
           case when s.stored then s.hours when c.n >= 7 then c.median end as usual,
           case when s.stored then coalesce(s.nights::int, 0) else c.n end as n
    from (select jsonb_typeof(r.inputs->'sleep_usual') is not distinct from 'object' as stored,
                 {{ insight_json_float("r.inputs->'sleep_usual'->'hours'") }} as hours,
                 {{ insight_json_float("r.inputs->'sleep_usual'->'nights'") }} as nights) s
) u
{% endmacro %}
