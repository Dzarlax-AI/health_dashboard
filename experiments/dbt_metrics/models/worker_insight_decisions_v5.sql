{{ config(enabled=var('hdbt_decision_worker', false), alias='hdbt_w_insight_v5', materialized='table') }}

-- insight_day/5: identical to /4 (worker_insight_decisions_v4.sql) except for
-- the source of resting_hr and hrv (science audit stage 4, S4-1): the receipt
-- series are night values, one per wake date (night heart rate and night SDNN
-- medians of the readiness night series). The night of the receipt day before
-- the noon commitment is provisional (inputs.provisional): its tile has state
-- "partial" with state_reason "provisional_night" and the findings read the last
-- committed night (insight_monitor_v1, insight_candidates_v1). A committed
-- night is judged like any tile; with no night today the tile shows the latest
-- night value with its date. Every other key behaves as in /4.
-- The receipt's stored result is {"authority":"dbt"}; the worker checks the
-- integrity of this result (tenant_aggregate_worker.py, INSIGHT_INTEGRITY)
-- instead of comparing it with a reference. Numbers stay numbers; the texts are
-- chosen from keys by Go.
with receipts as (
    select * from {{ ref('insight_receipts_v1') }} where formula_version = 5
), tiles as (
    select * from {{ ref('insight_monitor_v1') }} where age = 0 and shown
), ranked as (
    select * from {{ ref('insight_ranked_v1') }}
), series as (
    select * from {{ ref('insight_series_v1') }}
), num as (
    select r.input_hash, t.key, t.ord,
           jsonb_build_object(
               'key', t.key,
               'value', case when t.shown_value is not null then to_jsonb(round(t.shown_value::numeric, t.decimals)) end,
               'unit', t.unit,
               'usual_low', case when t.usual_low is not null
                    then to_jsonb(round((case when t.deviation then t.usual_low - t.median else t.usual_low end)::numeric, t.decimals)) end,
               'usual_high', case when t.usual_high is not null
                    then to_jsonb(round((case when t.deviation then t.usual_high - t.median else t.usual_high end)::numeric, t.decimals)) end,
               'state', t.state,
               'state_reason', t.state_reason,
               'as_of', t.as_of,
               'explanation_key', t.explanation_key) as tile
    from receipts r join tiles t using (input_hash)
), monitor as (
    select input_hash, jsonb_agg(tile order by ord) as monitor from num group by input_hash
), cards as (
    select input_hash,
           jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
               'finding_key', finding_key, 'kind', kind, 'direction', direction,
               'metrics', to_jsonb(metrics), 'novelty', novelty, 'rank', rank, 'action', action,
               'safety', case when safety then true end,
               'text_key', 'insight.' || finding_key
                           || case when kind = 'trend_positive' or novelty = 'new' then '.full' else '.short' end,
               'values', vals, 'norm', norm, 'explanation_key', explanation_key)) order by rank) as findings
    from ranked where status = 'card' group by input_hash
), chronic as (
    select input_hash,
           jsonb_agg(jsonb_build_object('finding_key', finding_key, 'kind', kind, 'direction', direction,
                                        'metrics', to_jsonb(metrics), 'novelty', novelty, 'streak', streak)
                     order by score desc, finding_key) as lines
    from ranked where status = 'line' group by input_hash
), dropped_out as (
    select input_hash,
           jsonb_agg(jsonb_build_object('finding_key', finding_key, 'kind', kind, 'direction', direction)
                     order by score desc, finding_key) as omitted
    from ranked where status = 'omitted' group by input_hash
), tile_domains as (
    select input_hash, domain,
           bool_or(state in ('above', 'below')) as deviates, bool_or(state = 'insufficient') as insufficient
    from tiles group by input_hash, domain
), finding_domains as (
    select input_hash, domain,
           (array_agg(finding_key order by rank) filter (where status = 'card'))[1] as card_key,
           (array_agg(finding_key order by score desc, finding_key) filter (where status in ('line', 'omitted')))[1] as other_key
    from ranked group by input_hash, domain
), domain_states as (
    select r.input_hash, d.key,
           case when d.key = 'energy' then case when jsonb_typeof(r.inputs->'energy') = 'object' then 'usual' else 'insufficient' end
                when fd.card_key is not null then 'shown'
                when fd.other_key is not null then 'omitted'
                when coalesce(td.deviates, false) then 'deviation'
                when coalesce(td.insufficient, false) then 'insufficient'
                else 'usual' end as state,
           case when d.key = 'energy' then null else coalesce(fd.card_key, fd.other_key) end as finding_key
    from receipts r
    cross join (values (1, 'recovery'), (2, 'sleep'), (3, 'energy')) d(ord, key)
    left join tile_domains td on td.input_hash = r.input_hash and td.domain = d.key
    left join finding_domains fd on fd.input_hash = r.input_hash and fd.domain = d.key
), domains as (
    select input_hash,
           jsonb_agg(jsonb_strip_nulls(jsonb_build_object('key', key, 'state', state, 'finding_key', finding_key))
                     order by case key when 'recovery' then 1 when 'sleep' then 2 else 3 end) as domains,
           bool_and(state = 'usual') as all_usual
    from domain_states group by input_hash
), verdict_inputs as (
    select r.input_hash,
           coalesce(r.inputs->>'mode', 'unknown') as mode,
           exists (select from series s where s.input_hash = r.input_hash and s.key = 'sleep_duration' and s.day = r.d and s.usable) as night,
           -- watch freshness is separate from the night series: a night with too little HR/HRV coverage has no
           -- point, but a fresh daily RHR/HRV (inputs.pulse_today) says the watch is not silent
           (exists (select from series s where s.input_hash = r.input_hash and s.key in ('resting_hr', 'hrv') and s.day = r.d)
            or coalesce(r.inputs->>'pulse_today' = 'true', false)) as pulse,
           (select c.finding_key from ranked c where c.input_hash = r.input_hash and c.status = 'card' and c.rank = 1
              and c.kind <> 'trend_positive') as reason_finding,
           (select c.action from ranked c where c.input_hash = r.input_hash and c.status = 'card' and c.rank = 1
              and c.kind <> 'trend_positive') as reason_action
    from receipts r
), verdicts as (
    select r.input_hash,
           jsonb_strip_nulls(jsonb_build_object(
               'state', case when not v.pulse then 'stale_watch' when not v.night then 'waiting_sleep' else 'ready' end,
               'mode', v.mode,
               'title_keys', case when v.mode in ('push_hard', 'moderate', 'active_recovery', 'rest')
                                  then jsonb_build_object('morning', 'verdict.' || v.mode || '.morning',
                                                          'day', 'verdict.' || v.mode || '.day',
                                                          'evening', 'verdict.' || v.mode || '.evening') end,
               'reason_finding_id', case when v.night then v.reason_finding end,
               'reason_key', case when not v.night then 'verdict.reason.no_night'
                                  when v.reason_finding is not null then 'verdict.reason.' || v.reason_finding
                                  when dm.all_usual then 'verdict.reason.all_usual'
                                  else 'verdict.reason.mode_only' end,
               'action_id', case when v.night and v.reason_finding is not null then v.reason_action
                                 else coalesce(r.policy->'mode_actions'->>v.mode, 'none') end))
           || jsonb_build_object('readiness_echo',
                case when jsonb_typeof(r.inputs->'readiness') = 'number' then r.inputs->'readiness' else 'null'::jsonb end) as verdict
    from receipts r join verdict_inputs v using (input_hash) join domains dm using (input_hash)
), evening as (
    select r.input_hash,
           case when r.wake_n >= 0 and r.wake_n < 1440 and r.need_n between 3 and 14  -- plausible inputs only
                then jsonb_build_object(
                    'wake_min', round(r.wake_n::numeric),
                    'bedtime_min', ((floor((r.wake_n - r.need_n * 60
                                            - (r.policy->'evening'->>'buffer_min')::float8)
                                           / (r.policy->'evening'->>'round_min')::float8 + 0.5)
                                     * (r.policy->'evening'->>'round_min')::float8)::int % 1440 + 1440) % 1440,
                    'sleep_need_h', to_jsonb(r.need_n),
                    'basis', to_jsonb(r.need_basis)) end as evening
    from receipts r
), pres_in as (
    select r.input_hash, r.inputs, r.d, r.policy, r.wake_n, r.need_n,
           vd.verdict->>'mode' as mode, vd.verdict->>'action_id' as action_id,
           (ev.evening->>'bedtime_min')::int as evening_bedtime
    from receipts r join verdicts vd using (input_hash) join evening ev using (input_hash)
), pres as (
    {{ insight_presentation_v1('pres_in') }}
)
select 'insight_day'::text as metric, r.decision_key, r.input_hash, 5 as formula_version,
       jsonb_build_object(
           'schema', 'insight_day/5',
           'policy_rev', r.inputs->'policy_rev',
           'verdict', vd.verdict,
           'monitor', mo.monitor,
           'findings', coalesce(c.findings, '[]'::jsonb),
           'lines', coalesce(ch.lines, '[]'::jsonb),
           'omitted', coalesce(o.omitted, '[]'::jsonb),
           'domains', dm.domains,
           'all_usual', dm.all_usual,
           'evening', ev.evening,
           'sleep_need', jsonb_build_object(
               'hours', to_jsonb(r.need_n), 'basis', r.need_basis, 'n', r.need_n_nights,
               'window', jsonb_build_object('from', r.window_from, 'to', r.window_to)),
           'typical_wake_min', to_jsonb(case when abs(r.wake_n) < 1e9 then round(r.wake_n::numeric)::int end),
           'presentation', pr.presentation) as result
from receipts r
join verdicts vd using (input_hash)
join monitor mo using (input_hash)
join domains dm using (input_hash)
join evening ev using (input_hash)
join pres pr using (input_hash)
left join cards c using (input_hash)
left join chronic ch using (input_hash)
left join dropped_out o using (input_hash)
