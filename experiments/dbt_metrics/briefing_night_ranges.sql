with briefing_nights as materialized (
    select wake_date,source,source_epoch,capture_completeness,duration_assessment,
           covered_interval_start,covered_interval_end
    from completed_night_sleep where wake_date between $1::text and $2::text
), briefing_episodes as materialized (
    select wake_date,source,source_epoch,episode_id,start_at,end_at,capture_state
    from completed_sleep_episode where wake_date between $1::text and $2::text
), briefing_points as materialized (
    select metric_name,date,qty,units,source,quality,origin from metric_points
    where metric_name in ('heart_rate','sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake')
      and substring(date,1,10) between $3::text and $4::text
), briefing_hrv as materialized (
    select * from {{ receipt_points }} receipt
), wide as materialized (
    {{ wide }}
), ranges as (
    select r.*, to_char(r.caller_from::date - 3, 'YYYY-MM-DD') as point_from, to_char(r.caller_to::date + 2, 'YYYY-MM-DD') as point_to
    from unnest($5::text[], $6::text[]) r(caller_from,caller_to)
), members as (
    select v.*, r.*, min(v.span_start) over scope as range_start, max(v.span_end) over scope as range_end,
           bool_or(coalesce((n.capture_completeness='partial' or exists (
               select from briefing_episodes f where f.wake_date=n.wake_date and f.source<>n.source
                 and f.capture_state='complete' and f.end_at>f.start_at)) and (
               to_char((n.covered_interval_start at time zone 'UTC')::date - 1, 'YYYY-MM-DD') < r.point_from or
               to_char((n.covered_interval_end at time zone 'UTC')::date + 1, 'YYYY-MM-DD') > r.point_to), false)) over scope as provisional_edge
    from ranges r join wide v on v.wake_date between r.caller_from and r.caller_to
    join briefing_nights n on n.wake_date=v.wake_date
    window scope as (partition by r.caller_from,r.caller_to)
), unusual_hrv_dates as materialized (
    select start_at, substring(date,1,10) as writer_day from briefing_hrv
    where substring(date,1,10) not between to_char((start_at at time zone 'UTC')::date - 1, 'YYYY-MM-DD')
                                       and to_char((start_at at time zone 'UTC')::date + 1, 'YYYY-MM-DD')
), checked as materialized (
    select m.*, (caller_from <> $1 or caller_to <> $2) and (
        provisional_edge or
        first_stage_day < greatest(point_from, to_char((range_start at time zone 'UTC')::date - 1, 'YYYY-MM-DD')) or
        last_stage_day > least(point_to, to_char((range_end at time zone 'UTC')::date + 1, 'YYYY-MM-DD')) or
        to_char((span_start at time zone 'UTC')::date - 1, 'YYYY-MM-DD') < point_from or
        to_char((span_end at time zone 'UTC')::date + 1, 'YYYY-MM-DD') > point_to or
        exists (select from unusual_hrv_dates h where h.start_at >= m.span_start and h.start_at < m.span_end
                  and h.writer_day not between m.point_from and m.point_to)
    ) is true as needs_edge
    from members m
), edges as (
    select caller_from,caller_to,point_from,point_to,range_start,range_end,provisional_edge,array_agg(wake_date) as dates
    from checked where needs_edge
    group by caller_from,caller_to,point_from,point_to,range_start,range_end,provisional_edge
)
select v.caller_from,v.caller_to,{{ columns }} from checked v where not v.needs_edge
union all
select edge.caller_from,edge.caller_to,{{ columns }}
from edges edge cross join lateral ({{ edges }}) v
