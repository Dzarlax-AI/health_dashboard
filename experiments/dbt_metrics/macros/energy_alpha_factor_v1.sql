{% macro energy_alpha_factor_v1(daily, target_day, formula_version, factor) %}
-- Energy drain normalisation (science audit D-23, load #5), formula revision 6 and later.
-- With the default factor (1.0) the factor becomes 500 / usual_kcal clamped to [0.4, 2.0]: a usual
-- day drains about 40 points for every profile instead of 0.08 x absolute kcal, which pinned
-- active, heavier profiles to an empty bank. A configured non-default factor is kept.
--
-- usual_kcal is the 28th smallest measured active kcal in the fixed calendar window D-56..D-1
-- (the median of a fully recorded window; the target day is partial and never part of it). A day
-- without a positive finite value is not a measurement and counts as unknown, never as low: with
-- fewer than 28 measurements usual_kcal is unknown and the factor is the floor 0.4.
-- Rule 7: missing measurements never raise the drain. Removing a measurement can only raise the
-- 28th smallest value of the window or leave fewer than 28 (unknown), so usual_kcal never falls
-- and the factor never rises; it depends only on the stored days of the date key, so replays
-- are deterministic. A median of whatever days exist, or a lookback that reaches further back
-- for missing days, could fall when a high day goes missing and raise the drain.
select u.usual_kcal, u.usual_kcal_days,
       case when {{ formula_version }} >= 6 and {{ factor }} = 1.0
            then least(2.0, greatest(0.4, coalesce(500.0 / u.usual_kcal, 0.0)))
            else {{ factor }} end as factor
from (
    select (array_agg(y.kcal order by y.kcal))[28] as usual_kcal, count(*)::int as usual_kcal_days
    from (select x.calories::text::float8 as kcal from {{ daily }} x
          where x.date between ({{ target_day }} - 56)::text and ({{ target_day }} - 1)::text) y
    where y.kcal > 0 and y.kcal < 'Infinity'::float8
) u
{% endmacro %}
