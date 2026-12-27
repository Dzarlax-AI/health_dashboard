{% macro insight_energy_hour_v2(grid, cutoff, zone, current_bank) %}
-- Same-hour energy comparison on the unified grid (phase 4). Same output as
-- v1 (median, n, direction); the history is grid_hourly_composites.energy_bank
-- instead of the 5-minute energy snapshots, so it is the whole recomputed
-- history on the current formula. The current value stays the live "now"
-- (the caller passes it only when the bank is final).
-- A grid row of local hour h is the bank at the end of that hour, (h+1):00.
-- The compared row is the one whose end is nearest to the local time now, on
-- each of the 28 preceding days, one per day. Pending sleep, a stale bank and
-- a bank without a sleep input are not comparable.
with target as (
    select date_trunc('hour', ({{ cutoff }} at time zone {{ zone }}) + interval '30 minutes') - interval '1 hour' as row_ts
), comparable as (
    select g.energy_bank as bank
    from {{ grid }} g cross join target t
    where g.date in (select to_char(t.row_ts::date - k, 'YYYY-MM-DD') from generate_series(1, 28) k)
      and g.local_hour = extract(hour from t.row_ts)::int
      and g.energy_bank between 0 and 100
      and not (coalesce(g.flags, '{}') && array['sleep_pending','energy_stale','missing_sleep_input']::text[])
      and {{ current_bank }} between 0 and 100
)
select median, n, case when {{ current_bank }} > median then 'above'
                       when {{ current_bank }} < median then 'below' else 'equal to' end
from (select percentile_cont(0.5) within group (order by bank) as median, count(*) as n
      from comparable having count(*) >= 10) baseline
{% endmacro %}
