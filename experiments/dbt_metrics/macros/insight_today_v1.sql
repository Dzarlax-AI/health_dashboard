{% macro insight_today_v1(snapshots, activity, params, pulse) %}
with params as ({{ params }}),
hours as ({{ pulse }}),
scored as ({{ hourly_stress('hours') }}),
-- Only complete hours with actual coverage enter a physiological comparison.
signals as (
    select ts, hour_z, threshold, ts at time zone zone as clock
    from scored cross join params
    where coverage_ok and sd > 0 and sd < 'Infinity'::float8
      and hour_hr > 0 and hour_hr < 'Infinity'::float8
      and baseline > 0 and baseline < 'Infinity'::float8
      and (ts at time zone zone)::date = local_now::date and ts + interval '1 hour' <= cutoff
), transitions as (
    select s.*, lag(ts) over w as prev, lag(hour_z) over w as prev_z
    from signals s window w as (order by ts)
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
    order by case when source like '%Ultra%' or source like '%Apple Watch%' then 1
                  when source like '%iPhone%' then 2 else 3 end, sum(avg_val) desc, source
    limit 1
), movement as (
    select substring(hour,12,2)::int as h, sum(avg_val) as kcal
    from {{ activity }} join daily_source using(source) cross join params
    where metric_name='active_energy' and substring(hour,1,10)=to_char(local_now,'YYYY-MM-DD')
      and substring(hour,12,2) ~ '^([01][0-9]|2[0-3])$'
      and substring(hour,12,2) < to_char(local_now,'HH24') and avg_val>0
      and abs(total-active_today)<0.01
    group by 1
), events as (
    select 'today_load' as id, h, 'Highest recorded active energy among completed hours' as note
    from movement where kcal=(select max(kcal) from movement) and (select count(*) from movement)>=2
      and (select count(*) from movement where kcal=(select max(kcal) from movement))=1
    union all
    select 'today_stress',extract(hour from clock)::int,'Awake pulse crossed back below or to the personal load threshold from the preceding hour'
    from transitions where ts-prev=interval '1 hour' and prev_z>threshold and hour_z<=threshold
    union all
    select 'today_stress',extract(hour from clock)::int,'Awake pulse above personal load threshold'
    from signals where hour_z>threshold
    union all
    select 'today_stress',extract(hour from clock)::int,'Awake pulse at or below the personal awake baseline'
    from signals where hour_z<=0
), periods as (
    select id,note,min(h) as first_hour,case when h<6 then 'overnight' when h<12 then 'morning'
                                   when h<18 then 'afternoon' else 'evening' end as part
    from events group by 1,2,4
), facts as (
    select id, string_agg(note || ' during ' || part, '; ' order by first_hour,note) as statement
    from periods group by id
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
    select 'stress_coverage',format('Of %s completed hours with usable awake pulse, %s above personal load threshold. These are hours, not separate episodes or emotions.',count(*),count(*) filter(where hour_z>threshold))
    from signals having count(*)>=2
    union all
    select 'load_coverage',format('Among %s completed hours with recorded active energy, the highest hour accounts for %s%% of that recorded energy only. No whole-day inference.',count(*),round((100*max(kcal)/sum(kcal))::numeric))
    from movement having count(*)>=2 and sum(kcal)>0
    union all
    select 'today_rest','A nap was recorded today. Its effect on energy is unknown.'
    from params where nap_hours>0 and nap_hours<=24
)
select id,statement from facts order by id
{% endmacro %}
