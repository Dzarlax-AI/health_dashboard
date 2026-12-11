{% macro energy_verdict_bands_v2(history) %}
-- Verdict bands, formula 2 (science audit D-14, load #11), for Energy formula revision 6.
-- The sample is the MORNING CAPACITY of each earlier day (the bank after the night, before the
-- day's drain), the same quantity the verdict is judged on, so the verdict no longer drifts with
-- the time of day. Formula 1 compared the current bank with a distribution of end-of-day
-- snapshots: morning banks almost always cleared p80 and evening banks fell below p50 on half
-- of the days. The morning capacity of a snapshot does not depend on when it was taken, so real
-- intraday and synthetic end-of-day snapshots of a day give the same sample; the latest one is
-- kept. The evaluated day itself is excluded (day < through_day). A held night
-- (missing_sleep_input) and imputed rows are not measurements and stay out.
samples as (
  select d.profile, d.capture_id, s.sample, h.day,
         least(100.0, greatest(0.0, coalesce((h.components->>'morning_capacity')::float8,
                                             (h.bank + h.drain_delta)::float8))) as bank,
         row_number() over (partition by d.profile,d.capture_id,s.sample,h.day
           order by h.ts_bucket desc,h.computed_at desc,h.formula_version desc,h.bank desc) as rn
  from decisions d cross join (values ('latest'),('compatible')) s(sample)
  join {{ history }} h using(profile,capture_id)
  where h.day::text >= (d.through_day-180)::text and h.day::text < d.through_day::text
    and not ('imputed_sleep'=any(h.flags)) and not ('missing_sleep_input'=any(h.flags)) and not ('imputed_activity'=any(h.flags))
    and not ('bootstrap_tail'=any(h.flags))
    and (h.formula_version=d.formula_version or
         -- Revision 6 raises the morning capacity slightly (no stage factor) and rescales the
         -- drain; revision 5 morning capacities are the warm-up sample until 30 revision-6 days
         -- exist. A held night is excluded above in both.
         (s.sample='compatible' and d.formula_version=6 and h.formula_version=5))
    and ((d.alpha_effective=0.08 and d.beta_effective=0) or
         d.settings_changed is null or h.computed_at>=d.settings_changed)
), {{ energy_calibrated_bands_v2() }}
{% endmacro %}
