-- The morning action stays anchored to capacity even when HRV is absent.
with cases(capture_id,hrv_z,morning_capacity,flags,confidence,expected) as (
    values ('low HRV',-2::float8,95,'{}'::text[],'','moderate'),
           ('missing HRV',null,95,'{}','','moderate'),
           ('low capacity',null,40,'{}','','rest'),
           ('debt',null,95,'{recovery_debt}','','active_recovery'),
           ('illness',null,95,'{}','high','rest'),
           ('signature',null,95,'{illness_signature}','','rest')
), inputs as (
    select c.*, ''::text as profile, ''::text as mode, 0 as latest_days,
           0 as compatible_days, 0 as used_days, ''::text as pattern,
           array[40,70,90]::float8[] as thresholds
    from cases c
), actions as ({{ energy_morning_guidance('inputs') }})
select capture_id from cases full join actions using(capture_id)
group by capture_id
having count(*)<>1 or bool_or(expected is distinct from verdict)
