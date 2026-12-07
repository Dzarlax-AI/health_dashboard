{% macro insight_typical_wake_v1(receipts) %}
select r.input_hash, w.wake_min, w.n
from {{ receipts }} r
cross join lateral (
    select count(*)::int as n,
           case when count(*) >= 7 then max(s.minutes) filter (where s.rn = floor(s.cnt / 2.0) + 1)::int end as wake_min
    from (
        select m.minutes, row_number() over (order by m.minutes) as rn, count(*) over () as cnt
        from (
            select case when jsonb_typeof(t->'minutes') = 'number' and abs((t->>'minutes')::numeric) < 1e15
                        then (t->>'minutes')::float8 end as minutes,
                   t->>'date' as wake_date
            from jsonb_array_elements(case when jsonb_typeof(r.inputs->'wake_times') = 'array'
                                           then r.inputs->'wake_times' else '[]'::jsonb end) t
        ) m
        where m.minutes is not null and m.wake_date >= (r.d - 14)::text and m.wake_date < r.d::text
    ) s
) w
{% endmacro %}
