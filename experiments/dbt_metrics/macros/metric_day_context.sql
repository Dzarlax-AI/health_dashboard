{% macro metric_day_context() %}
-- Select the largest weekday change before looking at context. This describes
-- a dated pair, never a causal effect or a long-term association.
with observations as (
 select channel, p.date as d, max(qty) as v
 from jsonb_each($4::jsonb) sources(channel, samples)
 cross join lateral jsonb_to_recordset(coalesce(nullif(samples,'null'::jsonb),'[]')) p(date date,qty numeric)
 where p.date between $1::date-15 and $1::date-1
 group by channel, p.date having count(*)=1
), pairs as (
 select a.d, a.v, b.v as prior
 from observations a join observations b on a.d=b.d+7 and a.channel=b.channel
 where a.channel='Metric' and a.d >= $1::date-7
), chosen as (
 select * from pairs where d >= $2::date and (select count(*) from pairs)>=5
 and case $3::text
 when 'step_count' then least(v,prior)>0 and abs(v-prior)>=1500
 when 'resting_heart_rate' then least(v,prior)>0 and abs(v-prior)>=3
 when 'night_heart_rate' then least(v,prior)>0 and abs(v-prior)>=3
 else false end
 order by abs(v-prior) desc,d desc limit 1
), context_pairs as (
 select a.channel, a.v, b.v as prior
 from chosen c join observations a on a.d=c.d-case when a.channel='Load' then 1 else 0 end
 join observations b on a.d=b.d+7 and a.channel=b.channel
 where case a.channel
 when 'Sleep' then least(a.v,b.v)>0 and greatest(a.v,b.v)<=24 and abs(a.v-b.v)>=0.5
 when 'Load' then least(a.v,b.v)>0 and abs(a.v-b.v)>=100 and abs(a.v-b.v)>=b.v*0.20
 when 'Recovery' then least(a.v,b.v)>=0 and greatest(a.v,b.v)<=100 and abs(a.v-b.v)>=5
 else false end
)
select to_char(d,'YYYY-MM-DD'),v::float8,prior::float8,
 (select round((v-prior)*60)::int from context_pairs where channel='Sleep'),
 (select round(v-prior)::int from context_pairs where channel='Load'),
 (select v::int from context_pairs where channel='Recovery'),
 (select prior::int from context_pairs where channel='Recovery'),
 to_char(d-7,'YYYY-MM-DD'),to_char(d-1,'YYYY-MM-DD'),to_char(d-8,'YYYY-MM-DD')
from chosen where exists(select 1 from context_pairs)
{% endmacro %}
