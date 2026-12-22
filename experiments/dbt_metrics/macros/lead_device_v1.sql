{% macro lead_device_v1(nights, dates, previous, preferred) %}
-- The device that leads the night and the one that leads the day, rule 1.
--  * Candidates: devices whose usable nights (days) in the last 28, the date
--    included, are at least half of the best. A phone is none beside a watch or
--    a ring.
--  * Among them the one that measures more of the channels a role reads, then
--    watch, ring, the rest, then more nights.
--  * The lead changes when the same other candidate is ahead on 3 dates in a row,
--    so a night without the lead changes nothing. Dates without any candidate keep
--    the lead and end the row. Only a phone yields at once.
--  * The person's own choice wins while that device has a usable night in the 28.
-- nights: usable rows date, channel, source; the night role reads hr, hrv and
-- sleep, the day role rhr. dates must be consecutive. previous holds at most one
-- row per role, the stored state of the day before the first date, so a rebuild
-- continues where the history stands. preferred: role, source.
with recursive asked as materialized (
    select r.role, a.date, a.date::date as d, row_number() over (partition by r.role order by a.date) as n
    from {{ dates }} a cross join (values ('night'),('day')) r(role)
), used as materialized (
    select case when channel='rhr' then 'day' else 'night' end as role, source, channel, date::date as d
    from {{ nights }} u where channel in ('hr','hrv','sleep','rhr')
), kinds as materialized (
    select source, {{ device_kind_v1('source') }} as kind from (select distinct source from used) s
), counted as materialized (
    select a.role, a.n, u.source, k.kind, count(distinct u.d) as nights, count(distinct u.channel) as channels
    from asked a join used u on u.role=a.role and u.d between a.d - 27 and a.d
    join kinds k on k.source=u.source
    group by a.role, a.n, u.source, k.kind
), allowed as (
    select w.*, max(nights) over (partition by role, n) as most, count(*) over (partition by role, n) as devices
    from (select c.*, bool_or(kind in ('watch','ring')) over (partition by role, n) as worn from counted c) w
    where not (w.worn and w.kind='phone')
), best as materialized (
    select distinct on (role, n) role, n, source, kind, devices
    from allowed where 2 * nights >= most
    order by role, n, channels desc, case kind when 'watch' then 0 when 'ring' then 1 else 2 end, nights desc, source collate "C"
), walk as (
    select r.role, 0::bigint as n, null::text as date, p.auto_source::text as auto_source,
           p.candidate::text as candidate, coalesce(p.candidate_days,0)::int as candidate_days, null::text as reason
    from (values ('night'),('day')) r(role) left join {{ previous }} p on p.role=r.role
    union all
    select a.role, a.n, a.date,
           case when x.takes then b.source else w.auto_source end,
           case when b.source is null or x.takes then null else b.source end,
           case when b.source is null or x.takes then 0 else x.run end,
           case when b.source is null or not x.takes then 'held' when b.devices = 1 then 'only_device' else 'leads' end
    from walk w join asked a on a.role=w.role and a.n=w.n+1
    left join best b on b.role=a.role and b.n=a.n
    cross join lateral (select case when w.candidate = b.source then w.candidate_days + 1 else 1 end as run) c
    cross join lateral (
        select c.run, coalesce(b.source is not null and (w.auto_source is null or b.source = w.auto_source or c.run >= 3
               or b.kind in ('watch','ring') and ({{ device_kind_v1('w.auto_source') }}) = 'phone'), false) as takes
    ) x
)
select w.date, w.role, coalesce(m.source, w.auto_source) as source,
       case when m.source is not null then 'manual' else w.reason end as reason,
       w.auto_source, w.candidate, w.candidate_days::smallint as candidate_days
from walk w
left join lateral (select c.source from {{ preferred }} p join counted c on c.role=p.role and c.source=p.source
                   where c.role=w.role and c.n=w.n limit 1) m on true
where w.n > 0 and w.auto_source is not null
{% endmacro %}
