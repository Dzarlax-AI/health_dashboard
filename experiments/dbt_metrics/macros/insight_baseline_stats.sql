{#- Personal baseline of insight_day/1: the median and the MAD-based spread
    (median absolute deviation * 1.4826) of the samples of each group. It is
    personal_baseline_stats() computed per (input_hash, age, key) instead of
    over one population; test_insight_day.py pins the two to the same numbers.
    Expects a CTE `samples(input_hash, age, key, value)`. -#}
{% macro insight_baseline_stats() %}
select m.input_hash, m.age, m.key, m.n as sample_count, m.median,
       percentile_cont(0.5) within group (order by abs(s.value - m.median)) * 1.4826 as sd
from (
    select input_hash, age, key, count(*) as n,
           percentile_cont(0.5) within group (order by value) as median
    from samples group by input_hash, age, key
) m
join samples s using (input_hash, age, key)
group by m.input_hash, m.age, m.key, m.n, m.median
{% endmacro %}
