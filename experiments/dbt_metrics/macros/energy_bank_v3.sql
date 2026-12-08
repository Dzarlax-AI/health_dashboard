{% macro energy_bank_v3(runs, days) %}
-- EnergyBank v2, formula revision 5 (science audit, plan 2.5/2.6/2.10):
--  * the duration term is min(1, sleep_total / need), need = the day's `sleep_need`
--    (the user's manual sleep goal effective on that date) else 7 h, not 8 h;
--  * awake time that was not recorded is unknown unless it is a structural zero
--    (the hourly cache drops zero-quantity sleep_awake rows, so a missing awake row
--    whose deep+rem+core add up to sleep_total within 2% is a recorded 0, the same
--    rule as rev. 4 and ok_awake_structural_zero). When the stages do not add up,
--    the efficiency factor is dropped for that night (the other multiplicative
--    factors stay, nothing is imputed) and the row carries the flag
--    `efficiency_unknown`;
--  * a coarse night (total known, no deep or rem) uses the duration factor alone
--    (sleep_input_status 'duration_only', flag `duration_only`);
--  * a night whose `sleep_total` is outside the plausible 3.0-14 h range (the bounds of
--    `completed_night_duration_assessment_v1`, e.g. a 1.25 h partial capture) has no usable
--    sleep input, exactly like a missing night: it is neither a real short night nor a
--    zero-quality night, and its need-based duration must not drive the bank down;
--  * a night without usable sleep input is not imputed from a 7-day average or a
--    median and does not count as a zero-quality night: that step holds the bank
--    (no restore, no drain applied), and the target day carries the flag
--    `missing_sleep_input` so readers show the last value with its date.
-- Each capture freezes the effective daily
-- inputs and coefficient settings of one computation. Later corrections have
-- their own capture and cannot rewrite an observed intraday bucket.
with recursive calendar as (
    select c.*, n as i, c.target_day - (20 - n) as day
    from {{ runs }} c
    cross join generate_series(0,20) n
), raw as (
    select c.*, d.sleep_total, d.active_kcal, d.hr_load, d.stress_flags,
           case when usable.ok and d.deep is not null and d.rem is not null then
                least(1.0, d.sleep_total/need.hours)
                * coalesce(d.sleep_total/(d.sleep_total+d.awake_eff), 1.0)
                * greatest(0.5, 1.0 - greatest(0.0,0.15-d.deep/d.sleep_total)
                                     - greatest(0.0,0.20-d.rem/d.sleep_total))
                when usable.ok then least(1.0, d.sleep_total/need.hours)
           end as sq,
           usable.ok and d.deep is not null and d.rem is not null and d.awake_eff is null as efficiency_unknown,
           usable.ok and (d.deep is null or d.rem is null) as duration_only,
           need.hours as sleep_need_h,
           case when d.active_kcal >= 0 then
                case when d.active_kcal > 0 and d.active_kcal < 'Infinity'::float8
                           and c.alpha*c.factor > 0 and c.alpha*c.factor < 'Infinity'::float8
                     then d.active_kcal*(c.alpha*c.factor) else 0.0 end
                + case when c.stress_enabled and c.beta > 0 and c.beta < 'Infinity'::float8
                            and d.hr_load > 0 and d.hr_load < 'Infinity'::float8
                       then d.hr_load*c.beta else 0.0 end
           end as drain
    from calendar c left join (
        -- Missing awake is a structural zero only when the stages account for the
        -- night (ok_awake_structural_zero: staged>0 and |staged-total|/total <= 2%);
        -- otherwise it stays unknown.
        select x.*, case when x.awake is not null then x.awake
                         when coalesce(x.deep,0)+coalesce(x.rem,0)+coalesce(x.core,0) > 0
                              and x.sleep_total > 0
                              and abs(coalesce(x.deep,0)+coalesce(x.rem,0)+coalesce(x.core,0)-x.sleep_total)
                                  /x.sleep_total <= 0.020000001 then 0.0 end as awake_eff
        from {{ days }} x
    ) d using (profile, capture_id, day)
    cross join lateral (
        -- Outside the plausible range the night counts as having no sleep input.
        select coalesce(d.sleep_total between {{ sleep_plausible_min_hours() }} and 14, false) as ok
    ) usable
    cross join lateral (
        -- A goal that is missing, not positive or not finite reads as no goal.
        select case when d.sleep_need > 0 and d.sleep_need < 'Infinity'::float8
                    then d.sleep_need else 7.0::float8 end as hours
    ) need
), filled as (
    -- effective_sq stays NULL for a night without usable sleep input: no average
    -- or median stands in for it. The activity fallback is unchanged.
    select d.*, d.sq as effective_sq,
           coalesce(d.drain,h.drain_fallback,0) as effective_drain
    from raw d
    cross join lateral (
        select case when count(p.drain) filter(where p.i >= d.i-7) >= 3
                    then avg(p.drain order by p.i) filter(where p.i >= d.i-7)
                    else percentile_cont(.5) within group(order by p.drain) end as drain_fallback
        from raw p where p.profile=d.profile and p.capture_id=d.capture_id and p.i<d.i
    ) h
    where d.i>=7
), steps(profile, capture_id, i, bank, restore, incoming, before_clamp) as (
    select profile,capture_id,6,50::float8,0::float8,50::float8,50::float8 from {{ runs }}
    union all
    select b.profile,b.capture_id,d.i,
           case when d.effective_sq is null then b.bank
                else greatest(-50.0,least(100.0,x.capacity-d.effective_drain)) end,
           case when d.effective_sq is null then 0::float8 else x.capacity-b.bank end,
           b.bank,
           case when d.effective_sq is null then b.bank else x.capacity-d.effective_drain end
    from steps b inner join filled d on b.profile=d.profile and b.capture_id=d.capture_id and d.i=b.i+1
    cross join lateral (select b.bank+(100.0-b.bank)*coalesce(d.effective_sq,0.0) as capacity) x
), coverage as (
    select profile,capture_id,
           count(*) filter(where sq is null or drain is null) as gap_count,
           20-coalesce(max(i) filter(where sq is not null and drain is not null),6) as trailing_gaps
    from filled group by profile,capture_id
), result as (
    select d.*,b.bank,b.restore,b.incoming,b.before_clamp,
           case when g.trailing_gaps>=5 or g.gap_count>7 then 'stale'
                when g.gap_count>=2 then 'estimated' else 'fresh' end as state,
           array_remove(array[case when d.sq is null then 'missing_sleep_input' end,
                              case when d.efficiency_unknown then 'efficiency_unknown' end,
                              case when d.duration_only then 'duration_only' end,
                              case when d.drain is null then 'imputed_activity' end],null)
               || coalesce(d.stress_flags,'{}'::text[]) as flags
    from filled d join steps b using (profile,capture_id,i)
    join coverage g using (profile,capture_id) where i=20
), rounded as (
    -- Go math.Round ties away from zero, including a signed balance.
    select *, (sign(bank)*floor(abs(bank)) + case when abs(bank)-floor(abs(bank))>=0.5 then sign(bank) else 0 end)::int as signed_bank
    from result
)
select profile,capture_id,target_day,snapshot_kind,state,flags,formula_version,
       case when sq is null then 'missing' when duration_only then 'duration_only' when efficiency_unknown then 'efficiency_unknown' else 'complete' end as sleep_input_status,
       alpha*factor as alpha_used,bank as unrounded_bank,signed_bank,
       greatest(0,signed_bank) as display_bank,
       case when state<>'stale' then greatest(0,signed_bank) end as visible_bank,
       case when state='stale' or effective_sq is null then 0 else
         (floor(effective_drain) + case when effective_drain-floor(effective_drain)>=0.5 then 1 else 0 end)::int end as drain_delta,
       case when state='stale' then 0 else
         (sign(restore)*(floor(abs(restore)) + case when abs(restore)-floor(abs(restore))>=0.5 then 1 else 0 end))::int end as restore_delta,
       case when state<>'stale' then jsonb_strip_nulls(jsonb_build_object(
           'sleep_quality', effective_sq, 'drain',effective_drain,'sleep_total_h',sleep_total,
           'sleep_need_h', case when sq is not null then sleep_need_h end,
           'efficiency_used', case when sq is not null then not (efficiency_unknown or duration_only) end,
           'active_kcal',active_kcal,'sustained_hr_load_z',hr_load)) end as components,
       case when snapshot_kind='retrospective_eod' and state='stale' then null
            when snapshot_kind='retrospective_eod' then array_append(flags,'backfilled')
            when state='stale' then array_append(flags,'energy_stale')
            else flags end as persisted_flags,
       effective_sq as effective_quality, restore as unrounded_restore, incoming, before_clamp
from rounded
{% endmacro %}
