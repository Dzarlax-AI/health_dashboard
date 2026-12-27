package health

var en = LangStrings{
	"admin_notify_daytime_title":   "Important daytime updates",
	"admin_notify_daytime_enabled": "Enable daytime messages",
	"admin_notify_daytime_hint":    "Off by default. Up to two proactive messages per day, at least one hour apart. Uses your time zone. Normal energy use does not trigger a message.",
	"admin_notify_daytime_start":   "From (hour)",
	"admin_notify_daytime_end":     "Until (hour)",
	"admin_notify_save_error":      "Settings were not saved. Check the daytime hours and try again.",
	"ai_block_energy_header":       "Energy",

	// Readiness
	"readiness_optimal": "Optimal",
	"readiness_fair":    "Fair",
	"readiness_low":     "Low",
	"tip_optimal":       "Great day for a challenging workout or important tasks.",
	"tip_fair":          "Some numbers are a bit off your usual. Moderate activity is a good choice.",
	"tip_low":           "Focus on recovery: hydrate, rest, and avoid intense exercise.",

	// Dashboard single-guidance contract.
	"dashboard_guidance_summary_push_hard":              "You have room for a challenging day.",
	"dashboard_guidance_summary_moderate":               "Keep today comfortably active.",
	"dashboard_guidance_summary_active_recovery":        "Choose gentle movement and recovery.",
	"dashboard_guidance_summary_rest":                   "Give recovery priority today.",
	"dashboard_guidance_reason_readiness_pending":       "Your recovery data is still arriving, so keep today to a normal effort without a hard workout.",
	"dashboard_guidance_reason_readiness_capped":        "Your recovery is held back by a limit: {cap}. Keep today to a normal effort without a hard workout.",
	"dashboard_guidance_cap_stress_headline":            "body under strain",
	"dashboard_guidance_cap_sleep_debt_headline":        "accumulated sleep debt",
	"dashboard_guidance_cap_illness_suspicion_high":     "signs of possible illness",
	"dashboard_guidance_cap_illness_suspicion_moderate": "a hint of possible illness",
	"dashboard_guidance_cap_generic":                    "another limit",
	"dashboard_guidance_reason_sleep_partial":           "Your sleep is recorded, but some details are missing, so keep today to a normal effort without a hard workout.",
	"dashboard_guidance_reason_sleep_missing":           "Last night's sleep hasn't arrived from your watch yet, so skip a hard workout today. Open the app on your phone to update your data.",
	"dashboard_guidance_reason_sleep_low":               "Your sleep record is still incomplete, so keep today to a normal effort without a hard workout.",

	// Per-section status labels (BriefingSection.Status) — surfaced via
	// EnrichLabels (internal/health/labels.go) so iOS / other consumers
	// don't maintain a parallel i18n table for the good/fair/low enum.
	"section_status_good": "Good",
	"section_status_fair": "Fair",
	"section_status_low":  "Low",

	// Section titles
	"sec_recovery": "Recovery",
	"sec_sleep":    "Sleep",
	"sec_activity": "Activity",
	"sec_cardio":   "Heart & breathing",

	// AI block headers — surfaced on /api/ai-briefing as the `header`
	// field of each entry in `sections[]` so iOS / other JSON consumers
	// don't maintain a parallel localization table. Per-block keys
	// rather than reusing `sec_*` because the briefing section names
	// (Sleep, Recovery) overlap with two of the four AI blocks but
	// not the other two (Yesterday, Plan for today) — keeping the
	// vocabularies independent avoids accidental drift when one of
	// the four AI block keys gets renamed.
	"ai_block_sleep_header":          "Sleep",
	"ai_block_yesterday_header":      "Yesterday",
	"ai_block_recovery_header":       "Recovery",
	"ai_block_recommendation_header": "Plan for today",

	// Detail labels
	"lbl_hrv":              "Heart rate variability (HRV)",
	"lbl_vs_avg":           "vs avg",
	"lbl_resting_hr":       "Resting HR",
	"lbl_hrv_night":        "Heart rate variability (HRV) in sleep",
	"lbl_resting_hr_night": "Heart rate in sleep",
	"lbl_duration":         "Duration",
	"lbl_deep_sleep":       "Deep sleep",
	"lbl_rem":              "REM sleep",
	"lbl_nap_badge":        "+%dm nap",
	"lbl_steps":            "Steps",
	"lbl_active_cal":       "Active calories",
	"lbl_exercise":         "Exercise",
	"lbl_blood_o2":         "Blood oxygen",
	"lbl_vo2":              "Cardio fitness (VO2 max)",
	"lbl_resp":             "Respiratory rate",

	// HRV detail notes
	"hrv_note_stable": "about the same as usual",
	"hrv_note_good":   "above your usual range — good sign",
	"hrv_note_low":    "lower than usual — you may be tired",

	// RHR detail notes
	"rhr_note_normal": "about the same as usual",
	"rhr_note_low":    "lower than usual — well rested",
	"rhr_note_high":   "higher than usual — may mean stress or incomplete recovery",

	// Recovery section summaries
	"rec_summary_good":              "You're well recovered. Your body's ready for activity.",
	"rec_summary_fair":              "Recovery is moderate. Keep today at a comfortable pace.",
	"rec_summary_low":               "Your body needs more rest. Take it easy if you can.",
	"rec_summary_fair_stress":       "HRV and resting heart rate look fine on their own, but other numbers point to built-up strain. Take it a bit easier today.",
	"rec_summary_fair_stress_night": "HRV and heart rate in sleep look fine on their own, but other numbers point to built-up strain. Take it a bit easier today.",

	// Sleep duration detail notes
	"sleep_dur_stable": "about the same as usual",
	"sleep_dur_more":   "more than usual — nice",
	"sleep_dur_less":   "less than you usually get",

	// Sleep deep detail notes
	"sleep_deep_good": "a good share of deep sleep",
	"sleep_deep_low":  "not much deep sleep, the kind that restores your body",

	// Sleep REM detail notes
	"sleep_rem_good": "a normal share of REM sleep",
	"sleep_rem_low":  "a small share of REM sleep",

	// Sleep regularity detail
	"lbl_sleep_regularity": "Bedtime consistency",
	"sleep_reg_regular":    "your bedtime is very regular — great for your energy",
	"sleep_reg_moderate":   "your bedtime varies a little — try to go to bed at the same time",
	"sleep_reg_irregular":  "your bedtime varies a lot — a steady schedule helps you feel rested",

	// Sleep section summaries (use fmt.Sprintf with one float64)
	"sleep_summary_good": "Averaging %s a night — you're sleeping well.",
	"sleep_summary_fair": "Averaging %s a night — decent, but there's room to improve.",
	"sleep_summary_low":  "Only %s a night on average. Try to get to bed earlier.",

	// Activity steps detail notes
	"steps_note_normal": "about the same as usual",
	"steps_note_good":   "more active than usual — keep it up",
	"steps_note_low":    "clearly fewer steps than usual",

	// Activity calories detail notes
	"cal_note_high":   "burning more than usual",
	"cal_note_low":    "lower than usual",
	"cal_note_normal": "about the same as usual",

	// Activity exercise detail notes
	"ex_note_good": "meeting the daily guideline",
	"ex_note_low":  "aim for 30 minutes of activity a day",

	// Activity section summaries (use fmt.Sprintf with one string)
	"act_summary_good": "Averaging %s steps a day — you're staying active.",
	"act_summary_fair": "Around %s steps a day — a bit below your usual pace.",
	"act_summary_low":  "Only %s steps recently. Try to move more today.",

	// Cardio SpO2 detail notes
	"spo2_note_good": "healthy range",
	"spo2_note_low":  "slightly low — worth monitoring",

	// Cardio VO2 detail notes
	"vo2_note_stable":  "stable cardio fitness",
	"vo2_note_good":    "improving — your fitness is trending up",
	"vo2_note_decline": "slight decline — stay consistent with cardio",

	// Cardio resp detail notes
	"resp_note_normal":  "normal range (12-20)",
	"resp_note_outside": "outside the usual range — keep an eye on how you feel",

	// Cardio section summaries
	"cardio_summary_good": "Heart and breathing numbers look healthy.",
	"cardio_summary_fair": "Some numbers are slightly off — keep an eye on them.",
	"cardio_summary_low":  "A few indicators need attention. Consider checking with a doctor.",

	// Metric value suffixes
	"unit_steps_day":  "%s/day",
	"unit_min_day":    "%s min/day",
	"unit_hrs_night":  "%s a night",
	"unit_ms":         "ms",
	"unit_bpm":        "bpm",
	"unit_steps":      "steps",
	"unit_kcal":       "kcal",
	"unit_min":        "min",
	"fmt_duration_hm": "%d h %d min",
	"fmt_duration_h":  "%d h",
	"fmt_duration_m":  "%d min",
	"unit_pct_total":  "%.0f%% of total",

	// Headline (cross-metric signal of the day)
	"headline_stress_title":                              "Your body is under strain",
	"headline_stress_detail":                             "Several numbers point the same way: %s. Take it lighter today.",
	"headline_part_rhr":                                  "resting heart rate %.0f bpm (%.0f above usual)",
	"headline_part_night_hr":                             "heart rate in sleep %.0f bpm (%.0f above usual)",
	"headline_part_hrv":                                  "heart rate variability (HRV) %.0f ms — lower than usual",
	"headline_part_sleep":                                "sleep %s",
	"headline_part_awake":                                "awake at night %s",
	"headline_sleep_debt_title":                          "Short on sleep",
	"headline_sleep_debt_detail":                         "Last night was %s, under 7 h. One short night is fine; try to get to bed earlier tonight.",
	"headline_stable_title":                              "Everything in range",
	"headline_stable_detail":                             "Your main numbers are close to your usual. Nothing to change.",
	"headline_dev_heart_rate_variability_above_baseline": "Heart rate variability (HRV) above your usual",
	"headline_dev_heart_rate_variability_below_baseline": "Heart rate variability (HRV) below your usual",
	"headline_dev_resting_heart_rate_above_baseline":     "Resting heart rate above your usual",
	"headline_dev_resting_heart_rate_below_baseline":     "Resting heart rate below your usual",
	"headline_dev_night_heart_rate_above_baseline":       "Heart rate in sleep above your usual",
	"headline_dev_night_heart_rate_below_baseline":       "Heart rate in sleep below your usual",
	"headline_dev_sleep_total_above_baseline":            "Slept more than usual",
	"headline_dev_sleep_total_below_baseline":            "Slept less than usual",
	"headline_dev_generic":                               "Something is different from your usual",
	"headline_dev_action_positive":                       "Nothing to change.",
	"headline_dev_action_info":                           "If you feel tired, ease off.",
	"headline_dev_action_warning":                        "Take it lighter today.",
	"headline_dev_detail":                                "Today %s, usually about %s.",

	// Energy Bank (action prescription)
	"energy_label":          "Energy",
	"energy_hourly_label":   "Last 72 hours",
	"energy_capacity_label": "Energy for today",
	"energy_current_label":  "Available now",
	"energy_drain_label":    "Used so far",
	"trend_vs_7d":           "vs 7d",
	"trend_vs_usual":        "vs usual",

	"energy_verdict_push_hard":         "Push hard",
	"energy_availability_preliminary":  "preliminary",
	"energy_verdict_moderate":          "Moderate day",
	"energy_verdict_active_recovery":   "Active recovery only",
	"energy_verdict_insufficient_data": "Insufficient data",
	"energy_reason_insufficient_data":  "Energy needs recent overnight data.",
	"energy_reason_readiness_only":     "Today’s readiness score is the basis for this advice.",
	"energy_verdict_rest":              "Rest day",

	"energy_reason_full_capacity": "Recovery looks good and you have enough energy for a harder session. If you feel tired, a normal pace is fine too.",
	"energy_reason_held":          "This advice is provisional. The latest Energy estimate is from %s.",
	"energy_reason_optimal":       "Morning energy supports your usual activity.",
	"energy_reason_low_capacity":  "Your body needs an easier day today. Keep it light.",
	"energy_reason_high_stress":   "Your body is under strain today: your heart readings differ from your usual. Skip hard workouts.",
	"energy_reason_acwr_spike":    "You've already done a lot today: %.0f%% of a typical day this month. A hard workout would be too much.",

	// v2.2 stress-flag verdict overrides — STRESS_MEASUREMENT.md §4.3.
	"energy_reason_illness_signature":           "Temperature, breathing and HRV together suggest your body may be fighting something. Rest today and watch how you feel.",
	"energy_reason_recovery_debt":               "Overnight HRV was lower and resting heart rate higher than usual. Possible causes include training, alcohol, late meals or early illness. Keep today light.",
	"energy_reason_illness_suspicion_moderate":  "Your body shows signs you may be getting sick, so stick to light activity today.",
	"energy_reason_illness_suspicion_high":      "Several signs look like you may be getting sick, so rest today.",
	"illness_reason_autonomic_moderate":         "Your body has shown extra strain on several recent days, even during normal activity. This can happen before an illness or during recovery. It is not a diagnosis.",
	"illness_reason_autonomic_low":              "One sign of strain on your body is outside its usual range. This is not a diagnosis.",
	"illness_reason_high":                       "Multiple wearable signals are consistent with respiratory stress or illness. This is not a diagnosis.",
	"illness_reason_moderate":                   "Some wearable signals are consistent with respiratory stress or illness. This is not a diagnosis.",
	"illness_reason_low":                        "One mild wearable signal is outside its usual range. This is not a diagnosis.",
	"illness_reason_none":                       "No converging wearable evidence of acute respiratory stress or illness.",
	"energy_reason_autonomic_prodrome_moderate": "Your body has been under extra strain for several days, so stick to light activity today.",

	// v2.2 hero-row stress-flag chips.
	"stress_flags_aria":                         "Strain signals",
	"stress_flag_illness_signature_label":       "Illness signs",
	"stress_flag_illness_signature_desc":        "Temperature, breathing and HRV changed the way they do when you get sick. Rest and watch how you feel.",
	"stress_flag_recovery_debt_label":           "Weaker overnight recovery",
	"stress_flag_recovery_debt_desc":            "Your body didn't fully recover overnight: HRV is lower and resting heart rate higher than usual. Keep today light.",
	"stress_flag_parasympathetic_rebound_label": "Higher pulse and HRV",
	"stress_flag_parasympathetic_rebound_desc":  "Both measurements are above your usual range.",
	"stress_flag_acute_stress_label":            "Short heart-rate jump",
	"stress_flag_acute_stress_desc":             "For about an hour your pulse was much higher than usual. Nothing to do.",
	"stress_flag_sustained_load_label":          "Long strain",
	"stress_flag_sustained_load_desc":           "Your pulse stayed above your usual for 4 hours or more in a row. Give yourself a break.",
	"stress_flag_stale_stress_label":            "Not enough pulse data",
	"stress_flag_stale_stress_desc":             "Your watch recorded less than 8 hours of pulse today, so daytime strain wasn't counted. Wear the watch during the day for a better estimate.",
	"stress_flag_data_accruing_label":           "Day in progress",
	"stress_flag_data_accruing_desc":            "We'll rate strain on your heart once the watch has about 8 hours of pulse. Nothing to do.",
	"stress_flag_calibration_warmup_label":      "Still learning you",
	"stress_flag_calibration_warmup_desc":       "A few more days of data are needed to know what's normal for you. Until then, advice may be cautious.",

	// Subjective morning check-in (inbox prompt).
	"checkin_prompt_text":        "How are you feeling this morning?",
	"checkin_btn_great":          "Great",
	"checkin_btn_ok":             "OK",
	"checkin_btn_meh":            "Not great",
	"checkin_btn_sick":           "Unwell",
	"checkin_ack_great":          "Logged: Great. Have a good one.",
	"checkin_ack_ok":             "Logged: OK.",
	"checkin_ack_meh":            "Logged: Not great. Take it easy today.",
	"checkin_ack_sick":           "Logged: Unwell. Rest up.",
	"checkin_ack_saved":          "Thanks, your answer was saved.",
	"checkin_ack_late":           "Thanks, your answer was saved.",
	"wake_feedback_prompt":       "It looks like you woke up at %s. Is that right?",
	"wake_feedback_btn_yes":      "Yes",
	"wake_feedback_btn_earlier":  "Earlier",
	"wake_feedback_btn_later":    "Later",
	"wake_feedback_btn_returned": "I went back to sleep",
	"wake_feedback_ack_yes":      "Thanks, wake time confirmed.",
	"wake_feedback_ack_adjust":   "Thanks, this helps us guess your wake time better.",

	// Proactive context prompts. Answers are categorical only; never store
	// free text or the concrete real-world event behind the anomaly.
	"context_prompt_low_sleep_text":           "Your last sleep was much shorter than usual. Was something unusual going on?",
	"context_prompt_btn_poor_sleep_context":   "Bad sleep",
	"context_prompt_btn_stress_context":       "Stress",
	"context_prompt_btn_travel_context":       "Travel",
	"context_prompt_btn_unknown_context":      "Not sure",
	"context_prompt_btn_skip_context":         "Skip",
	"context_prompt_ack_saved":                "Saved for future reports.",
	"context_prompt_ack_skipped":              "No context saved.",
	"context_prompt_ack_expired":              "This question is no longer current.",
	"context_prompt_label_poor_sleep_context": "Marked: slept badly.",
	"context_prompt_label_stress_context":     "Marked: stress.",
	"context_prompt_label_travel_context":     "Marked: travel.",
	"context_prompt_label_unknown_context":    "Marked: reason unknown.",
	"tg_context_notes":                        "Your notes",

	"energy_note_capacity":              "morning energy: what was left from yesterday plus sleep (%s)",
	"energy_component_morning_capacity": "Morning energy",
	"energy_component_activity_load":    "Activity today vs your usual month",
	"energy_component_autonomic_stress": "Body strain (resting heart rate and HRV)",

	"details": "Details",

	// Report sections
	"tg_morning_header":              "Morning report",
	"tg_evening_header":              "Day so far",
	"tg_readiness":                   "Recovery",
	"tg_preliminary":                 "Preliminary",
	"tg_readiness_today":             "today",
	"tg_readiness_trend":             "7-day trend",
	"tg_today":                       "Today so far",
	"tg_morning_today":               "Today",
	"tg_morning_metrics":             "At a glance",
	"tg_morning_metrics_preliminary": "Energy and recovery may still change: your night may not have been recorded fully.",
	"tg_morning_as_of_date":          "As of %s",
	"tg_morning_metrics_as_of_date":  "Energy and recovery may still change: this report uses data from %s.",
	"tg_sleep_average":               "average of recent nights (up to 7)",
	"tg_morning_why":                 "Why",
	"tg_morning_updated":             "Updated",
	"tg_source_watch":                "Watch",
	"tg_source_activity":             "Activity",
	"tg_source_sleep":                "Sleep",
	"tg_yesterday":                   "Yesterday",
	"tg_recommendation":              "Plan for today",
	"tg_alerts":                      "Worth a look",
	"tg_sources":                     "Sources",
	"tg_energy":                      "Energy",
	"tg_energy_morning":              "It was %d this morning",
	"tg_energy_morning_dated":        "On %s it was %d in the morning",
	"score_of_100":                   "%d of 100",
	"tg_no_data":                     "No fresh data yet.",
	"tg_warn_stale":                  "<i>Your last data is %d day(s) old. Open the app on your phone to send new data.</i>",
	"tg_warn_no_sleep":               "<i>No sleep for last night yet. Open the app on your phone to update your data.</i>",
	"tg_warn_no_activity":            "<i>No activity data for today yet.</i>",
	"tg_latest_activity":             "Latest activity · %s",
	"tg_vs_yesterday_up":             "+%.0f%% vs yesterday",
	"tg_vs_yesterday_down":           "%.0f%% vs yesterday",

	// Per-metric "device off" banners. %s is the localised duration ("36h",
	// "2 days") computed at render time.
	"tg_watch_off":     "🔕 <b>Apple Watch hasn't sent data</b> for %s, so recovery can't be rated. Wear your watch and the data will appear.",
	"tg_phone_off":     "📵 <b>Your phone hasn't sent steps</b> for %s, so activity is skipped. Open the app on your phone to update your data.",
	"tg_sleep_silence": "😴 <b>No sleep recorded</b> — the last night with data was %s ago. Wear your watch to bed.",
	"tg_dur_hours":     "%d h",
	"tg_dur_days":      "%d days",

	// Weekly data-quality digest
	"tg_digest_header":     "🔬 Weekly data quality",
	"tg_digest_clean":      "All good: no odd readings in the last %d days.",
	"tg_digest_impossible": "🚫 <b>Readings that can't be right</b> (sensor slips, left out of calculations)",
	"tg_digest_suspect":    "⚠️ <b>Unusual readings</b>: far outside your normal range and left out of calculations",
	"tg_digest_missed":     "😴 <b>Nights with no sleep data</b>",
	"tg_digest_watch_off":  "🔕 <b>Watch off</b> for about %d h this week",
	"tg_digest_more_in_ui": "<i>Details are on the admin page.</i>",

	// Onboarding nudge — sent once per week while a tenant has ≥30 days
	// of complete daily_scores but <10 backfilled energy_snapshots.
	"tg_energy_backfill_nudge_header": "📊 Advice can fit you better",
	"tg_energy_backfill_nudge_body":   "You have {complete} days of full history, but energy was calculated for only {backfilled} of them. Until the history is recalculated, the rest / moderate / go-harder advice uses average cut-offs instead of yours and may be off.",
	"tg_energy_backfill_nudge_cta":    "Open Settings → recalculate energy history",

	// Monthly stress-validation nudge — fires once when the §4.5
	// rubric verdict transitions to "validated". Surfaces the
	// actionable signal that β may now be tuned per §6 Q3.
	"tg_stress_validation_header": "🎯 Stress score checked",
	"tg_stress_validation_body":   "Stress and recovery measures showed an association last month. This observation alone does not justify changing energy drain settings.",
	"tg_stress_validation_cta":    "Open the admin page → stress score check",
}
