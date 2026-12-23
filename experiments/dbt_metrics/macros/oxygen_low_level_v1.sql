{% macro oxygen_low_level_v1(day) %}
-- Does a date have more low oxygen readings than usual for this person? A wrist or
-- finger sensor gives a few low readings on most days, so their count alone says
-- little. oxygen_samples (source, qty, quality, day) holds the date and the 30 dates
-- before it. Each device is compared with itself: its share of low readings on the
-- date against its own shares on the earlier dates with at least 5 readings; with
-- fewer than 7 such dates it says nothing. Repeated readings under 92 % need only
-- pass the middle of the usual shares: they matter more and are rarer.
with per_day as (
    select source, day, count(*) as n,
           count(*) filter (where qty < 94) as below94, count(*) filter (where qty < 92) as below92
    from oxygen_samples
    where source is not null and qty > 0 and quality = 'ok'
    group by source, day
), usual as (
    select source, percentile_cont(0.9) within group (order by below94::float8 / n) as share94,
           percentile_cont(0.5) within group (order by below92::float8 / n) as share92
    from per_day
    where day < {{ day }} and n >= 5
    group by source
    having count(*) >= 7
)
select coalesce(max(case when t.below92 >= 3 and t.below92::float8 / t.n > u.share92 then 'strong' end),
                max(case when t.below94 >= 2 and t.below94::float8 / t.n > u.share94 then 'mild' end), '') as level
from per_day t join usual u using (source)
where t.day = {{ day }}
{% endmacro %}
