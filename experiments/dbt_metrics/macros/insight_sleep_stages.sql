{% macro insight_sleep_stages(nights, segments, params) %}
-- The usual phases over the window and minimum of the usual duration (night_state_v1).
with params as ({{ params }}),
nights as ({{ nights }}),
eligible as (
    select * from nights where capture_completeness='complete' and duration_assessment='plausible'
        and finalization_state='final' and claim_eligibility='eligible' and duration_hours>0
), target as (
    select n.*, p.episode from eligible n join params p on p.day=n.wake_date
    where n.input_hash=p.fingerprint and n.source<>'' and n.source_epoch<>''
), segments as ({{ segments }}),
intervals as (
    select distinct n.wake_date,n.duration_hours,s.metric,s.ts,s.ts+s.hours*interval '1 hour' as ends
    from eligible n join target t using(source,source_epoch,algorithm_version)
    join segments s on s.source=n.source and s.local_day=n.wake_date
    where n.wake_date<t.wake_date and n.wake_date::date>=t.wake_date::date-28
      and s.hours>0 and s.hours<=24
), ordered as (
    select *,max(ends) over (partition by wake_date order by ts,ends,metric rows between unbounded preceding and 1 preceding) as prior_end
    from intervals
), prior as (
    select wake_date,round(duration_hours*60)::int as total,
        round(sum(extract(epoch from ends-ts)/60) filter(where metric='sleep_deep'))::int as deep,
        round(sum(extract(epoch from ends-ts)/60) filter(where metric='sleep_core'))::int as core,
        round(sum(extract(epoch from ends-ts)/60) filter(where metric='sleep_rem'))::int as rem
    from ordered group by wake_date,duration_hours
    having not bool_or(metric='sleep_unspecified') and not bool_or(ts<prior_end-interval '1 second')
       and abs(sum(extract(epoch from ends-ts)/60) filter(where metric<>'sleep_awake')-duration_hours*60)<=1
), measured as (
    select * from prior
    union all
    select wake_date,(episode->>'asleep_minutes')::int,(episode->>'deep_minutes')::int,
           (episode->>'core_minutes')::int,(episode->>'rem_minutes')::int
    from target where coalesce((episode->>'unspecified_minutes')::int,0)=0
      and abs((episode->>'asleep_minutes')::int-duration_hours*60)<=1
), phases as (
    select wake_date,phase,minutes,100.0*minutes/total as share
    from measured cross join lateral (values ('deep',deep),('core',core),('REM',rem)) v(phase,minutes)
    where total>0 and least(deep,core,rem)>=0 and abs(deep+core+rem-total)<=1
), detail as (
    select a.phase,a.minutes,a.share,count(b.minutes) as n,
           percentile_cont(0.5) within group(order by b.minutes) as typical_minutes,
           percentile_cont(0.5) within group(order by b.share) as typical_share
    from phases a join params p on a.wake_date=p.day
    left join phases b on a.phase=b.phase and b.wake_date<a.wake_date
    group by a.phase,a.minutes,a.share
)
select 'sleep_phase_reference' as id,
    'Last night, minutes and % of recorded sleep (awake excluded)' ||
    case when min(n)>=10 then format(' vs personal medians over %s comparable nights in previous 28 days',min(n)) else '' end ||
    ': ' || string_agg(format('%s %s min (%s%%)',phase,minutes,round(share,1)) ||
       case when n>=10 then format(' vs %s min (%s%%)',round(typical_minutes::numeric,1),round(typical_share::numeric,1)) else '' end,
       ', ' order by phase) as statement,
    case when min(n)>=10 then max(abs(share-typical_share)) end as gap
from detail having count(*)=3
{% endmacro %}
