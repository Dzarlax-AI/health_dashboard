{% macro insight_score_factors(inputs) %}
-- Only consume the already selected, date-aligned score components.
with inputs as ({{ inputs }}),
factors as (
    select name, factor from inputs cross join lateral (values
        ('duration vs target',(quality->>'duration_pct')::int),
        ('continuity',(quality->>'continuity_pct')::int),
        ('deep and REM structure',(quality->>'structure_pct')::int)) v(name,factor)
    where quality->>'confidence'='final' and (quality->>'score_pct')::int between 0 and 100
), components as (
    select elem->>'key' as name,(elem->>'points')::numeric as points
    from inputs cross join lateral jsonb_array_elements(recovery->'components') elem
    where recovery->>'status'='calculated' and recovery->>'confidence'='final'
      and elem->>'key' in ('hrv','rhr','sleep')
)
select 'sleep_score_factors' as id,
    'Last night score factors out of 100, multiplied before rounding: ' ||
    string_agg(name || ' ' || factor, ', ' order by factor,name) ||
    '. Lower factors reduce the score more. Structure is not a phase share.' as statement
from factors where factor between 0 and 100 having count(*)=3
union all
select 'recovery_score_factors',
    'Morning recovery contributions in points before caps and rounding: ' ||
    string_agg(name || ' ' || round(points,2),', ' order by abs(points) desc,name) ||
    '. Unlisted components not scored.' ||
    case when coalesce(recovery->>'cap_reason','')<>'' then ' Score limited by ' || (recovery->>'cap_reason') || '.' else '' end
from components cross join inputs group by recovery having count(points)>0
union all
select 'energy_score_factors',
    format('Energy score only. Recorded morning %s, cumulative spend %s, now %s.',morning,drain,bank) ||
    case when restored is not null then format(' Overnight recharge term %s before limits.',restored) else '' end
from inputs where morning between 0 and 100 and bank between 0 and 100 and drain>=0
    and flags <@ {{ insight_energy_events() }}
{% endmacro %}
