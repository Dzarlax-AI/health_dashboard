{% macro insight_energy_hour_v1(snapshots, cutoff, zone, current_bank) %}
with observations as (
    select ts_bucket, bank, formula_version, flags,
           ts_bucket at time zone {{ zone }} as local_ts,
           {{ cutoff }} at time zone {{ zone }} as local_now
    from {{ snapshots }}
    where ts_bucket between {{ cutoff }} - interval '30 days' and {{ cutoff }}
      and date = to_char(ts_bucket at time zone {{ zone }}, 'YYYY-MM-DD')
), latest as (
    select * from observations order by ts_bucket desc limit 1
), comparable as (
    select distinct on (o.local_ts::date) o.bank
    from observations o join latest l using (formula_version)
    where l.bank = {{ current_bank }} and l.bank between 0 and 100
      and l.ts_bucket > {{ cutoff }} - interval '1 hour'
      and date_trunc('hour', l.local_ts) = date_trunc('hour', l.local_now)
      and l.flags <@ {{ insight_energy_events() }} and o.flags <@ {{ insight_energy_events() }}
      and o.bank between 0 and 100
      and o.local_ts::date between l.local_now::date - 28 and l.local_now::date - 1
      and extract(hour from o.local_ts) = extract(hour from l.local_now)
    order by o.local_ts::date, abs(extract(epoch from (o.local_ts::time - l.local_ts::time))), o.ts_bucket desc
)
select median, n, case when {{ current_bank }} > median then 'above'
                       when {{ current_bank }} < median then 'below' else 'equal to' end
from (select percentile_cont(0.5) within group (order by bank) as median, count(*) as n
      from comparable having count(*) >= 7) baseline
{% endmacro %}
