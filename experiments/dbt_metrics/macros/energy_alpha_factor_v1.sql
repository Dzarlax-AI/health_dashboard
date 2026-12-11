{% macro energy_alpha_factor_v1(daily, target_day, formula_version, factor) %}
-- Energy drain normalisation (science audit D-23, load #5), formula revision 6 and later.
-- usual_kcal is the median active kcal of the latest 56 measured days within D-365..D-1 (the
-- target day is partial and never part of it; a day without a positive finite value is not a
-- measurement, so a missing or unworn day neither lowers nor raises it, and sparse recording
-- only reaches further back instead of losing the normalisation). With at least 7 such days
-- (the D-7 minimum of a base) the default factor (1.0) becomes 500 / usual_kcal clamped to
-- [0.4, 2.0]: a usual day drains about 40 points for every profile instead of 0.08 x absolute
-- kcal, which pinned active, heavier profiles to an empty bank. A configured non-default
-- factor is kept. With 1-6 measured days the normalisation may only lower the drain
-- (least(1.0, ...)): losing the 7th measurement then never raises it (rule 7), e.g. a factor of
-- 0.5 stays 0.5 at 6 days instead of jumping back to 1.0. With no measured day the factor stays.
select u.usual_kcal, u.usual_kcal_days,
       case when {{ formula_version }} >= 6 and {{ factor }} = 1.0 and u.usual_kcal_days >= 1
                 and u.usual_kcal > 0 and u.usual_kcal < 'Infinity'::float8
            then case when u.usual_kcal_days >= 7
                      then least(2.0, greatest(0.4, 500.0 / u.usual_kcal))
                      else least(1.0, greatest(0.4, 500.0 / u.usual_kcal)) end
            else {{ factor }} end as factor
from (
    select percentile_cont(0.5) within group (order by k.kcal) as usual_kcal, count(*)::int as usual_kcal_days
    from (select y.kcal from (select x.date, x.calories::text::float8 as kcal from {{ daily }} x
                              where x.date between ({{ target_day }} - 365)::text and ({{ target_day }} - 1)::text) y
          where y.kcal > 0 and y.kcal < 'Infinity'::float8
          order by y.date desc limit 56) k
) u
{% endmacro %}
