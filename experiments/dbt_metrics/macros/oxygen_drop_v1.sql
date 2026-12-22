{% macro oxygen_drop_v1() %}
-- Drops of blood oxygen worth telling about at once. oxygen_samples (source, qty, at)
-- are the readings of the looked-at span; at is an instant. A drop is held when two
-- readings of one device in a row, at most 90 minutes apart, are under 92 %, and
-- single when one reading is under 90 %. other_* is the nearest reading of another
-- device within 45 minutes: a single drop it does not see is often the sensor.
with ordered as (
    select source, qty::float8 as qty, at,
           lag(qty::float8) over w as before_qty, lag(at) over w as before_at
    from oxygen_samples
    where source is not null and qty > 0
    window w as (partition by source order by at)
), drops as (
    select 'held' as level, source, before_at as from_at, at as to_at, before_qty as from_qty, qty as to_qty
    from ordered
    where qty < 92 and before_qty < 92 and at - before_at <= interval '90 minutes'
    union all
    select 'single', source, at, at, qty, qty from ordered where qty < 90
)
select d.level, d.source, d.from_at, d.to_at, d.from_qty, d.to_qty, o.source as other_source, o.qty as other_qty
from drops d
left join lateral (
    select x.source, x.qty::float8 as qty
    from oxygen_samples x
    where x.source <> d.source and x.qty > 0
      and x.at between d.from_at - interval '45 minutes' and d.to_at + interval '45 minutes'
    order by abs(extract(epoch from x.at - d.to_at)), x.source
    limit 1
) o on true
order by d.to_at, d.level, d.source
{% endmacro %}
