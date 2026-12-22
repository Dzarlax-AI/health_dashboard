{% macro oxygen_day_v1() %}
-- The oxygen readings of one date outside the night average. The caller gives
-- oxygen_samples (source, qty, quality, at), day_start (at: the end of the
-- night) and sleep_spans (s_at, e_at). latest is the newest awake reading.
-- low_* is set only for repeated low readings: one wrist reading proves nothing.
-- It is a fact of the day; the illness evidence also asks whether that is more
-- than usual (oxygen_low_level_v1), with the same counts.
with valid as (
    select qty::float8 as qty, at
    from oxygen_samples
    where source is not null and qty > 0 and quality = 'ok'
), counts as (
    select count(*) filter (where qty < 94) as below94, count(*) filter (where qty < 92) as below92
    from valid
), latest as (
    select v.qty, v.at
    from valid v
    join day_start d on v.at >= d.at
    where not exists (select 1 from sleep_spans s where v.at >= s.s_at and v.at < s.e_at)
    order by v.at desc, v.qty
    limit 1
)
select l.qty, l.at,
       (case when c.below92 >= 3 then 92 when c.below94 >= 2 then 94 end)::int as low_threshold,
       (case when c.below92 >= 3 then c.below92 when c.below94 >= 2 then c.below94 end)::int as low_count
from counts c
left join latest l on true
{% endmacro %}
