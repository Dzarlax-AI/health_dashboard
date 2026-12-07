{% macro illness_signals_v1(inputs) %}
select d.profile, d.capture,
       coalesce(jsonb_agg(
           jsonb_build_object('objective', false, 'primary_signal', false, 'auto_or_temp', false, 'strong', false,
                              'illness_signature', false, 'confounder', false, 'prodrome', false, 'persistence', false,
                              'subjective_sick', false, 'contributes', false)
           || jsonb_strip_nulls(s.signal) || s.ops order by s.ord, s.sub) filter (where s.signal is not null), '[]'::jsonb) as signals
from (select distinct profile, capture from {{ inputs }}) d
left join {{ inputs }} s on s.profile = d.profile and s.capture = d.capture
group by d.profile, d.capture
{% endmacro %}
