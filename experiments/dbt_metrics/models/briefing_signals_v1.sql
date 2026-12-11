{{ config(enabled=var('briefing_components_shadow', false) or var('tenant_native_catalog', false), materialized='ephemeral' if var('tenant_native_catalog', false) else 'view', post_hook="alter view {{ this }} set (security_invoker = true)") }}

with captures as (select * from ({{ today_metric_captures_v1('stress') }})),
steps as (
 select profile,capture,s,position,greatest(1,max((s->>'Val')::float8) over(partition by profile,capture)) as max_steps
 from captures cross join lateral jsonb_array_elements(coalesce(nullif(inputs->'raw'->'StepsWithDates','null'),'[]')) with ordinality t(s,position)
), paired as (
 select c.profile,c.capture,jsonb_agg(jsonb_build_object('date',s->>'Date','load',
    round(((s->>'Val')::float8/max_steps*100)::numeric,1),'hrv',round((h->>'Val')::numeric,1)) order by position) as series
 from captures c join steps using(profile,capture)
 join lateral (select h from jsonb_array_elements(coalesce(nullif(inputs->'raw'->'HRVWithDates','null'),'[]')) with ordinality t(h,i)
               where h->>'Date'=s->>'Date' order by i desc limit 1) matched on true
 group by 1,2
)
select c.profile,c.capture,
  -- Formula 1 and 2 receipts replay their hrv_drop terms at z 1.0, formulas 3 and 4 at 2.0.
  -- Formulas 1-3 replay the raw load sum; formula 4 the load per scored hour on a 15-hour scale.
  -- v1 receipts replay with their original semantics (empty series -> 0).
  -- v2, v3 and v4 receipts replay NULL for an unmeasured day and compare at the REAL
  -- precision the daily_scores column stored when the receipt was captured.
  case (inputs->>'stress_formula_version')::int
       when 1 then coalesce(signals.load, 0)
       when 2 then signals.load::real::text::float8
       when 3 then signals.load::real::text::float8
       when 4 then signals.load::real::text::float8
       else signals.load end as load,
  signals.acute, signals.sustained, signals.illness_signature, signals.recovery_debt, signals.rebound,
  case when inputs ? 'stress_capture_v1' then null
       when inputs->>'walking' is null then 'no_walking_hr' when (inputs->>'walking')::float8 between 50 and 180 then 'ok'
       else 'walking_hr_out_of_range' end as walking_reason, case when not (inputs ? 'stress_capture_v1') then coalesce(paired.series,'[]') end as correlation
from captures c
cross join lateral (select
    array(select z::float8 from jsonb_array_elements_text(coalesce(nullif(inputs->'hour_z','null'), '[]'))
          with ordinality as h(z, position) order by position) as hour_z,
    coalesce((inputs->>'z_threshold')::float8,1) as threshold,
    (inputs->>'temp')::float8 as temp, (inputs->>'resp')::float8 as resp,
    (inputs->>'drop')::float8 as hrv_drop, (inputs->>'stress_formula_version')::int as formula, (inputs->>'rhr')::float8 as rhr,
    (inputs->>'day_hr')::float8 as day_hr) i
cross join lateral ({{ briefing_stress_signals('(case when i.formula >= 3 then 2.0 else 1.0 end)', '(case when i.formula >= 4 then 15.0 end)') }}) signals
left join paired using(profile,capture)
