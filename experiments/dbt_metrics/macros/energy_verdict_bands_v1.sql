{% macro energy_verdict_bands_v1(history) %}
samples as (
  select d.profile, d.capture_id, s.sample, h.day,
         least(100, greatest(0,h.bank)) as bank,
         row_number() over (partition by d.profile,d.capture_id,s.sample,h.day
           order by h.ts_bucket desc,h.computed_at desc,h.formula_version desc,h.bank desc) as rn
  from decisions d cross join (values ('latest'),('compatible')) s(sample)
  join {{ history }} h using(profile,capture_id)
  where h.day::text between (d.through_day-180)::text and d.through_day::text
    and not ('imputed_sleep'=any(h.flags)) and not ('missing_sleep_input'=any(h.flags)) and not ('imputed_activity'=any(h.flags))
    and not ('bootstrap_tail'=any(h.flags))
    and (h.formula_version=d.formula_version or
         (s.sample='compatible' and d.formula_version=2 and h.formula_version=1
            and not d.stress_enabled and d.alpha_effective=0.08 and d.beta_effective=0) or
         -- v4 changes only structural-zero awake nights, not drain coefficients,
         -- so v3 stays compatible under any settings; the settings_changed
         -- guard below still drops snapshots from before a settings change.
         (s.sample='compatible' and d.formula_version=4 and h.formula_version=3) or
         -- v5 keeps the 0-100 scale and the drain terms. Against v4 it changes the
         -- duration denominator (8 h -> the day's need, default 7 h: a 7-8 h night
         -- restores slightly more), drops the efficiency factor for unrecorded awake
         -- (numerically the v4 structural zero) and holds missing nights (those rows
         -- carry missing_sleep_input and are excluded above). The compatible sample
         -- is only the warm-up until 30 v5 days exist; the older, slightly lower
         -- distribution makes the personal thresholds marginally conservative, which
         -- is better than falling back to the fixed default bands. v3 is accepted
         -- through v4 (same chain).
         (s.sample='compatible' and d.formula_version=5 and h.formula_version in (3,4)))
    and ((d.alpha_effective=0.08 and d.beta_effective=0) or
         d.settings_changed is null or h.computed_at>=d.settings_changed)
), {{ energy_calibrated_bands_v1() }}
{% endmacro %}
