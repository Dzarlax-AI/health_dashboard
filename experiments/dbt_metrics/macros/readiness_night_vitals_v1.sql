{% macro readiness_night_vitals_v1(nights, episodes, points, hrv, epochs, extra_columns='', bounds_source='night_seg') %}
/*
  Night window, night heart rate and night HRV of readiness formula 5
  (docs/ai-plans/2026-12-08-readiness-v5-night-window.md, 3.1-3.4). One row per
  canonical wake date of `nights`, computed in one pass over all dates.

  Inputs (relations; columns used):
    nights    completed_night_sleep: wake_date, source, source_epoch, capture_completeness,
              duration_assessment, covered_interval_start, covered_interval_end. The row names the
              sleep owner (source + epoch). A plausible complete or partial night is eligible; a
              partial night without stored episodes is provisional (episodes from its stage points).
              A complete night whose stored episodes all belong to another source takes its episodes
              from the owner's stage points too: the app sends the episodes of the longest sleeper,
              which need not be the owner. A night with no complete stored episode at all stays without one.
    episodes  completed_sleep_episode: episode_id, wake_date, source, source_epoch,
              start_at, end_at, capture_state.
    points    raw metric_points: metric_name, date, qty, units, source, quality, origin. Heart
              rate and the five sleep_* stage metrics are read here; stage rows are intervals
              (start = the stored instant, length = qty hours).
    hrv       semantic_hrv_observation_v1 (on hrv_receipt_points_v1): source, qty, unit, time_kind, start_at,
              end_at, analytic_status, channel, live_contract_receipt, min_qty, max_qty, ordinal.
              An observation counts when analytic_status = 'eligible' (quality, unit, sdnn, time
              precision, conflicting duplicates are decided there, not repeated here) or when it is a
              live observation whose only defect is the missing method: analytic_status =
              'unknown_method', channel = 'live_unattributed', unit 'ms', time_kind timestamp or
              interval, a live JSON receipt (live_contract_receipt: origin live, content type application/json, the
              pre-2026-11-15 type, or application/json; metrics-contract=2), the
              copies of its instant agree (min_qty = max_qty) and it is the first copy (ordinal = 1).
              The only HealthKit HRV type is SDNN and the live contract maps only its identifier to
              heart_rate_variability, so such a sample is SDNN. An explicit other method stays out
              (status other_method). This assumption is local to formula 5: the observation model
              and every other consumer keep treating the method as unknown.
    epochs    source_epochs: epoch_id, kind, start_date, end_date, confirmed.

  Every comparison of times is by instant (UTC), never by the date text or the local clock.
  Reasons (a null reason means the value exists):
    night_not_eligible, no_complete_episode, ambiguous_segment, segment_cap_conflict,
    partial_stage_attribution (night level, all channels), short_night, insufficient_hr,
    insufficient_hrv (channel level). When several night reasons apply the first of the list
    above is reported.
*/
with recursive night as (
    select n.wake_date, n.source as owner_source, n.source_epoch as owner_epoch,
           (n.capture_completeness in ('complete', 'partial') and n.duration_assessment = 'plausible') as eligible,
           (n.capture_completeness = 'partial') as provisional,
           n.covered_interval_start, n.covered_interval_end,
           coalesce((select e.epoch_id from {{ epochs }} e
                     where e.kind = 'source_epoch' and e.confirmed
                       and e.start_date <= n.wake_date and (e.end_date is null or e.end_date >= n.wake_date)
                     order by e.start_date desc limit 1), 'unknown') as profile_epoch
    from {{ nights }} n
), stored_ep as (
    select e.wake_date, e.episode_id, e.start_at, e.end_at
    from {{ episodes }} e
    join night n on n.wake_date = e.wake_date and n.owner_source = e.source and n.owner_epoch = e.source_epoch
    where n.eligible and e.capture_state = 'complete' and e.end_at > e.start_at
), prov_pt as (
    -- Provisional night: the morning before the noon commitment has the partial night row but no
    -- episodes yet. Foreign night: the stored episodes are another source's. The episodes are
    -- built from the owner's stage intervals inside the covered interval, split where nothing is recorded for more than 30 minutes (the native session rule).
    -- The value is recomputed when the complete night and its episodes arrive.
    select n.wake_date, t.s_at, t.s_at + (p.qty::text::numeric * 3600) * interval '1 second' as e_at
    from night n
    join {{ points }} p on p.source = n.owner_source
    cross join lateral (select ({{ step_instant('p.date') }}) at time zone 'UTC' as s_at) t
    where n.eligible
      and (n.provisional or exists (select 1 from {{ episodes }} f
                                    where f.wake_date = n.wake_date and f.source <> n.owner_source
                                      and f.capture_state = 'complete' and f.end_at > f.start_at))
      and n.covered_interval_start is not null and n.covered_interval_end > n.covered_interval_start
      and not exists (select 1 from stored_ep x where x.wake_date = n.wake_date)
      and p.metric_name in ('sleep_deep', 'sleep_rem', 'sleep_core', 'sleep_unspecified', 'sleep_awake')
      and substring(p.date, 1, 10) between to_char((n.covered_interval_start at time zone 'UTC')::date - 1, 'YYYY-MM-DD')
                                       and to_char((n.covered_interval_end at time zone 'UTC')::date + 1, 'YYYY-MM-DD')
      and p.quality = 'ok' and p.qty > 0 and p.qty < 24
      and lower(p.units) in ('h', 'hr', 'hrs', 'hour', 'hours')
      and not (coalesce(p.origin, 'live') <> 'apple_health_xml' and substring(p.date, 12, 8) = '00:00:00')
      and t.s_at is not null
      and t.s_at >= n.covered_interval_start and t.s_at < n.covered_interval_end
), prov_gap as (
    select wake_date, s_at, e_at,
           max(e_at) over (partition by wake_date order by s_at, e_at
                           rows between unbounded preceding and 1 preceding) as prior_end
    from prov_pt
), prov_session as (
    select wake_date, s_at, e_at,
           sum(case when prior_end is null or s_at > prior_end + interval '30 minutes' then 1 else 0 end)
               over (partition by wake_date order by s_at, e_at rows unbounded preceding) as session
    from prov_gap
), ep as (
    select wake_date, episode_id, start_at, end_at from stored_ep
    union all
    select wake_date, 'provisional:' || session, min(s_at), max(e_at)
    from prov_session
    group by wake_date, session
), anchor as (
    select distinct on (wake_date) wake_date, episode_id
    from ep
    order by wake_date, end_at - start_at desc, start_at, episode_id
), joined(wake_date, episode_id) as (
    -- Chain of episodes whose gap to an already included part is at most 60 minutes.
    select wake_date, episode_id from anchor
    union
    select e.wake_date, e.episode_id
    from joined j
    join ep i on i.wake_date = j.wake_date and i.episode_id = j.episode_id
    join ep e on e.wake_date = j.wake_date and e.episode_id <> j.episode_id
             and greatest(e.start_at - i.end_at, i.start_at - e.end_at) <= interval '60 minutes'
), leftover as (
    select e.wake_date, e.episode_id,
           min(greatest(e.start_at - i.end_at, i.start_at - e.end_at)) as gap
    from ep e
    join joined j on j.wake_date = e.wake_date
    join ep i on i.wake_date = j.wake_date and i.episode_id = j.episode_id
    where not exists (select 1 from joined x where x.wake_date = e.wake_date and x.episode_id = e.episode_id)
    group by e.wake_date, e.episode_id
), seg as (
    select e.wake_date, e.episode_id, e.start_at, e.end_at, tstzrange(e.start_at, e.end_at, '[)') as r
    from ep e
    join joined j on j.wake_date = e.wake_date and j.episode_id = e.episode_id
), night_seg as (
    select wake_date, count(*) as n_seg, min(start_at) as span_start, max(end_at) as span_end,
           range_agg(r) as cover
    from seg
    group by wake_date
), bounds as (
    select to_char((min(span_start) at time zone 'UTC')::date - 1, 'YYYY-MM-DD') as lo_day,
           to_char((max(span_end) at time zone 'UTC')::date + 1, 'YYYY-MM-DD') as hi_day
    from {{ bounds_source }}
), stage_pt as materialized (
    select p.source, substring(p.date,1,10) as writer_day, substring(p.metric_name from 7) as stage, t.s_at,
           t.s_at + (p.qty::text::numeric * 3600) * interval '1 second' as e_at
    from {{ points }} p
    cross join bounds b
    cross join lateral (select ({{ step_instant('p.date') }}) at time zone 'UTC' as s_at) t
    where p.metric_name in ('sleep_deep', 'sleep_rem', 'sleep_core', 'sleep_unspecified', 'sleep_awake')
      and substring(p.date, 1, 10) between b.lo_day and b.hi_day
      and p.quality = 'ok' and p.qty > 0 and p.qty < 24
      and lower(p.units) in ('h', 'hr', 'hrs', 'hour', 'hours')
      -- A local-midnight whole-second row of a live source is a day summary, not an interval.
      and not (coalesce(p.origin, 'live') <> 'apple_health_xml' and substring(p.date, 12, 8) = '00:00:00')
      and t.s_at is not null
), stage_n as (
    select ns.wake_date, s.stage, s.writer_day, tstzrange(s.s_at, s.e_at, '[)') as r
    from night n
    join night_seg ns on ns.wake_date = n.wake_date
    join stage_pt s on s.source = n.owner_source and tstzrange(s.s_at, s.e_at, '[)') && ns.cover
), stage_agg as (
    select wake_date,
           min(writer_day) as first_stage_day, max(writer_day) as last_stage_day,
           bool_or(stage in ('deep', 'rem', 'core', 'awake')) as detailed,
           range_agg(r) as all_cover,
           coalesce(range_agg(r) filter (where stage in ('deep', 'rem', 'core', 'unspecified')), '{}'::tstzmultirange) as asleep_cover,
           coalesce(range_agg(r) filter (where stage = 'awake'), '{}'::tstzmultirange) as awake_cover
    from stage_n
    group by wake_date
), seg_attr as (
    -- A segment is attributed when stage intervals (union, any stage) cover >= 90 % of it.
    select s.wake_date, s.episode_id,
           coalesce((select sum(upper(u) - lower(u))
                     from unnest(coalesce(a.all_cover, '{}'::tstzmultirange) * tstzmultirange(s.r)) u),
                    interval '0') >= (s.end_at - s.start_at) * 0.9 as attributed
    from seg s
    left join stage_agg a on a.wake_date = s.wake_date
), night_state as (
    select n.wake_date, n.owner_source, n.owner_epoch, n.profile_epoch, n.eligible,
           ns.n_seg, ns.span_start, ns.span_end, a.first_stage_day, a.last_stage_day,
           (select episode_id from anchor a where a.wake_date = n.wake_date) as anchor_episode_id,
           coalesce(a.detailed, false) as staged,
           coalesce((select bool_or(not x.attributed) from seg_attr x where x.wake_date = n.wake_date), false) as any_unattributed,
           exists (select 1 from leftover l where l.wake_date = n.wake_date and l.gap <= interval '3 hours') as ambiguous,
           (ns.n_seg > 1 and ns.span_end - ns.span_start > interval '16 hours') as cap_conflict,
           case when coalesce(a.detailed, false)
                then (a.asleep_cover - a.awake_cover) * ns.cover
                else ns.cover end as win
    from night n
    left join night_seg ns on ns.wake_date = n.wake_date
    left join stage_agg a on a.wake_date = n.wake_date
), night_flag as (
    select s.*,
           case when not s.eligible then 'night_not_eligible'
                when s.n_seg is null then 'no_complete_episode'
                when s.ambiguous then 'ambiguous_segment'
                when s.cap_conflict then 'segment_cap_conflict'
                when s.staged and s.any_unattributed then 'partial_stage_attribution'
           end as night_reason
    from night_state s
), win as (
    select f.wake_date, f.win as w, lower(f.win) as lo, upper(f.win) as hi,
           (select coalesce(sum(extract(epoch from upper(u) - lower(u))), 0) / 3600.0 from unnest(f.win) u) as hours,
           (select jsonb_agg(jsonb_build_array(extract(epoch from lower(u)), extract(epoch from upper(u))) order by lower(u))
            from unnest(f.win) u) as wjson
    from night_flag f
    where f.night_reason is null and f.win is not null and not isempty(f.win)
), slots as (
    -- Elapsed one-hour slots from the window start (UTC instants) that overlap the window.
    select w.wake_date,
           count(*) filter (where w.w && tstzrange(w.lo + k * interval '1 hour', w.lo + (k + 1) * interval '1 hour', '[)')) as total
    from win w
    cross join lateral generate_series(0, ceil(extract(epoch from w.hi - w.lo) / 3600)::int - 1) k
    group by w.wake_date
), hr_raw as materialized (
    select coalesce(p.source, '') as source, p.qty::float8 as qty, p.units,
           ({{ step_instant('p.date') }}) at time zone 'UTC' as at
    from {{ points }} p
    cross join bounds b
    where p.metric_name = 'heart_rate' and substring(p.date, 1, 10) between b.lo_day and b.hi_day
      and p.quality = 'ok' and p.qty is not null
), win_day as materialized (
    -- UTC days each window touches.
    select w.wake_date, w.w, w.lo, w.hi, d::date as utc_day
    from win w
    cross join lateral generate_series((w.lo at time zone 'UTC')::date, (w.hi at time zone 'UTC')::date, interval '1 day') d
), hr_in as (
    select d.wake_date, d.lo, r.source, r.at, r.qty, r.qty::text || '/' || coalesce(r.units, '') as reading
    from win_day d
    join hr_raw r on (r.at at time zone 'UTC')::date = d.utc_day
    where r.at >= d.lo and r.at < d.hi and d.w @> r.at
), hr_point as (
    -- One reading per device and instant; two different values at one instant drop both.
    select wake_date, lo, source, at, min(qty) as qty
    from hr_in
    group by wake_date, lo, source, at
    having min(reading) = max(reading)
), hr_dev as (
    select p.wake_date, p.source, count(*) as n,
           count(distinct floor(extract(epoch from p.at - p.lo) / 3600)) as hours_hit
    from hr_point p
    group by p.wake_date, p.source
), hrv_ok as materialized (
    select o.source, o.qty, o.time_kind, o.start_at, o.end_at
    from {{ hrv }} o
    where o.analytic_status = 'eligible'
       or (o.analytic_status = 'unknown_method' and o.channel = 'live_unattributed' and o.unit = 'ms'
           and o.live_contract_receipt and o.time_kind in ('timestamp', 'interval')
           and o.min_qty = o.max_qty and o.ordinal = 1)
), hrv_in as (
    select w.wake_date, o.source, o.start_at, o.end_at, o.qty::float8 as qty
    from win w
    join hrv_ok o
      on o.start_at >= w.lo - interval '1 day' and o.start_at < w.hi
     and ((o.time_kind = 'timestamp' and w.w @> o.start_at)
          or (o.time_kind = 'interval' and w.w @> tstzrange(o.start_at, o.end_at, '[)')))
), hrv_dev as (
    select p.wake_date, p.source, count(*) as n,
           count(distinct floor(extract(epoch from p.start_at - w.lo) / 3600)) as hours_hit
    from hrv_in p
    join win w on w.wake_date = p.wake_date
    group by p.wake_date, p.source
), src_rank as (
    -- Apple Watch, then other watches and bands, then rings.
    select s.source,
           case when s.source ~* 'apple watch' then 1
                when s.source ~* '(\mring|oura|ringconn|ultrahuman)' then 3
                else 2 end as rk
    from (select source from hr_dev union select source from hrv_dev) s
), hr_pick as materialized (
    select distinct on (d.wake_date) d.wake_date, d.source, d.n, d.hours_hit, w.wjson
    from hr_dev d
    join win w on w.wake_date = d.wake_date
    join slots s on s.wake_date = d.wake_date
    join src_rank r on r.source = d.source
    where w.hours >= 3 and d.n >= 24 and d.hours_hit * 3 >= s.total * 2
    order by d.wake_date, r.rk, d.n desc, d.source
), hr_val as materialized (
    select k.wake_date, k.source, k.n, k.hours_hit,
           percentile_cont(0.5) within group (order by p.qty) as value,
           encode(sha256(convert_to(jsonb_build_array(k.wjson, k.source,
               jsonb_agg(jsonb_build_array(extract(epoch from p.at), p.qty) order by p.at))::text, 'UTF8')), 'hex') as points_version
    from hr_pick k
    join hr_point p on p.wake_date = k.wake_date and p.source = k.source
    group by k.wake_date, k.source, k.n, k.hours_hit, k.wjson
), hrv_pick as materialized (
    select distinct on (d.wake_date) d.wake_date, d.source, d.n, d.hours_hit
    from hrv_dev d
    join src_rank r on r.source = d.source
    where d.n >= 3
    order by d.wake_date, r.rk, d.n desc, d.source
), hrv_val as materialized (
    select k.wake_date, k.source, k.n, k.hours_hit,
           percentile_cont(0.5) within group (order by p.qty) as value,
           encode(sha256(convert_to(jsonb_build_array(w.wjson, k.source,
               jsonb_agg(jsonb_build_array(extract(epoch from p.start_at), extract(epoch from p.end_at), p.qty)
                         order by p.start_at, p.end_at, p.qty))::text, 'UTF8')), 'hex') as points_version
    from hrv_pick k
    join hrv_in p on p.wake_date = k.wake_date and p.source = k.source
    join win w on w.wake_date = k.wake_date
    group by k.wake_date, k.source, k.n, k.hours_hit, w.wjson
)
select f.wake_date, {{ extra_columns }} f.owner_source, f.owner_epoch, f.profile_epoch,
       f.anchor_episode_id, coalesce(f.n_seg, 0) as n_segments,
       case when f.night_reason is not null then null when f.staged then 'staged' else 'whole_episode' end as window_basis,
       case when f.night_reason is null then w.lo end as window_start,
       case when f.night_reason is null then w.hi end as window_end,
       case when f.night_reason is null then coalesce(w.hours, 0) end as window_hours,
       s.total as window_hour_slots,
       f.night_reason,
       h.value as hr_value, h.n as hr_n, h.hours_hit as hr_hours_hit,
       h.hours_hit::float8 / nullif(s.total, 0) as hr_coverage,
       h.source as hr_source, case when h.source is not null then f.profile_epoch end as hr_epoch,
       case when h.source is not null then 'median' end as hr_method,
       case when h.source is not null then h.source || ' | ' || f.profile_epoch || ' | median' end as hr_cohort,
       (h.source is not null and h.source <> f.owner_source) as hr_device_differs_from_owner,
       h.points_version as hr_points_version,
       case when h.value is not null then null
            when f.night_reason is not null then f.night_reason
            when coalesce(w.hours, 0) < 3 then 'short_night'
            else 'insufficient_hr' end as hr_reason,
       v.value as hrv_value, v.n as hrv_n, v.hours_hit as hrv_hours_hit,
       v.hours_hit::float8 / nullif(s.total, 0) as hrv_coverage,
       v.source as hrv_source, case when v.source is not null then f.profile_epoch end as hrv_epoch,
       case when v.source is not null then 'sdnn' end as hrv_method,
       case when v.source is not null then v.source || ' | ' || f.profile_epoch || ' | sdnn' end as hrv_cohort,
       (v.source is not null and v.source <> f.owner_source) as hrv_device_differs_from_owner,
       case when v.n >= 4 then 'final' when v.n = 3 then 'limited' end as hrv_quality,
       v.points_version as hrv_points_version,
       case when v.value is not null then null
            when f.night_reason is not null then f.night_reason
            else 'insufficient_hrv' end as hrv_reason
from night_flag f
left join win w on w.wake_date = f.wake_date
left join slots s on s.wake_date = f.wake_date
left join hr_val h on h.wake_date = f.wake_date
left join hrv_val v on v.wake_date = f.wake_date
{% endmacro %}
