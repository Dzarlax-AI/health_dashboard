{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- Finding candidates of insight_day/1 (design section 4.2): illness_like,
-- recovery_strain, single-metric signals, sleep_debt_3n, positive trends and
-- the week shifts of breathing and wrist temperature (the former Go alerts:
-- policy week_shift).
-- Steps and energy produce no findings in v1. Novelty and ranking come later.
-- insight_day/4: a partial value (partial_today keys on the receipt day) never
-- feeds a finding. The tiles here are the judged rows (for those keys the last
-- complete day, see insight_monitor_v1) and the series leave that value out.
-- insight_day/5: only while the receipt lists the key as provisional (the night
-- of the day is not committed yet); a committed night is read like any value.
with receipts as (
    select * from {{ ref('insight_receipts_v1') }}
), tiles as (
    select * from {{ ref('insight_monitor_v1') }} where judged
), series as (
    select s.* from {{ ref('insight_series_v1') }} s
    join receipts r using (input_hash)
    where not (r.formula_version >= 4 and s.day = r.d
               and exists (select from jsonb_array_elements(r.policy->'monitor') m
                           where m->>'key' = s.key and (m->>'partial_today')::boolean is true
                             and (r.formula_version = 4
                                  or coalesce(jsonb_typeof(r.inputs->'provisional') = 'array'
                                              and (r.inputs->'provisional') ? s.key, false))))
), adverse_categories as (
    select input_hash, age, count(distinct category) as n, array_agg(distinct category order by category) as cats,
           array_agg(key order by ord) as keys
    from tiles where adverse and category is not null group by input_hash, age
), illness as (
    select r.input_hash, c0.cats, c0.keys
    from receipts r
    join adverse_categories c0 on c0.input_hash = r.input_hash and c0.age = 0
    join adverse_categories c1 on c1.input_hash = r.input_hash and c1.age = 1
    where c0.n >= (r.policy->'illness_like'->>'min_categories')::int
      and c1.n >= (r.policy->'illness_like'->>'min_categories')::int
), strain as (
    select r.input_hash, array_agg(t.key order by t.ord) as keys
    from receipts r
    join tiles t on t.input_hash = r.input_hash and t.age = 0 and t.adverse
     and t.key in (select jsonb_array_elements_text(r.policy->'recovery_strain'->'keys'))
    where not exists (select from illness i where i.input_hash = r.input_hash)
    group by r.input_hash, r.policy
    having count(*) = jsonb_array_length(r.policy->'recovery_strain'->'keys')
), illness_finding(input_hash, finding_key, kind, direction, metrics, safety, severity, action, vals, norm, explanation_key, domain) as (
    select r.input_hash, 'illness_like'::text, 'combined'::text, 'mixed'::text,
           i.keys, true,
           (r.policy->'illness_like'->>'severity')::float8,
           r.policy->'illness_like'->>'action',
           jsonb_build_object('categories', to_jsonb(i.cats)),
           '{}'::jsonb, null::text, 'recovery'::text
    from receipts r join illness i using (input_hash)
), strain_finding(input_hash, finding_key, kind, direction, metrics, safety, severity, action, vals, norm, explanation_key, domain) as (
    select r.input_hash, 'recovery_strain'::text, 'combined'::text, 'mixed'::text,
           s.keys, false, (r.policy->'recovery_strain'->>'severity')::float8,
           r.policy->'recovery_strain'->>'action', '{}'::jsonb, '{}'::jsonb, null::text, 'recovery'::text
    from receipts r join strain s using (input_hash)
), signal_finding(input_hash, finding_key, kind, direction, metrics, safety, severity, action, vals, norm, explanation_key, domain) as (
    select r.input_hash, t0.key || '_' || t0.adverse_dir, 'signal'::text, t0.adverse_dir,
           array[t0.key], false,
           (r.policy->'signal'->>'severity')::float8
             + least((r.policy->'signal'->>'z_bonus_cap')::float8,
                     (r.policy->'signal'->>'z_weight')::float8 * t0.z_abs),
           r.policy->'signal'->>'action',
           jsonb_build_object('value', round((t0.v)::numeric, t0.decimals), 'days', 2),
           jsonb_build_object('median', round(t0.median::numeric, t0.decimals),
                              'usual_low', round(t0.usual_low::numeric, t0.decimals),
                              'usual_high', round(t0.usual_high::numeric, t0.decimals)),
           t0.explanation_key, t0.domain
    from receipts r
    join tiles t0 on t0.input_hash = r.input_hash and t0.age = 0 and t0.adverse and t0.signal
    join tiles t1 on t1.input_hash = r.input_hash and t1.age = 1 and t1.key = t0.key and t1.adverse
    where not exists (select from illness i where i.input_hash = r.input_hash)
      and not exists (select from strain s where s.input_hash = r.input_hash and t0.key = any (s.keys))
), sleep_finding(input_hash, finding_key, kind, direction, metrics, safety, severity, action, vals, norm, explanation_key, domain) as (
    select r.input_hash, 'sleep_debt_3n'::text, 'multiday'::text, 'below'::text,
           array['sleep_duration'], false,
           (r.policy->'sleep_debt'->>'severity')::float8
             + least((r.policy->'sleep_debt'->>'bonus_cap')::float8,
                     floor((-x.total_min - (r.policy->'sleep_debt'->>'total_min')::numeric)
                           / (r.policy->'sleep_debt'->>'step_min')::float8)),
           r.policy->'sleep_debt'->>'action',
           jsonb_build_object('total_min', round(x.total_min)),
           jsonb_build_object('median_h', round(t0.median::numeric, 1)),
           t0.explanation_key, 'sleep'::text
    from receipts r
    join tiles t0 on t0.input_hash = r.input_hash and t0.age = 0 and t0.key = 'sleep_duration'
    cross join lateral (
        -- numeric at 0.1-minute precision: float8 sums such as -119.99999999999989
        -- would otherwise reject an exact 120-minute debt.
        select count(*) as nights, round((sum(s.value::numeric - t0.median::numeric) * 60), 1) as total_min,
               count(*) filter (where s.value < t0.median) as short_nights
        from series s
        where s.input_hash = r.input_hash and s.key = 'sleep_duration' and s.usable
          and s.day between r.d - ((r.policy->'sleep_debt'->>'nights')::int - 1) and r.d
    ) x
    where t0.sample_count >= (r.policy->>'sleep_min_nights')::int
      and x.nights = (r.policy->'sleep_debt'->>'nights')::int
      and x.total_min <= -(r.policy->'sleep_debt'->>'total_min')::numeric
      and x.short_nights >= (r.policy->'sleep_debt'->>'min_short_nights')::int
), trend_days as (
    select r.input_hash, r.d, r.policy, m.cfg->>'key' as key, m.cfg, g.t
    from receipts r
    cross join lateral jsonb_array_elements(r.policy->'trend'->'metrics') m(cfg)
    cross join lateral generate_series(0, (r.policy->'trend'->>'persist_days')::int - 1) g(t)
), trend_recent as (
    select td.input_hash, td.key, td.t, count(s.value) as n_recent,
           percentile_cont(0.5) within group (order by s.value) as median_recent
    from trend_days td
    left join series s on s.input_hash = td.input_hash and s.key = td.key and s.usable
     and s.day between td.d - td.t - ((td.policy->'trend'->>'recent_days')::int - 1) and td.d - td.t
    group by td.input_hash, td.key, td.t
), samples as (
    select td.input_hash, td.t as age, td.key, s.value
    from trend_days td
    join series s on s.input_hash = td.input_hash and s.key = td.key and s.usable
     and s.day between td.d - td.t - ((td.policy->'trend'->>'recent_days')::int + (td.policy->'trend'->>'baseline_days')::int - 1)
                   and td.d - td.t - (td.policy->'trend'->>'recent_days')::int
), trend_baseline as (
    {{ insight_baseline_stats() }}
), trend_checked as (
    select td.input_hash, td.policy, td.key, td.cfg, td.t, tr.n_recent, tr.median_recent,
           tb.sample_count as n_baseline, tb.median as median_baseline,
           coalesce(tr.n_recent >= (td.policy->'trend'->>'min_recent')::int
                    and tb.sample_count >= (td.policy->'trend'->>'min_baseline')::int
                    and (case when td.cfg->>'good' = 'above' then tr.median_recent - tb.median
                              else tb.median - tr.median_recent end)
                        >= greatest((td.policy->'trend'->>'sd_factor')::float8 * tb.sd,
                                    (td.cfg->>'min_delta')::float8), false) as holds
    from trend_days td
    join trend_recent tr using (input_hash, key, t)
    left join trend_baseline tb on tb.input_hash = td.input_hash and tb.key = td.key and tb.age = td.t
), trend_finding(input_hash, finding_key, kind, direction, metrics, safety, severity, action, vals, norm, explanation_key, domain) as (
    select r.input_hash, c.cfg->>'finding_key', 'trend_positive'::text, c.cfg->>'good',
           array[c.key], false, (r.policy->'trend'->>'severity')::float8, 'none'::text,
           jsonb_build_object('now', round(c0.median_recent::numeric, 1), 'before', round(c0.median_baseline::numeric, 1)),
           '{}'::jsonb, c.cfg->>'explanation_key', 'recovery'::text
    from receipts r
    cross join lateral jsonb_array_elements(r.policy->'trend'->'metrics') c0m(cfg)
    cross join lateral (select c0m.cfg, c0m.cfg->>'key' as key) c
    join trend_checked c0 on c0.input_hash = r.input_hash and c0.key = c.key and c0.t = 0
    where (select count(*) filter (where k.holds) from trend_checked k
           where k.input_hash = r.input_hash and k.key = c.key)
              = (r.policy->'trend'->>'persist_days')::int
      and coalesce(r.inputs->>'mode', '') not in (select jsonb_array_elements_text(r.policy->'trend'->'suppress_modes'))
      and not (r.readiness_n is not null
               and r.readiness_n < (r.policy->'trend'->>'min_readiness')::float8)
      and not exists (select from tiles t where t.input_hash = r.input_hash and t.age = 0 and t.adverse
                        and t.key in (select m->>'key' from jsonb_array_elements(r.policy->'trend'->'metrics') m))
      and not exists (select from {{ ref('insight_shown_v1') }} sh
                      where sh.input_hash = r.input_hash and sh.kind = 'trend_positive'
                        and sh.day >= r.d - ((r.policy->'trend'->>'cooldown_days')::int - 1))
), week_checked as (
    select r.input_hash, r.policy, w.cfg, w.cfg->>'key' as key,
           count(s.value) filter (where s.day >= r.d - ((r.policy->'week_shift'->>'recent_days')::int - 1)) as n_recent,
           avg(s.value) filter (where s.day >= r.d - ((r.policy->'week_shift'->>'recent_days')::int - 1)) as mean_recent,
           count(s.value) filter (where s.day < r.d - ((r.policy->'week_shift'->>'recent_days')::int - 1)) as n_base,
           avg(s.value) filter (where s.day < r.d - ((r.policy->'week_shift'->>'recent_days')::int - 1)) as mean_base,
           stddev_pop(s.value) filter (where s.day < r.d - ((r.policy->'week_shift'->>'recent_days')::int - 1)) as sd_base
    from receipts r
    cross join lateral jsonb_array_elements(r.policy->'week_shift'->'metrics') w(cfg)
    left join series s on s.input_hash = r.input_hash and s.key = w.cfg->>'key' and s.usable and s.value > 0
     and s.day between r.d - ((r.policy->'week_shift'->>'recent_days')::int
                              + (r.policy->'week_shift'->>'baseline_days')::int - 1) and r.d
    group by r.input_hash, r.policy, w.cfg
), week_finding(input_hash, finding_key, kind, direction, metrics, safety, severity, action, vals, norm, explanation_key, domain) as (
    select c.input_hash, c.cfg->>'finding_key', 'multiday'::text,
           case when c.mean_recent > c.mean_base then 'above' else 'below' end,
           array[c.key], false,
           (c.policy->'week_shift'->>'severity')::float8, c.policy->'week_shift'->>'action',
           jsonb_build_object('now', round(c.mean_recent::numeric, (c.cfg->>'decimals')::int),
                              'before', round(c.mean_base::numeric, (c.cfg->>'decimals')::int)),
           jsonb_build_object('sd', round(c.sd_base::numeric, (c.cfg->>'decimals')::int + 1)),
           null::text, c.cfg->>'domain'
    from week_checked c
    where c.n_recent >= (c.policy->'week_shift'->>'min_recent')::int
      and c.n_base >= (c.policy->'week_shift'->>'min_baseline')::int
      and c.n_recent + c.n_base >= (c.policy->'week_shift'->>'min_total')::int
      and c.sd_base > 0
      and abs(c.mean_recent - c.mean_base) > (c.policy->'week_shift'->>'sd_factor')::float8 * c.sd_base
)
select * from illness_finding
union all select * from strain_finding
union all select * from signal_finding
union all select * from sleep_finding
union all select * from trend_finding
union all select * from week_finding
