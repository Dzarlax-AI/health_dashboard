{% macro day_conclusion_revision_v1(today, hours, published, now_hour) %}
-- What changed since the conclusion a person was last given today, rule 1.
--  * today: the day_conclusion rows of today. hours: today's local_hour, load, bank.
--  * published: at most one row, the last published conclusion of today.
-- change:
--   first      nothing was published today;
--   moved      the day went on (more hours, more movement, another part of day);
--   refined    data about time the conclusion had already covered changed, and with
--              them it would have been another one;
--   confirmed  such data changed a reason this conclusion names; it is the same.
-- cause names those data. A change that alters neither the conclusion nor a reason
-- has no change (NULL). past_hour is the last finished hour the conclusion used:
-- its load and energy are compared later, the running hour is still growing.
with now_row as (
    select * from {{ today }} t where t.local_hour <= {{ now_hour }} and t.has_data order by t.local_hour desc limit 1
), anchored as (
    select n.*, p.local_hour as past_hour, p.load::float8 as past_load, p.bank::float8 as past_bank
    from now_row n left join lateral (
        select h.local_hour, h.load, h.bank from {{ hours }} h where h.local_hour < {{ now_hour }} order by h.local_hour desc limit 1
    ) p on true
), compared as (
    select a.*, p.kind as previous_kind, p.reasons as previous_reasons, r.kind as replayed_kind,
           case
               when p.kind is null then null
               when p.score is null and p.sleep is null and (a.score is not null or a.sleep is not null) then 'night_arrived'
               when p.night_partial and not a.night_partial or p.score is null and a.score is not null
                    or p.sleep is null and a.sleep is not null then 'night_completed'
               when case when a.illness in ('high','moderate') then a.illness end is distinct from case when p.illness in ('high','moderate') then p.illness end
                    or p.score is not null and a.score is null or p.sleep is not null and a.sleep is null -- a value was withdrawn
                    or abs(a.score - p.score) >= 1 or abs(a.sleep - p.sleep) >= 0.25 then 'night_changed'
           end as night_cause,
           case when p.kind is not null and (abs(q.load - p.past_load) >= 10 or abs(q.bank - p.past_bank) >= 5
                    or p.past_load is not null and q.load is null or p.past_bank is not null and q.bank is null) then 'activity_changed' end as activity_cause
    from anchored a
    left join {{ published }} p on true
    left join {{ today }} r on r.local_hour = p.local_hour
    left join {{ hours }} q on q.local_hour = p.past_hour
), caused as (
    -- With both changed, the one the conclusion speaks of.
    select c.*, case when c.kind in ('enough','recover','low','quiet') then coalesce(c.activity_cause, c.night_cause)
                     else coalesce(c.night_cause, c.activity_cause) end as cause
    from compared c
), named as (
    select c.*, case when c.cause = 'activity_changed' then array['load_full','load_high','energy_low']
                     else array['illness','illness_mild','recovery_low','recovery_high','night_short','sleep_debt','night_long'] end as family,
           case when c.cause = 'activity_changed' then c.kind in ('enough','recover','recover_sleep','low')
                else c.kind in ('pause','unwell','easy','bed','recover_sleep','catch_up','room') end as names_it
    from caused c
)
select n.*,
       case
           when n.previous_kind is null then 'first'
           when n.kind <> n.previous_kind and n.cause is not null and n.replayed_kind <> n.previous_kind then 'refined'
           when n.kind <> n.previous_kind then 'moved'
           when n.cause is not null and n.names_it
                and (select coalesce(array_agg(x order by x),'{}') from unnest(n.reasons) x where x = any(n.family))
                    <> (select coalesce(array_agg(x order by x),'{}') from unnest(n.previous_reasons) x where x = any(n.family)) then 'confirmed'
       end as change
from named n
{% endmacro %}
