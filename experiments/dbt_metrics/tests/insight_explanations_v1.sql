with cohort as (
 select (date '2026-12-15'-i)::text wake_date,case when i=0 then 6 else 8 end duration_hours,
 'device' as source,case when i=8 then 'old' else 'active' end source_epoch,'same' algorithm_version,
 'complete' capture_completeness,'plausible' duration_assessment,'final' finalization_state,'eligible' claim_eligibility,'abc' input_hash
 from generate_series(0,9) i
), observations as (
 select 'device' as source,wake_date local_day,wake_date::timestamp + offset_h*interval '1 hour' ts,metric,hours
 from cohort cross join (values ('sleep_deep',0,1.5),('sleep_rem',2,2),('sleep_core',4,4.5)) x(metric,offset_h,hours)
 where wake_date<>'2026-12-06' or metric<>'sleep_rem'
), sample as (
 select '2026-12-15' as day,'abc' as fingerprint,
 '{"asleep_minutes":360,"deep_minutes":80,"rem_minutes":100,"core_minutes":180}'::jsonb episode
), good as ({{ insight_sleep_stages('select * from cohort','select * from observations','select * from sample') }}),
few as ({{ insight_sleep_stages("select * from cohort where wake_date<>'2026-12-14'",'select * from observations','select * from sample') }}),
missing as ({{ insight_sleep_stages('select * from cohort','select * from observations',"select day,fingerprint,episode-'rem_minutes' as episode from sample") }}),
scores as (
 select '{"confidence":"final","score_pct":85,"duration_pct":88,"structure_pct":100,"continuity_pct":97}'::jsonb quality,
 '{"confidence":"final","status":"calculated","components":[{"key":"hrv","points":-3.5}]}'::jsonb recovery,
 80 morning,25 drain,55 bank,30 restored,array[]::text[] flags
), outputs as ({{ insight_score_factors('select * from scores') }}),
blocked as ({{ insight_score_factors("select null::jsonb quality,null::jsonb recovery,morning,drain,bank,restored,array['imputed_activity'] flags from scores") }})
select 'stage comparison' where not exists (select 1 from good where statement like '%over 7 comparable%deep 80 min (22.2%) vs 90.0 min (18.8%)%')
union all select 'source or partial history' where exists (select 1 from few where statement like '% vs %')
union all select 'missing REM' where exists (select 1 from missing)
union all select 'factors' where (select count(*) from outputs)<>3 or exists(select 1 from blocked)
