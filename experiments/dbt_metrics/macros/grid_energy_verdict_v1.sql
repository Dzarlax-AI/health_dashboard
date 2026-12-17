{% macro grid_energy_verdict_v1(hours, dates) %}
-- Energy verdict of the unified grid, rule 1: verdict formula 2 (energy_guidance_v2
-- through energy_morning_guidance) and bands formula 2 (energy_calibrated_bands_v2)
-- evaluated on grid values instead of energy_snapshots.
--  * The morning capacity of date D is the bank before the day's drain: bank + cumulative
--    drain of D's first grid hour that is not sleep_pending (the end of that hour already
--    holds up to an hour of drain). The same value GridEnergyDays shows as Capacity, and
--    the quantity of energy_verdict_bands_v2 (morning_capacity, else bank + drain_delta).
--  * The band sample is the morning capacity of D-180..D-1. The grid has one energy
--    formula, so the latest and the compatible samples are the same rows: 30+ days
--    give personal bands, 20-29 provisional bands, fewer the defaults.
--  * A capacity hour flagged missing_sleep_input (held night) or energy_stale is not
--    a measurement: it is left out of the sample and gives no verdict for its date.
--  * dates has one row per evaluated date: date, flags (text[]), confidence, pattern
--    (the live illness inputs of the safety caps; NULL for past days).
with capacity as (
    select distinct on (date) date,
           least(100.0, greatest(0.0, energy_bank::float8 + coalesce(energy_drain::float8, 0))) as bank,
           coalesce(flags,'{}') && array['missing_sleep_input','energy_stale'] as held
    from {{ hours }}
    where energy_bank is not null and not ('sleep_pending' = any(coalesce(flags,'{}')))
    order by date, local_hour
), decisions as (
    select ''::text as profile, d.date as capture_id, d.date::date as through_day,
           null::float8 as hrv_z, floor(c.bank + 0.5)::int as morning_capacity,
           coalesce(d.flags,'{}'::text[]) as flags, d.confidence::text as confidence, d.pattern::text as pattern
    from {{ dates }} d join capacity c on c.date = d.date and not c.held
), samples as (
    select d.profile, d.capture_id, s.sample, c.date::date as day,
           least(100.0, greatest(0.0, c.bank)) as bank, 1 as rn
    from decisions d cross join (values ('latest'),('compatible')) s(sample)
    join capacity c on not c.held and c.date::date >= d.through_day - 180 and c.date::date < d.through_day
), {{ energy_calibrated_bands_v2() }}, guidance as (
    {{ energy_morning_guidance('bands') }}
)
select g.capture_id as date, g.verdict, g.reason, g.mode, g.rest, g.recovery, g.push, g.used_days,
       d.morning_capacity
from guidance g join decisions d on d.capture_id = g.capture_id
{% endmacro %}
