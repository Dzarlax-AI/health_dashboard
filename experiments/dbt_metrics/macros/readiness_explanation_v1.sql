{% macro readiness_explanation_v1(rows) %}
-- Explanation arithmetic of one morning readiness decision. The rows relation holds
-- readiness_score_v1 output columns for exactly one row with src='today' (the
-- morning reader) and the history-reader rows (src='history') of the previous
-- 30 dates. Every number of the explanation is produced here: z terms,
-- effective weights, component points, the pre-clip score, cap stages, the
-- previous-day comparison, the 30-day baseline (an absent component counts as
-- 0 in the mean) and the movers with their residual. Go only orders blocks.
with rows_in as (
    select * from {{ rows }}
), today as (
    select * from rows_in where src='today' limit 1
), days as (
    select h.* from rows_in h cross join today t
    where h.src='history' and h.display_score is not null
      and h.target_date between to_char(t.target_date::date-30,'YYYY-MM-DD')
                            and to_char(t.target_date::date-1,'YYYY-MM-DD')
), all_rows as (
    select * from today union all select * from days
), zed as (
    select r.*,
        -- rhr_z_today / rhr_z_trend: the terms formula 7 scored with (spread floored at 1 bpm); null for
        -- formulas 3 to 6, which keep the recomputation below.
        coalesce(r.rhr_z_today, case when r.rhr_today is null or r.rhr_base is null or r.rhr_sd is null or r.rhr_sd<1e-9 then 0::float8
             else (r.rhr_today-r.rhr_base)/r.rhr_sd end) as rhr_zt,
        coalesce(r.rhr_z_trend, case when r.rhr_recent is null or r.rhr_base is null or r.rhr_sd is null or r.rhr_sd<1e-9 then 0::float8
             else (r.rhr_recent-r.rhr_base)/r.rhr_sd end) as rhr_zr,
        -- sleep_z_today / sleep_z_trend: the terms formula 8 scored with (trend over the six previous nights, today's
        -- night counted once); null for formulas 3 to 7, which keep the recomputation below.
        coalesce(r.sleep_z_today, case when r.sleep_today is null or r.sleep_base is null or r.sleep_sd is null or r.sleep_sd<1e-9 then 0::float8
             else (r.sleep_today-r.sleep_base)/r.sleep_sd end) as sleep_zt,
        coalesce(r.sleep_z_trend, case when r.sleep_recent is null or r.sleep_base is null or r.sleep_sd is null or r.sleep_sd<1e-9 then 0::float8
             else (r.sleep_recent-r.sleep_base)/r.sleep_sd end) as sleep_zr
    from all_rows r
), comps as (
    select r.src, r.target_date, k.ord, k.key, k.contribution, k.z, k.weight, k.z_terms,
           case when k.key='sleep' then r.sleep_z_raw::float8 end as z_raw,
           case when k.key='sleep' then r.sleep_z_clipped::float8 end as z_clipped,
           coalesce(r.denominator,0)::float8 as den
    from zed r cross join lateral (values
        (1,'hrv',r.hrv_contribution::float8,
            0.6::float8*coalesce(r.hrv_z_today,0)+0.4::float8*coalesce(r.hrv_z_trend,0),0.40::float8,
            jsonb_build_array(
                jsonb_build_object('key','today_vs_baseline','z',coalesce(r.hrv_z_today,0),'coefficient',0.6),
                jsonb_build_object('key','recent7_vs_baseline','z',coalesce(r.hrv_z_trend,0),'coefficient',0.4))),
        (2,'rhr',r.rhr_contribution::float8,coalesce(r.rhr_z,0)::float8,0.25::float8,
            jsonb_build_array(
                jsonb_build_object('key','today_vs_baseline','z',r.rhr_zt,'coefficient',-0.6),
                jsonb_build_object('key','recent7_vs_baseline','z',r.rhr_zr,'coefficient',-0.4))),
        (3,'sleep',r.sleep_contribution::float8,coalesce(r.sleep_z,0)::float8,0.35::float8,
            jsonb_build_array(
                jsonb_build_object('key','today_vs_baseline','z',r.sleep_zt,'coefficient',0.6),
                jsonb_build_object('key','recent7_vs_baseline','z',r.sleep_zr,'coefficient',0.4),
                jsonb_build_object('key','clip_adjustment','z',coalesce(r.sleep_z_clipped-r.sleep_z_raw,0),'coefficient',1),
                jsonb_build_object('key','duration_penalty','z',coalesce(r.sleep_duration_penalty,0),'coefficient',1),
                jsonb_build_object('key','variability_penalty','z',coalesce(r.sleep_variability_penalty,0),'coefficient',1)))
    ) k(ord,key,contribution,z,weight,z_terms)
    where k.contribution is not null
), pts as (
    select c.*, case when c.den<>0 then c.weight/c.den else 0::float8 end as weight_effective
    from comps c
), points as (
    select p.*, case when p.den<>0 then 15*p.z*p.weight_effective else 0::float8 end as points
    from pts p
), caps as (
    select 1 as ord,'evidence' as stage,evidence_reason as reason,null::int as lim,
           raw_score as before_v,after_evidence as after_v
    from today where evidence_reason is not null and after_evidence is not null
    union all
    select 2,'sleep_quality','sleep_quality_low',null::int,after_evidence,after_quality
    from today where coalesce(low_sleep_quality,false) and after_evidence is not null and after_quality is not null
    union all
    select 3,'ceiling',cap_reason,case when cap_reason='illness_suspicion_high' then 45 else 65 end,
           after_quality,display_score
    from today where coalesce(cap_reason,'')<>'' and after_quality is not null
), steps as (
    select case when t.raw_score is null then null::float8
                when coalesce(t.denominator,0)<>0 then 70+15*t.numerator/t.denominator else 70::float8 end as pre_clip,
           coalesce(t.display_score,0) as displayed
    from today t
), steps2 as (
    select s.*, least(100::float8,greatest(0::float8,s.pre_clip)) as clipped from steps s
), prev_date as (
    select to_char(target_date::date-1,'YYYY-MM-DD') as d from today
), nd as (select count(*)::int as n from days),
cmp as (
    select 'previous'::text as name, h.target_date as date, h.display_score as displayed, 0 as n
    from days h cross join prev_date p where h.target_date=p.d
    union all
    select 'baseline', null, floor(sum(display_score::float8)/count(*)+0.5)::int, count(*)::int
    from days having count(*)>0
), cmp_pts as (
    select 'previous'::text as name, c.ord, c.key, c.points, 0 as n
    from points c cross join prev_date p where c.src='history' and c.target_date=p.d
    union all
    select 'baseline', c.ord, c.key, sum(c.points order by c.target_date)/(select n from nd), count(*)::int
    from points c where c.src='history' group by c.ord, c.key
), today_pts as (
    select ord, key, points from points where src='today'
), cap_eff as (
    select reason, sum((after_v-before_v)::float8) as effect from caps group by reason
), mv as (
    select c.name, k.ord as seq, 'component'::text as kind, k.key,
           coalesce(tp.points,0)-coalesce(bp.points,0) as delta,
           case when tp.points is null then 'absent_today' when bp.points is null then 'absent_before' end as note
    from cmp c cross join (values (1,'hrv'),(2,'rhr'),(3,'sleep')) k(ord,key)
    left join today_pts tp on tp.ord=k.ord
    left join cmp_pts bp on bp.name=c.name and bp.ord=k.ord
    where tp.points is not null or bp.points is not null
    union all
    select c.name, 10+row_number() over (partition by c.name order by e.reason collate "C"),
           'cap', e.reason, e.effect-0, null::text
    from cmp c cross join cap_eff e
), movers as (
    select c.name,
        coalesce((select jsonb_agg(jsonb_strip_nulls(jsonb_build_object('kind',m.kind,'key',m.key,
                    'delta_points',m.delta,'note',m.note)) order by abs(m.delta) desc, m.seq)
                  from mv m where m.name=c.name),'[]'::jsonb)
        || jsonb_build_array(jsonb_build_object('kind','residual','key','rounding_and_nonlinearity',
              'delta_points',((select displayed from steps)-c.displayed)::float8
                 -coalesce((select sum(m.delta order by m.seq) from mv m where m.name=c.name),0))) as items
    from cmp c
)
select jsonb_build_object(
    'intercept',70,'scale',15,'clip',jsonb_build_array(0,100),'pre_clip',s.pre_clip,'clipped',s.clipped,'rounded',floor(s.clipped+0.5)::int,
    'components',coalesce((select jsonb_agg(jsonb_build_object('key',p.key,'z',p.z,'z_terms',p.z_terms,
            'z_raw',p.z_raw,'z_clipped',p.z_clipped,'weight_nominal',p.weight,'weight_effective',p.weight_effective,
            'contribution',p.contribution,'points',p.points) order by p.ord)
        from points p where p.src='today'),'[]'::jsonb),
    'caps',coalesce((select jsonb_agg(jsonb_strip_nulls(jsonb_build_object('stage',c.stage,'reason',c.reason,
            'limit',c.lim,'before',c.before_v,'after',c.after_v)) order by c.ord) from caps c),'[]'::jsonb),
    'previous_day',(select jsonb_build_object('date',c.date,'displayed',c.displayed,
            'components',coalesce((select jsonb_agg(jsonb_build_object('key',p.key,'points',p.points) order by p.ord)
                from cmp_pts p where p.name='previous'),'[]'::jsonb),
            'caps','[]'::jsonb) from cmp c where c.name='previous'),
    'baseline',(select jsonb_build_object('window_from',(select to_char(target_date::date-30,'YYYY-MM-DD') from today),
            'window_through',(select d from prev_date),'n',c.n,'displayed',c.displayed,
            'components',coalesce((select jsonb_agg(jsonb_build_object('key',p.key,'points',p.points,'n',p.n) order by p.ord)
                from cmp_pts p where p.name='baseline'),'[]'::jsonb),
            'caps','[]'::jsonb) from cmp c where c.name='baseline'),
    'movers_vs_previous_day',coalesce((select items from movers where name='previous'),'[]'::jsonb),
    'movers_vs_baseline',coalesce((select items from movers where name='baseline'),'[]'::jsonb)
)::text as explanation
from steps2 s
{% endmacro %}
