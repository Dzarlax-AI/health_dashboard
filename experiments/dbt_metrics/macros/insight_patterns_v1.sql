{% macro insight_patterns_v1(today, scores, workouts, zone, sleep_minutes, energy, activity, hour_start, cutoff, bank, nights, reference_days=28, sport_days=28, weekday_days=84) %}
with night_source as materialized (
    select * from {{ nights }} x
), night_days as (
    select n.wake_date::date as day, round(n.duration_hours*60)::int as minutes
    from night_source n
    join night_source current_night using (source,source_epoch,algorithm_version)
    where current_night.wake_date = to_char({{ today }},'YYYY-MM-DD')
      and n.wake_date::date between {{ today }} - {{ sport_days }} and {{ today }}
      and n.capture_completeness='complete' and n.duration_assessment='plausible'
      and n.finalization_state='final' and n.claim_eligibility='eligible'
), daily as (
    select day, minutes, score
    from night_days left join (
        select key::date as day, value::int as score from jsonb_each_text({{ scores }})
        where value::int between 0 and 100
    ) r using(day)
), sessions as (
    select distinct (start_time at time zone {{ zone }})::date + 1 as day, name
    from {{ workouts }}
    where start_time >= (({{ today }} - {{ sport_days }} - 1)::timestamp at time zone {{ zone }})
      and end_time < ({{ today }}::timestamp at time zone {{ zone }})
      and end_time > start_time and duration_sec > 0 and trim(name) <> ''
      and (end_time at time zone {{ zone }})::date = (start_time at time zone {{ zone }})::date
), single_sport as (
    select day, min(name) as sport from sessions group by day having count(*)=1
), observations as (
    select d.day,m.kind,m.val
    from daily d left join single_sport s using(day)
    cross join lateral (values ('sleep',case when {{ sleep_minutes }}>0 then minutes end),
        ('recovery',score),
        ('after_sport',case when s.sport=(select sport from single_sport where day={{ today }}) then score end)
    ) m(kind,val)
    where m.val is not null and (m.kind='after_sport' or d.day >= {{ today }} - {{ reference_days }})
), stats as (
    select kind, max(val) filter(where day={{ today }}) as current_value,
        count(*) filter(where day<{{ today }}) as n,
        percentile_cont(0.5) within group(order by val) filter(where day<{{ today }}) as baseline,
        count(*) filter(where day between {{ today }}-7 and {{ today }}-1) as recent_n,
        count(*) filter(where day between {{ today }}-14 and {{ today }}-8) as older_n,
        percentile_cont(0.5) within group(order by val) filter(where day between {{ today }}-7 and {{ today }}-1) as recent,
        percentile_cont(0.5) within group(order by val) filter(where day between {{ today }}-14 and {{ today }}-8) as older
    from observations group by kind
), energy_samples as (
    select ts_bucket, bank, flags, formula_version, ts_bucket at time zone {{ zone }} as local_ts
    from {{ energy }}
    where ts_bucket between {{ hour_start }} - ({{ weekday_days }} + 2) * interval '1 day' and {{ cutoff }}
      and date = to_char(ts_bucket at time zone {{ zone }},'YYYY-MM-DD')
      and extract(hour from ts_bucket at time zone {{ zone }}) =
          extract(hour from {{ hour_start }} at time zone {{ zone }})
), anchor as (
    select * from energy_samples
    where ts_bucket >= {{ hour_start }} and local_ts::date = {{ today }}
    order by ts_bucket desc limit 1
), aligned as (
    select distinct on (e.local_ts::date) e.local_ts::date as day, e.bank
    from energy_samples e join anchor a using(formula_version)
    where a.bank={{ bank }} and a.bank between 0 and 100
      and a.flags <@ {{ insight_energy_events() }} and e.flags <@ {{ insight_energy_events() }} and e.bank between 0 and 100
      and e.local_ts::date between {{ today }} - {{ weekday_days }} and {{ today }}
    order by e.local_ts::date, abs(extract(epoch from (e.local_ts::time-a.local_ts::time))), e.ts_bucket desc
), energy_reference as (
    select kind, count(*) as n, min(bank) as low, max(bank) as high,
           percentile_cont(0.5) within group (order by bank) as baseline
    from aligned cross join (values ('weekday'),('same_hour')) types(kind)
    where day < {{ today }} and case when kind='weekday'
          then extract(isodow from day)=extract(isodow from {{ today }})
          else day >= {{ today }} - {{ reference_days }} end
    -- The same weekday comes round twelve times in the window.
    group by kind having count(*)>=case when kind='weekday' then 7 else 10 end
), joint as (
    select day,minutes,score,bank from daily join aligned using(day)
    where day >= {{ today }} - {{ reference_days }} and score is not null and {{ sleep_minutes }}>0
), medians as (
    select count(*) as n,
           percentile_cont(0.5) within group(order by minutes) as sleep_mid,
           percentile_cont(0.5) within group(order by score) as score_mid,
           percentile_cont(0.5) within group(order by bank) as bank_mid
    from joint where day<{{ today }} having count(*)>=10
), matching as (
    -- Same side of all three medians, not equality or a prediction.
    select j.day,m.n, a.bank, m.bank_mid,
           case when a.minutes>sleep_mid then 'longer' else 'shorter' end as duration,
           case when a.score>score_mid then 'higher' else 'lower' end as recovery,
           case when a.bank>bank_mid then 'higher' else 'lower' end as energy
    from joint a cross join medians m cross join joint j
    where a.day={{ today }} and a.minutes={{ sleep_minutes }} and j.day<a.day
      and (a.minutes-sleep_mid)*(j.minutes-sleep_mid)>0
      and (a.score-score_mid)*(j.score-score_mid)>0
      and (a.bank-bank_mid)*(j.bank-bank_mid)>0
    order by j.day desc limit 1
), activity as (
    select substring(hour,1,10) as day_key, substring(hour,12,2)::int as h, source, sum(avg_val) as kcal
    from {{ activity }}
    where metric_name='active_energy' and avg_val>0
      and substring(hour,1,10) between to_char({{ today }}-{{ reference_days }},'YYYY-MM-DD') and to_char({{ today }},'YYYY-MM-DD')
      and substring(hour,12,2) ~ '^([01][0-9]|2[0-3])$'
      and substring(hour,12,2)<to_char({{ hour_start }} at time zone {{ zone }},'HH24')
    group by 1,2,3
), profiles as (
    select source,day_key,array_agg(h order by h) as hours,
           (array_agg(h order by kcal desc,h))[1] as peak
    from activity group by source,day_key
    having count(*)>=6 and (array_agg(kcal order by kcal desc))[1]>(array_agg(kcal order by kcal desc))[2]
), rhythm as (
    -- Abstain when multiple sources compete. Require identical observed hours.
    select a.peak,count(*) as n,percentile_cont(0.5) within group(order by b.peak) as typical
    from profiles a join profiles b using(source,hours)
    where a.day_key=to_char({{ today }},'YYYY-MM-DD') and b.day_key<a.day_key
      and (select count(distinct source) from activity where day_key=a.day_key)=1
      and (select count(distinct source) from activity where day_key=b.day_key)=1
    group by a.peak having count(*)>=10
), candidates as (
select kind,current_value,baseline,n,
       case when current_value>baseline then 'above' else 'below' end as direction,
       case when recent_n>=5 and older_n>=5 and (recent-baseline)*(current_value-baseline)>0
             and (older-baseline)*(current_value-baseline)>0 then 'two_weeks'
            else '' end as repeated
from stats where current_value<>baseline and n>=case when kind='after_sport' then 5 else 10 end
  and (kind<>'sleep' or current_value={{ sleep_minutes }})
union all
select 'trend_'||s.kind, s.current_value,s.baseline,s.n,
       case when s.current_value>y.val then 'rose' else 'fell' end,
       case when abs(s.current_value-y.val)<abs(y.val-z.val) then 'smaller'
            when abs(s.current_value-y.val)>abs(y.val-z.val) then 'larger' else 'equal' end
from stats s join observations y on y.kind=s.kind and y.day={{ today }}-1
join observations z on z.kind=s.kind and z.day={{ today }}-2
where s.kind in ('sleep','recovery') and s.n>=10 and (s.current_value-y.val)*(y.val-z.val)>0
  and (s.kind<>'sleep' or s.current_value={{ sleep_minutes }})
union all
select kind,{{ bank }},baseline,n,case when {{ bank }}>baseline then 'above' else 'below' end,
       case when {{ bank }}>high or {{ bank }}<low then 'outside' else '' end
from energy_reference where {{ bank }}<>baseline and (kind='weekday' or {{ bank }}>high or {{ bank }}<low)
union all
select 'joint',bank,bank_mid,n,energy,
       format('Most recent comparable match on %s. On both dates sleep duration was %s, morning recovery %s and energy at this hour %s than their respective medians across matched days.',to_char(day,'YYYY-MM-DD'),duration,recovery,energy)
from matching
union all
select 'rhythm',peak,typical,n,case when peak>typical then 'later' else 'earlier' end,''
from rhythm where abs(peak-typical)>=2
)
select * from candidates
order by case kind when 'after_sport' then 0 when 'joint' then 1 when 'rhythm' then 2
    when 'same_hour' then 3 when 'weekday' then 4 when 'trend_recovery' then 5 when 'trend_sleep' then 6 else 7 end,kind
{% endmacro %}
