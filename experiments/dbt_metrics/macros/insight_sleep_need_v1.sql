{% macro insight_sleep_need_v1(receipts) %}
select r.input_hash,
       case when g.goal > 0 then g.goal
            when c.n >= 7 then floor(c.median * 1000 + 0.5) / 1000 end as need_h,
       case when g.goal > 0 then 'goal' when c.n >= 7 then 'usual' else 'none' end as basis,
       c.n as n,
       r.d - 30 as window_from,
       r.d - 1 as window_to
from {{ receipts }} r
cross join lateral (select case when jsonb_typeof(r.inputs->'sleep_goal_h') = 'number'
                                then (r.inputs->>'sleep_goal_h')::float8 end as goal) g
cross join lateral (
    select count(*)::int as n,
           avg(s.hours) filter (where s.rn in (floor((s.cnt + 1) / 2.0), floor(s.cnt / 2.0) + 1)) as median
    from (
        select h.hours, row_number() over (order by h.hours) as rn, count(*) over () as cnt
        from (
            select case when jsonb_typeof(n->'hours') = 'number' and abs((n->>'hours')::numeric) < 1e15
                        then (n->>'hours')::float8 end as hours,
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
{% endmacro %}
