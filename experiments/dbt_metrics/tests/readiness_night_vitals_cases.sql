{{ config(enabled=var('readiness_night_vitals_cases', false)) }}

-- Every expected key of every fixture case must equal the model output (numbers within 1e-6);
-- a case without a model row also fails.
with m as (select wake_date, to_jsonb(v) as j from {{ ref('readiness_night_vitals_v1') }} v)
select e.case_name, x.key, x.value::text as expected, m.j->x.key as actual
from {{ source('source_data','readiness_night_vitals_expected') }} e
join m on m.wake_date = e.wake_date
cross join lateral jsonb_each(e.expected) x
where case when jsonb_typeof(x.value) = 'number'
            then jsonb_typeof(m.j->x.key) is distinct from 'number'
                 or abs((m.j->>x.key)::float8 - (x.value#>>'{}')::float8) > 1e-6
            else m.j->x.key is distinct from x.value end
union all
select e.case_name, '<row>', 'present', null
from {{ source('source_data','readiness_night_vitals_expected') }} e
where not exists (select 1 from m where m.wake_date = e.wake_date)
