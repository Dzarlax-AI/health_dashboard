{% macro readiness_top_movers_v1(movers) %}
-- The movers the explanation shows. movers holds the full mover lists of
-- readiness_explanation_v1 (name 'previous' or 'baseline', pos = the position in
-- the list, kind, key, delta_points, note). Per name: the three largest
-- non-residual movers by |delta| (ties keep the list order), then the residual only
-- when |delta| >= 0.5 points. One row: top_movers, a JSON object with the arrays
-- "previous" and "baseline" (empty when nothing qualifies).
with m as (
    select * from {{ movers }}
), ranked as (
    select m.*,
           row_number() over (partition by m.name order by abs(m.delta_points) desc, m.pos) as rk
    from m where m.kind <> 'residual'
), picked as (
    select r.name, r.rk as ord, r.kind, r.key, r.delta_points, r.note from ranked r where r.rk <= 3
    union all
    select m.name, 1000 + m.pos, m.kind, m.key, m.delta_points, m.note
    from m where m.kind = 'residual' and abs(m.delta_points) >= 0.5::float8
)
select jsonb_build_object(
    'previous', coalesce((select jsonb_agg(jsonb_strip_nulls(jsonb_build_object('kind',p.kind,'key',p.key,
                'delta_points',p.delta_points,'note',p.note)) order by p.ord) from picked p where p.name='previous'),'[]'::jsonb),
    'baseline', coalesce((select jsonb_agg(jsonb_strip_nulls(jsonb_build_object('kind',p.kind,'key',p.key,
                'delta_points',p.delta_points,'note',p.note)) order by p.ord) from picked p where p.name='baseline'),'[]'::jsonb)
)::text as top_movers
{% endmacro %}
