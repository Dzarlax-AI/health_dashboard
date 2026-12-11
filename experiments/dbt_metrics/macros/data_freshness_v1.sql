{% macro data_freshness_v1(now) %}
with seen as (
  -- The newest point of each metric: one backward probe of the unique key
  -- (metric_name, date, source) instead of aggregating the metric's whole
  -- history. date is NOT NULL, so this is max(date); a metric without points
  -- yields no row, as the grouped form did.
  select n.metric_name, l.d
  from (values ('sleep_total'), ('heart_rate_variability'), ('resting_heart_rate'), ('step_count')) n(metric_name)
  cross join lateral (
    select m.date as d from metric_points m
    where m.metric_name = n.metric_name
    order by m.date desc
    limit 1
  ) l
), stamped as (
  -- The newest text timestamp of a metric is parsed as the readers always did:
  -- "YYYY-MM-DD HH:MM:SS +hhmm" or "+hh:mm", or RFC 3339. One that does not
  -- parse leaves the metric unknown; an older valid point does not stand in.
  select s.metric_name,
         case when s.d ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01]) ([01]?[0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.,][0-9]+)? ([+-](0[0-9]|1[0-5])(:?)[0-5][0-9])$'
                or s.d ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])T([01]?[0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.,][0-9]+)?(Z|[+-](0[0-9]|1[0-5]):[0-5][0-9])$' then
           case when left(s.d, 4) <> '0000'
                 and substring(s.d, 9, 2)::int <= extract(day from make_date(left(s.d, 4)::int, substring(s.d, 6, 2)::int, 1) + interval '1 month' - interval '1 day')::int
             then regexp_replace(replace(s.d, ',', '.'), '^([0-9]{4}-[0-9]{2}-[0-9]{2}[ T])([0-9]):', '\10\2:')::timestamptz
           end
         end as ts
  from seen s
), groups as (
  -- Silence thresholds: sleep 36 h, watch (HRV or resting heart rate, the
  -- fresher of the two) 36 h, phone (step count, written by phone and watch) 24 h.
  select g.grp, g.silence_h, g.metric_name
  from (values ('sleep', 36, 'sleep_total'),
               ('watch', 36, 'heart_rate_variability'),
               ('watch', 36, 'resting_heart_rate'),
               ('phone', 24, 'step_count')) g(grp, silence_h, metric_name)
), last_seen as (
  select g.grp, min(g.silence_h) as silence_h, max(st.ts) as last_seen
  from groups g
  left join stamped st on st.metric_name = g.metric_name
  group by g.grp
), aged as (
  select l.grp, l.silence_h, l.last_seen,
         case when l.last_seen is not null then greatest({{ now }} - l.last_seen, interval '0') end as age
  from last_seen l
)
select a.grp,
       a.last_seen is not null as known,
       extract(epoch from a.last_seen)::float8 as last_seen_epoch,
       case when a.age is not null then floor(extract(epoch from a.age) / 3600)::int end as age_hours,
       a.silence_h as silence_hours,
       (a.last_seen is null or a.age > a.silence_h * interval '1 hour') as stale
from aged a
order by a.grp
{% endmacro %}
