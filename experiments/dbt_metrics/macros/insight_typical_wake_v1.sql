{% macro insight_typical_wake_v1(receipts) %}
-- Minutes that cannot be represented as float8 are dropped; a median of 1e9 minutes or more does not fit an integer minute and reads as unknown (wake_min null, n unchanged).
select r.input_hash, w.wake_min, w.n
from {{ receipts }} r
cross join lateral (
    select count(*)::int as n,
           case when count(*) >= 7
                then case when abs(max(s.minutes) filter (where s.rn = floor(s.cnt / 2.0) + 1)) < 1e9
                          then max(s.minutes) filter (where s.rn = floor(s.cnt / 2.0) + 1)::int end
           end as wake_min
    from (
        select m.minutes, row_number() over (order by m.minutes) as rn, count(*) over () as cnt
        from (
            select {{ insight_json_float("t->'minutes'") }} as minutes,
                   t->>'date' as wake_date
            from jsonb_array_elements(case when jsonb_typeof(r.inputs->'wake_times') = 'array'
                                           then r.inputs->'wake_times' else '[]'::jsonb end) t
        ) m
        where m.minutes is not null and m.wake_date >= (r.d - 14)::text and m.wake_date < r.d::text
    ) s
) w
{% endmacro %}
