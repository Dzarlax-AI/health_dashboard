-- Run with a read-only connection and the stand tenant search_path.
-- Retrospective sensitivity only. Archived pairs can include late revisions.
with pairs as materialized (
    select n.sub_score,n.source_epoch,n.date::date as day,n.predicted_value as p,
           (t.target_value>=0.5)::int as y,
           case n.sub_score when 'acute_risk' then 3 else 14 end as horizon
    from naive_baselines n join target_snapshots t using(date,sub_score,target_kind,source_epoch)
    where (n.sub_score,n.target_kind) in (('acute_risk','event_t1_t3'),('chronic_load','chronic_label'))
      and n.baseline_kind='event_base_rate' and n.source_epoch not in ('','unknown')
      and t.eligible and n.predicted_value is not null and t.target_value is not null
), predictions as (
    select a.*,b.rate,a.p>=greatest(b.rate,b.p80) as elevated
    from pairs a cross join lateral (
        select avg(y) as rate,percentile_cont(0.8) within group (order by p) as p80
        from pairs b where b.sub_score=a.sub_score and b.source_epoch=a.source_epoch
          and b.day between a.day-179 and a.day-a.horizon-1
        having count(*)>=90 and sum(y)>=10
    ) b
)
-- Keep one fixed calendar residue per horizon. Adjacent evaluation
-- targets in the same arm never share an outcome day. Show all offsets.
select sub_score,phase,count(*) as tested,sum(y) as events,
       count(*) filter(where elevated) as alerts,sum(y) filter(where elevated) as hits,
       round(avg((p-y)^2)::numeric,4) as brier,round(avg((rate-y)^2)::numeric,4) as base_brier
from predictions cross join lateral (values (-1),((day-date '2000-01-01') % horizon)) phases(phase)
group by sub_score,phase order by sub_score,phase;
