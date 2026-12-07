{% macro weekly_data_quality_v1(now, today, days) %}
with win as (
  select to_char({{ now }} - interval '1 day' * {{ days }}, 'YYYY-MM-DD') as floor_day
), flagged as (
  select m.quality as kind, m.metric_name as key, count(*)::int as n
  from metric_points m, win
  where m.quality in ('impossible', 'suspect')
    and substring(m.date, 1, 10) >= win.floor_day
  group by m.quality, m.metric_name
), missed as (
  -- A night is missed when its local day (the last {{ days }} days before today)
  -- has no sleep_total row with data inside the window.
  select 'missed_night'::text as kind, to_char((({{ today }})::date) - i, 'YYYY-MM-DD') as key, null::int as n
  from generate_series(1, {{ days }}) i, win
  where not exists (
    select 1 from metric_points m
    where m.metric_name = 'sleep_total' and m.quality = 'ok' and m.qty > 0
      and substring(m.date, 1, 10) >= win.floor_day
      and substring(m.date, 1, 10) = to_char((({{ today }})::date) - i, 'YYYY-MM-DD')
  )
), hrv as (
  select max(m.date) as d from metric_points m where m.metric_name = 'heart_rate_variability'
), hrv_ts as (
  select case when h.d ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01]) ([01]?[0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.,][0-9]+)? ([+-](0[0-9]|1[0-5])(:?)[0-5][0-9])$'
              or h.d ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])T([01]?[0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.,][0-9]+)?(Z|[+-](0[0-9]|1[0-5]):[0-5][0-9])$' then
         case when left(h.d, 4) <> '0000'
               and substring(h.d, 9, 2)::int <= extract(day from make_date(left(h.d, 4)::int, substring(h.d, 6, 2)::int, 1) + interval '1 month' - interval '1 day')::int
           then regexp_replace(replace(h.d, ',', '.'), '^([0-9]{4}-[0-9]{2}-[0-9]{2}[ T])([0-9]):', '\10\2:')::timestamptz
         end
       end as ts
  from hrv h
), watch_off as (
  -- Rough watch-off estimate: the silence since the last HRV write, capped at
  -- the window; under 6 hours it is not reported (0).
  select 'watch_off_hours'::text as kind, ''::text as key,
         case when g.gap > interval '6 hours' then floor(extract(epoch from g.gap) / 3600)::int else 0 end as n
  from (select least({{ now }} - t.ts, make_interval(hours => {{ days }} * 24)) as gap from hrv_ts t where t.ts is not null) g
)
select kind, key, n from flagged
union all select kind, key, n from missed
union all select kind, key, n from watch_off
order by kind, key
{% endmacro %}
