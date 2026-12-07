{% macro insight_presentation_v1(receipts) %}
-- The verdict decisions the presentation used to take in Go (insight_day/3).
-- receipts has input_hash, inputs (jsonb), d (date), policy (jsonb, insight_policy),
-- mode and action_id (the verdict of the result), wake_n (typical wake, minutes),
-- need_n (sleep need, hours) and evening_bedtime (minutes, null without an
-- evening block). One row per receipt: presentation (jsonb).
--   preliminary: the mode and action of a verdict shown before the night arrives
--     (a capped mode, only for the modes it may speak for).
--   night: the usual bedtime and the minute of the night from which it is past.
--   update: the facts the "what changed" rules compare.
-- Half-up roundings use floor(x + 0.5) on float8 to match Go's math.Round.
select r.input_hash,
       jsonb_build_object(
           'day_parts', r.policy#>'{presentation,day_parts}',
           'stand_in', jsonb_build_object(
               'same_mode_only', r.policy#>'{presentation,stand_in,same_mode_only}',
               'drop_kinds', r.policy#>'{presentation,stand_in,drop_kinds}',
               'drop_on_readiness_mismatch', r.policy#>'{presentation,stand_in,drop_on_readiness_mismatch}',
               'drop_modes', coalesce(r.policy#>'{trend,suppress_modes}', '[]'::jsonb)),
           'preliminary', jsonb_build_object(
               'cap_modes', coalesce(r.policy#>'{presentation,preliminary,cap_modes}', '{}'::jsonb),
               'mode', case when pm.allowed then to_jsonb(pm.capped) end,
               'action_id', case when pm.allowed then to_jsonb(pm.action) end),
           -- default_wake_min: the usual wake time the presenter assumes when the
           -- receipt has no valid typical wake time (and no morning report hour)
           'night', jsonb_build_object(
               'default_wake_min', r.policy#>'{presentation,night,default_wake_min}',
               'bedtime_min', b.bed,
               'past_from_min', case when b.bed is null then null
                   when r.wake_n is not null
                        and b.bed > case when r.wake_n >= 0 and r.wake_n < 1440 then round(r.wake_n::numeric)::int
                                         else (r.policy#>>'{presentation,night,default_wake_min}')::int end
                   then 0 else b.bed end),
           'update', jsonb_build_object(
               'rules', coalesce(r.policy#>'{presentation,update_reasons}', '[]'::jsonb),
               'fallback', r.policy#>'{presentation,update_fallback}',
               'facts', jsonb_build_object(
                   'sleep_today_milli', f.sleep_milli,
                   'readiness', rd.readiness))
       ) as presentation
from {{ receipts }} r
cross join lateral (
    select case
        when r.evening_bedtime is not null then r.evening_bedtime
        when r.wake_n is not null and r.wake_n >= 0 and r.wake_n < 1440 and r.need_n > 0 and r.need_n < 1e15
            then (((round(r.wake_n::numeric)::bigint - floor(r.need_n * 60 + 0.5)::bigint) % 1440 + 1440) % 1440)::int
        end as bed
) b
cross join lateral (
    select m.capped,
           m.capped in (select jsonb_array_elements_text(coalesce(r.policy#>'{presentation,preliminary,modes}', '[]'::jsonb))) as allowed,
           coalesce(nullif(nullif(m.candidate, ''), 'none'), nullif(nullif(r.policy#>>array['mode_actions', m.capped], ''), 'none')) as action
    from (select coalesce(r.policy#>>array['presentation', 'preliminary', 'cap_modes', r.mode], r.mode) as capped,
                 case when r.policy#>>array['presentation', 'preliminary', 'cap_modes', r.mode] is not null
                      then r.policy#>>array['mode_actions', r.policy#>>array['presentation', 'preliminary', 'cap_modes', r.mode]]
                      else r.action_id end as candidate) m
) pm
cross join lateral (
    select {{ insight_json_float("r.inputs->'readiness'") }} as readiness
) rd
cross join lateral (
    select case when v.value is null then null
                when v.value >= 0 then floor(v.value * 1000 + 0.5)::bigint
                else -floor(-v.value * 1000 + 0.5)::bigint end as sleep_milli
    from (select {{ insight_json_float("first_point.p->1") }} as value
          from (select 1) one
          left join lateral (
              select t.p from jsonb_array_elements(case when jsonb_typeof(r.inputs#>'{series,sleep_duration}') = 'array'
                                                        then r.inputs#>'{series,sleep_duration}' else '[]'::jsonb end)
                              with ordinality t(p, o)
              where jsonb_typeof(t.p) = 'array' and t.p->>0 = to_char(r.d, 'YYYY-MM-DD')
              order by t.o limit 1) first_point on true) v
) f
{% endmacro %}
