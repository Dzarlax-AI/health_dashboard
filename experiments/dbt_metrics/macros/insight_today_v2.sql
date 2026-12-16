{% macro insight_today_v2(snapshots, activity, params) %}
-- Today facts for the AI (phase 4 of the unified grid). v1 is kept unchanged
-- for parity. v2 states today_stress, stress_coverage and the new
-- today_activity_load from the grid day as the server assembled it
-- (health.DaySignals: the same values as the briefing, the Energy screen and
-- MCP) and never re-derive a threshold here. Daytime stress is the rest-hours index of grid rule 3; the
-- sustained heart-rate load of formula 4 is not called stress.
--   params: cutoff, zone, local_now, current_bank, morning, active_today,
--           nap_hours, and the day signals: sig_date, as_of_hour (latest
--           completed local hour, null for a finished day), load_pct, load_f4,
--           day_stress, rest_hours, stress_state, stress_elevated.
with params as ({{ params }}),
day as (
    -- Only today's signals describe "today so far".
    select p.*,
           case when as_of_hour is null then 'the end of the day'
                else lpad(((as_of_hour + 1) % 24)::text, 2, '0') || ':00' end as as_of
    from params p
    where sig_date = to_char(local_now, 'YYYY-MM-DD')
), snapshots as (
    select ts_bucket, bank, flags, formula_version, ts_bucket at time zone zone as clock
    from {{ snapshots }} cross join params
    where date = to_char(local_now,'YYYY-MM-DD') and ts_bucket <= cutoff
      and (ts_bucket at time zone zone)::date = local_now::date
), latest as (
    select * from snapshots order by ts_bucket desc limit 1
), changes as (
    select s.ts_bucket, s.clock, lag(s.clock) over w as prior_clock, s.bank, lag(s.bank) over w as prior, s.ts_bucket-lag(s.ts_bucket) over w as gap
    from snapshots s cross join latest l cross join params
    where l.bank=current_bank and l.ts_bucket > cutoff - interval '1 hour'
      and l.flags <@ {{ insight_energy_events() }} and s.formula_version=l.formula_version
      and s.flags <@ {{ insight_energy_events() }} and s.bank between 0 and 100
    window w as (order by s.ts_bucket)
), energy_events as (
    select ts_bucket, clock, bank < prior as falling
    from changes where gap > interval '0' and gap <= interval '1 hour' and bank<>prior
      and extract(hour from clock)::int / 6 = extract(hour from prior_clock)::int / 6
), daily_source as (
    select source, sum(avg_val) as total
    from {{ activity }} cross join params
    where metric_name='active_energy' and substring(hour,1,10)=to_char(local_now,'YYYY-MM-DD')
      and avg_val>0
    group by source
    order by case ({{ device_kind_v1('source') }}) when 'watch' then 1 when 'phone' then 2 else 3 end, sum(avg_val) desc, source
    limit 1
), movement as (
    select substring(hour,12,2)::int as h, sum(avg_val) as kcal
    from {{ activity }} join daily_source using(source) cross join params
    where metric_name='active_energy' and substring(hour,1,10)=to_char(local_now,'YYYY-MM-DD')
      and substring(hour,12,2) ~ '^([01][0-9]|2[0-3])$'
      and substring(hour,12,2) < to_char(local_now,'HH24') and avg_val>0
      and abs(total-active_today)<0.01
    group by 1
), peak as (
    -- today_load stays the most active recorded hour (as in v1): it names an
    -- hour of the day, not a load number, so it cannot contradict the grid.
    select 'today_load' as id, h, 'Highest recorded active energy among completed hours' as note
    from movement where kcal=(select max(kcal) from movement) and (select count(*) from movement)>=2
      and (select count(*) from movement where kcal=(select max(kcal) from movement))=1
), facts as (
    select id, string_agg(note || ' during ' || part, '; ' order by first_hour,note) as statement
    from (select id,note,min(h) as first_hour,case when h<6 then 'overnight' when h<12 then 'morning'
                                   when h<18 then 'afternoon' else 'evening' end as part
          from peak group by 1,2,4) periods
    group by id
    union all
    select 'today_activity_load',
      case when load_pct is not null then
             format('Activity load by %s is %s%% of a usual whole day (steps and active energy so far against personal medians; 100 = a usual day, not capped)',
                    as_of, round(load_pct::numeric))
           else format('Activity load by %s is %s of 100 against the 28-day averages (short personal history)', as_of, load_f4) end
    from day where load_pct is not null or load_f4 is not null
    union all
    select 'today_stress',
      case stress_state
        when 'index' then format('Daytime stress index by %s is %s of 100: the share of %s rest hours (calm hours with few steps) with pulse above the personal rest baseline%s',
                                 as_of, round(day_stress::numeric), rest_hours,
                                 case when stress_elevated then '; above the personal usual level' else '' end)
        when 'preliminary' then format('Daytime stress is preliminary by %s: %s rest hours so far, the index needs at least 4', as_of, rest_hours)
        when 'accruing' then format('Daytime stress is still accruing by %s: no rest hours yet', as_of)
        when 'cold_baseline' then 'No daytime stress index: the personal rest baseline is still forming'
        when 'missing_steps' then 'No daytime stress index: steps are missing, rest hours cannot be identified'
        when 'insufficient' then 'No daytime stress index: fewer than 4 rest hours'
      end
    from day where stress_state in ('index','preliminary','accruing','cold_baseline','missing_steps','insufficient')
      and (stress_state <> 'index' or (day_stress is not null and rest_hours is not null))
      and (stress_state <> 'preliminary' or rest_hours is not null)
    union all
    select 'stress_coverage',
      format('By %s, %s completed hours were rest hours with usable pulse; the daytime stress index needs at least 4. These are hours, not separate episodes or emotions.', as_of, rest_hours)
    from day where rest_hours is not null and stress_state in ('index','preliminary','accruing')
    union all
    -- One first occurrence per direction and period. Never reconstruct a
    -- continuous curve or imply a return to the earlier score across gaps.
    select 'today_energy_path', string_agg(note || ' during ' || part, '; ' order by first_seen)
    from (
        select min(ts_bucket) as first_seen,
               case when falling then 'Recorded energy score decreased' else 'Recorded energy score increased' end as note,
               case when extract(hour from clock)<6 then 'overnight' when extract(hour from clock)<12 then 'morning'
                    when extract(hour from clock)<18 then 'afternoon' else 'evening' end as part
        from energy_events group by 2,3
    ) path having count(*)>0
    union all
    select 'today_energy_change',
      case when current_bank > morning then 'Current energy score above the recorded morning score'
           when current_bank = morning then 'Current energy score equals the recorded morning score'
           when current_bank * 2 > morning then 'Current energy score below morning but more than half the morning level remains'
           when current_bank * 2 = morning then 'Current energy score is half the morning level'
           else 'Current energy score below half the morning level' end
    from params where morning between 1 and 100 and current_bank between 0 and 100
    union all
    select 'load_coverage',format('Among %s completed hours with recorded active energy, the highest hour accounts for %s%% of that recorded energy only. No whole-day inference.',count(*),round((100*max(kcal)/sum(kcal))::numeric))
    from movement having count(*)>=2 and sum(kcal)>0
    union all
    select 'today_rest','A nap was recorded today. Its effect on energy is unknown.'
    from params where nap_hours>0 and nap_hours<=24
)
select id,statement from facts order by id
{% endmacro %}
