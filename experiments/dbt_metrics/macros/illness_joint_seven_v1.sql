{% macro illness_joint_seven_v1(inputs) %}
-- One profile per evaluation. Dates are the reader's distinct D-29..D-7
-- observations from the current device cohort, in original units.
-- Apply the prediction spread per channel before taking the weaker support.
with support as (
    select i.day, i.key,
           case when i.ch_ok and cardinality(i.ch_vals)=i.ch_n and i.ch_n>=7
                     and (select count(*) from unnest(i.ch_dates) d
                          where d::date between i.day::date-14 and i.day::date-1)>=3
                then greatest(0, (
                    select case when i.key='hrv' then (ln(x)-ln(i.ch_today))/ln(1.05::float8)
                                else i.ch_today-x end as margin
                    from unnest(i.ch_vals) x where x>0 and x<'Infinity'::float8 and i.ch_today>0
                    order by margin desc offset 6 limit 1
                )) / (sqrt(1+pi()/(2*i.ch_n))*i.ch_n/(i.ch_n-0.8)) else 0 end as strength
    from {{ inputs }} i where i.ch_night and i.key in ('rhr','hrv')
)
select day, case when count(distinct key)=2 then min(strength) else 0 end as joint
from support group by day
{% endmacro %}
