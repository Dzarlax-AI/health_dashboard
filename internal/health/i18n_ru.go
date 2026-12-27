package health

// Russian copy rules (see i18n_copy_test.go): address the reader as «ты»
// without assuming gender, say what a signal means before the number, and
// end every warning with an action. No Latin words except the allowlisted
// brand and unit names; heart-rate variability is «вариабельность пульса
// (ВСР)» on first mention and «ВСР» afterwards.
var ru = LangStrings{
	"admin_notify_daytime_title":   "Важные изменения в течение дня",
	"admin_notify_daytime_enabled": "Включить дневные сообщения",
	"admin_notify_daytime_hint":    "По умолчанию выключено. Не больше двух сообщений в день, не чаще раза в час. Время — в твоём часовом поясе. Обычный расход энергии сообщений не вызывает.",
	"admin_notify_daytime_start":   "С (час)",
	"admin_notify_daytime_end":     "До (час)",
	"admin_notify_save_error":      "Настройки не сохранились. Проверь часы дневных сообщений и попробуй ещё раз.",
	"ai_block_energy_header":       "Энергия",

	"readiness_optimal": "Оптимально",
	"readiness_fair":    "Умеренно",
	"readiness_low":     "Низкая",
	"tip_optimal":       "Хороший день для тренировки или важных дел.",
	"tip_fair":          "Есть небольшие отклонения от обычного. Подойдёт умеренная активность.",
	"tip_low":           "Сегодня главное — восстановление: пей воду, отдыхай, обойдись без интенсивных нагрузок.",

	// The single recommendation on the main screen.
	"dashboard_guidance_summary_push_hard":              "Сегодня есть силы на серьёзную нагрузку.",
	"dashboard_guidance_summary_moderate":               "Сегодня лучше держать комфортный темп.",
	"dashboard_guidance_summary_active_recovery":        "Сегодня выбери лёгкое движение и отдых.",
	"dashboard_guidance_summary_rest":                   "Сегодня поставь восстановление на первое место.",
	"dashboard_guidance_reason_readiness_pending":       "Данные о восстановлении ещё приходят, поэтому сегодня лучше обычная нагрузка без тяжёлой тренировки.",
	"dashboard_guidance_reason_readiness_capped":        "Восстановление ограничено: {cap}. Поэтому сегодня лучше обычная нагрузка без тяжёлой тренировки.",
	"dashboard_guidance_cap_stress_headline":            "организм под нагрузкой",
	"dashboard_guidance_cap_sleep_debt_headline":        "накопленный недосып",
	"dashboard_guidance_cap_illness_suspicion_high":     "признаки возможной болезни",
	"dashboard_guidance_cap_illness_suspicion_moderate": "намёк на возможную болезнь",
	"dashboard_guidance_cap_generic":                    "другое ограничение",
	"dashboard_guidance_reason_sleep_partial":           "Сон записан, но части подробностей нет, поэтому сегодня лучше обычная нагрузка без тяжёлой тренировки.",
	"dashboard_guidance_reason_sleep_low":               "Запись сна пока неполная, поэтому сегодня лучше обычная нагрузка без тяжёлой тренировки.",
	"dashboard_guidance_reason_sleep_missing":           "Сон за эту ночь ещё не пришёл с часов, поэтому сегодня лучше без тяжёлой тренировки. Открой приложение на телефоне, чтобы обновить данные.",

	// Per-section status labels (BriefingSection.Status) — surfaced via
	// EnrichLabels so iOS / web consumers don't maintain a parallel i18n
	// table for the good/fair/low enum.
	"section_status_good": "Хорошо",
	"section_status_fair": "Средне",
	"section_status_low":  "Низко",

	"sec_recovery": "Восстановление",
	"sec_sleep":    "Сон",
	"sec_activity": "Активность",
	"sec_cardio":   "Сердце и дыхание",

	// AI block headers — see i18n_en.go for the rationale on keeping
	// these independent of the sec_* section names.
	"ai_block_sleep_header":          "Сон",
	"ai_block_yesterday_header":      "Вчера",
	"ai_block_recovery_header":       "Восстановление",
	"ai_block_recommendation_header": "План на сегодня",

	"lbl_hrv":              "Вариабельность пульса (ВСР)",
	"lbl_vs_avg":           "к среднему",
	"lbl_resting_hr":       "Пульс покоя",
	"lbl_hrv_night":        "Вариабельность пульса (ВСР) во сне",
	"lbl_resting_hr_night": "Пульс во сне",
	"lbl_duration":         "Продолжительность",
	"lbl_deep_sleep":       "Глубокий сон",
	"lbl_rem":              "Быстрый сон (REM)",
	"lbl_nap_badge":        "+%d мин днём",
	"lbl_steps":            "Шаги",
	"lbl_active_cal":       "Активные калории",
	"lbl_exercise":         "Упражнения",
	"lbl_blood_o2":         "Кислород в крови",
	"lbl_vo2":              "Кардиоформа (VO2 max)",
	"lbl_resp":             "Частота дыхания",

	"hrv_note_stable": "примерно как обычно",
	"hrv_note_good":   "выше обычного — хороший знак",
	"hrv_note_low":    "ниже обычного — возможна усталость",

	"rhr_note_normal": "как обычно",
	"rhr_note_low":    "ниже обычного — организм хорошо отдохнул",
	"rhr_note_high":   "выше обычного — возможен стресс или неполное восстановление",

	"rec_summary_good":              "Восстановление хорошее, организм готов к активности.",
	"rec_summary_fair":              "Восстановление среднее. Сегодня лучше держать умеренный темп.",
	"rec_summary_low":               "Организму нужно больше отдыха. Сегодня обойдись без перегрузок.",
	"rec_summary_fair_stress":       "ВСР и пульс покоя по отдельности в норме, но другие показатели говорят о накопленной нагрузке. Сегодня — лёгкий день.",
	"rec_summary_fair_stress_night": "ВСР и пульс во сне по отдельности в норме, но другие показатели говорят о накопленной нагрузке. Сегодня — лёгкий день.",

	"sleep_dur_stable": "как обычно",
	"sleep_dur_more":   "больше обычного — отлично",
	"sleep_dur_less":   "меньше обычного",

	"sleep_deep_good": "хорошая доля глубокого сна",
	"sleep_deep_low":  "глубокого сна мало, а именно он восстанавливает организм",

	"sleep_rem_good": "нормальная доля быстрого сна",
	"sleep_rem_low":  "доля быстрого сна небольшая",

	// Sleep regularity detail
	"lbl_sleep_regularity": "Постоянство режима сна",
	"sleep_reg_regular":    "ты ложишься очень регулярно — это хорошо для бодрости",
	"sleep_reg_moderate":   "время сна немного плавает — старайся ложиться в одно и то же время",
	"sleep_reg_irregular":  "время сна сильно плавает — постоянный режим помогает высыпаться",

	"sleep_summary_good": "В среднем %s за ночь — сон хороший.",
	"sleep_summary_fair": "В среднем %s за ночь — неплохо, но можно лучше.",
	"sleep_summary_low":  "В среднем всего %s за ночь. Попробуй ложиться раньше.",

	"steps_note_normal": "как обычно",
	"steps_note_good":   "активнее обычного — так держать",
	"steps_note_low":    "заметно меньше шагов, чем обычно",

	"cal_note_high":   "больше обычного",
	"cal_note_low":    "меньше обычного",
	"cal_note_normal": "как обычно",

	"ex_note_good": "дневная норма выполнена",
	"ex_note_low":  "цель — 30 минут активности в день",

	"act_summary_good": "В среднем %s шагов в день — активность хорошая.",
	"act_summary_fair": "Около %s шагов в день — немного меньше обычного.",
	"act_summary_low":  "Всего %s шагов в день. Постарайся сегодня больше двигаться.",

	"spo2_note_good": "в норме",
	"spo2_note_low":  "немного низко — стоит последить",

	"vo2_note_stable":  "кардиоформа стабильна",
	"vo2_note_good":    "растёт — форма улучшается",
	"vo2_note_decline": "немного снизилась — продолжай кардиотренировки",

	"resp_note_normal":  "в норме (12–20)",
	"resp_note_outside": "вне обычных значений — последи за самочувствием",

	"cardio_summary_good": "Показатели сердца и дыхания в норме.",
	"cardio_summary_fair": "Некоторые показатели немного отклонились — продолжай следить.",
	"cardio_summary_low":  "Несколько показателей требуют внимания. Стоит показаться врачу.",

	"unit_steps_day": "%s/день",
	"unit_min_day":   "%s мин/день",
	"unit_hrs_night": "%s за ночь",
	"unit_pct_total": "%.0f%% от общего",
	"unit_ms":        "мс",
	"unit_bpm":       "уд/мин",
	"unit_steps":     "шагов",
	"unit_kcal":      "ккал",
	"unit_min":       "мин",

	// Durations: hours and minutes, never decimal hours.
	"fmt_duration_hm": "%d ч %d мин",
	"fmt_duration_h":  "%d ч",
	"fmt_duration_m":  "%d мин",

	// Headline (cross-metric signal of the day)
	"headline_stress_title":                              "Организм под нагрузкой",
	"headline_stress_detail":                             "Сразу несколько показателей говорят о нагрузке: %s. Сегодня лучше снизить интенсивность.",
	"headline_part_rhr":                                  "пульс покоя %.0f уд/мин (на %.0f выше обычного)",
	"headline_part_night_hr":                             "пульс во сне %.0f уд/мин (на %.0f выше обычного)",
	"headline_part_hrv":                                  "вариабельность пульса (ВСР) %.0f мс — ниже обычного",
	"headline_part_sleep":                                "сон %s",
	"headline_part_awake":                                "без сна ночью %s",
	"headline_sleep_debt_title":                          "Недосып",
	"headline_sleep_debt_detail":                         "Прошлой ночью — %s, это меньше 7 ч. Одна короткая ночь не страшна; постарайся сегодня лечь пораньше.",
	"headline_stable_title":                              "Сегодня всё в норме",
	"headline_stable_detail":                             "Главные показатели близки к твоим обычным. Ничего менять не нужно.",
	"headline_dev_heart_rate_variability_above_baseline": "Вариабельность пульса (ВСР) выше обычной",
	"headline_dev_heart_rate_variability_below_baseline": "Вариабельность пульса (ВСР) ниже обычной",
	"headline_dev_resting_heart_rate_above_baseline":     "Пульс покоя выше обычного",
	"headline_dev_resting_heart_rate_below_baseline":     "Пульс покоя ниже обычного",
	"headline_dev_night_heart_rate_above_baseline":       "Пульс во сне выше обычного",
	"headline_dev_night_heart_rate_below_baseline":       "Пульс во сне ниже обычного",
	"headline_dev_sleep_total_above_baseline":            "Сон был дольше обычного",
	"headline_dev_sleep_total_below_baseline":            "Сон был короче обычного",
	"headline_dev_generic":                               "Показатель отличается от обычного",
	"headline_dev_detail":                                "Сегодня %s, обычно около %s.",
	"headline_dev_action_positive":                       "Ничего менять не нужно.",
	"headline_dev_action_info":                           "Если чувствуешь усталость, сбавь темп.",
	"headline_dev_action_warning":                        "Сегодня — лёгкий день.",

	// Energy Bank (action prescription)
	"energy_label":          "Запас энергии",
	"energy_hourly_label":   "Последние 72 часа",
	"energy_capacity_label": "Энергия на сегодня",
	"energy_current_label":  "Доступно сейчас",
	"energy_drain_label":    "Уже потрачено",
	"trend_vs_7d":           "к 7 дн.",
	"trend_vs_usual":        "к обычному",

	"energy_verdict_push_hard":         "Можно интенсивно",
	"energy_availability_preliminary":  "предварительно",
	"energy_verdict_moderate":          "Умеренный день",
	"energy_verdict_active_recovery":   "Лёгкое восстановление",
	"energy_verdict_insufficient_data": "Недостаточно данных",
	"energy_reason_insufficient_data":  "Для оценки энергии нужны свежие данные за ночь.",
	"energy_reason_readiness_only":     "Основание для совета — сегодняшняя оценка готовности.",
	"energy_verdict_rest":              "День отдыха",

	"energy_reason_full_capacity": "Восстановление хорошее, и энергии хватает на тренировку посильнее. Если чувствуешь усталость, обычный темп тоже подойдёт.",
	"energy_reason_held":          "Совет предварительный. Последняя оценка энергии за %s.",
	"energy_reason_optimal":       "Утренний запас энергии позволяет выбрать обычную нагрузку.",
	"energy_reason_low_capacity":  "Организму сегодня нужен лёгкий день. Держи нагрузку небольшой.",
	"energy_reason_high_stress":   "Организм сегодня под нагрузкой: показатели сердца отличаются от обычных. Лучше обойтись без тяжёлых тренировок.",
	"energy_reason_acwr_spike":    "Активности сегодня уже много: %.0f%% от обычного дня за месяц. Тяжёлая тренировка будет лишней.",

	// v2.2 stress-flag verdict overrides — STRESS_MEASUREMENT.md §4.3.
	"energy_reason_illness_signature":           "Температура, дыхание и ВСР вместе указывают, что организм, возможно, борется с инфекцией. Сегодня лучше отдохнуть и последить за самочувствием.",
	"energy_reason_recovery_debt":               "Ночью ВСР была ниже обычной, а пульс покоя выше. Причиной могут быть нагрузка, алкоголь, поздняя еда или начало болезни. Сегодня держи день лёгким.",
	"energy_reason_illness_suspicion_moderate":  "Организм подаёт признаки возможной болезни, поэтому сегодня лучше только лёгкая активность.",
	"energy_reason_illness_suspicion_high":      "Несколько признаков похожи на начало болезни, поэтому сегодня лучше отдохнуть.",
	"illness_reason_autonomic_moderate":         "В последние дни организм несколько раз был под повышенной нагрузкой даже при обычной активности. Так бывает перед болезнью или во время восстановления. Это не диагноз.",
	"illness_reason_autonomic_low":              "Один показатель нагрузки на организм вышел за обычный диапазон. Это не диагноз.",
	"illness_reason_high":                       "Несколько показателей с часов похожи на признаки респираторной нагрузки или болезни. Это не диагноз.",
	"illness_reason_moderate":                   "Часть показателей с часов похожа на признаки респираторной нагрузки или болезни. Это не диагноз.",
	"illness_reason_low":                        "Один показатель с часов немного вышел за обычный диапазон. Это не диагноз.",
	"illness_reason_none":                       "Показатели с часов не указывают на респираторную нагрузку или болезнь.",
	"energy_reason_autonomic_prodrome_moderate": "В последние дни организм несколько раз был под повышенной нагрузкой, поэтому сегодня лучше только лёгкая активность.",

	// v2.2 hero-row stress-flag chips.
	"stress_flags_aria":                         "Сигналы нагрузки",
	"stress_flag_illness_signature_label":       "Признаки болезни",
	"stress_flag_illness_signature_desc":        "Температура, дыхание и ВСР изменились так, как бывает при болезни. Отдохни и последи за самочувствием.",
	"stress_flag_recovery_debt_label":           "Слабее восстановление ночью",
	"stress_flag_recovery_debt_desc":            "За ночь организм не восстановился полностью: ВСР ниже, а пульс покоя выше обычного. Сегодня — лёгкий день.",
	"stress_flag_parasympathetic_rebound_label": "Пульс и ВСР выше обычного",
	"stress_flag_parasympathetic_rebound_desc":  "Оба показателя выше личной нормы.",
	"stress_flag_acute_stress_label":            "Короткий скачок пульса",
	"stress_flag_acute_stress_desc":             "Около часа пульс был заметно выше обычного. Ничего делать не нужно.",
	"stress_flag_sustained_load_label":          "Долгая нагрузка",
	"stress_flag_sustained_load_desc":           "Пульс 4 часа подряд или дольше держался выше обычного. Дай себе передышку.",
	"stress_flag_stale_stress_label":            "Мало данных о пульсе",
	"stress_flag_stale_stress_desc":             "Часы записали пульс меньше чем за 8 часов, поэтому дневная нагрузка не учтена. Носи часы днём, чтобы оценка была точнее.",
	"stress_flag_data_accruing_label":           "День ещё идёт",
	"stress_flag_data_accruing_desc":            "Нагрузку на сердце оценим, когда часы запишут около 8 часов пульса. Ничего делать не нужно.",
	"stress_flag_calibration_warmup_label":      "Узнаём тебя",
	"stress_flag_calibration_warmup_desc":       "Нужно ещё несколько дней данных, чтобы понять, что для тебя норма. Пока советы могут быть осторожными.",

	// Subjective morning check-in (inbox prompt).
	"checkin_prompt_text":        "Как ты себя чувствуешь этим утром?",
	"checkin_btn_great":          "Отлично",
	"checkin_btn_ok":             "Нормально",
	"checkin_btn_meh":            "Так себе",
	"checkin_btn_sick":           "Нездоровится",
	"checkin_ack_great":          "Записано: отлично. Хорошего дня.",
	"checkin_ack_ok":             "Записано: нормально.",
	"checkin_ack_meh":            "Записано: так себе. Побереги себя сегодня.",
	"checkin_ack_sick":           "Записано: нездоровится. Отдыхай.",
	"checkin_ack_saved":          "Спасибо, ответ сохранён.",
	"checkin_ack_late":           "Спасибо, ответ сохранён.",
	"wake_feedback_prompt":       "Похоже, подъём был в %s. Верно?",
	"wake_feedback_btn_yes":      "Да",
	"wake_feedback_btn_earlier":  "Раньше",
	"wake_feedback_btn_later":    "Позже",
	"wake_feedback_btn_returned": "Потом снова был сон",
	"wake_feedback_ack_yes":      "Спасибо, время подтверждено.",
	"wake_feedback_ack_adjust":   "Спасибо, так мы точнее определим время подъёма.",

	// Proactive context prompts. Answers are categorical only; never store
	// free text or the concrete real-world event behind the anomaly.
	"context_prompt_low_sleep_text":           "Последний сон был заметно короче обычного. Было что-то особенное?",
	"context_prompt_btn_poor_sleep_context":   "Плохо спалось",
	"context_prompt_btn_stress_context":       "Стресс",
	"context_prompt_btn_travel_context":       "Поездка",
	"context_prompt_btn_unknown_context":      "Не знаю",
	"context_prompt_btn_skip_context":         "Пропустить",
	"context_prompt_ack_saved":                "Сохранено, учтём в следующих отчётах.",
	"context_prompt_ack_skipped":              "Ничего не сохранено.",
	"context_prompt_ack_expired":              "Этот вопрос уже неактуален.",
	"context_prompt_label_poor_sleep_context": "Отмечено: плохо спалось.",
	"context_prompt_label_stress_context":     "Отмечено: стресс.",
	"context_prompt_label_travel_context":     "Отмечено: поездка.",
	"context_prompt_label_unknown_context":    "Отмечено: причина неизвестна.",
	"tg_context_notes":                        "Твои отметки",

	"energy_note_capacity":              "утренний запас: остаток со вчера плюс сон (%s)",
	"energy_component_morning_capacity": "Утренний запас энергии",
	"energy_component_activity_load":    "Активность сегодня и обычная за месяц",
	"energy_component_autonomic_stress": "Нагрузка на организм (пульс покоя и ВСР)",

	"details": "Подробнее",

	// Report sections
	"tg_morning_header":              "Утренний отчёт",
	"tg_evening_header":              "Что накопилось за день",
	"tg_readiness":                   "Восстановление",
	"tg_preliminary":                 "Предварительно",
	"tg_readiness_today":             "сегодня",
	"tg_readiness_trend":             "за 7 дней",
	"tg_today":                       "Сегодня",
	"tg_morning_today":               "Сегодня",
	"tg_morning_metrics":             "Главное",
	"tg_morning_metrics_preliminary": "Цифры энергии и восстановления могут измениться: возможно, ночь записалась не полностью.",
	"tg_morning_as_of_date":          "По данным на %s",
	"tg_morning_metrics_as_of_date":  "Цифры энергии и восстановления могут измениться: отчёт основан на данных за %s.",
	"tg_sleep_average":               "среднее за последние ночи (до 7)",
	"tg_morning_why":                 "Почему",
	"tg_morning_updated":             "Обновлено",
	"tg_source_watch":                "Часы",
	"tg_source_activity":             "Активность",
	"tg_source_sleep":                "Сон",
	"tg_yesterday":                   "Вчера",
	"tg_recommendation":              "План на сегодня",
	"tg_alerts":                      "Обрати внимание",
	"tg_sources":                     "Источники",
	"tg_energy":                      "Энергия",
	"tg_energy_morning":              "Утром было %d",
	"tg_energy_morning_dated":        "Утром %s было %d",
	"score_of_100":                   "%d из 100",
	"tg_no_data":                     "Свежих данных пока нет.",
	"tg_warn_stale":                  "<i>Последние данные — %d дн. назад. Открой приложение на телефоне, чтобы отправить новые.</i>",
	"tg_warn_no_sleep":               "<i>Сна за прошлую ночь пока нет. Открой приложение на телефоне, чтобы обновить данные.</i>",
	"tg_warn_no_activity":            "<i>Данных об активности за сегодня пока нет.</i>",
	"tg_latest_activity":             "Последняя активность · %s",
	"tg_vs_yesterday_up":             "+%.0f%% ко вчера",
	"tg_vs_yesterday_down":           "%.0f%% ко вчера",

	// Per-metric "device off" banners
	"tg_watch_off":     "🔕 <b>Apple Watch не присылают данные</b> уже %s, поэтому восстановление оценить нельзя. Надень часы, и данные появятся.",
	"tg_phone_off":     "📵 <b>Телефон не присылает шаги</b> уже %s, поэтому активность пропущена. Открой приложение на телефоне, чтобы обновить данные.",
	"tg_sleep_silence": "😴 <b>Сон не записан</b> — последняя ночь с данными была %s назад. Надевай часы на ночь.",
	"tg_dur_hours":     "%d ч",
	"tg_dur_days":      "%d дн.",

	// Weekly data-quality digest (operator only).
	"tg_digest_header":     "🔬 Качество данных за неделю",
	"tg_digest_clean":      "Всё в порядке: за последние %d дн. странных показаний не было.",
	"tg_digest_impossible": "🚫 <b>Показания, которых не может быть</b> (сбой датчика, в расчёты не входят)",
	"tg_digest_suspect":    "⚠️ <b>Необычные показания</b>: сильно выходят за обычный диапазон и в расчёты не входят",
	"tg_digest_missed":     "😴 <b>Ночи без данных о сне</b>",
	"tg_digest_watch_off":  "🔕 <b>Часы были сняты</b> около %d ч за неделю",
	"tg_digest_more_in_ui": "<i>Подробности — на странице администратора.</i>",

	// Onboarding nudge (operator only).
	"tg_energy_backfill_nudge_header": "📊 Можно точнее настроить советы",
	"tg_energy_backfill_nudge_body":   "Полная история есть за {complete} дн., но запас энергии посчитан только для {backfilled} из них. Пока история не пересчитана, советы «отдых / умеренно / интенсивно» опираются на средние пороги, а не на твои, и могут быть неточными.",
	"tg_energy_backfill_nudge_cta":    "Открыть Настройки → пересчёт истории энергии",

	// Monthly stress-validation nudge (operator only) — STRESS_MEASUREMENT.md §4.5.
	"tg_stress_validation_header": "🎯 Оценка стресса проверена",
	"tg_stress_validation_body":   "За прошлый месяц показатели стресса и восстановления менялись согласованно. Этого наблюдения недостаточно, чтобы менять настройки расхода энергии.",
	"tg_stress_validation_cta":    "Открыть страницу администратора → проверка оценки стресса",
}
